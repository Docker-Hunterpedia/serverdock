package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// The reads (plan 0049 D1, D5, D11), by the user serverdock-journal: services, the journal
// and the settings. Everything here is other programs' words, and strangers write into the
// journal: it is cleaned, cut and limited, and never written to ServerDock's own log.

const (
	// maxJournalLine holds one entry of `journalctl -o json`, which leaves out a field of
	// more than 4 KiB.
	maxJournalLine = 64 << 10
	journalDir     = "/var/log/journal"
	aptArchives    = "/var/cache/apt/archives"
)

// readProgEnv is exactly the environment of the reader's programs.
var readProgEnv = []string{"PATH=" + hostEnvPath, "LC_ALL=C"}

// readFunc answers one read: its data, or a reason.
type readFunc func(ctx context.Context, h *hostJobEnv, values map[string]string) (any, string)

// hostReads is what each read of hostjob's table does; a test holds the two together.
var hostReads = map[string]readFunc{
	hostjob.ReadPing: func(_ context.Context, h *hostJobEnv, _ map[string]string) (any, string) {
		return map[string]int{"uid": h.Geteuid()}, ""
	},
	hostjob.ReadServices: readServices,
	hostjob.ReadJournal:  readJournal,
	hostjob.ReadSettings: readSettings,
	hostjob.ReadKeyUses:  readKeyUses,
	hostjob.ReadSignIns:  readSignIns,
}

// maxKeyUses bounds the keys whose last sign-in is reported.
const maxKeyUses = 1000

// readKeyUses is D8's "last used": the newest sign-in of each key that sshd accepted, from
// its own lines only. _UID and _COMM are set by journald: another account cannot write them.
func readKeyUses(ctx context.Context, h *hostJobEnv, _ map[string]string) (any, string) {
	out := hostjob.KeyUses{Uses: map[string]int64{}}
	exit, err := h.Prog.RunProg(ctx, []string{"journalctl", "--no-pager", "--quiet", "--output=json", "--output-fields=MESSAGE",
		"--reverse", "--lines=" + strconv.Itoa(hostjob.MaxLogRead), "_UID=0", "_COMM=sshd", "_COMM=sshd-session"}, readProgEnv,
		func(raw, cutSum string) {
			l, _, ok := hostjob.ParseJournalLine([]byte(raw))
			if !ok || cutSum != "" {
				return
			}
			fp := hostjob.SignInKey(l.Text)
			if fp == "" || out.Uses[fp] != 0 || len(out.Uses) == maxKeyUses {
				return
			}
			if t, err := time.Parse(time.RFC3339Nano, l.Time); err == nil {
				out.Uses[fp] = t.Unix()
			}
		})
	// Out of time is not an error: what was found holds, the rest is "not known".
	if ctx.Err() == nil && (err != nil || exit != 0) {
		return nil, hostjob.ReasonCommand
	}
	return out, ""
}

// The sign-ins of SSH (plan 0060 D5): what is counted, how long it may take and how far
// back the accounts that used a password are looked for.
const (
	signInSpan    = 24 * time.Hour
	signInPast    = 30 * 24 * time.Hour
	signInBudget  = 4 * time.Second
	maxPwAccounts = 20
)

// sshdMatches take only what the journal itself marks as root's sshd. OpenSSH 10 has more
// than one program.
var sshdMatches = []string{"_UID=0", "_COMM=sshd", "_COMM=sshd-session", "_COMM=sshd-auth"}

type sshdEntry struct {
	at, mono int64
	boot     string
	pid      int
	msg      string
}

