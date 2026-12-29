package hostjob

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// SSH protection (plan 0060): the one file ServerDock writes for sshd, the state root keeps
// beside it, and what both sides read of them. Root writes; the service only reads.

// The files and units.
const (
	SSHDropIn = "/etc/ssh/sshd_config.d/00-serverdock.conf"
	// SSHOldFile is there while a change waits: going back renames it onto SSHDropIn.
	// sshd's "Include *.conf" does not read the name.
	SSHOldFile    = SSHDropIn + ".old"
	SSHStateDir   = checks.HostStateDir + "/ssh"
	SSHPendingDir = SSHStateDir + "/pending"
	SSHChangeFile = SSHPendingDir + "/change.json"
	SSHLastFile   = SSHStateDir + "/last.json"
	SSHLockPath   = "/run/serverdock-ssh.lock"
	SSHOffMarker  = "/etc/serverdock/ssh.off"

	SSHRestoreUnit = "serverdock-ssh-restore.service"
	SSHUndoUnit    = "serverdock-ssh-undo.service"
	SSHOpenUnit    = "serverdock-ssh-open.service"
	SSHTimer       = "serverdock-ssh-timer"

	// SSHWaitSeconds is how long a change waits for Keep (D4).
	SSHWaitSeconds = 180

	SSHFormat  = 1
	MaxSSHFile = 32 << 10
)

// The settings (D1). "own" means ServerDock writes nothing and the server's setting counts.
const (
	SSHOwn  = "own"
	SSHOff  = "off"
	SSHKeys = "keys"

	ProofSignIn = "signin"
	ProofTick   = "tick"
)

// SSHSettings is what ServerDock's file sets.
type SSHSettings struct {
	Password string `json:"password"`
	Root     string `json:"root"`
}

// Valid says the two values are of the list.
func (s SSHSettings) Valid() bool {
	return (s.Password == SSHOwn || s.Password == SSHOff) && (s.Root == SSHOwn || s.Root == SSHKeys || s.Root == SSHOff)
}

const sshFileHeader = "# Written by ServerDock from the dashboard (SSH protection).\n" +
	"# To undo by hand: sudo rm " + SSHDropIn + " && sudo systemctl try-reload-or-restart ssh\n"

// Render is the whole of ServerDock's file for these settings: only fixed lines.
func (s SSHSettings) Render() []byte {
	b := sshFileHeader
	if s.Password == SSHOff {
		b += "PasswordAuthentication no\nKbdInteractiveAuthentication no\n"
	}
	switch s.Root {
	case SSHKeys:
		b += "PermitRootLogin prohibit-password\n"
	case SSHOff:
		b += "PermitRootLogin no\n"
	}
	return []byte(b)
}

// ParseSSHFile reads ServerDock's file. A file that is not byte for byte one that Render
// makes is not ours.
func ParseSSHFile(b []byte) (SSHSettings, bool) {
	for _, p := range []string{SSHOwn, SSHOff} {
		for _, r := range []string{SSHOwn, SSHKeys, SSHOff} {
			if s := (SSHSettings{Password: p, Root: r}); bytes.Equal(b, s.Render()) {
				return s, true
			}
		}
	}
	return SSHSettings{}, false
}

// ReadSSHSettings reads ServerDock's file; without it both are the server's own. ok is
// false for a file that is not ours, or cannot be read.
func ReadSSHSettings(fsys checks.FS) (s SSHSettings, ok bool) {
	b, err := fsys.ReadFileNoFollow(SSHDropIn, MaxSSHFile)
	if errors.Is(err, fs.ErrNotExist) {
		return SSHSettings{Password: SSHOwn, Root: SSHOwn}, true
	}
	if err != nil {
		return SSHSettings{}, false
	}
	return ParseSSHFile(b)
}

// SSHProver is an account whose sign-in with one of these keys counts for Keep (D4).
type SSHProver struct {
	Account      string   `json:"account"`
	Fingerprints []string `json:"fingerprints"`
}

