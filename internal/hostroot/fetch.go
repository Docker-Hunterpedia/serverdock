package hostroot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentupgrade"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// How serverdock-host arrives and updates (plan 0062 D3): one function for both, run by
// root. It takes nothing from the agent or the panel: the address is in root's agent.env,
// the keys and the floor are root's files.

const (
	// ProgramPath is the helper. Its folder and file are root's.
	ProgramPath = "/usr/local/lib/serverdock-host/serverdock-host"
	// FloorFile holds the oldest version that may be installed.
	FloorFile = "/etc/serverdock-agent/host-floor"
	KeysDir   = "/etc/serverdock-agent/keys"

	releaseBase = "https://github.com/Docker-Hunterpedia/serverdock/releases"
	// maxProgram bounds the download, whatever the manifest lists.
	maxProgram  = 40 << 20
	maxManifest = 16 << 10
)

// Updater installs the helper.
type Updater struct {
	Gate         Gate
	GOOS, GOARCH string
	Fetch        release.Fetcher
	// SelfCheck runs the new file's own check before it replaces anything.
	SelfCheck func(ctx context.Context, path string) error
	// Ping asks both sockets of the installed program, as the agent's user.
	Ping func(ctx context.Context) error
	// Hook is called after "fetched" and "renamed"; an error ends the run there (a test's cut).
	Hook func(step string) error
}

func (u *Updater) hook(step string) error {
	if u.Hook == nil {
		return nil
	}
	return u.Hook(step)
}

// floor is the version in FloorFile, "" when there is none.
func (u *Updater) floor() string {
	b, err := u.Gate.rootFile(FloorFile)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// base is the release address of root's agent.env.
func (u *Updater) base() (string, error) {
	b, err := u.Gate.rootFile(EnvFile)
	if err != nil {
		return "", err
	}
	s := ""
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(line, "SERVERDOCK_RELEASE_BASE_URL="); ok {
			s = strings.TrimSpace(v)
		}
	}
	return release.ValidateBaseURL(s, releaseBase)
}

// verify checks the manifest with the keys root's installer wrote, without the retired ones.
func (u *Updater) verify(manifest, sig []byte) (*release.Manifest, error) {
	dir := u.Gate.p(KeysDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("the release keys of this server could not be read: %w", err)
	}
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".pem")
		if !ok || !agentupgrade.ValidKeyID(id) {
			continue
		}
		pem, err := u.Gate.rootFile(KeysDir + "/" + e.Name())
		if err != nil {
			continue
		}
		keys, err := release.NewKeySet(pem, []byte(release.PlaceholderMarker))
		if err != nil {
			continue
		}
		m, signer, err := release.CheckHost(manifest, sig, keys)
		if err != nil {
			continue
		}
		// The file's name is the id of the key in it, and the key is not retired.
		if err := agentupgrade.RootTrusts(dir, signer); err != nil {
			return nil, err
		}
		return m, nil
	}
	return nil, errors.New("the release is not signed by a key this server trusts")
}

// Install fetches the newest helper, checks it and puts it in place. When it does not
// answer afterwards, the program that was there comes back.
func (u *Updater) Install(ctx context.Context) error {
	target := u.Gate.p(ProgramPath)
	dir := filepath.Dir(target)
	floor := u.floor()
	// A floor that is there and cannot be read stops the run: nothing older may slip in.
	if _, err := os.Lstat(u.Gate.p(FloorFile)); !errors.Is(err, fs.ErrNotExist) && floor == "" {
		return errors.New(FloorFile + " cannot be read, so nothing is installed")
	}
	base, err := u.base()
	if err != nil {
		return fmt.Errorf("the release address: %w", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		return err
	}
	// What a cut run left.
	left, _ := filepath.Glob(dir + "/.stage*")
	for _, p := range left {
		_ = os.RemoveAll(p)
	}
	stage, err := os.MkdirTemp(dir, ".stage") // mode 0700: only root opens it
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)

	manifest, err := u.Fetch.FetchSmall(ctx, release.DownloadURL(base, "", release.HostManifestName), maxManifest)
	if err != nil {
		return err
	}
	sig, err := u.Fetch.FetchSmall(ctx, release.DownloadURL(base, "", release.HostSigName), maxManifest)
	if err != nil {
		return err
	}
	m, err := u.verify(manifest, sig)
	if err != nil {
		return err
	}
	if floor != "" {
		if c, err := release.CompareVersions(m.Version, floor); err != nil || c < 0 {
			return fmt.Errorf("version %s is older than this server takes (%s)", m.Version, floor)
		}
	}
	name := release.HostBinaryName(u.GOOS, u.GOARCH)
	file, ok := m.Find(name)
	if !ok || file.OS != u.GOOS || file.Arch != u.GOARCH || file.Size > maxProgram {
		return fmt.Errorf("the release has no program for %s/%s", u.GOOS, u.GOARCH)
	}
	fresh := stage + "/serverdock-host"
	if err := u.Fetch.FetchBinary(ctx, release.DownloadURL(base, "", name), fresh, file); err != nil {
		return err
	}
	if err := os.Chmod(fresh, 0o755); err != nil {
		return err
	}
	if err := u.SelfCheck(ctx, fresh); err != nil {
		return fmt.Errorf("the new program failed its own check: %w", err)
	}
	if err := u.hook("fetched"); err != nil {
		return err
	}

	old := target + ".old"
	_ = os.Remove(old)
	had := true
	if err := os.Link(target, old); errors.Is(err, fs.ErrNotExist) {
		had = false
	} else if err != nil {
		return err
	}
	if err := os.Rename(fresh, target); err != nil {
		return err
	}
	if err := syncDir(dir); err != nil {
		return err
	}
	if err := u.hook("renamed"); err != nil {
		return err
	}
	if err := u.Ping(ctx); err != nil {
		var back error
		if had {
			back = os.Rename(old, target)
		} else {
			back = os.Remove(target)
		}
		if back != nil {
			return fmt.Errorf("the new program does not answer (%v), and the old one could not be put back: %w", err, back)
		}
		_ = syncDir(dir)
		return fmt.Errorf("the new program did not answer, so the old one is back: %w", err)
	}
	return u.raiseFloor(floor, m)
}

// raiseFloor takes the manifest's floor when it is higher, and never more than what is
// installed.
func (u *Updater) raiseFloor(floor string, m *release.Manifest) error {
	next := m.Floor
	if c, err := release.CompareVersions(next, m.Version); err != nil || c > 0 {
		next = m.Version
	}
	if floor != "" {
		if c, err := release.CompareVersions(next, floor); err != nil || c <= 0 {
			return nil
		}
	}
	return writeRootFile(u.Gate.p(FloorFile), next+"\n")
}

// writeRootFile replaces a file that root alone writes and everyone reads.
func writeRootFile(path, text string) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".new")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(text)
	if err == nil {
		err = f.Chmod(0o644)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
