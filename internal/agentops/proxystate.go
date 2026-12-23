package agentops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// DATA/proxy-state.json (plan 0031 D7): the last route list an edge proxy applied, so a
// remote server that reboots while the hub is down serves its apps again. The result is
// the truth: it is written after each successful proxy_apply, and a failed write does not
// fail the apply (the result says saved:false and why). When the state that could not be
// saved protects an app, the older file is removed too (plan 0040): a restart must not serve
// it, so that server's apps wait for the hub. It holds no key, because uploaded
// certificates are refused on a remote server; the salted hashes of site logins (plan 0037)
// are in it, and only the agent's own user can read it.

// ProxyStateFile is the file name inside the data directory.
const ProxyStateFile = "proxy-state.json"

// ProxyStateVersion is the newest version this binary reads. A later version adds fields
// behind a higher number, which an older binary refuses whole.
const ProxyStateVersion = 3

// The older versions. proxyStatePlain is written when a binary from before the site rules may
// serve every app of the file, proxyStateLogins when a site asks for a login: such a binary
// refuses it whole, so after a downgrade a protected site is never served open from the file.
const (
	proxyStatePlain  = 1
	proxyStateLogins = 2
)

// stateVersion is the one rule of the version a state is written with (plan 0040): 3 when an
// app is closed without its protection, or a name uses the tunnel, a wildcard or DNS-01
// (plan 0041), since an older binary ignores those fields.
func stateVersion(a ApplyArgs) int {
	closed := slices.ContainsFunc(a.Routes, func(r Route) bool { return r.Closed }) ||
		slices.ContainsFunc(a.Domains, func(d DomainSpec) bool { return d.Closed })
	switch {
	case closed || a.needsNewNames():
		return ProxyStateVersion
	case a.protects():
		return proxyStateLogins
	}
	return proxyStatePlain
}

// maxProxyStateBytes bounds the file, written and read.
const maxProxyStateBytes = 1 << 20

type proxyStateFile struct {
	V         int             `json:"v"`
	AppliedAt string          `json:"applied_at"`
	Args      json.RawMessage `json:"args"`
}

// ProxyStateStore keeps the saved state of one data directory and whether the last write
// worked (server_info's proxy_state). The zero value is not usable: use NewProxyStateStore.
type ProxyStateStore struct {
	path string
	now  func() time.Time
	euid int // the user the agent runs as: the file must be owned by it

	remove func(string) error // os.Remove; a test makes it fail

	mu     sync.Mutex
	saved  bool
	reason string
}

// NewProxyStateStore returns a store for DATA/proxy-state.json under dataDir.
func NewProxyStateStore(dataDir string) *ProxyStateStore {
	return &ProxyStateStore{path: filepath.Join(dataDir, ProxyStateFile), now: time.Now, euid: os.Geteuid(), saved: true, remove: os.Remove}
}

// Status is "saved" and the reason when not: what server_info reports.
func (s *ProxyStateStore) Status() (bool, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saved, s.reason
}

// Save writes the state of a successful apply and records the outcome. It never returns an
// error: the caller puts the pair in the result.
func (s *ProxyStateStore) Save(a ApplyArgs) (saved bool, reason string) {
	err := s.write(a)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saved, s.reason = err == nil, ""
	if err != nil {
		s.reason = "the saved routes could not be written: " + errText(err) + s.dropOlder(a)
	}
	return s.saved, s.reason
}

// MarkStale records that an apply landed its routes but not its configuration, so the saved file
// is not what runs now. It writes no state.
func (s *ProxyStateStore) MarkStale(a ApplyArgs) (saved bool, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saved, s.reason = false, "the last apply did not load its domain settings; the saved routes are from an earlier apply"
	if more := s.dropOlder(a); more != "" {
		s.reason = "the last apply did not load its domain settings" + more
	}
	return s.saved, s.reason
}

// shields says whether an older file could open an app that a closes: a login, a closed app or
// the tunnel. A guard that closes nothing does not count: without the file every app here would
// wait for the hub. A wildcard or a block row does not either: block keeps the file safe for
// those.
func (a ApplyArgs) shields() bool {
	return a.protects() || a.Tunnel ||
		slices.ContainsFunc(a.Routes, func(r Route) bool { return r.Closed }) ||
		slices.ContainsFunc(a.Domains, func(d DomainSpec) bool { return d.Closed || d.Via != "" })
}

