package checks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// Server (Linux) updates from the panel (plan 0030, ADR 0028). Root runs three fixed
// operations (check, upgrade, reboot) and writes what happened to files; the service only
// reads them. This file is the format of those files, their strict reader and the writer
// root uses. The directory and the files are root:serverdock 0750 and 0640: they hold
// package-manager output (cleaned and redacted, but treated as sensitive), so nobody else
// on the host can read them. Nothing here runs at load.
const (
	HostUpdatesDir        = HostStateDir + "/updates"
	HostUpdatesStatusFile = "status.json"
	HostUpdatesLogFile    = "log.txt"
	HostRequestsDir       = "/var/lib/serverdock/host-requests"
	HostUpdatesOffMarker  = "/etc/serverdock/host-updates.off"
	// DpkgUpdatesDir is not empty while dpkg was interrupted.
	DpkgUpdatesDir = "/var/lib/dpkg/updates"
	// UnitHeader is the first line of every unit file the installer writes: a unit
	// without it belongs to the admin and is never replaced.
	UnitHeader = "# Written by `serverdock install`; replaced on every install."

	MaxHostUpdatesStatus = 64 << 10
	MaxHostUpdatesLog    = 1 << 20
	HostUpdatesLogTail   = 64 << 10
	HostUpdatesFormat    = 1
	// KeepLogLines is how many last lines root holds back while the log is cut.
	KeepLogLines = 50
	// LogCutLine is the line root writes when the log reached its cap.
	LogCutLine = "… output cut at 1 MiB …"
	// RefreshLimit is the least time between two `apt-get update` runs, whatever the kind.
	RefreshLimit = 5 * time.Minute
	// RunAlivePath holds an OFD write lock for as long as a runner is alive (world-readable; the service probes it with F_OFD_GETLK).
	RunAlivePath = "/run/serverdock-host-update-run.alive"
)

// The three operations.
const (
	UpdateCheck   = "check"
	UpdateUpgrade = "upgrade"
	UpdateReboot  = "reboot"
)

// UpdateKinds is the constant list the installer and the runner use; a kind never comes from input.
var UpdateKinds = []string{UpdateCheck, UpdateUpgrade, UpdateReboot}

// ValidUpdateKind reports whether k is one of the three.
func ValidUpdateKind(k string) bool {
	return k == UpdateCheck || k == UpdateUpgrade || k == UpdateReboot
}

// The states of a run.
const (
	RunRunning    = "running"
	RunSucceeded  = "succeeded"
	RunFailed     = "failed"
	RunRebooting  = "rebooting"
	maxPanelBoots = 3
)

// The fixed reason codes of a refusal or of a failed run (plan 0030 D2).
const (
	ReasonUnsupported     = "unsupported"
	ReasonDeadman         = "deadman"
	ReasonStale           = "stale"
	ReasonDpkgInterrupted = "dpkg_interrupted"
	ReasonTooSoon         = "too_soon"
	ReasonLowDisk         = "low_disk"
	ReasonLowBoot         = "low_boot"
	ReasonTooMany         = "too_many"
	ReasonUpgradeFailed   = "upgrade_failed"
	ReasonDpkgBusy        = "dpkg_busy"
	ReasonBadRequest      = "bad_request"
	ReasonBusy            = "busy"
	ReasonChanged         = "changed"
	ReasonAptFailed       = "apt_failed"
	ReasonTimeout         = "timeout"
	ReasonStopped         = "stopped" // the runner got SIGTERM before the unit's time limit
	ReasonRebootFailed    = "reboot_failed"
)

var refusalReasons = map[string]bool{
	ReasonUnsupported: true, ReasonDeadman: true, ReasonStale: true, ReasonDpkgInterrupted: true,
	ReasonTooSoon: true, ReasonLowDisk: true, ReasonLowBoot: true, ReasonTooMany: true,
	ReasonUpgradeFailed: true, ReasonDpkgBusy: true, ReasonBadRequest: true, ReasonBusy: true,
}

var runReasons = map[string]bool{
	ReasonChanged: true, ReasonAptFailed: true, ReasonTimeout: true, ReasonRebootFailed: true, ReasonStopped: true, ReasonDpkgInterrupted: true,
}

