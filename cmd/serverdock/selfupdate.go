package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/update"
)

// The self-update job (plan 0002 M7b steps 1 and 2; plan 0010). It runs inside the
// server as the system job "update": pause the scheduler, wait (bounded) until no
// other job of this boot runs, verify the signed manifest, download and hash the new
// binary, run its self-check, close writes, check free space, take the rollback
// snapshot, write the new version's manifest pair, write update.json, swap, and ask
// the process to exit so systemd starts the candidate.

const (
	quiesceWait     = 10 * time.Minute
	quiescePoll     = time.Second
	selfCheckLimit  = 30 * time.Second
	updateFetchTime = 20 * time.Minute
	// exitRollback is the exit status after a rollback step (never 78: systemd must
	// restart into the old binary).
	exitRollback = 75
)

// writeGate closes writes while the update takes its snapshot (plan 0010 D6).
type writeGate struct{ closed atomic.Bool }

func (g *writeGate) Closed() bool { return g != nil && g.closed.Load() }
func (g *writeGate) Close()       { g.closed.Store(true) }
func (g *writeGate) Open()        { g.closed.Store(false) }

// The steps of an update, as system.maintenance answers them in job.step (plan 0054 D11). They are
// held in memory only: update.json stays as an older version reads it. The sixth, "checking", is the
// new program's trial (statusRaw).
const (
	stepSignature = "signature"
	stepDownload  = "download"
	stepJobs      = "jobs" // only when something has to be waited for
	stepBackup    = "backup"
	stepRestart   = "restart"
	stepChecking  = "checking"
)

// updateStep is the newest step of one update job. A failed job keeps it, which names where it stopped.
type updateStep struct {
	job  int64
	step string
}

func (u *updater) setStep(job int64, step string) { u.step.Store(&updateStep{job, step}) }

// stepOf is the step of the job, or "" when this process did not run it.
func (u *updater) stepOf(job int64) string {
	if s := u.step.Load(); s != nil && s.job == job {
		return s.step
	}
	return ""
}

// pauser is the part of the scheduler the update needs.
type pauser interface {
	Pause()
	Resume()
	BootID() string
}

// updater is the update job's world. Tests fill in the hooks.
type updater struct {
	Data       string
	Version    string
	Floor      string
	GOOS       string
	GOARCH     string
	BaseURL    string
	HTTP       *http.Client
	Keys       func() (*release.KeySet, error)
	RootKeys   string // /etc/serverdock/keys
	DB         *store.Store
	Jobs       *jobs.Store
	Sched      pauser
	Gate       *writeGate
	Exit       func() // asks the server to stop cleanly (exit 0); systemd restarts it
	Log        *slog.Logger
	Now        func() time.Time
	Wait, Poll time.Duration
	FreeSpace  func(string) (uint64, error)
	SelfCheck  func(ctx context.Context, path string) (versionInfo, error)
	OnDeferred func(since time.Time, blocking string)
	OnStart    func()

	step atomic.Pointer[updateStep]

	beforeSnapshot func() // tests
}

// updatePayload is the update job's payload.
type updatePayload struct {
	Version string `json:"version,omitempty"`
}

// errNotNewer is returned when the release is not newer than the running version.
var errNotNewer = errors.New("not newer")

func (u *updater) defaults() {
	if u.Now == nil {
		u.Now = time.Now
	}
	if u.Wait == 0 {
		u.Wait = quiesceWait
	}
	if u.Poll == 0 {
		u.Poll = quiescePoll
	}
	if u.FreeSpace == nil {
		u.FreeSpace = store.FreeSpace
	}
	if u.SelfCheck == nil {
		u.SelfCheck = runSelfCheck
	}
	if u.GOOS == "" {
		u.GOOS, u.GOARCH = runtime.GOOS, runtime.GOARCH
	}
	if u.Log == nil {
		u.Log = slog.New(slog.DiscardHandler)
	}
}

// waitForAdoption defers the update while an adoption is in a working state.
func (u *updater) waitForAdoption(ctx context.Context) error {
	yes, err := jobs.AdoptionUnderWay(ctx, u.DB.R)
	if err != nil {
		return fmt.Errorf("whether an adoption is under way could not be read, so nothing was changed: %w", err)
	}
	if !yes {
		return nil
	}
	const blocking = "an adoption that is under way"
	if u.OnDeferred != nil {
		u.OnDeferred(u.Now(), blocking)
	}
	return jobs.Deferred("update deferred: blocked by " + blocking + "; it was not started, nothing was changed")
}

