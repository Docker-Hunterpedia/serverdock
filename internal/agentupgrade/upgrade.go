package agentupgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/release/httpfetch"
)

// MaxVersionLen bounds the version an `agent_upgrade` request names.
const MaxVersionLen = 32

var versionRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`) })

// Refusal is an upgrade that was not started: its text is safe to show (it names no secret).
type Refusal struct{ Msg string }

func (r *Refusal) Error() string { return r.Msg }

// IsRefusal marks it for agentops.Refusal.
func (r *Refusal) IsRefusal() {}

func refuse(format string, a ...any) error { return &Refusal{Msg: fmt.Sprintf(format, a...)} }

// Source is where a release's files come from: the release server or, for a host with no route
// out, a directory (--from).
type Source interface {
	Small(ctx context.Context, name string, limit int64) ([]byte, error)
	Binary(ctx context.Context, name, path string, f release.File) error
}

// HTTPSource fetches from a base URL with the capped, no-downgrade-redirect fetcher.
type HTTPSource struct {
	Base    string // validated; the version is in the path
	Version string // "" for the latest
	Fetcher httpfetch.Fetcher
}

func (s HTTPSource) Small(ctx context.Context, name string, limit int64) ([]byte, error) {
	return s.Fetcher.FetchSmall(ctx, release.DownloadURL(s.Base, s.Version, name), limit)
}

func (s HTTPSource) Binary(ctx context.Context, name, path string, f release.File) error {
	return s.Fetcher.FetchBinary(ctx, release.DownloadURL(s.Base, s.Version, name), path, f)
}

// DirSource reads the same file names from a directory (air-gapped hosts). The files are
// verified exactly like downloaded ones.
type DirSource struct{ Dir string }

func (s DirSource) Small(_ context.Context, name string, limit int64) ([]byte, error) {
	f, err := os.Open(filepath.Join(s.Dir, name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", name, limit)
	}
	return b, nil
}

func (s DirSource) Binary(_ context.Context, name, path string, f release.File) error {
	in, err := os.Open(filepath.Join(s.Dir, name))
	if err != nil {
		return err
	}
	defer in.Close()
	return writeVerified(in, path, f)
}

// Upgrader runs one agent upgrade at a time.
type Upgrader struct {
	Layout  Layout
	Version string // this program's version
	Floor   string // this program's own floor
	Edge    bool   // the full binary (main manifest) or the slim agent (agent manifest)
	// Source returns where the files of the named version come from ("" for the latest). It is
	// built by the caller from the base URL recorded at install, never from the hub.
	Source func(version string) Source
	GOOS   string
	GOARCH string
	Keys   func() (*release.KeySet, error)
	// RootKeys is the root-owned key directory (RootTrusts): the release's signing key must be in it
	// and not retired, whoever embedded what.
	RootKeys string
	Hooks    Hooks
	// SelfCheck runs the new program's self-check and returns the version it reports.
	SelfCheck func(ctx context.Context, path string) (string, error)
	// FreeBytes returns the free space of the directory.
	FreeBytes func(dir string) (uint64, error)

	mu      sync.Mutex
	running bool
}

// Request is one upgrade.
type Request struct {
	Version    string // required from the hub; "" (latest) only by hand
	Downgrade  bool   // by hand only (--downgrade-to): allows an older version
	BelowFloor bool   // never from the hub
}

// Result is what the hub is told: accepted, and the two versions.
type Result struct {
	Accepted bool   `json:"accepted"`
	From     string `json:"from"`
	To       string `json:"to"`
	// Noop is true for the answer to a request whose trial is already running: nothing was done.
	Noop bool `json:"-"`
}

// Upgrade verifies, downloads and swaps. On success the new program is in place; the caller
// ends the process (after answering) so the supervisor starts it.
func (u *Upgrader) Upgrade(ctx context.Context, req Request) (Result, error) {
	if err := u.Layout.Check(); err != nil {
		return Result{}, refuse("%v", err)
	}
	if req.Version != "" && (len(req.Version) > MaxVersionLen || !versionRe().MatchString(req.Version)) {
		return Result{}, refuse("the version must look like 0.1.0")
	}
	u.mu.Lock()
	if u.running {
		u.mu.Unlock()
		return Result{}, refuse("an upgrade is already running")
	}
	u.running = true
	u.mu.Unlock()
	defer func() { u.mu.Lock(); u.running = false; u.mu.Unlock() }()
	// And no other process (the op and a manual upgrade) at the same time.
	unlock, err := u.Layout.lock()
	if err != nil {
		var ref *Refusal
		if errors.As(err, &ref) {
			return Result{}, err
		}
		return Result{}, refuse("the upgrade lock could not be taken: %v", err)
	}
	defer unlock()

	// A trial that is running: the same version is already accepted; anything else waits.
	if st, ok, err := ReadState(u.Layout); err == nil && ok && (st.Phase == PhaseTrial || st.Phase == PhaseHubTimeout) && (st.To == u.Version || st.From == u.Version) {
		if st.To == u.Version && req.Version == u.Version {
			return Result{Accepted: true, From: st.From, To: st.To, Noop: true}, nil
		}
		return Result{}, refuse("the upgrade from %s to %s is still on trial", st.From, st.To)
	}
	if req.Version != "" {
		c, err := release.CompareVersions(req.Version, u.Version)
		if err != nil {
			return Result{}, refuse("the version is not valid")
		}
		switch {
		case c == 0:
			return Result{}, refuse("this agent already runs %s", u.Version)
		case c < 0 && !req.Downgrade:
			return Result{}, refuse("%s is older than this agent (%s); a downgrade is done by hand on the server", req.Version, u.Version)
		}
		if !req.BelowFloor && floorAbove(u.Floor, req.Version) {
			return Result{}, refuse("%s is below this agent's security floor %s", req.Version, u.Floor)
		}
	}
	src := u.Source(req.Version)
	if src == nil {
		return Result{}, refuse("no release source is set")
	}
	keys, err := u.Keys()
	if err != nil || !keys.Usable() {
		return Result{}, refuse("this program has no usable release keys")
	}
	manifestName, sigName := release.AgentManifestName, release.AgentSigName
	if u.Edge {
		manifestName, sigName = "serverdock-release.txt", "serverdock-release.txt.sig"
	}
	mb, err := src.Small(ctx, manifestName, release.MaxManifestSize)
	if err != nil {
		return Result{}, refuse("the release manifest could not be read: %v", err)
	}
	sb, err := src.Small(ctx, sigName, release.MaxSignatureSize)
	if err != nil {
		return Result{}, refuse("the release signature could not be read: %v", err)
	}
	var m *release.Manifest
	var keyID string
	var bf release.File
	var found bool
	if u.Edge {
		m, keyID, err = release.Check(mb, sb, keys)
	} else {
		m, keyID, err = release.CheckAgent(mb, sb, keys)
	}
	if err != nil {
		return Result{}, refuse("the release could not be verified, so nothing was installed: %v", err)
	}
	if err := RootTrusts(u.RootKeys, keyID); err != nil {
		return Result{}, refuse("%v; nothing was installed", err)
	}
	if u.Edge {
		bf, found = m.FindBinary(u.goos(), u.goarch())
	} else {
		bf, found = m.FindAgent(u.goos(), u.goarch())
	}
	if !found {
		return Result{}, refuse("the release has no program for %s %s", u.goos(), u.goarch())
	}
	if req.Version != "" && m.Version != req.Version {
		return Result{}, refuse("the signed manifest is for %s, not %s", m.Version, req.Version)
	}
	c, err := release.CompareVersions(m.Version, u.Version)
	if err != nil || (c == 0) || (c < 0 && !req.Downgrade) {
		return Result{}, refuse("the release %s is not newer than this agent (%s)", m.Version, u.Version)
	}
	if !req.BelowFloor && floorAbove(u.Floor, m.Version) {
		return Result{}, refuse("%s is below this agent's security floor %s", m.Version, u.Floor)
	}
	// Room for the new program, the link-less copy of the old one, and the check: 2.5 times.
	if u.FreeBytes != nil {
		if free, err := u.FreeBytes(filepath.Dir(u.Layout.Binary)); err == nil && free < uint64(bf.Size)*5/2 {
			return Result{}, refuse("not enough free space for the new program (%d bytes needed)", uint64(bf.Size)*5/2)
		}
	}
	newPath := u.Layout.New()
	_ = os.Remove(newPath)
	if err := src.Binary(ctx, bf.Name, newPath, bf); err != nil {
		_ = os.Remove(newPath)
		return Result{}, refuse("the program could not be downloaded or did not match the manifest: %v", err)
	}
	if err := os.Chmod(newPath, 0o755); err != nil {
		_ = os.Remove(newPath)
		return Result{}, err
	}
	got, err := u.selfCheck(ctx, newPath)
	if err != nil || got != m.Version {
		_ = os.Remove(newPath)
		if err == nil {
			err = fmt.Errorf("it reports version %q, not %s", got, m.Version)
		}
		return Result{}, refuse("the new program failed its self-check, so nothing was swapped: %v", err)
	}
	if err := Swap(u.Layout, u.Version, m.Version, m.Floor, u.Hooks); err != nil {
		return Result{}, fmt.Errorf("the swap failed: %w", err)
	}
	return Result{Accepted: true, From: u.Version, To: m.Version}, nil
}

func (u *Upgrader) goos() string {
	if u.GOOS != "" {
		return u.GOOS
	}
	return runtime.GOOS
}

func (u *Upgrader) goarch() string {
	if u.GOARCH != "" {
		return u.GOARCH
	}
	return runtime.GOARCH
}

func (u *Upgrader) selfCheck(ctx context.Context, path string) (string, error) {
	if u.SelfCheck != nil {
		return u.SelfCheck(ctx, path)
	}
	return RunSelfCheck(ctx, path, u.Edge)
}

// RunSelfCheck runs `PATH version --self-check` (--json for none) with a clean environment, a
// time limit and a size limit, and returns the version it reports.
func RunSelfCheck(ctx context.Context, path string, edge bool) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "version", "--self-check")
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	out, err := cmd.Output()
	if err != nil {
		return "", errors.New("it did not run cleanly")
	}
	if len(out) > 64<<10 {
		return "", errors.New("its output is too long")
	}
	var v struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(out, &v); err != nil || v.Version == "" {
		return "", errors.New("its output is not readable")
	}
	return v.Version, nil
}