// HostUpdates is status.json (at most 64 KiB, format 1).
type HostUpdates struct {
	Format      int          `json:"format"`
	Seq         int64        `json:"seq"` // +1 per run that started; a refusal does not count
	Run         *UpdateRun   `json:"run,omitempty"`
	LastRefusal *Refusal     `json:"last_refusal,omitempty"`
	LastCheck   *CheckResult `json:"last_check,omitempty"`
	LastRefresh time.Time    `json:"last_refresh,omitzero"` // when the last apt-get update started
	Reboots     []time.Time  `json:"reboots,omitempty"`     // the last 3 panel reboots
	// LastUpgradeFailed is when the latest upgrade that started ended badly (not `changed`). A reboot waits for a later successful check.
	LastUpgradeFailed time.Time `json:"last_upgrade_failed,omitzero"`
}

// UpdateRun is the latest run that started.
type UpdateRun struct {
	Seq           int64     `json:"seq"`
	Kind          string    `json:"kind"`
	State         string    `json:"state"`
	Reason        string    `json:"reason,omitempty"`
	ExitCode      int       `json:"exit_code,omitempty"`
	BootID        string    `json:"boot_id"`
	StartedAt     time.Time `json:"started_at"`
	FinishedAt    time.Time `json:"finished_at,omitzero"`
	LogCut        bool      `json:"log_cut,omitempty"`
	RestartNeeded Tri       `json:"restart_needed,omitempty"`
}