func parseSSHDEntry(raw string) (sshdEntry, bool) {
	var j struct {
		Message  any    `json:"MESSAGE"`
		PID      string `json:"_PID"`
		Boot     string `json:"_BOOT_ID"`
		Realtime string `json:"__REALTIME_TIMESTAMP"`
		Mono     string `json:"__MONOTONIC_TIMESTAMP"`
	}
	if json.Unmarshal([]byte(raw), &j) != nil {
		return sshdEntry{}, false
	}
	msg, ok := j.Message.(string)
	e := sshdEntry{msg: msg, boot: j.Boot}
	e.at, _ = strconv.ParseInt(j.Realtime, 10, 64)
	e.at /= 1e6
	e.mono, _ = strconv.ParseInt(j.Mono, 10, 64)
	e.pid, _ = strconv.Atoi(j.PID)
	return e, ok
}

func readSignIns(ctx context.Context, h *hostJobEnv, _ map[string]string) (any, string) {
	now := h.Install.now()
	ctx, cancel := context.WithTimeout(ctx, signInBudget)
	defer cancel()
	journal := func(ctx context.Context, line func(string), args ...string) error {
		argv := append([]string{"journalctl", "--no-pager", "--quiet", "--output=json", "--output-fields=MESSAGE,_PID,_BOOT_ID"}, args...)
		exit, err := h.Prog.RunProg(ctx, argv, readProgEnv, func(raw, cutSum string) {
			if cutSum == "" {
				line(raw)
			}
		})
		if err == nil && exit != 0 {
			err = errExit
		}
		return err
	}
	// The oldest entry of the journal: a young one says only since when it knows.
	oldest := int64(0)
	first, stop := context.WithCancel(ctx)
	_ = journal(first, func(raw string) {
		if e, ok := parseSSHDEntry(raw); ok && oldest == 0 {
			oldest = e.at
			stop()
		}
	})
	stop()

	count := hostjob.NewSignInCounter()
	err := journal(ctx, func(raw string) {
		if e, ok := parseSSHDEntry(raw); ok {
			if ev, ok := hostjob.ParseSignIn(e.msg); ok {
				count.Add(ev, e.at, e.mono, strings.ReplaceAll(e.boot, "-", ""), e.pid)
			}
		}
	}, append([]string{"--since=@" + strconv.FormatInt(now.Add(-signInSpan).Unix(), 10)}, sshdMatches...)...)
	if err != nil && ctx.Err() == nil || oldest == 0 {
		return hostjob.SSHSignIns{Top: []hostjob.AddressCount{}, Guessed: []hostjob.GuessedSignIn{}, Keys: []hostjob.KeySignIn{}, PasswordAccounts: []string{}}, ""
	}
	out := count.Result(ctx.Err() == nil)
	out.Since = max(oldest, now.Add(-signInSpan).Unix())

	accounts := []string{}
	err = journal(ctx, func(raw string) {
		e, ok := parseSSHDEntry(raw)
		if !ok {
			return
		}
		if ev, ok := hostjob.ParseSignIn(e.msg); ok && ev.Accepted && ev.Method != "publickey" &&
			len(accounts) < maxPwAccounts && !slices.Contains(accounts, ev.Account) {
			accounts = append(accounts, ev.Account)
		}
	}, append([]string{"--since=@" + strconv.FormatInt(now.Add(-signInPast).Unix(), 10), "--grep=^Accepted (password|keyboard)"}, sshdMatches...)...)
	// journalctl --grep ends with status 1 when nothing matches.
	if ctx.Err() == nil && (err == nil || errors.Is(err, errExit)) {
		out.PasswordAccounts, out.PasswordSince = accounts, max(oldest, now.Add(-signInPast).Unix())
	}
	return out, ""
}

// The descriptions of well-known services are ours.
var serviceNames = map[string]string{
	"serverdock.service":          "ServerDock",
	"docker.service":              "Docker, which runs the apps",
	"containerd.service":          "The container runtime under Docker",
	"ssh.service":                 "SSH sign-in to the server",
	"sshd.service":                "SSH sign-in to the server",
	"fail2ban.service":            "Blocks addresses after failed sign-ins",
	"unattended-upgrades.service": "Automatic security updates",
	"cron.service":                "Scheduled commands",
	"systemd-timesyncd.service":   "Keeps the clock right",
	"systemd-journald.service":    "Collects the logs",
	"tailscaled.service":          "Tailscale VPN",
}

