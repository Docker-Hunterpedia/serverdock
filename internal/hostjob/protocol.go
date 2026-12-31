// Package hostjob is the root helper behind the server buttons (plan 0049, ADR 0054): one
// request and one answer over a socket that systemd holds, the list of jobs compiled in, the
// record root keeps of them, and the service's side, which asks, follows and settles.
// Nothing here starts a goroutine or a timer while no job runs.
package hostjob

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"regexp"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostfw"
)

// The limits of one request and one answer (D2).
const (
	MaxRequest  = 16 << 10
	ReadTimeout = 5 * time.Second
	MaxLine     = 4 << 10
	MaxOutput   = 1 << 20
	// writeTimeout bounds one line of the answer: a caller that stops reading holds nothing up.
	writeTimeout = 5 * time.Second
	// maxDrain is how much of a request that is too large is still read away before the
	// refusal, so that the caller gets its answer.
	maxDrain = 1 << 20
)

// The steps a job reports, a fixed list.
const (
	StepChecking   = "checking"
	StepRestarting = "restarting"
	StepWorking    = "working"
	// The firewall's and SSH protection's.
	StepSaving    = "saving"
	StepApplying  = "applying"
	StepVerifying = "verifying"
)

var steps = []string{StepChecking, StepRestarting, StepWorking, StepSaving, StepApplying, StepVerifying}

// The states. A record holds running, succeeded, failed or interrupted; an answer ends with
// succeeded, failed or refused (nothing was changed); unknown is only the service's.
const (
	StateRunning     = "running"
	StateSucceeded   = "succeeded"
	StateFailed      = "failed"
	StateInterrupted = "interrupted"
	StateRefused     = "refused"
	StateUnknown     = "unknown"
)

// Why a request was refused or a job failed: fixed words.
const (
	ReasonBadRequest  = "bad_request"
	ReasonTooLarge    = "too_large"
	ReasonTimeout     = "timeout"
	ReasonUnknownJob  = "unknown_job"
	ReasonBadValue    = "bad_value"
	ReasonBusy        = "busy"
	ReasonNoRecord    = "record"
	ReasonCommand     = "command_failed"
	ReasonStopped     = "stopped"
	ReasonUnsupported = "unsupported"
	ReasonConsoleOff  = "console_off"
	// Why a check of root refused to go on (nothing, or nothing more, was changed).
	ReasonProtected    = "protected"
	ReasonNoUnit       = "no_unit"
	ReasonNotStartable = "not_startable"
	ReasonNeedsCode    = "needs_code"
	ReasonPackages     = "packages_busy"
	ReasonSSHConfig    = "ssh_config"
	ReasonZone         = "unknown_zone"
	ReasonSwapExists   = "swap_exists"
	ReasonSwapOurs     = "swap_other_size"
	ReasonSwapFS       = "swap_filesystem"
	ReasonSwapSpace    = "swap_space"
	ReasonSwapMemory   = "swap_memory"
	ReasonForeignFile  = "foreign_file"
	ReasonByHand       = "set_by_hand"
	ReasonNotAsAsked   = "not_as_asked"
	ReasonInstall      = "install_failed"
	// ReasonInstalled: the job installed a package and failed later: the package stays.
	ReasonInstalled = "installed_then_failed"
	// ReasonCrashed: it started and stopped again.
	ReasonCrashed = "stopped_again"
	// ReasonUpdatesConsole: server updates were turned off at the console.
	ReasonUpdatesConsole = "updates_console_off"
	// ReasonTimerMasked: a timer of apt is masked, so nothing was changed.
	ReasonTimerMasked = "timer_masked"

	// SSH keys, the terminal and the backup folders (D8 to D10).
	ReasonAccount       = "account"
	ReasonSSHUnknown    = "ssh_settings"
	ReasonKeysElsewhere = "keys_elsewhere"
	ReasonPubkeyOff     = "pubkey_off"
	ReasonKeyFile       = "key_file"
	ReasonKeyModes      = "key_permissions"
	ReasonKeyThere      = "key_restricted"
	ReasonNoKey         = "no_key"
	ReasonKeyTwice      = "key_twice"
	ReasonKeyFixed      = "key_other_file"
	ReasonLastKey       = "last_key"
	ReasonUnsureKey     = "last_key_unsure"
	// ReasonShellConsole: the terminal was turned off at the console.
	ReasonShellConsole = "terminal_console_off"
	ReasonNeedsRoot    = "needs_allow_root"
	ReasonShellLeft    = "terminal_not_off"
	ReasonFolderPath   = "folder_path"
	ReasonFolderTaken  = "folder_overlap"
	ReasonFolderOwner  = "folder_owner"
	ReasonFolderFull   = "folder_not_empty"
	ReasonNoFolder     = "no_folder"
	ReasonDockerRoot   = "docker_unknown"
	// ReasonRestart: ServerDock did not come back with the change, so it was taken back.
	ReasonRestart = "restart_failed"
	// ReasonRestartLeft: it did not come back, and taking the change back failed too.
	ReasonRestartLeft = "restart_not_restored"

	// Check and repair (D12). ReasonDownload: the release could not be fetched or checked,
	// so nothing was changed. ReasonUnfinished: the installer started and did not finish.
	// ReasonStillDiffers: it finished and something still differs.
	ReasonDownload       = "release_unavailable"
	ReasonUnfinished     = "repair_unfinished"
	ReasonStillDiffers   = "repair_incomplete"
	ReasonPackagesBroken = "packages_broken"
	ReasonNoCompare      = "not_compared"

	// SSH protection (plan 0060 D2).
	ReasonSSHUnsure     = "ssh_unsure"
	ReasonSSHUnloaded   = "ssh_unloaded"
	ReasonSSHNoAnswer   = "ssh_no_answer"
	ReasonSSHNoInclude  = "ssh_no_include"
	ReasonSSHNoKey      = "ssh_no_key"
	ReasonSSHRootOnly   = "ssh_root_only"
	ReasonSSHMethods    = "ssh_methods"
	ReasonSSHLoosens    = "ssh_loosens"
	ReasonSSHChanged    = "ssh_changed"
	ReasonSSHConsole    = "ssh_console_off"
	ReasonChangeWaiting = "change_waiting"
	// ReasonSSHDied: SSH did not answer after the reload, so the old settings went back.
	ReasonSSHDied = "ssh_died"
	// ReasonSSHGone: the change to keep or take back is not there any more.
	ReasonSSHGone    = "ssh_gone"
	ReasonSSHSession = "ssh_session"
	// What is true after a way back that did not work, and a Go back that came after Keep.
	ReasonSSHBackFailed  = "ssh_back_failed"
	ReasonSSHNotRestored = "ssh_not_restored"
	ReasonSSHWasKept     = "ssh_was_kept"

	// DetailNoDocker goes with ReasonDockerRoot: there is no docker command on root's PATH.
	DetailNoDocker = "docker-command-missing"
)

