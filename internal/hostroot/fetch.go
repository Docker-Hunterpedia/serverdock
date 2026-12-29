package hostroot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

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

// ErrBusy: another run is installing the helper.
var ErrBusy = errors.New("the helper is being installed by another run; try again when it has finished")

// Fetcher downloads the files of a release: Curl in the program.
type Fetcher interface {
	// Check says whether it can download at all, before anything is changed.
	Check() error
	FetchSmall(ctx context.Context, url string, limit int64) ([]byte, error)
	FetchBinary(ctx context.Context, url, path string, f release.File) error
}

// Updater installs the helper.
type Updater struct {
	Gate         Gate
	GOOS, GOARCH string
	Fetch        Fetcher
	// MinVersion is the oldest version the calling program takes, from its own build:
	// serverdock-host gives its version, the installer its build floor. The floor file
	// counts too; the higher of the two holds.
	MinVersion string
	// SelfCheck runs the new file's own check before it replaces anything, and says what the
	// file is.
	SelfCheck func(ctx context.Context, path string) (Stamp, error)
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
	base, err := release.ValidateBaseURL(s, releaseBase)
	if err == nil && !strings.HasPrefix(base, "https://") {
		err = errors.New("the helper is downloaded over https only")
	}
	return base, err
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
		if !ok || !release.ValidKeyID(id) {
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
		if err := release.RootTrusts(dir, signer); err != nil {
			return nil, err
		}
		return m, nil
	}
	return nil, errors.New("the release is not signed by a key this server trusts")
}

// ownFolder says the program's folder and the one above it are root's and that nobody else
// can write them: in another account's folder the program could be swapped after its check.
// Nothing is repaired.
func (u *Updater) ownFolder(dir string) error {
	for _, d := range []string{filepath.Dir(dir), dir} {
		st, err := os.Lstat(d)
		if err != nil {
			return err
		}
		sys, ok := st.Sys().(*syscall.Stat_t)
		if !ok || !st.IsDir() || int(sys.Uid) != u.Gate.RootUID || st.Mode().Perm()&0o022 != 0 {
			return fmt.Errorf("%s is not a folder that only root can write, so nothing is installed", d)
		}
	}
	return nil
}

// lock keeps a second run out: the installer and helper.update must not cross.
func lock(dir string) (func(), error) {
	f, err := os.OpenFile(dir+"/.lock", os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrBusy
		}
		return nil, err
	}
	return func() { f.Close() }, nil
}

// leftoverAge is how old a half written file of root's is before it is removed: a younger
// one may be being written by `on` or `off`, which take no lock.
const leftoverAge = time.Hour

func (u *Updater) removeLeftovers(dir string) {
	stages, _ := filepath.Glob(dir + "/.stage*")
	for _, p := range stages {
		_ = os.RemoveAll(p)
	}
	written, _ := filepath.Glob(u.Gate.p(filepath.Dir(FloorFile)) + "/.new*")
	for _, p := range written {
		if st, err := os.Lstat(p); err == nil && st.Mode().IsRegular() && time.Since(st.ModTime()) > leftoverAge {
			_ = os.Remove(p)
		}
	}
}

// Stamp is what a build of the helper says it is.
type Stamp struct{ Version, OS, Arch string }

