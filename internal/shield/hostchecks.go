package shield

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostfw"
)

// HostChecksTTL is how long the host checks keep their answer. The cache is lazy: the
// age is checked on read, and there is no timer (plan 0015 D10).
const HostChecksTTL = 60 * time.Second

// DocsURL is the docs link of every ShieldDock host check and of the panel allowlist. It
// is a constant, never built from input.
const DocsURL = "https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/shielddock.md"

// GuideURL is the "Safely update the server" guide (plan 0023 D9). A constant, never
// built from input.
const GuideURL = "https://serverdock.oday-bakkour.com/docs/guides/safe-server-updates/"

// Host check ids.
const (
	CheckSSHPassword = "ssh-password"
	CheckUpdates     = "updates"
	CheckRestart     = "restart-needed"
	CheckOpenPorts   = "open-ports"
	CheckFirewall    = "firewall"
)

// HostCheck is one ShieldDock host check as the panel shows it.
type HostCheck struct {
	ID     string `json:"id" doc:"ssh-password, updates, restart-needed, open-ports or firewall"`
	State  string `json:"state" doc:"ok, warning or unknown; unknown is never shown as ok"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
	// Command is what fixes it in a shell. It is not part of Detail: the panel leads with its own button.
	Command string `json:"command,omitempty" doc:"the command that fixes it on the server, on a warning of the updates and restart-needed checks; where server updates from the panel are on, Settings › Updates does the same"`
	Source  string `json:"source" doc:"service: read by the running server from files; doctor: from the last 'sudo serverdock doctor' (see checked_at)"`
	// CheckedAt is when the doctor wrote the answer; empty for a service read.
	CheckedAt string `json:"checked_at,omitempty" doc:"RFC 3339, only when source is doctor"`
	Docs      string `json:"docs"`
	Guide     string `json:"guide,omitempty" doc:"a how-to guide (https), on the updates and restart-needed checks"`
}

// HostChecksDeps are what the host checks read. None of it runs a program.
type HostChecksDeps struct {
	FS checks.FS
	// StatusPath is the host status file (checks.HostStatusPath in production).
	StatusPath string
	// ExpectedPorts are the ports ServerDock itself expects to listen publicly (80, 443,
	// the agent listener) plus the published ports of its services. Nil means only 22,
	// 80 and 443.
	ExpectedPorts func(ctx context.Context) []int
	Now           func() time.Time
	// InContainer: ServerDock runs in a container, so the host's restart flag is out of sight.
	InContainer bool
	// FirewallState is what root last read of ServerDock's firewall, "" before a read.
	FirewallState func() string
}

// HostChecks answers the host checks with a 60-second lazy cache.
type HostChecks struct {
	d   HostChecksDeps
	mu  sync.Mutex
	at  time.Time
	val []HostCheck
	ok  bool
}

// NewHostChecks returns the checks.
func NewHostChecks(d HostChecksDeps) *HostChecks {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.StatusPath == "" {
		d.StatusPath = checks.HostStatusPath
	}
	return &HostChecks{d: d}
}

// Get returns the checks, read at most once a minute.
func (h *HostChecks) Get(ctx context.Context) []HostCheck {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.d.Now()
	if h.ok && now.Sub(h.at) < HostChecksTTL && !h.at.After(now) {
		return h.val
	}
	h.val, h.at, h.ok = h.read(ctx), now, true
	return h.val
}

func (h *HostChecks) read(ctx context.Context) []HostCheck {
	status, statusErr := checks.ReadHostStatus(h.d.FS, h.d.StatusPath)
	var doc *checks.HostStatusChecks
	if statusErr == nil {
		doc = status.Checks
	}
	ports, portsOK := checks.PublicListeners(h.d.FS)
	unexpected := h.unexpected(ctx, ports)
	out := []HostCheck{
		h.sshCheck(doc),
		h.updatesCheck(),
		restartCheck(checks.RebootRequired(h.d.FS, h.d.InContainer)),
		portsCheck(portsOK, unexpected),
		h.firewall(firewallCheck(doc, statusErr, portsOK, unexpected)),
	}
	for i := range out {
		out[i].Docs = DocsURL + "#" + out[i].ID
		if out[i].ID == CheckUpdates || out[i].ID == CheckRestart {
			out[i].Guide = GuideURL
		}
	}
	return out
}

func (h *HostChecks) unexpected(ctx context.Context, ports []int) []int {
	exp := map[int]bool{22: true, 80: true, 443: true}
	if h.d.ExpectedPorts != nil {
		for _, p := range h.d.ExpectedPorts(ctx) {
			exp[p] = true
		}
	}
	var out []int
	for _, p := range ports {
		if !exp[p] {
			out = append(out, p)
		}
	}
	sort.Ints(out)
	return out
}

func checkedAt(doc *checks.HostStatusChecks) string {
	return doc.WrittenAt.UTC().Format(time.RFC3339)
}

func (h *HostChecks) sshCheck(doc *checks.HostStatusChecks) HostCheck {
	c := HostCheck{ID: CheckSSHPassword, Title: "SSH password sign-in", Source: "service"}
	ans := checks.SSHPasswordFromConfig(h.d.FS)
	if ans.State == checks.TriUnknown && doc != nil && doc.SSHPassword != checks.TriUnknown {
		c.Source, c.CheckedAt = "doctor", checkedAt(doc)
		ans = checks.SSHPassword{State: doc.SSHPassword, Reason: "As sshd -T reported it when sudo serverdock doctor last ran."}
	}
	switch ans.State {
	case checks.TriOff:
		c.State = "ok"
		c.Detail = "SSH accepts keys only. " + ans.Reason
	case checks.TriOn:
		c.State = "warning"
		c.Detail = "SSH accepts passwords, which can be guessed. " + ans.Reason + " Sign in with a key, then set PasswordAuthentication no and KbdInteractiveAuthentication no and reload ssh."
	default:
		c.State = "unknown"
		c.Detail = "Could not tell whether SSH accepts passwords. " + ans.Reason
		if !strings.Contains(c.Detail, "sudo serverdock doctor") {
			c.Detail += " Run: sudo serverdock doctor"
		}
	}
	return c
}

func (h *HostChecks) updatesCheck() HostCheck {
	c := HostCheck{ID: CheckUpdates, Title: "System updates", Source: "service"}
	u := checks.UpdatesFromFiles(h.d.FS)
	auto := ""
	switch u.Automatic {
	case checks.TriOn:
		auto = " Automatic security updates are on."
	case checks.TriOff:
		auto = " Automatic security updates are off."
	}
	switch {
	case !u.Known:
		c.State = "unknown"
		c.Detail = "Could not read the pending updates: this server has no readable Ubuntu update-notifier file." + auto + " Check with: apt list --upgradable"
	case u.Security > 0 && u.Automatic != checks.TriOn:
		c.State, c.Command = "warning", "sudo apt upgrade"
		c.Detail = fmt.Sprintf("%s pending, %s.%s", plural(u.Pending, "update"), plural(u.Security, "security update"), auto)
	case u.Pending > 0:
		c.State = "ok"
		c.Detail = fmt.Sprintf("%s pending, %s.%s", plural(u.Pending, "update"), plural(u.Security, "security update"), auto)
	default:
		c.State = "ok"
		c.Detail = "No pending updates." + auto
	}
	return c
}

// restartEnding closes every warning text of the restart-needed row.
const restartEnding = " Restart when it suits you: your apps stop, usually for a minute or two, then Docker and ServerDock start them again and ServerDock checks them."

// restartCheck words the restart-needed row (plan 0023 D2). Unknown is never "ok".
func restartCheck(r checks.Reboot) HostCheck {
	c := HostCheck{ID: CheckRestart, Title: "Restart needed", Source: "service"}
	switch r.State {
	case checks.TriOn:
		c.State, c.Command = "warning", "sudo reboot"
		kernel := ""
		if r.Newer != "" {
			kernel = fmt.Sprintf("a newer kernel, %s, is installed", r.Newer)
		}
		switch {
		case r.Flag && r.ListRead && len(r.Packages) > 0:
			c.Detail = "Updates were installed that need a restart of the server to finish: " + packageList(r.Packages, r.More) + "."
		case r.Flag:
			c.Detail = "Updates were installed that need a restart of the server to finish (the list of packages could not be read)."
		case kernel != "":
			c.Detail = fmt.Sprintf("Restart needed: %s, but the server still runs %s.", kernel, r.Running)
		default:
			c.Detail = fmt.Sprintf("Restart needed: the running kernel's file (%s) was replaced after the server booted.", r.Running)
		}
		if r.Flag && kernel != "" {
			c.Detail += fmt.Sprintf(" A newer kernel, %s, is installed (running %s).", r.Newer, r.Running)
		}
		c.Detail += restartEnding
	case checks.TriOff:
		c.State = "ok"
		switch {
		case r.Ubuntu && r.KernelRead:
			c.Detail = "No restart is needed: no installed package asked for one, and the running kernel is the newest installed."
		case r.Ubuntu:
			c.Detail = "No restart is needed: no installed package asked for one."
		default:
			c.Detail = "No restart is needed for the kernel: the running kernel is the newest installed. Debian does not mark every other update (libc, for example) as needing a restart."
		}
	default:
		c.State = "unknown"
		c.Detail = r.Reason
	}
	return c
}

// packageList shows at most 5 names, then "and N more" (N counts the rest plus more).
func packageList(names []string, more int) string {
	const show = 5
	shown := names
	if len(shown) > show {
		shown = shown[:show]
	}
	rest := len(names) - len(shown) + more
	out := strings.Join(shown, ", ")
	if rest > 0 {
		out += fmt.Sprintf(" and %d more", rest)
	}
	return out
}

// ObserveRestartNeeded feeds the restart-needed row, and only that row, into the
// episodes (quiet). The daily housekeeping run calls it, so a server nobody opens still
// hears about it (plan 0023 D3). It reads through the same 60 s cache as Get.
func (h *HostChecks) ObserveRestartNeeded(ctx context.Context, eps *Episodes) {
	if eps == nil {
		return
	}
	for _, c := range h.Get(ctx) {
		if c.ID == CheckRestart {
			observeHostCheck(ctx, eps, c)
		}
	}
}

// observeHostCheck opens or closes the check's episode. Unknown neither opens nor closes.
// The restart-needed episode is quiet (a restart is needed, but not at once).
func observeHostCheck(ctx context.Context, eps *Episodes, c HostCheck) {
	if c.State == "unknown" {
		return
	}
	title := c.Title + ": " + c.State
	if c.ID == CheckRestart {
		eps.ObserveQuiet(ctx, SourceHostCheck, c.ID, title, c.State != "ok")
		return
	}
	eps.Observe(ctx, SourceHostCheck, c.ID, title, c.State != "ok")
}

func portsCheck(ok bool, unexpected []int) HostCheck {
	c := HostCheck{ID: CheckOpenPorts, Title: "Open ports", Source: "service"}
	switch {
	case !ok:
		c.State, c.Detail = "unknown", "Could not read the listening ports."
	case len(unexpected) == 0:
		c.State, c.Detail = "ok", "Only the expected TCP ports listen on public addresses (SSH, 80, 443 and ServerDock's own)."
	default:
		c.State = "warning"
		c.Detail = "These TCP ports listen on a public address and are not ServerDock's: " + portList(unexpected) + ". If you did not mean to expose them, close them or bind them to 127.0.0.1. To see which program owns each port, run: sudo ss -tlnp"
	}
	return c
}

// firewall says so when ServerDock's own firewall is on, by what root saved (plan 0050 D8).
// status.json gets no new value, so older readers keep working.
func (h *HostChecks) firewall(c HostCheck) HostCheck {
	s, err := hostfw.ReadSettings(h.d.FS, 0, uint32(os.Getegid()))
	if err != nil || !s.On {
		return c
	}
	read := ""
	if h.d.FirewallState != nil {
		read = h.d.FirewallState()
	}
	// The saved settings alone are not the server's state.
	c.Source = "service"
	switch read {
	case hostfw.StateOn:
		c.State, c.Detail = "ok", "ServerDock's firewall is on."
	case hostfw.StateRemoved, hostfw.StateNotLoaded, hostfw.StateRestoreFailed:
		c.State, c.Detail = "warning", "ServerDock's firewall is turned on and its rules are not loaded. Open the Firewall tab."
	default:
		c.State, c.Detail = "unknown", "ServerDock's firewall is turned on; open the Firewall tab to see whether its rules are loaded."
	}
	return c
}

func firewallCheck(doc *checks.HostStatusChecks, statusErr error, portsOK bool, unexpected []int) HostCheck {
	c := HostCheck{ID: CheckFirewall, Title: "Firewall", Source: "doctor"}
	if doc == nil || doc.Firewall == checks.FirewallUnknown {
		c.Source = "service"
		c.State = "unknown"
		if statusErr != nil && !errors.Is(statusErr, checks.ErrNoHostStatus) {
			c.Detail = "The host status file is not valid, so the firewall is not known. Run: sudo serverdock doctor"
		} else {
			c.Detail = "The firewall needs root to read. Run: sudo serverdock doctor"
		}
		return c
	}
	c.CheckedAt = checkedAt(doc)
	switch doc.Firewall {
	case checks.FirewallUFW:
		c.State, c.Detail = "ok", "ufw is active."
	case checks.FirewallFirewalld:
		c.State, c.Detail = "ok", "firewalld is active."
	default:
		switch {
		case portsOK && len(unexpected) > 0:
			c.State = "warning"
			c.Detail = "Neither ufw nor firewalld is active, and ports other than ServerDock's listen on public addresses (see Open ports)."
		default:
			c.State = "ok"
			c.Detail = "Neither ufw nor firewalld is active. That is fine while only the expected ports listen."
		}
	}
	return c
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
}

func portList(ps []int) string {
	const show = 12
	var b strings.Builder
	for i, p := range ps {
		if i == show {
			fmt.Fprintf(&b, " and %d more", len(ps)-show)
			break
		}
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(strconv.Itoa(p))
	}
	return b.String()
}