// dropOlder removes the saved file, or empties it, when a, which did not take its place,
// shields an app: served after a restart, the older file could open it. It returns what to
// add to the reason, "" when the older file may stay.
func (s *ProxyStateStore) dropOlder(a ApplyArgs) string {
	if !a.shields() {
		return ""
	}
	err := s.remove(s.path)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if err != nil {
		var f *os.File
		if f, err = os.OpenFile(s.path, os.O_WRONLY|os.O_TRUNC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0); err == nil {
			err = f.Close()
		}
	}
	if err != nil {
		return "; the older ones could not be removed (" + errText(err) + "): a restart would serve them, maybe without the protection"
	}
	return "; the older ones were removed: after a restart the apps here wait for the hub"
}

// errText is a short, path-free text of a file error.
func errText(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		err = pe.Err
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		err = le.Err
	}
	return agent.CleanText(err.Error(), 96)
}

func (s *ProxyStateStore) write(a ApplyArgs) error {
	a.RetryFailed = false
	args, err := json.Marshal(a)
	if err != nil {
		return err
	}
	b, err := json.Marshal(proxyStateFile{V: stateVersion(a), AppliedAt: s.now().UTC().Format(time.RFC3339), Args: args})
	if err != nil {
		return err
	}
	if len(b) > maxProxyStateBytes {
		return errors.New("the state is too large")
	}
	// A temporary file of its own name in the same directory (mode 0600, never a shared name).
	f, err := os.CreateTemp(filepath.Dir(s.path), ProxyStateFile+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, s.path)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if d, derr := os.Open(filepath.Dir(s.path)); derr == nil { // best effort: make the rename durable
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// load reads the saved state. found is false when there is no file. An unknown version, a
// file that does not parse or one that is too large is an error: the agent then starts with
// no routes. Fields this version does not know are ignored (only version 1 fields apply).
func (s *ProxyStateStore) load() (a ApplyArgs, found bool, err error) {
	f, err := os.OpenFile(s.path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return a, false, nil
	}
	if err != nil {
		return a, true, fmt.Errorf("the saved routes could not be read: %s", errText(err))
	}
	defer f.Close()
	// The same rules as the token and identity files: a regular file (a fifo or device would block
	// or lie), owned by the agent's user, not writable by group or others. Anything else is
	// "cannot read": the proxy starts with no routes.
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return a, true, errors.New("the saved routes are not a regular file")
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); !ok || int(sys.Uid) != s.euid {
		return a, true, errors.New("the saved routes are not owned by the user the agent runs as")
	}
	if st.Mode().Perm()&0o022 != 0 {
		return a, true, errors.New("the saved routes can be written by group or others")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxProxyStateBytes+1))
	if err != nil || len(b) > maxProxyStateBytes {
		return a, true, errors.New("the saved routes could not be read or are too large")
	}
	var env proxyStateFile
	if err := json.Unmarshal(b, &env); err != nil {
		return a, true, errors.New("the saved routes do not parse")
	}
	if env.V < proxyStatePlain || env.V > ProxyStateVersion {
		return a, true, fmt.Errorf("the saved routes are version %d, this binary reads versions %d to %d", env.V, proxyStatePlain, ProxyStateVersion)
	}
	if err := json.Unmarshal(env.Args, &a); err != nil {
		return a, true, errors.New("the saved routes do not parse")
	}
	return a, true, nil
}

type startupKey struct{}

// startupCtx marks an in-process apply of the agent's own saved state. Only code in this
// process can set it; a request from the hub never carries it.
func startupCtx(ctx context.Context) context.Context {
	return context.WithValue(ctx, startupKey{}, true)
}

func isStartup(ctx context.Context) bool { v, _ := ctx.Value(startupKey{}).(bool); return v }

// RestoreProxyState applies the saved state through the proxy_apply handler, before the
// agent dials. It runs every check of a proxy_apply except one: the upstream must be a
// running container of this agent, because at boot Docker may not have started the
// containers yet, and the file is the agent's own record of an apply that passed that
// check. A state it cannot read or that fails a check is logged and the proxy starts with no
// routes. It reports whether routes were applied.
func RestoreProxyState(ctx context.Context, store *ProxyStateStore, apply agent.Handler, log *slog.Logger) bool {
	a, found, err := store.load()
	if !found && err == nil {
		return false
	}
	if err == nil {
		var raw []byte
		if raw, err = json.Marshal(a); err == nil {
			cctx, cancel := context.WithTimeout(startupCtx(ctx), 30*time.Second)
			defer cancel()
			_, err = apply(cctx, raw, nil)
		}
	}
	if err != nil {
		log.Warn("the saved proxy routes were not applied; the proxy starts with no routes", "reason", agent.CleanText(err.Error(), 200))
		return false
	}
	log.Info("applied the saved proxy routes")
	return true
}