// run is the job. It returns jobs.Deferred when other jobs kept running past the
// wait bound, an error when the update was refused or failed (nothing changed), and
// after a swap it waits for the shutdown it asked for, so the job stays "running"
// for the next boot to settle from update.json.
func (u *updater) run(ctx context.Context, j jobs.Job) error {
	u.defaults()
	var p updatePayload
	if len(j.Payload) > 0 {
		_ = json.Unmarshal(j.Payload, &p)
	}
	u.setStep(j.ID, stepSignature)
	// 1. Verify and prepare first, while the scheduler keeps running: the manifest, the
	// download and the self-check can take minutes and change nothing, so deploys and
	// restarts are not held up for them (and a refusal pauses nothing).
	m, mb, sb, err := u.fetchVerified(ctx, p.Version)
	if err != nil {
		return err
	}
	bf, ok := m.FindBinary(u.GOOS, u.GOARCH)
	if !ok {
		return fmt.Errorf("release %s has no program for %s %s; nothing was changed", m.Version, u.GOOS, u.GOARCH)
	}
	bin := filepath.Join(u.Data, update.BinDir)
	newPath := filepath.Join(bin, update.New)
	if free, err := u.FreeSpace(bin); err == nil && free < uint64(bf.Size)*5/2 {
		return fmt.Errorf("not enough free space for the new program (%s free, %s needed); nothing was changed", humanBytes(int64(free)), humanBytes(bf.Size*5/2))
	}
	u.setStep(j.ID, stepDownload)
	if err := u.download(ctx, m.Version, bf, newPath); err != nil {
		_ = os.Remove(newPath)
		return err
	}
	cleanNew := true
	defer func() {
		if cleanNew {
			_ = os.Remove(newPath)
		}
	}()
	vi, err := u.SelfCheck(ctx, newPath)
	if err != nil {
		return fmt.Errorf("the new program failed its self-check, so nothing was swapped: %v", err)
	}
	if vi.Version != m.Version || vi.Arch != u.GOARCH || vi.OS != u.GOOS {
		return fmt.Errorf("the new program reports %s %s/%s, expected %s %s/%s; nothing was swapped", vi.Version, vi.OS, vi.Arch, m.Version, u.GOOS, u.GOARCH)
	}
	// An adoption under way goes first (plan 0044): asked before the pause, so that its next
	// deploy is not held up, and once more after it.
	if err := u.waitForAdoption(ctx); err != nil {
		u.setStep(j.ID, stepJobs)
		return err
	}
	// 2. Quiesce: the scheduler first, so no new job can start, then the generic check.
	u.Sched.Pause()
	swapped := false
	defer func() {
		if !swapped {
			u.Gate.Open()
			u.Sched.Resume()
		}
	}()
	if err := u.waitForAdoption(ctx); err != nil {
		u.setStep(j.ID, stepJobs)
		return err
	}
	if blocking, ok := u.quiesce(ctx, j.ID); !ok {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if u.OnDeferred != nil {
			u.OnDeferred(u.Now(), blocking)
		}
		return jobs.Deferred("update deferred: blocked by " + blocking + "; it was not started, nothing was changed")
	}
	if u.OnStart != nil {
		u.OnStart()
	}
	u.setStep(j.ID, stepBackup)
	// Writes get 503 from here on, before the snapshot.
	u.Gate.Close()
	if free, err := u.FreeSpace(u.Data); err != nil || free < store.SnapshotSpace(u.Data) {
		return fmt.Errorf("not enough free space for the rollback snapshot (%s needed); nothing was changed", humanBytes(int64(store.SnapshotSpace(u.Data))))
	}
	started := u.Now().UTC()
	snapName := "update-snapshot-" + started.Format("20060102T150405.000Z") + ".db"
	snapPath := filepath.Join(u.Data, "backups", snapName)
	if err := os.MkdirAll(filepath.Dir(snapPath), 0o700); err != nil {
		return err
	}
	if u.beforeSnapshot != nil {
		u.beforeSnapshot()
	}
	if err := u.DB.Snapshot(ctx, snapPath); err != nil {
		return fmt.Errorf("the rollback snapshot failed, so nothing was changed: %v", err)
	}
	cleanSnap := true
	defer func() {
		if cleanSnap {
			_ = os.Remove(snapPath)
		}
	}()
	// The new version's manifest pair goes in before the swap; the old pair is removed
	// only after done (ADR 0016: the wrapper always finds a manifest for the binary).
	pairWritten, err := writeManifestPair(bin, m.Version, mb, sb)
	if err != nil {
		return fmt.Errorf("the new manifest could not be written: %v; nothing was changed", err)
	}
	st := &update.State{Format: 1, From: u.Version, To: m.Version, Phase: update.PhaseTrial, Snapshot: snapName, StartedAt: started, JobID: j.ID}
	// Room for the way back, set aside while there still is some.
	err = update.Reserve(u.Data)
	if err == nil {
		err = update.Write(u.Data, st)
	}
	if err != nil {
		update.Release(u.Data)
		if pairWritten {
			removeManifestPair(bin, m.Version)
		}
		return fmt.Errorf("update.json could not be written: %v; nothing was changed", err)
	}
	if err := update.Swap(u.Data); err != nil {
		_ = os.Remove(update.Path(u.Data))
		update.Release(u.Data)
		if pairWritten {
			removeManifestPair(bin, m.Version)
		}
		return fmt.Errorf("%v; the current version keeps running", err)
	}
	swapped, cleanNew, cleanSnap = true, false, false
	u.Log.Info("update: the new version is in place; restarting into its trial", "from", u.Version, "to", m.Version)
	u.setStep(j.ID, stepRestart)
	u.Exit()
	// Stay running until the shutdown cancels this job: the next boot settles it.
	<-ctx.Done()
	return ctx.Err()
}

