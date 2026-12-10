package shield

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// HostChecksTTL is how long the host checks keep their answer. The cache is lazy: the
// age is checked on read, and there is no timer (plan 0015 D10).
const HostChecksTTL = 60 * time.Second

// DocsURL is the docs link of every ShieldDock host check and of the panel allowlist. It
// is a constant, never built from input.
const DocsURL = "https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/shielddock.md"

// Host check ids.
const (
	CheckSSHPassword = "ssh-password"
	CheckUpdates     = "updates"
	CheckOpenPorts   = "open-ports"
	CheckFirewall    = "firewall"
)

// HostCheck is one ShieldDock host check as the panel shows it.
type HostCheck struct {
	ID     string `json:"id" doc:"ssh-password, updates, open-ports or firewall"`
	State  string `json:"state" doc:"ok, warning or unknown; unknown is never shown as ok"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Source string `json:"source" doc:"service: read by the running server from files; doctor: from the last 'sudo serverdock doctor' (see checked_at)"`
	// CheckedAt is when the doctor wrote the answer; empty for a service read.
	CheckedAt string `json:"checked_at,omitempty" doc:"RFC 3339, only when source is doctor"`
	Docs      string `json:"docs"`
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
		portsCheck(portsOK, unexpected),
		firewallCheck(doc, statusErr, portsOK, unexpected),
	}
	for i := range out {
		out[i].Docs = DocsURL + "#" + out[i].ID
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
		c.State = "warning"
		c.Detail = fmt.Sprintf("%s pending, %s.%s Install them with: sudo apt upgrade", plural(u.Pending, "update"), plural(u.Security, "security update"), auto)
	case u.Pending > 0:
		c.State = "ok"
		c.Detail = fmt.Sprintf("%s pending, %s.%s", plural(u.Pending, "update"), plural(u.Security, "security update"), auto)
	default:
		c.State = "ok"
		c.Detail = "No pending updates." + auto
	}
	return c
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