func readServices(ctx context.Context, h *hostJobEnv, _ map[string]string) (any, string) {
	lines, err := h.lines(ctx, readProgEnv, "systemctl", "list-units", "--all", "--type=service,timer",
		"--no-legend", "--plain", "--no-pager", "--full")
	if err != nil {
		return nil, failedReason(ctx)
	}
	names, more := hostjob.ParseUnitList(lines, hostjob.MaxServices)
	out := hostjob.ServicesData{Services: []hostjob.ServiceInfo{}, More: more}
	if len(names) == 0 {
		return out, ""
	}
	lines, err = h.lines(ctx, readProgEnv, append([]string{"systemctl", "show", "--no-pager", "--property=" + hostjob.ShowProperties, "--"}, names...)...)
	if err != nil {
		return nil, failedReason(ctx)
	}
	listed := hostjob.ParseShow(lines)
	known := map[string]hostjob.Unit{}
	for _, u := range listed {
		addUnit(known, u)
	}
	if err := h.askHolders(ctx, readProgEnv, known); err != nil {
		return nil, failedReason(ctx)
	}
	seen := map[string]bool{}
	for _, u := range listed {
		if u.Load != "loaded" || u.Fragment == "" || seen[u.ID] {
			continue
		}
		seen[u.ID] = true
		all, ok := holders(known, u)
		u.Holds = all
		on := u.Active == "active" || u.Active == "activating" || u.Active == "reloading"
		s := hostjob.ServiceInfo{Name: u.ID, Description: u.Description, Active: u.Active, Sub: u.Sub, FileState: u.FileState,
			Important: !ok || hostjob.Needs(hostjob.OpRestart, u),
			CutsOff:   !ok || hostjob.RestartCutsOff(u),
			CanStart:  !on && hostjob.Judge(u, u.ID, hostjob.OpStart) == "",
			CanStop:   ok && on && hostjob.Judge(u, u.ID, hostjob.OpStop) == "",
			// Restart starts a unit that is not running, under the same rule.
			CanRestart: ok && hostjob.Judge(u, u.ID, hostjob.OpRestart) == ""}
		if d, ok := serviceNames[u.ID]; ok {
			s.Description = d
		}
		out.Services = append(out.Services, s)
	}
	slices.SortFunc(out.Services, func(a, b hostjob.ServiceInfo) int { return strings.Compare(a.Name, b.Name) })
	return out, ""
}

var (
	logSpans  = map[string]time.Duration{"15m": 15 * time.Minute, "1h": time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour}
	logLevels = map[string]string{"warning": "--priority=warning", "error": "--priority=err"}
)

// journalArgv is the fixed list of arguments for a read. forward says it reads from a
// cursor or a time on; otherwise it reads backwards from the newest line.
func journalArgv(v map[string]string, now time.Time) (argv []string, forward bool) {
	argv = []string{"journalctl", "--no-pager", "--quiet", "--output=json",
		"--output-fields=MESSAGE,PRIORITY,_SYSTEMD_UNIT,SYSLOG_IDENTIFIER,_TRANSPORT"}
	if p := logLevels[v["level"]]; p != "" {
		argv = append(argv, p)
	}
	switch {
	case v["after"] != "":
		argv, forward = append(argv, "--after-cursor="+v["after"]), true
	case v["since"] != "":
		argv, forward = append(argv, "--since=@"+v["since"]), true
	default:
		if span := logSpans[v["range"]]; span > 0 {
			argv = append(argv, "--since=@"+strconv.FormatInt(now.Add(-span).Unix(), 10))
		}
		argv = append(argv, "--reverse", "--lines="+strconv.Itoa(hostjob.MaxLogRead))
	}
	switch v["source"] {
	case hostjob.SourceServerDock:
		argv = append(argv, "--unit="+hostjob.UnitServerDock)
	case hostjob.SourceDocker:
		argv = append(argv, "--unit=docker.service")
	case hostjob.SourceSignins:
		// The facilities auth and authpriv; two matches of one field are either.
		argv = append(argv, "SYSLOG_FACILITY=4", "SYSLOG_FACILITY=10")
	case hostjob.SourceKernel:
		argv = append(argv, "_TRANSPORT=kernel")
	case hostjob.SourceService:
		argv = append(argv, "--unit="+v["unit"])
	}
	return argv, forward
}

