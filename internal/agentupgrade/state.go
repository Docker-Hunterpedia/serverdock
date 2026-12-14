// Package agentupgrade is the agent's own upgrade (plan 0032 D5): the swap, the trial in the
// new program, and the guard that the old program runs before every start while a trial is
// on. It uses the standard library and internal/release only, so the slim agent links it.
package agentupgrade

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// The phases of upgrade.json.
const (
	PhaseTrial      = "trial"                 // swapped; the new program has not yet spoken to the hub
	PhaseDone       = "done"                  // hello succeeded on an enrolled session
	PhaseHubTimeout = "hub_timeout"           // five minutes without such a session
	PhaseRolledBack = "rolled_back"           // the guard put the old program back
	PhaseKeptBelow  = "kept_below_floor_risk" // timed out, but the old version is below the security floor
	StateFile       = "upgrade.json"
	ProxyStateFile  = "proxy-state.json"
	ProxyStatePrev  = "proxy-state.prev.json"
	TrialWindow     = 5 * time.Minute
	ExitHubTimeout  = 75 // the new program's exit when no hub session came in the trial
	MaxAttempts     = 3  // failed starts before the guard rolls back, at the fourth start
	// CountWindow: a start counts as a failed attempt only when it comes within this long of the
	// previous counted one. A healthy program that is restarted now and then never adds up to a rollback.
	CountWindow       = 10 * time.Minute
	maxStateFileBytes = 4 << 10
)

// State is DATA/upgrade.json. The guard acts only on a file whose From is its own version, and the
// new program only on one whose To is its own.
type State struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Floor    string `json:"floor"` // the verified manifest's floor of the release being installed
	Phase    string `json:"phase"`
	Attempts int    `json:"attempts"`
	// LastAttemptAt is when the guard last counted a start; the count restarts from zero when the next
	// start comes more than CountWindow later.
	LastAttemptAt string `json:"last_attempt_at,omitempty"`
	StartedAt     string `json:"started_at"`
	Reason        string `json:"reason,omitempty"`
	At            string `json:"at,omitempty"` // when the phase last changed
}

// Layout says where the files are. Binary is the program's path (in DATA/bin), Data the data
// directory. The guard derives Binary from its own path without ".prev".
type Layout struct {
	Binary string
	Data   string
}

func (l Layout) Prev() string  { return l.Binary + ".prev" }
func (l Layout) New() string   { return l.Binary + ".new" }
func (l Layout) state() string { return filepath.Join(l.Data, StateFile) }

// Check refuses a layout whose program is not in DATA/bin (an agent that serverdock did not install).
func (l Layout) Check() error {
	if l.Binary == "" || l.Data == "" {
		return errors.New("the program or data directory is not known")
	}
	if filepath.Dir(l.Binary) != filepath.Join(l.Data, "bin") {
		return errors.New("this agent is not installed under its data directory's bin/, so it cannot upgrade itself")
	}
	return nil
}

// ReadState reads upgrade.json. A missing file is (State{}, false, nil); a damaged one is an error.
func ReadState(l Layout) (State, bool, error) {
	f, err := os.OpenFile(l.state(), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return State{}, false, nil
	}
	if err != nil {
		return State{}, false, err
	}
	defer f.Close()
	b := make([]byte, maxStateFileBytes+1)
	n, err := f.Read(b)
	if err != nil && n == 0 {
		return State{}, false, fmt.Errorf("reading %s: %w", StateFile, err)
	}
	if n > maxStateFileBytes {
		return State{}, false, errors.New("upgrade.json is too large")
	}
	var s State
	dec := json.NewDecoder(strings.NewReader(string(b[:n])))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return State{}, false, fmt.Errorf("upgrade.json is not readable: %w", err)
	}
	switch s.Phase {
	case PhaseTrial, PhaseDone, PhaseHubTimeout, PhaseRolledBack, PhaseKeptBelow:
	default:
		return State{}, false, errors.New("upgrade.json has an unknown phase")
	}
	if s.Attempts < 0 || s.Attempts > 100 {
		return State{}, false, errors.New("upgrade.json has a bad attempt count")
	}
	return s, true, nil
}

// WriteState writes upgrade.json atomically: a temporary file, fsync, rename, fsync of the directory.
func WriteState(l Layout, s State) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return writeAtomic(l.state(), append(b, '\n'), 0o600)
}

func writeAtomic(path string, b []byte, mode os.FileMode) error {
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
	return syncDir(filepath.Dir(path))
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// Last is what server_info reports as last_upgrade.
type Last struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Phase  string `json:"phase"`
	Reason string `json:"reason,omitempty"`
	At     string `json:"at,omitempty"`
}

// LastFor returns the upgrade this program was part of: a file whose To or From is its own version.
func LastFor(l Layout, own string) *Last {
	s, ok, err := ReadState(l)
	if err != nil || !ok || (s.To != own && s.From != own) {
		return nil
	}
	at := s.At
	if at == "" {
		at = s.StartedAt
	}
	return &Last{From: s.From, To: s.To, Phase: s.Phase, Reason: s.Reason, At: at}
}