// SSHChange is the change that waits (pending/change.json).
type SSHChange struct {
	Format  int    `json:"format"`
	ID      string `json:"id"`
	BootID  string `json:"boot_id"`
	Session string `json:"session"`
	// Deadline and LoadNS are on CLOCK_MONOTONIC, the timer's clock. LoadNS is 0 until
	// SSH was reloaded with the new file.
	Deadline int64       `json:"deadline"`
	LoadNS   int64       `json:"load_ns"`
	New      SSHSettings `json:"new"`
	Old      SSHSettings `json:"old"`
	// Active are the units of SSH that ran before the change: going back starts them.
	Active  []string    `json:"active"`
	Before  []int       `json:"before_pids"`
	Provers []SSHProver `json:"provers"`
}

// SSHLast is the last change that was asked for (last.json). It is written once, before the
// way back is armed. Whether the change was kept is not stored: SSHKept reads it.
type SSHLast struct {
	Format int         `json:"format"`
	ID     string      `json:"id"`
	New    SSHSettings `json:"new"`
	// Active are the units of SSH that ran before the change.
	Active []string `json:"active"`
}

// SSHKept says the change id stands: it is the last one, the old settings are not there to go
// back to, and the file says what it asked for.
func SSHKept(fsys checks.FS, last SSHLast, id string) bool {
	if id == "" || last.ID != id {
		return false
	}
	if _, err := fsys.Lstat(SSHOldFile); !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	now, ok := ReadSSHSettings(fsys)
	return ok && now == last.New
}

// SSHUnits are the units of sshd that may be active.
var SSHUnits = []string{"ssh.service", "ssh.socket"}

var errSSHState = errors.New("the SSH state is not what root writes")

func readSSHJSON(fsys checks.FS, path string, v any) error {
	b, err := fsys.ReadFileNoFollow(path, MaxSSHFile)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil || len(bytes.TrimSpace(b[dec.InputOffset():])) != 0 {
		return errSSHState
	}
	return nil
}

// ReadSSHChange reads the change that waits. ok is false when there is none for this boot:
// a leftover of an earlier boot blocks nothing. An error says it cannot be told, which
// counts as waiting.
func ReadSSHChange(fsys checks.FS, bootID string) (c SSHChange, ok bool, err error) {
	switch err = readSSHJSON(fsys, SSHChangeFile, &c); {
	case errors.Is(err, fs.ErrNotExist):
		return SSHChange{}, false, nil
	case err != nil:
		return SSHChange{}, false, err
	}
	if c.Format != SSHFormat || !ValidID(c.ID) || !c.New.Valid() || !c.Old.Valid() ||
		slices.ContainsFunc(c.Active, func(u string) bool { return !slices.Contains(SSHUnits, u) }) {
		return SSHChange{}, false, errSSHState
	}
	if bootID == "" || c.BootID != bootID {
		return SSHChange{}, false, nil
	}
	return c, true, nil
}

// ReadSSHLast reads the last change; without one it is the zero value.
func ReadSSHLast(fsys checks.FS) SSHLast {
	var l SSHLast
	if readSSHJSON(fsys, SSHLastFile, &l) != nil || l.Format != SSHFormat ||
		slices.ContainsFunc(l.Active, func(u string) bool { return !slices.Contains(SSHUnits, u) }) {
		return SSHLast{}
	}
	return l
}