var reasons = []string{"", ReasonBadRequest, ReasonTooLarge, ReasonTimeout, ReasonUnknownJob, ReasonBadValue,
	ReasonBusy, ReasonNoRecord, ReasonCommand, ReasonStopped, ReasonUnsupported, ReasonConsoleOff,
	ReasonProtected, ReasonNoUnit, ReasonNotStartable, ReasonNeedsCode, ReasonPackages, ReasonSSHConfig, ReasonZone,
	ReasonSwapExists, ReasonSwapOurs, ReasonSwapFS, ReasonSwapSpace, ReasonSwapMemory, ReasonForeignFile, ReasonByHand,
	ReasonNotAsAsked, ReasonInstall,
	ReasonInstalled, ReasonCrashed, ReasonUpdatesConsole, ReasonTimerMasked,
	ReasonAccount, ReasonSSHUnknown, ReasonKeysElsewhere, ReasonPubkeyOff, ReasonKeyFile, ReasonKeyModes, ReasonKeyThere,
	ReasonNoKey, ReasonKeyTwice, ReasonKeyFixed, ReasonLastKey, ReasonUnsureKey, ReasonShellConsole, ReasonNeedsRoot,
	ReasonShellLeft, ReasonFolderPath, ReasonFolderTaken, ReasonFolderOwner, ReasonFolderFull, ReasonNoFolder,
	ReasonDockerRoot, ReasonRestart, ReasonRestartLeft,
	ReasonDownload, ReasonUnfinished, ReasonStillDiffers, ReasonPackagesBroken, ReasonNoCompare,
	ReasonSSHUnsure, ReasonSSHUnloaded, ReasonSSHNoAnswer, ReasonSSHNoInclude, ReasonSSHNoKey, ReasonSSHRootOnly, ReasonSSHMethods,
	ReasonSSHLoosens, ReasonSSHChanged, ReasonSSHConsole, ReasonChangeWaiting, ReasonSSHDied, ReasonSSHGone, ReasonSSHSession,
	ReasonSSHBackFailed, ReasonSSHNotRestored, ReasonSSHWasKept,
	hostfw.ReasonConsoleOff, hostfw.ReasonOther, hostfw.ReasonPending, hostfw.ReasonIface, hostfw.ReasonGone, hostfw.ReasonNft,
	hostfw.ReasonUFWChanged, hostfw.ReasonUFWDocker, hostfw.ReasonUFWUnread, hostfw.ReasonUFWStillOn, hostfw.ReasonUFWForward, hostfw.ReasonScan, hostfw.ReasonSession}

// Request is the one JSON object a caller sends.
type Request struct {
	ID     string                     `json:"id"`
	Job    string                     `json:"job"`
	Values map[string]json.RawMessage `json:"values,omitempty"`
}

// Refusal is why a request is not acted on.
type Refusal struct{ Reason string }

func (r *Refusal) Error() string { return "refused: " + r.Reason }