// Refusal is why a request did not start a run.
type Refusal struct {
	Kind   string    `json:"kind"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
	Seq    int64     `json:"seq"` // the current seq, not incremented
	// CTime is the change time of the request file root consumed (zero when there was none to read). The service matches its own file's ctime.
	CTime time.Time `json:"ctime,omitzero"`
}

var hostUpdatePatterns = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
})

// Terminal reports whether the run has ended (it will not change any more).
func (r *UpdateRun) Terminal() bool { return r.State == RunSucceeded || r.State == RunFailed }

// Validate refuses any value outside the enumerations, a missing time and a format this
// program does not know.
func (h *HostUpdates) Validate() error {
	if h.Format != HostUpdatesFormat {
		return fmt.Errorf("host updates format %d is not %d", h.Format, HostUpdatesFormat)
	}
	if h.Seq < 0 {
		return errors.New("host updates seq is negative")
	}
	if r := h.Run; r != nil {
		if !ValidUpdateKind(r.Kind) {
			return errors.New("host updates run kind is not check, upgrade or reboot")
		}
		switch r.State {
		case RunRunning, RunSucceeded, RunFailed, RunRebooting:
		default:
			return errors.New("host updates run state is not known")
		}
		if r.Reason != "" && !runReasons[r.Reason] {
			return errors.New("host updates run reason is not a known code")
		}
		if r.Seq < 1 || r.Seq > h.Seq {
			return errors.New("host updates run seq is out of range")
		}
		if !hostUpdatePatterns().MatchString(r.BootID) {
			return errors.New("host updates run boot_id is not a boot id")
		}
		if r.StartedAt.IsZero() {
			return errors.New("host updates run has no start time")
		}
		if r.Terminal() && r.FinishedAt.IsZero() {
			return errors.New("host updates run has ended but has no end time")
		}
		switch r.RestartNeeded {
		case "", TriOn, TriOff, TriUnknown:
		default:
			return errors.New("host updates restart_needed is not on, off or unknown")
		}
	}
	if f := h.LastRefusal; f != nil {
		if !ValidUpdateKind(f.Kind) || !refusalReasons[f.Reason] && !runReasons[f.Reason] {
			return errors.New("host updates refusal is not a known kind and reason")
		}
		if f.At.IsZero() || f.Seq < 0 || f.Seq > h.Seq {
			return errors.New("host updates refusal has a bad time or seq")
		}
	}
	if c := h.LastCheck; c != nil {
		if err := c.validate(); err != nil {
			return err
		}
	}
	if len(h.Reboots) > maxPanelBoots {
		return errors.New("host updates keeps at most 3 reboots")
	}
	for _, t := range h.Reboots {
		if t.IsZero() {
			return errors.New("host updates reboot has no time")
		}
	}
	return nil
}

func (c *CheckResult) validate() error {
	if c.At.IsZero() {
		return errors.New("host updates check has no time")
	}
	if c.Pending < 0 || c.Security < 0 || c.Security > c.Pending || c.More < 0 {
		return errors.New("host updates check counts are not valid")
	}
	if !validSHA256(c.ListSHA256) {
		return errors.New("host updates check list_sha256 is not a SHA-256")
	}
	if len(c.Packages) > MaxPackages {
		return errors.New("host updates check lists too many packages")
	}
	for _, p := range c.Packages {
		if !ValidPackageName(p.Name) || !ValidPackageVersion(p.To) || p.From != "" && !ValidPackageVersion(p.From) {
			return errors.New("host updates check has a package that is not valid")
		}
	}
	return nil
}

// DecodeHostUpdates is the strict decoder (and the fuzz target): at most 64 KiB, one
// document, no unknown field, enumerations only.
func DecodeHostUpdates(b []byte) (*HostUpdates, error) {
	if len(b) > MaxHostUpdatesStatus {
		return nil, ErrTooLarge
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var h HostUpdates
	if err := dec.Decode(&h); err != nil {
		return nil, errors.New("the host updates file is not valid")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("the host updates file has more than one document")
	}
	if err := h.Validate(); err != nil {
		return nil, err
	}
	return &h, nil
}

// ErrNoHostUpdates means the file does not exist (no run has happened yet).
var ErrNoHostUpdates = errors.New("no host updates file")

// ErrBadHostUpdates wraps a file that has the right owner and mode but does not decode.
var ErrBadHostUpdates = errors.New("the host updates file is not valid")

// checkUpdatesOwner is the common test of the directory and of a file in it: a real entry
// (never a link), owned by root, group gid, with exactly mode.
func checkUpdatesOwner(fsys FS, path string, uid, gid uint32, dir bool) error {
	st, err := fsys.Lstat(path)
	if err != nil {
		if isNotExist(err) {
			return ErrNoHostUpdates
		}
		return errors.New("the host updates files could not be looked at")
	}
	want := os.FileMode(0o640)
	ok := st.IsRegular()
	if dir {
		want, ok = 0o750, st.IsDir()
	}
	if !ok || st.UID != uid || st.GID != gid || st.Mode.Perm() != want {
		return errors.New("the host updates files are not root:serverdock with mode 0750 (directory) and 0640 (files)")
	}
	return nil
}

// ReadHostUpdates reads status.json from dir. It refuses a link, an owner other than root,
// a group other than gid (the service's own) and a mode other than 0750 for the directory
// and 0640 for the file.
func ReadHostUpdates(fsys FS, dir string, gid uint32) (*HostUpdates, error) {
	return ReadHostUpdatesAs(fsys, dir, 0, gid)
}

// ReadHostUpdatesAs is ReadHostUpdates for a directory owned by uid (root's own read, and tests).
func ReadHostUpdatesAs(fsys FS, dir string, uid, gid uint32) (*HostUpdates, error) {
	if err := checkUpdatesOwner(fsys, dir, uid, gid, true); err != nil {
		return nil, err
	}
	p := dir + "/" + HostUpdatesStatusFile
	if err := checkUpdatesOwner(fsys, p, uid, gid, false); err != nil {
		return nil, err
	}
	b, err := fsys.ReadFileNoFollow(p, MaxHostUpdatesStatus)
	if err != nil {
		return nil, errors.New("the host updates file could not be read")
	}
	h, err := DecodeHostUpdates(b)
	if err != nil {
		return nil, fmt.Errorf("%w (%v)", ErrBadHostUpdates, err)
	}
	return h, nil
}

// HostUpdatesLog is the tail of the latest run's log.
type HostUpdatesLog struct {
	Text string
	Cut  bool // the file was longer than the tail
}

// ReadHostUpdatesLog reads the last 64 KiB of log.txt after the same ownership checks. A
// partial first line is dropped, and the text is valid UTF-8 without control characters
// (root cleaned it already; the reader does not trust that).
func ReadHostUpdatesLog(fsys FS, dir string, gid uint32) (HostUpdatesLog, error) {
	return ReadHostUpdatesLogAs(fsys, dir, 0, gid)
}

// ReadHostUpdatesLogAs is ReadHostUpdatesLog for a directory owned by uid (tests).
func ReadHostUpdatesLogAs(fsys FS, dir string, uid, gid uint32) (HostUpdatesLog, error) {
	if err := checkUpdatesOwner(fsys, dir, uid, gid, true); err != nil {
		return HostUpdatesLog{}, err
	}
	p := dir + "/" + HostUpdatesLogFile
	st, err := fsys.Lstat(p)
	if err != nil {
		if isNotExist(err) {
			return HostUpdatesLog{}, nil
		}
		return HostUpdatesLog{}, errors.New("the host updates log could not be looked at")
	}
	if err := checkUpdatesOwner(fsys, p, uid, gid, false); err != nil {
		return HostUpdatesLog{}, err
	}
	b, err := fsys.ReadTailNoFollow(p, HostUpdatesLogTail)
	if err != nil {
		return HostUpdatesLog{}, errors.New("the host updates log could not be read")
	}
	var out HostUpdatesLog
	if st.Size > int64(len(b)) {
		out.Cut = true
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			b = b[i+1:]
		}
	}
	var sb strings.Builder
	for _, line := range strings.Split(string(b), "\n") {
		if sb.Len() > 0 || line != "" {
			sb.WriteString(cleanLogLine(line))
			sb.WriteByte('\n')
		}
	}
	out.Text = strings.TrimRight(sb.String(), "\n")
	if out.Text != "" {
		out.Text += "\n"
	}
	return out, nil
}

func cleanLogLine(s string) string {
	if !utf8.ValidString(s) || strings.ContainsAny(s, "\x00\x1b\r") {
		return SanitizeAptLine(s)
	}
	return s
}

// HostChangeArmed answers whether a change of the way into the server, SSH's or the
// firewall's, waits for Keep (plan 0060 D3, plan 0050 D5). The actions, the jobs, the root
// runner and helper, upgrade, uninstall and self-update ask it before they start anything.
func HostChangeArmed(fsys FS) bool {
	if fsys == nil {
		return false
	}
	return ChangeWaits(fsys, HostSSHChange) || ChangeWaits(fsys, HostFirewallChange)
}

// ChangeWaits answers for one of the two: the file of the waiting change is there with this
// boot's id, or cannot be read. A leftover of an earlier boot blocks nothing.
func ChangeWaits(fsys FS, path string) bool {
	if fsys == nil {
		return false
	}
	b, err := fsys.ReadFileNoFollow(path, 32<<10)
	if err != nil {
		return !isNotExist(err)
	}
	var c struct {
		BootID string `json:"boot_id"`
	}
	boot, berr := fsys.ReadFile("/proc/sys/kernel/random/boot_id", 64)
	if json.Unmarshal(b, &c) != nil || c.BootID == "" || berr != nil {
		return true
	}
	return c.BootID == strings.TrimSpace(string(boot))
}

// The four states of "server updates from the panel" (plan 0030 D6).
const (
	HostUpdatesOn          = "on"
	HostUpdatesOff         = "off"
	HostUpdatesNotSetUp    = "not_set_up"
	HostUpdatesUnavailable = "unavailable"
)

// UnitPath is where a unit of the three kinds lives.
func UnitPath(kind, suffix string) string {
	return "/etc/systemd/system/serverdock-host-update-" + kind + "." + suffix
}

// UnitWantsPath is the link that enables a .path unit.
func UnitWantsPath(kind string) string {
	return "/etc/systemd/system/paths.target.wants/serverdock-host-update-" + kind + ".path"
}

// HostUpdatesSupported says the host is Debian or Ubuntu (or says it is like one) and
// ServerDock does not run in a container: the only systems that get the units.
func HostUpdatesSupported(fsys FS) bool {
	if RunningInContainer(fsys) {
		return false
	}
	b, err := fsys.ReadFile(osReleasePath, maxOSReleaseRead)
	if err != nil {
		return false
	}
	o := ParseOSRelease(b)
	return o.ID == "ubuntu" || o.ID == "debian" || hasWord(o.IDLike, "ubuntu") || hasWord(o.IDLike, "debian")
}

// HostUpdatesAvailability tells the four states apart from files only (no D-Bus).
func HostUpdatesAvailability(fsys FS) string {
	if !HostUpdatesSupported(fsys) {
		return HostUpdatesUnavailable
	}
	if _, err := fsys.Lstat(HostUpdatesOffMarker); err == nil {
		return HostUpdatesOff
	}
	for _, k := range UpdateKinds {
		head, err := fsys.ReadFile(UnitPath(k, "path"), 4<<10)
		if err != nil || !strings.HasPrefix(string(head), UnitHeader) {
			return HostUpdatesNotSetUp
		}
		if _, err := fsys.Lstat(UnitWantsPath(k)); err != nil {
			return HostUpdatesNotSetUp
		}
	}
	return HostUpdatesOn
}

// HostUpdatesWriter is root's writer of the updates directory (plan 0030 D3). It is its
// own code: WriteHostStatus forces its directory to 0755, and this one is 0750.
type HostUpdatesWriter struct {
	Dir      string
	UID, GID int // root and the serverdock group; a test passes its own ids
}

// Prepare creates the directory when it is missing (explicit chown and chmod, so the umask
// does not matter) and refuses any existing directory that is a link or has another
// owner, group or mode. Nothing is changed in that case.
func (w HostUpdatesWriter) Prepare() error {
	if err := os.MkdirAll(filepath.Dir(w.Dir), 0o755); err != nil {
		return err
	}
	st, err := os.Lstat(w.Dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := os.Mkdir(w.Dir, 0o700); err != nil {
			return err
		}
		if err := os.Lchown(w.Dir, w.UID, w.GID); err != nil {
			return err
		}
		return os.Chmod(w.Dir, 0o750)
	case err != nil:
		return err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !st.IsDir() || !ok || int(sys.Uid) != w.UID || int(sys.Gid) != w.GID || st.Mode().Perm() != 0o750 {
		return fmt.Errorf("%s is not a directory owned by root:serverdock with mode 0750; it was not changed", w.Dir)
	}
	return nil
}

// WriteStatus replaces status.json atomically: a temp file (O_EXCL, O_NOFOLLOW), owner and
// mode set before any byte is written, fsync, rename, directory fsync.
func (w HostUpdatesWriter) WriteStatus(h *HostUpdates) error {
	if err := h.Validate(); err != nil {
		return err
	}
	b, err := json.Marshal(h)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if len(b) > MaxHostUpdatesStatus {
		return ErrTooLarge
	}
	if err := w.Prepare(); err != nil {
		return err
	}
	tmp := filepath.Join(w.Dir, fmt.Sprintf(".status.%d.tmp", os.Getpid()))
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if err := w.own(f); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(w.Dir, HostUpdatesStatusFile)); err != nil {
		return err
	}
	ok = true
	if d, err := os.Open(w.Dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

func (w HostUpdatesWriter) own(f *os.File) error {
	if err := f.Chown(w.UID, w.GID); err != nil {
		return err
	}
	return f.Chmod(0o640)
}

// OpenLog opens log.txt for appending, after the same checks (an Lstat that it is a regular
// file, O_NOFOLLOW). With truncate it empties it first (the start of a run). Owner and mode
// are set before any byte is written.
func (w HostUpdatesWriter) OpenLog(truncate bool) (*os.File, error) {
	if err := w.Prepare(); err != nil {
		return nil, err
	}
	p := filepath.Join(w.Dir, HostUpdatesLogFile)
	flags := os.O_WRONLY | os.O_CREATE | os.O_APPEND | syscall.O_NOFOLLOW
	if st, err := os.Lstat(p); err == nil {
		if !st.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not a regular file", p)
		}
		if truncate {
			flags |= os.O_TRUNC
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	f, err := os.OpenFile(p, flags, 0o600)
	if err != nil {
		return nil, err
	}
	if err := w.own(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// AptLog writes the sanitized lines of one run to w, at most MaxHostUpdatesLog bytes. Past
// the cap it writes LogCutLine once, keeps draining, holds the last 50 lines in memory and
// writes them at Finish.
type AptLog struct {
	W    io.Writer
	cap  int
	n    int
	Cut  bool
	tail []string
	err  error
}

// NewAptLog returns a log over w with the production cap.
func NewAptLog(w io.Writer) *AptLog { return &AptLog{W: w, cap: MaxHostUpdatesLog} }

// Line writes one line; the caller has sanitized it.
func (l *AptLog) Line(s string) {
	if l.cap == 0 {
		l.cap = MaxHostUpdatesLog
	}
	if l.Cut {
		l.tail = append(l.tail, s)
		if len(l.tail) > KeepLogLines {
			l.tail = l.tail[1:]
		}
		return
	}
	if l.n+len(s)+1 > l.cap-len(LogCutLine)-1 {
		l.Cut = true
		l.write(LogCutLine + "\n")
		l.tail = append(l.tail, s)
		return
	}
	l.write(s + "\n")
}

func (l *AptLog) write(s string) {
	if l.err != nil {
		return
	}
	n, err := io.WriteString(l.W, s)
	l.n += n
	l.err = err
}

// Finish appends the held-back last lines, and returns the first write error, if any. The
// held-back lines go past the cap by at most 50 lines of 1000 characters.
func (l *AptLog) Finish() error {
	for _, s := range l.tail {
		l.write(s + "\n")
	}
	l.tail = nil
	return l.err
}

// SetCap changes the cap (tests).
func (l *AptLog) SetCap(n int) { l.cap = n }