// ReadBootID is this boot's id, "" when it cannot be read.
func ReadBootID(fsys checks.FS) string {
	b, err := fsys.ReadFile(bootIDPath, 64)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// ---- what the root read says (D6) ----

// The states of SSHProtection.
const (
	SSHReady      = "ready"
	SSHWaiting    = "waiting"
	SSHConsoleOff = "console_off"
	SSHForeign    = "foreign"
	SSHUnknown    = "unknown"

	// Notices: the old settings could not be put back; they were put back and SSH did not
	// load them; SSH does not answer.
	SSHNoticeRestore   = "restore_failed"
	SSHNoticeNotLoaded = "not_loaded"
	SSHNoticeNoAnswer  = "not_answering"
)

// SSHWait is the change that waits, as the page shows it.
type SSHWait struct {
	ID          string `json:"id"`
	SecondsLeft int    `json:"seconds_left"`
	Password    string `json:"password"`
	Root        string `json:"root"`
	// Unfinished: SSH was not seen to load it yet, so it cannot be kept.
	Unfinished bool `json:"unfinished,omitempty"`
}

// SSHRefusals is why each choice would be refused now ("" when it would not).
type SSHRefusals struct {
	PasswordOff string `json:"password_off"`
	RootKeys    string `json:"root_keys"`
	RootOff     string `json:"root_off"`
}

// SSHChoiceProvers are, for each choice, the accounts and keys that passed its check: the
// ones a person can still get in with.
type SSHChoiceProvers struct {
	PasswordOff []SSHProver `json:"password_off"`
	RootKeys    []SSHProver `json:"root_keys"`
	RootOff     []SSHProver `json:"root_off"`
}

// SSHProtection is ServerDock's two settings and what stands in their way.
type SSHProtection struct {
	State    string `json:"state" doc:"ready, waiting (a change waits for Keep), console_off, foreign (a file ServerDock did not write is in the way) or unknown"`
	Password string `json:"password" doc:"ServerDock's setting of password sign-in: off, or own (the server's own setting counts)"`
	Root     string `json:"root" doc:"ServerDock's setting of root's sign-in: keys, off or own"`
	RootNow  string `json:"root_now" doc:"what sshd does with root now: yes, keys, forced, no or unknown"`
	// OwnPassword is read from the files without ServerDock's.
	OwnPassword string           `json:"own_password" doc:"the server's own password sign-in, without ServerDock's file: on, off or unknown"`
	Seen        string           `json:"seen" doc:"send it back with a change: the change is refused when the settings differ"`
	Change      *SSHWait         `json:"change,omitempty"`
	Notice      string           `json:"notice" doc:"empty, restore_failed, not_loaded or not_answering"`
	Refusals    SSHRefusals      `json:"refusals"`
	Provers     SSHChoiceProvers `json:"provers"`
	// Listens and Configured differ when sshd's files were changed and not loaded.
	Listens    []string `json:"listens" doc:"where SSH listens now (\"*\" is every address)"`
	Configured []string `json:"configured" doc:"where sshd's files say it listens"`
}

// ---- the values of the jobs ----

// sshSetValues are the values of ssh.set.
func sshSetValues(v map[string]json.RawMessage) (map[string]string, bool) {
	out, ok := strs(v, "password", "root", "seen", "session")
	if !ok || len(out) != 4 || !(SSHSettings{Password: out["password"], Root: out["root"]}).Valid() ||
		!ValidSSHSeen(out["seen"]) || !validSession(out["session"]) {
		return nil, false
	}
	return out, true
}

// ValidSSHSeen says s is a digest of settings.
func ValidSSHSeen(s string) bool { return ValidID(s) }

func validSession(s string) bool {
	return s != "" && len(s) <= 64 && !strings.ContainsFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_')
	})
}

func sshKeepValues(v map[string]json.RawMessage) (map[string]string, bool) {
	out, ok := strs(v, "id", "session", "proof")
	if !ok || !ValidID(out["id"]) || !validSession(out["session"]) || out["proof"] != ProofSignIn && out["proof"] != ProofTick {
		return nil, false
	}
	return out, true
}

func sshBackValues(v map[string]json.RawMessage) (map[string]string, bool) {
	out, ok := strs(v, "id")
	if !ok || !ValidID(out["id"]) {
		return nil, false
	}
	return out, true
}