// persistentJournal says the logs are kept over a restart of the server.
func (e *installEnv) persistentJournal() bool { return len(e.listNames(journalDir)) > 0 }

func readJournal(ctx context.Context, h *hostJobEnv, v map[string]string) (any, string) {
	now := h.Install.now()
	argv, forward := journalArgv(v, now)
	out := hostjob.JournalData{Lines: []hostjob.LogLine{}, Persistent: h.Install.persistentJournal()}
	// A wide read is one the panel searches: more lines, for it to choose from.
	maxLines, budget := hostjob.MaxLogLines, hostjob.MaxOutput
	if v["wide"] == hostjob.Yes {
		maxLines, budget = hostjob.MaxLogRead, hostjob.WideOutput
	}

	// The program is stopped as soon as the page is full.
	rctx, stop := context.WithCancel(ctx)
	defer stop()
	var read, size int
	var newest, last string
	full := false
	exit, err := h.Prog.RunProg(rctx, argv, readProgEnv, func(raw, cutSum string) {
		if full || cutSum != "" {
			return
		}
		l, cursor, ok := hostjob.ParseJournalLine([]byte(raw))
		if !ok {
			return
		}
		// The size as it is sent: what JSON escapes grows.
		n := 100 + len(l.Source) + len(l.Text)
		if len(out.Lines) == maxLines || size+n > budget || read == hostjob.MaxLogRead {
			full, out.Truncated = true, true
			stop()
			return
		}
		read++
		if newest == "" {
			newest = cursor
		}
		last = cursor
		size += n
		out.Lines = append(out.Lines, l)
	})
	switch {
	case ctx.Err() != nil:
		out.Truncated = true // the time ran out
	case !full && (err != nil || exit != 0):
		return nil, hostjob.ReasonCommand
	case !forward && read == hostjob.MaxLogRead:
		out.Truncated = true
	}
	if forward {
		// Following goes on after the last line that was looked at.
		out.Cursor = last
		if out.Cursor == "" {
			out.Cursor = v["after"]
		}
		if out.Cursor == "" {
			out.Since, _ = strconv.ParseUint(v["since"], 10, 40)
		}
		return out, ""
	}
	slices.Reverse(out.Lines)
	if out.Cursor = newest; newest == "" {
		out.Since = uint64(now.Unix())
	}
	return out, ""
}

// cacheBytes is what the downloaded packages take.
func (e *installEnv) cacheBytes() (n uint64) {
	for _, name := range e.listNames(aptArchives) {
		if st, err := os.Lstat(e.p(aptArchives + "/" + name)); err == nil && st.Mode().IsRegular() && strings.HasSuffix(name, ".deb") {
			n += uint64(st.Size())
		}
	}
	return n
}

func readSettings(ctx context.Context, h *hostJobEnv, _ map[string]string) (any, string) {
	// Without D-Bus timedatectl answers nothing: the zones are then empty, the rest stays.
	zones, err := h.zones(ctx)
	if err != nil {
		zones = []string{}
	}
	auto, err := h.autoSettings(ctx)
	if err != nil {
		return nil, failedReason(ctx)
	}
	usage, _ := h.lines(ctx, readProgEnv, "journalctl", "--disk-usage")
	return hostjob.Settings{TimeZone: h.zone(ctx), TimeZones: zones, Swap: h.swapSettings(), AutoUpdates: auto,
		JournalBytes: hostjob.ParseDiskUsage(usage), CacheBytes: h.Install.cacheBytes()}, ""
}
