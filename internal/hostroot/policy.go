// Package hostroot is the root side of the server buttons. This file is what a connected
// server allows (plan 0062 D2 and D4): a list of names that refuses by default, and the level
// that root on that server chose for one panel. Nothing here runs by itself.
package hostroot

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// Level is how much the panel may do on a connected server.
type Level string

// The two levels of D4. LevelCare includes LevelUpdates.
const (
	LevelUpdates Level = "updates"
	LevelCare    Level = "care"
)

// Files of a connected server, all root's.
const (
	// EnvFile is the agent installer's: the panel this server is connected to.
	EnvFile = "/etc/serverdock-agent/agent.env"
	// LevelFile holds "LEVEL sha256:HEX": the level and the panel it was given to.
	LevelFile = "/etc/serverdock-agent/host-level"
	// OffMarker is written by `serverdock-host off`; only `on` removes it.
	OffMarker = "/etc/serverdock-agent/host-off"
	// PanelUnit says this machine has a panel of its own.
	PanelUnit = "/etc/systemd/system/serverdock.service"
)

// lowest is every name serverdock-host answers, jobs and reads, with the lowest level that
// may ask for it. A name that is not here does not exist there.
var lowest = map[string]Level{
	hostjob.ReadPing:        LevelUpdates,
	hostjob.ReadServices:    LevelUpdates,
	hostjob.JobHelperUpdate: LevelUpdates,
	hostjob.ReadJournal:     LevelCare,
	hostjob.ReadSettings:    LevelCare,
	hostjob.JobUnitStart:    LevelCare,
	hostjob.JobUnitStop:     LevelCare,
	hostjob.JobUnitRestart:  LevelCare,
	hostjob.JobTimeZone:     LevelCare,
	hostjob.JobDiskClean:    LevelCare,
	hostjob.JobSwapMake:     LevelCare,
	hostjob.JobSwapRemove:   LevelCare,
	hostjob.JobAutoUpdates:  LevelCare,
}

func (l Level) covers(need Level) bool {
	return l == LevelCare || l == LevelUpdates && need == LevelUpdates
}

// Allowed are the names of a level, sorted.
func Allowed(l Level) []string {
	var out []string
	for name, need := range lowest {
		if l.covers(need) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// Gate reads what root on this server chose. It reads the files at every call.
type Gate struct {
	// Root is "" on a real host; RootUID is 0 there.
	Root    string
	RootUID int
}

func (g Gate) p(abs string) string { return filepath.Join(g.Root, abs) }

func refusal(reason string) error { return &hostjob.Refusal{Reason: reason} }

// Check says whether name may be asked for. It is asked right after a request was decoded,
// before anything else looks at it.
func (g Gate) Check(name string) error {
	need, listed := lowest[name]
	if !listed {
		return refusal(hostjob.ReasonUnknownJob)
	}
	level, err := g.Level()
	if err != nil {
		return err
	}
	if !level.covers(need) {
		return refusal(hostjob.ReasonLevel)
	}
	return nil
}

// Level is the level in force, or why nothing is allowed.
func (g Gate) Level() (Level, error) {
	// A marker that cannot be looked at counts as there.
	if _, err := os.Lstat(g.p(OffMarker)); !errors.Is(err, fs.ErrNotExist) {
		return "", refusal(hostjob.ReasonConsoleOff)
	}
	if _, err := os.Lstat(g.p(PanelUnit)); !errors.Is(err, fs.ErrNotExist) {
		return "", refusal(hostjob.ReasonOwnPanel)
	}
	level, given, err := g.Chosen()
	if err != nil {
		return "", refusal(hostjob.ReasonLevel)
	}
	panel, err := g.Panel()
	if err != nil || panel != given {
		return "", refusal(hostjob.ReasonLevel)
	}
	return level, nil
}

var fingerprint = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Chosen is what the level file says: the level and the panel's CA fingerprint.
func (g Gate) Chosen() (Level, string, error) {
	b, err := g.rootFile(LevelFile)
	if err != nil {
		return "", "", err
	}
	f := strings.Fields(string(b))
	if len(f) != 2 || Level(f[0]) != LevelUpdates && Level(f[0]) != LevelCare || !fingerprint.MatchString(f[1]) {
		return "", "", errors.New(LevelFile + " is not what serverdock-host writes")
	}
	return Level(f[0]), f[1], nil
}

// Panel is the CA fingerprint of the panel the agent is connected to, from root's agent.env.
// The last --ca-fingerprint counts, as the agent reads its flags.
func (g Gate) Panel() (string, error) {
	b, err := g.rootFile(EnvFile)
	if err != nil {
		return "", err
	}
	var fields []string
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(line, "SERVERDOCK_AGENT_FLAGS="); ok {
			fields = strings.Fields(v)
		}
	}
	out := ""
	for i, w := range fields {
		name, val, eq := strings.Cut(strings.TrimLeft(w, "-"), "=")
		switch {
		case !strings.HasPrefix(w, "-") || name != "ca-fingerprint":
		case eq:
			out = val
		case i+1 < len(fields):
			out = fields[i+1]
		}
	}
	if !fingerprint.MatchString(out) {
		return "", errors.New(EnvFile + " names no panel")
	}
	return out, nil
}

// maxRootFile bounds one of root's files; a longer one is refused, not cut.
const maxRootFile = 8 << 10

// rootFile reads a small file of root's: a regular file, not writable by others, in a folder
// of root's that others cannot write either.
func (g Gate) rootFile(abs string) ([]byte, error) {
	path := g.p(abs)
	for _, p := range []string{filepath.Dir(path), path} {
		st, err := os.Lstat(p)
		if err != nil {
			return nil, err
		}
		sys, ok := st.Sys().(*syscall.Stat_t)
		if !ok || int(sys.Uid) != g.RootUID || st.Mode().Perm()&0o022 != 0 || p == path && !st.Mode().IsRegular() || p != path && !st.IsDir() {
			return nil, errors.New(abs + " or its folder is not root's alone")
		}
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxRootFile+1))
	if err == nil && len(b) > maxRootFile {
		err = errors.New(abs + " is too large")
	}
	if err != nil {
		return nil, err
	}
	return b, nil
}

// kept are the units that protect the server: never stopped on a connected server.
var kept = []string{"fail2ban", "rsyslog", "auditd", "unattended-upgrades", "apt-daily", "apt-daily-upgrade"}

// Refused is the rule a connected server adds to hostjob.Judge: why op is never done to u,
// which was asked for as name, or "". u.Holds are all that need it, directly or through
// others: they stop with it.
func Refused(op string, u hostjob.Unit, name string) string {
	if op != hostjob.OpStop {
		return ""
	}
	for _, n := range slices.Concat([]string{u.ID, name}, u.Names, u.Holds) {
		b := strings.TrimSuffix(strings.TrimSuffix(n, ".service"), ".timer")
		if slices.Contains(kept, b) || strings.HasPrefix(b, "crowdsec") {
			return hostjob.ReasonProtected
		}
	}
	return ""
}