// Install fetches the newest helper, checks it and puts it in place. When it does not
// answer afterwards, the last program that did comes back. The file ".old" is there only
// while a program has not answered yet.
func (u *Updater) Install(ctx context.Context) error {
	target := u.Gate.p(ProgramPath)
	dir := filepath.Dir(target)
	if _, err := release.ParseSemVer(u.MinVersion); err != nil {
		return fmt.Errorf("the lowest version this program takes is not set: %w", err)
	}
	if err := u.Fetch.Check(); err != nil {
		return err
	}
	// What is missing is made; what is there is only looked at.
	for _, d := range []string{filepath.Dir(dir), dir} {
		if _, err := os.Lstat(d); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
		if err := os.Chmod(d, 0o755); err != nil {
			return err
		}
	}
	if err := u.ownFolder(dir); err != nil {
		return err
	}
	unlock, err := lock(dir)
	if err != nil {
		return err
	}
	defer unlock()
	u.removeLeftovers(dir)

	floor := u.floor()
	// A floor that is there and cannot be read stops the run: nothing older may slip in.
	if _, err := os.Lstat(u.Gate.p(FloorFile)); !errors.Is(err, fs.ErrNotExist) && floor == "" {
		return errors.New(FloorFile + " cannot be read, so nothing is installed")
	}
	// The higher of the floor and the caller's own version.
	lowest := u.MinVersion
	if floor != "" {
		c, err := release.CompareVersions(floor, lowest)
		if err != nil {
			return errors.New(FloorFile + " does not hold a version, so nothing is installed")
		}
		if c > 0 {
			lowest = floor
		}
	}
	old := target + ".old"
	answered, err := u.settle(ctx, dir, target, old, floor, lowest)
	if err != nil {
		return err
	}
	base, err := u.base()
	if err != nil {
		return fmt.Errorf("the release address: %w", err)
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
	if c, err := release.CompareVersions(m.Version, lowest); err != nil || c < 0 {
		return fmt.Errorf("version %s is older than this server takes (%s)", m.Version, lowest)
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
	stamp, err := u.SelfCheck(ctx, fresh)
	if err != nil {
		return fmt.Errorf("the new program failed its own check: %w", err)
	}
	// The floor rests on the manifest's version, the next run's lowest on the program's own.
	if want := (Stamp{m.Version, u.GOOS, u.GOARCH}); stamp != want {
		return fmt.Errorf("the new program says it is %q, but %q was signed", stamp, want)
	}
	if err := u.hook("fetched"); err != nil {
		return err
	}

	// The program in place is linked as ".old" when it has answered before: a floor file or
	// an answer in this run says so. A ".old" that is still there is the last that did.
	had := true
	if _, err := os.Lstat(old); errors.Is(err, fs.ErrNotExist) {
		if floor == "" && !answered {
			had = false
		} else if err := os.Link(target, old); errors.Is(err, fs.ErrNotExist) {
			had = false
		} else if err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	// The link is on disk before the program is replaced.
	if err := syncDir(dir); err != nil {
		return err
	}
	if err := os.Rename(fresh, target); err != nil {
		return err
	}
	// From here on every way out asks first whether the new program answers.
	synced := syncDir(dir)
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
		if !had {
			return fmt.Errorf("the new program did not answer, so it was removed: %w", err)
		}
		return fmt.Errorf("the new program did not answer, so the old one is back: %w", err)
	}
	if synced != nil {
		return fmt.Errorf("the new program answers, but its folder could not be written to disk: %w", synced)
	}
	// Before ".old" goes: without the floor an older release would be taken again.
	if err := u.raiseFloor(floor, m.Version); err != nil {
		return fmt.Errorf("the new program is in place and answers, but its version could not be recorded: %w", err)
	}
	if had {
		if err := os.Remove(old); err != nil {
			return err
		}
		return syncDir(dir)
	}
	return nil
}

// settle decides about what a cut run left, before anything is fetched, and says whether the
// program in place has answered. ".old" older than this server takes, or one that cannot say
// its version, is never put back: a failed ping alone may only mean "busy". When the program
// in place answers it is the good one, and ".old" goes too.
func (u *Updater) settle(ctx context.Context, dir, target, old, floor, lowest string) (answered bool, err error) {
	remove := func() error {
		if err := os.Remove(old); err != nil {
			return err
		}
		return syncDir(dir)
	}
	_, lerr := os.Lstat(old)
	switch {
	case errors.Is(lerr, fs.ErrNotExist):
		// A first install cut after the rename: no floor, no ".old", and a program that may
		// work. It is asked, so that it is not thrown away for one that does not answer.
		if _, err := os.Lstat(target); err == nil && floor == "" {
			answered = u.Ping(ctx) == nil
		}
		return answered, nil
	case lerr != nil:
		return false, lerr
	}
	stamp, serr := u.SelfCheck(ctx, old)
	if serr == nil {
		if c, err := release.CompareVersions(stamp.Version, lowest); err == nil && c >= 0 {
			if u.Ping(ctx) != nil {
				return false, nil
			}
			return true, remove()
		}
	}
	// It does not say the program in place is good: that is judged as if ".old" never was.
	if err := remove(); err != nil {
		return false, err
	}
	return u.Ping(ctx) == nil, nil
}

// raiseFloor records the installed version, when it is higher than what is recorded. An
// equal version can still be installed again, as a repair.
func (u *Updater) raiseFloor(floor, installed string) error {
	if floor != "" {
		if c, err := release.CompareVersions(installed, floor); err != nil || c <= 0 {
			return nil
		}
	}
	return writeRootFile(u.Gate.p(FloorFile), installed+"\n")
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

// syncDir writes a folder to disk; a test replaces it.
var syncDir = func(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