// quiesce waits until no other job of this boot runs. It returns the blocking job
// when the wait bound passes.
func (u *updater) quiesce(ctx context.Context, self int64) (string, bool) {
	deadline := u.Now().Add(u.Wait)
	for {
		others, err := u.Jobs.OtherRunning(ctx, u.Sched.BootID(), self)
		if err == nil && len(others) == 0 {
			return "", true
		}
		blocking := "a job whose state could not be read"
		if len(others) > 0 {
			o := others[0]
			blocking = fmt.Sprintf("%s job %d (%s)", o.Kind, o.ID, o.LockKey)
		}
		u.setStep(self, stepJobs)
		if !u.Now().Before(deadline) {
			return blocking, false
		}
		select {
		case <-ctx.Done():
			return blocking, false
		case <-time.After(u.Poll):
		}
	}
}

// fetchVerified downloads the manifest and its signature (capped), verifies them with
// this binary's keys, requires the signer to be in the root key set and not retired,
// and refuses a release that is not newer than the running one or is below the floor.
func (u *updater) fetchVerified(ctx context.Context, want string) (*release.Manifest, []byte, []byte, error) {
	base, err := validateBaseURL(u.BaseURL)
	if err != nil {
		return nil, nil, nil, err
	}
	mb, err := fetchCapped(ctx, u.HTTP, downloadURL(base, want, manifestFileName), release.MaxManifestSize)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("the release manifest could not be downloaded: %v; nothing was changed", err)
	}
	sb, err := fetchCapped(ctx, u.HTTP, downloadURL(base, want, sigFileName), release.MaxSignatureSize)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("the release signature could not be downloaded: %v; nothing was changed", err)
	}
	m, err := u.verify(mb, sb, want)
	if err != nil {
		return nil, nil, nil, err
	}
	return m, mb, sb, nil
}

func (u *updater) verify(mb, sb []byte, want string) (*release.Manifest, error) {
	keys, err := u.Keys()
	if err != nil {
		return nil, fmt.Errorf("this program's release keys are not usable: %v; nothing was changed", err)
	}
	m, keyID, err := release.Check(mb, sb, keys)
	if err != nil {
		return nil, fmt.Errorf("the release could not be verified, so nothing was changed: %v", err)
	}
	if err := rootTrusts(u.RootKeys, keyID); err != nil {
		return nil, fmt.Errorf("%v. Update with sudo serverdock upgrade instead, which refreshes the root key set; nothing was changed", err)
	}
	if want != "" && m.Version != want {
		return nil, fmt.Errorf("asked for %s but the signed manifest is for %s; nothing was changed", want, m.Version)
	}
	c, err := release.CompareVersions(m.Version, u.Version)
	if err != nil {
		// A development build has no version to compare with.
		return nil, fmt.Errorf("this program's version %q cannot be compared with %s; nothing was changed", u.Version, m.Version)
	}
	if c <= 0 {
		return nil, fmt.Errorf("%w: release %s is not newer than the running %s (self-update never goes back; a downgrade is sudo serverdock upgrade --downgrade-to after restoring data); nothing was changed", errNotNewer, m.Version, u.Version)
	}
	if u.Floor != "" {
		if c, err := release.CompareVersions(m.Version, u.Floor); err == nil && c < 0 {
			return nil, fmt.Errorf("release %s is below this program's security floor %s; nothing was changed", m.Version, u.Floor)
		}
	}
	return m, nil
}

// rootTrusts requires keyID to have its file in the root key set and not be retired
// (plan 0009 hand-off: root must keep trusting the binary after the swap).
func rootTrusts(dir, keyID string) error {
	if !keyIDRe().MatchString(keyID) {
		return fmt.Errorf("the signing key id %q is malformed", keyID)
	}
	retired, err := readRetiredFile(filepath.Join(dir, "retired"))
	if err != nil {
		return fmt.Errorf("the retired key list could not be read: %v", err)
	}
	if retired[keyID] {
		return fmt.Errorf("the release is signed by key %s, which is retired on this host", keyID)
	}
	b, err := readCapped(filepath.Join(dir, keyID+".pem"), 16<<10)
	if err != nil {
		return fmt.Errorf("the release is signed by key %s, which is not in this host's root key set (%s)", keyID, dir)
	}
	pub, err := release.ParsePublicKey(b)
	if err != nil {
		return fmt.Errorf("the root key file for %s is not a key: %v", keyID, err)
	}
	if id, err := release.KeyID(pub); err != nil || id != keyID {
		return fmt.Errorf("the root key file for %s holds another key", keyID)
	}
	return nil
}