var requestID = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9a-f]{32}$`) })

// ValidID says id is a request id: 32 hexadecimal digits.
func ValidID(id string) bool { return requestID().MatchString(id) }

// ReadRequest reads the caller's bytes: to their end, or past the limit (the rest is read
// away), within ReadTimeout altogether. A refusal is returned only after that.
func ReadRequest(conn net.Conn) ([]byte, error) {
	if err := conn.SetReadDeadline(time.Now().Add(ReadTimeout)); err != nil {
		return nil, &Refusal{ReasonTimeout}
	}
	b, err := io.ReadAll(io.LimitReader(conn, MaxRequest+1))
	if err == nil && len(b) > MaxRequest {
		_, _ = io.CopyN(io.Discard, conn, maxDrain)
		return nil, &Refusal{ReasonTooLarge}
	}
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return nil, &Refusal{ReasonTimeout}
		}
		return nil, &Refusal{ReasonBadRequest}
	}
	return b, nil
}

// DecodeRequest is the strict decoder (and the fuzz target): one object with exactly these
// keys, nothing after it, and an id of the right shape. What the job and its values mean is
// for the tables.
func DecodeRequest(b []byte) (Request, error) {
	var r Request
	if len(b) > MaxRequest {
		return r, &Refusal{ReasonTooLarge}
	}
	bad := &Refusal{ReasonBadRequest}
	if !utf8.Valid(b) {
		return r, bad
	}
	var raw map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&raw); err != nil || raw == nil || dec.InputOffset() != int64(len(b)) {
		return r, bad
	}
	for k, v := range raw {
		var err error
		switch k {
		case "id":
			err = json.Unmarshal(v, &r.ID)
		case "job":
			err = json.Unmarshal(v, &r.Job)
		case "values":
			err = json.Unmarshal(v, &r.Values)
		default: // also "ID" or "Job": the decoder of structs would take them
			return Request{}, bad
		}
		if err != nil {
			return Request{}, bad
		}
	}
	if !ValidID(r.ID) || r.Job == "" {
		return Request{}, bad
	}
	return r, nil
}

// Result ends an answer.
type Result struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	// Detail names what a failure is about (ValidDetail).
	Detail string `json:"detail,omitempty"`
	// Output is other programs' text, cleaned (D2).
	Output []string `json:"output,omitempty"`
	// Data is what a read job found.
	Data json.RawMessage `json:"data,omitempty"`
}

type answerLine struct {
	Step   string  `json:"step,omitempty"`
	Result *Result `json:"result,omitempty"`
}

var detailShape = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[A-Za-z][A-Za-z:-]{0,79}( in /etc/apt/[A-Za-z0-9_./-]{1,150})?$`)
})

// ValidDetail says d is a setting's name, with the file of apt that names it or without. No
// other text of a failure reaches the panel.
func ValidDetail(d string) bool { return detailShape().MatchString(d) }

// Output collects other programs' lines, cleaned: at most MaxLine a line and MaxOutput in all.
type Output struct {
	Lines []string
	// Detail is the job's Result.Detail.
	Detail string
	n      int
}

// Add takes one raw line.
func (o *Output) Add(raw string) {
	if o.n >= MaxOutput {
		return
	}
	s := cut(checks.CleanLine(raw), min(MaxLine, MaxOutput-o.n))
	if s == "" {
		return
	}
	o.Lines, o.n = append(o.Lines, s), o.n+len(s)
}

// cut shortens s to at most n bytes, on a character's boundary.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Answer writes the lines of an answer. A caller that has gone is not an error: after the
// first write that fails, nothing more is tried, and the job goes on.
type Answer struct {
	conn net.Conn
	gone bool
}

// NewAnswer answers on conn.
func NewAnswer(conn net.Conn) *Answer { return &Answer{conn: conn} }

func (a *Answer) write(l answerLine) {
	if a.gone {
		return
	}
	b, err := json.Marshal(l)
	if err == nil {
		if err = a.conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err == nil {
			_, err = a.conn.Write(append(b, '\n'))
		}
	}
	a.gone = err != nil
}

// Step says where the job is.
func (a *Answer) Step(s string) { a.write(answerLine{Step: s}) }

// Result ends the answer.
func (a *Answer) Result(r Result) { a.write(answerLine{Result: &r}) }

// maxAnswer bounds what the service reads of one answer (the output, escaped, and the rest).
const maxAnswer = 8 * wideOutput

// ReadAnswer reads an answer to its result. An error means there is none.
func ReadAnswer(r io.Reader, onStep func(string)) (Result, error) {
	dec := json.NewDecoder(io.LimitReader(r, maxAnswer))
	dec.DisallowUnknownFields()
	for {
		var l answerLine
		if err := dec.Decode(&l); err != nil {
			return Result{}, errNoResult
		}
		if res := l.Result; res != nil {
			switch res.State {
			case StateSucceeded, StateFailed, StateRefused:
			default:
				return Result{}, errNoResult
			}
			if !slices.Contains(reasons, res.Reason) {
				res.Reason = ""
			}
			if !ValidDetail(res.Detail) {
				res.Detail = ""
			}
			return *res, nil
		}
		if onStep != nil && slices.Contains(steps, l.Step) {
			onStep(l.Step)
		}
	}
}

var errNoResult = errors.New("the connection ended without a result")