// fetchCapped downloads at most limit bytes over the release client (no https -> http).
func fetchCapped(ctx context.Context, c *http.Client, urlStr string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, limitFetchSmall)
	defer cancel()
	resp, err := releaseGet(ctx, c, urlStr)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.ContentLength > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", lastPart(urlStr), limit)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", lastPart(urlStr), limit)
	}
	return b, nil
}

func releaseGet(ctx context.Context, c *http.Client, urlStr string) (*http.Response, error) {
	if c == nil {
		c = newReleaseClient()
	}
	cc := *c
	cc.CheckRedirect = releaseRedirectPolicy
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "serverdock-update")
	resp, err := cc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("the server answered %d for %s", resp.StatusCode, lastPart(urlStr))
	}
	return resp, nil
}

// download writes the new binary to bin/serverdock.new through a temp file in the
// same directory: that exact file is hashed and checked, then renamed (the hashed
// bytes are the renamed bytes).
func (u *updater) download(ctx context.Context, ver string, bf release.File, dst string) error {
	ctx, cancel := context.WithTimeout(ctx, updateFetchTime)
	defer cancel()
	base, err := validateBaseURL(u.BaseURL)
	if err != nil {
		return err
	}
	resp, err := releaseGet(ctx, u.HTTP, downloadURL(base, ver, bf.Name))
	if err != nil {
		return fmt.Errorf("the new program could not be downloaded: %v; nothing was changed", err)
	}
	defer resp.Body.Close()
	tmp := dst + ".tmp"
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o700)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	n, err := io.Copy(f, io.LimitReader(resp.Body, bf.Size+1))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("the new program could not be downloaded: %v; nothing was changed", err)
	}
	if n != bf.Size {
		return fmt.Errorf("the new program is %d bytes, the manifest lists %d; nothing was changed", n, bf.Size)
	}
	// Hash the file that will be renamed, not the stream.
	sum, err := hashFile(tmp)
	if err != nil {
		return err
	}
	if sum != bf.SHA256 {
		return errors.New("the downloaded program does not have the SHA-256 the signed manifest lists; nothing was changed")
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	return store.SyncDir(filepath.Dir(dst))
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// runSelfCheck runs `NEW version --self-check` and parses its JSON.
func runSelfCheck(ctx context.Context, path string) (versionInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, selfCheckLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "version", "--self-check")
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	out, err := cmd.Output()
	if err != nil {
		return versionInfo{}, fmt.Errorf("it did not run cleanly (%v)", err)
	}
	if len(out) > 64<<10 {
		return versionInfo{}, errors.New("its output is too long")
	}
	var vi versionInfo
	if err := json.Unmarshal(out, &vi); err != nil {
		return versionInfo{}, fmt.Errorf("its output is not readable (%v)", err)
	}
	return vi, nil
}

func manifestPairNames(ver string) (string, string) {
	return "serverdock-release-" + ver + ".txt", "serverdock-release-" + ver + ".txt.sig"
}

// writeManifestPair writes bin/serverdock-release-<V>.txt{,.sig} (0644). It reports
// whether it wrote them (an existing identical pair is left as it is).
func writeManifestPair(bin, ver string, mb, sb []byte) (bool, error) {
	if strings.ContainsAny(ver, "/\\") {
		return false, errors.New("bad version")
	}
	mn, sn := manifestPairNames(ver)
	if old, err := os.ReadFile(filepath.Join(bin, mn)); err == nil && string(old) == string(mb) {
		if olds, err := os.ReadFile(filepath.Join(bin, sn)); err == nil && string(olds) == string(sb) {
			return false, nil
		}
	}
	for _, f := range []struct {
		name string
		b    []byte
	}{{mn, mb}, {sn, sb}} {
		if err := writeFileAtomic(filepath.Join(bin, f.name), f.b, 0o644); err != nil {
			return true, err
		}
	}
	return true, nil
}

func removeManifestPair(bin, ver string) {
	if ver == "" || strings.ContainsAny(ver, "/\\") {
		return
	}
	mn, sn := manifestPairNames(ver)
	_ = os.Remove(filepath.Join(bin, mn))
	_ = os.Remove(filepath.Join(bin, sn))
	_ = store.SyncDir(bin)
}

func writeFileAtomic(path string, b []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Chmod(mode); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return store.SyncDir(filepath.Dir(path))
}
