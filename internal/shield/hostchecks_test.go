package shield

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// mapFS is a small file system: path -> content, all root-owned 0644 unless listed in
// owners. It counts reads.
type mapFS struct {
	emptyFS
	files map[string]string
	uid   map[string]uint32
	reads atomic.Int32
}

func (m *mapFS) ReadFile(name string, limit int) ([]byte, error) {
	m.reads.Add(1)
	s, ok := m.files[name]
	if !ok {
		return nil, fs.ErrNotExist
	}
	if len(s) > limit {
		return nil, checks.ErrTooLarge
	}
	return []byte(s), nil
}
func (m *mapFS) ReadFileNoFollow(name string, limit int) ([]byte, error) {
	return m.ReadFile(name, limit)
}
func (m *mapFS) ReadTailNoFollow(name string, max int) ([]byte, error) {
	b, err := m.ReadFile(name, 1<<30)
	if err != nil {
		return nil, err
	}
	if len(b) > max {
		b = b[len(b)-max:]
	}
	return b, nil
}
func (m *mapFS) Lstat(name string) (checks.FileInfo, error) {
	s, ok := m.files[name]
	if !ok {
		return checks.FileInfo{}, fs.ErrNotExist
	}
	return checks.FileInfo{Mode: 0o644, UID: m.uid[name], Size: int64(len(s))}, nil
}
func (m *mapFS) ReadDir(name string) ([]string, error) {
	var out []string
	for p := range m.files {
		if rest, ok := strings.CutPrefix(p, strings.TrimSuffix(name, "/")+"/"); ok && !strings.Contains(rest, "/") {
			out = append(out, rest)
		}
	}
	if len(out) == 0 {
		return nil, fs.ErrNotExist
	}
	return out, nil
}

const procHeader = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"

func procLine(addrHex string, port int) string {
	return "   0: " + addrHex + ":" + strings.ToUpper(strings.TrimLeft(hex4(port), "")) + " 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1 1\n"
}

func hex4(p int) string {
	const digits = "0123456789ABCDEF"
	return string([]byte{digits[p>>12&0xf], digits[p>>8&0xf], digits[p>>4&0xf], digits[p&0xf]})
}

func byID(list []HostCheck) map[string]HostCheck {
	out := map[string]HostCheck{}
	for _, c := range list {
		out[c.ID] = c
	}
	return out
}

func TestHostChecksUnknownWithoutFile(t *testing.T) {
	got := byID(NewHostChecks(HostChecksDeps{FS: emptyFS{}}).Get(context.Background()))
	if len(got) != 5 {
		t.Fatalf("got %v", got)
	}
	for id, c := range got {
		if c.State != "unknown" {
			t.Errorf("%s: %s with nothing to read; unknown is never ok", id, c.State)
		}
		if c.Detail == "" || !strings.HasPrefix(c.Docs, DocsURL+"#") {
			t.Errorf("%s: %+v", id, c)
		}
		if strings.Contains(c.Detail, "/var/") || strings.Contains(c.Detail, "/etc/ssh/sshd_config.d/50") {
			t.Errorf("%s: a host path in the text: %q", id, c.Detail)
		}
	}
	if !strings.Contains(got[CheckFirewall].Detail, "sudo serverdock doctor") {
		t.Errorf("the firewall check says how to find out: %q", got[CheckFirewall].Detail)
	}
}

func TestHostChecksFromServiceAndDoctor(t *testing.T) {
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	status := checks.HostStatus{Format: 1, Checks: &checks.HostStatusChecks{WrittenAt: now.Add(-time.Hour), SSHPassword: checks.TriOff, Firewall: checks.FirewallNone}}
	sb, _ := json.Marshal(status)
	m := &mapFS{files: map[string]string{
		checks.SSHDConfigPath:                       "Include /etc/ssh/sshd_config.d/*.conf\nKbdInteractiveAuthentication no\n",
		"/etc/ssh/sshd_config.d/50-cloud-init.conf": "PasswordAuthentication yes\n",
		checks.UpdatesNotifierPath:                  "3 updates can be applied immediately.\n2 of these updates are standard security updates.\n",
		checks.AutoUpgradesPath:                     "APT::Periodic::Unattended-Upgrade \"0\";\n",
		"/proc/net/tcp":                             procHeader + procLine("00000000", 22) + procLine("00000000", 443) + procLine("00000000", 8443) + procLine("0100007F", 5432),
		"/proc/net/tcp6":                            procHeader,
		checks.HostStatusPath:                       string(sb),
	}, uid: map[string]uint32{}}
	hc := NewHostChecks(HostChecksDeps{FS: m, Now: func() time.Time { return now }, ExpectedPorts: func(context.Context) []int { return []int{8443} }})
	got := byID(hc.Get(context.Background()))
	// The service could read the files, so its live answer wins over the doctor's older one.
	if c := got[CheckSSHPassword]; c.State != "warning" || c.Source != "service" {
		t.Errorf("ssh: %+v", c)
	}
	if c := got[CheckUpdates]; c.State != "warning" || !strings.Contains(c.Detail, "3 updates pending, 2 security updates") || !strings.Contains(c.Detail, "off") {
		t.Errorf("updates: %+v", c)
	}
	// The command is its own field: the panel leads with a button, so the detail names none.
	if c := got[CheckUpdates]; c.Command != "sudo apt upgrade" || strings.Contains(c.Detail, "sudo") {
		t.Errorf("updates command: %+v", c)
	}
	if c := got[CheckSSHPassword]; c.Command != "" {
		t.Errorf("ssh has no command: %+v", c)
	}
	// 8443 is a service's public port and 5432 is loopback: nothing unexpected.
	if c := got[CheckOpenPorts]; c.State != "ok" {
		t.Errorf("ports: %+v", c)
	}
	if c := got[CheckFirewall]; c.State != "ok" || c.Source != "doctor" || c.CheckedAt != "2026-12-10T08:00:00Z" {
		t.Errorf("firewall: %+v", c)
	}

	// The sshd drop-in unreadable: the doctor's sshd -T answer is used, with its time.
	m2 := &mapFS{files: map[string]string{checks.SSHDConfigPath: "Include /etc/ssh/sshd_config.d/*.conf\n", checks.HostStatusPath: string(sb),
		"/proc/net/tcp": procHeader + procLine("00000000", 22) + procLine("0A00000A", 6379)}, uid: map[string]uint32{}}
	denied := &deniedDir{mapFS: m2}
	got = byID(NewHostChecks(HostChecksDeps{FS: denied, Now: func() time.Time { return now }}).Get(context.Background()))
	if c := got[CheckSSHPassword]; c.State != "ok" || c.Source != "doctor" || c.CheckedAt == "" {
		t.Errorf("ssh from doctor: %+v", c)
	}
	// 6379 on a public address with no firewall: both checks warn.
	if c := got[CheckOpenPorts]; c.State != "warning" || !strings.Contains(c.Detail, "6379") {
		t.Errorf("ports: %+v", c)
	}
	if c := got[CheckFirewall]; c.State != "warning" {
		t.Errorf("firewall: %+v", c)
	}
	// A status file the service user owns is not trusted.
	m2.uid[checks.HostStatusPath] = 999
	got = byID(NewHostChecks(HostChecksDeps{FS: denied, Now: func() time.Time { return now }}).Get(context.Background()))
	if c := got[CheckFirewall]; c.State != "unknown" || !strings.Contains(c.Detail, "not valid") {
		t.Errorf("untrusted status file: %+v", c)
	}
}

// deniedDir makes the sshd drop-in directory unreadable.
type deniedDir struct{ *mapFS }

func (d *deniedDir) ReadDir(name string) ([]string, error) {
	if name == "/etc/ssh/sshd_config.d/" || name == "/etc/ssh/sshd_config.d" {
		return nil, fs.ErrPermission
	}
	return d.mapFS.ReadDir(name)
}

func TestHostChecksCached60sNoTimer(t *testing.T) {
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	m := &mapFS{files: map[string]string{}}
	hc := NewHostChecks(HostChecksDeps{FS: m, Now: func() time.Time { return now }})
	hc.Get(context.Background())
	n := m.reads.Load()
	now = now.Add(HostChecksTTL - time.Second)
	hc.Get(context.Background())
	if m.reads.Load() != n {
		t.Fatal("read again within 60 seconds")
	}
	now = now.Add(2 * time.Second)
	hc.Get(context.Background())
	if m.reads.Load() == n {
		t.Fatal("not read again after 60 seconds")
	}
	// A clock that went backwards is not a fresh cache.
	n = m.reads.Load()
	now = now.Add(-time.Hour)
	hc.Get(context.Background())
	if m.reads.Load() == n {
		t.Fatal("a cache from the future was used")
	}
}

// sink is an audit sink for a registry in tests.
type sink struct{ recAudit }

func (s *sink) Denied(ctx context.Context, e audit.Entry) (bool, error) {
	_, err := s.Append(ctx, e)
	return true, err
}

func TestTokensCannotWriteAccess(t *testing.T) {
	r := newRig(t)
	reg := actions.New(&sink{}, slog.New(slog.DiscardHandler), actions.WithClock(r.clk.now))
	Register(reg, Deps{Access: r.acc, Episodes: r.eps, Surge: &Surge{}, Checks: NewHostChecks(HostChecksDeps{FS: emptyFS{}}), Now: r.clk.now})
	ctx := context.Background()
	set := json.RawMessage(`{"entries":[{"cidr":"203.0.113.7"}]}`)
	for _, name := range []string{"access.set", "access.confirm", "access.disable", "access.get"} {
		raw := json.RawMessage(`{}`)
		if name == "access.set" {
			raw = set
		}
		for _, a := range []actions.Actor{actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin), actions.MCPActor("1", actions.RoleAdmin)} {
			if _, err := reg.Invoke(ctx, a, name, raw, actions.Options{}); !errors.Is(err, actions.ErrDenied) {
				t.Errorf("%s by %s: %v", name, a.Kind(), err)
			}
		}
	}
	// shield.status is a plain read that tokens and MCP may run; it carries no address.
	res, err := reg.Invoke(ctx, actions.MCPActor("1", actions.RoleAdmin), "shield.status", json.RawMessage(`{}`), actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res.Out)
	if strings.Contains(string(b), "203.0.113") {
		t.Fatalf("shield.status carries an address: %s", b)
	}
	// A user needs fresh two-factor for the writes.
	stale := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Time{}).WithPeer(netip.MustParseAddr("203.0.113.7"))
	if _, err := reg.Invoke(ctx, stale, "access.set", set, actions.Options{}); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("stale 2FA: %v", err)
	}
	fresh := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, r.clk.now().Add(time.Minute))
	// The requester's own address must be on the list; behind Cloudflare it is refused.
	if _, err := reg.Invoke(ctx, fresh.WithPeer(netip.MustParseAddr("198.51.100.9")), "access.set", set, actions.Options{}); !errors.Is(err, actions.ErrConflict) {
		t.Fatalf("requester not on list: %v", err)
	}
	if _, err := reg.Invoke(ctx, fresh.WithPeer(netip.MustParseAddr("104.16.1.1")), "access.set", set, actions.Options{}); err == nil || !strings.Contains(err.Error(), "Cloudflare") {
		t.Fatalf("behind Cloudflare: %v", err)
	}
	me := fresh.WithPeer(netip.MustParseAddr("203.0.113.7"))
	// A list that holds only the requester's single address has warnings: it needs the
	// acknowledgement (plan 0018 E8).
	var ue *actions.UserError
	if _, err := reg.Invoke(ctx, me, "access.set", set, actions.Options{}); !errors.As(err, &ue) || ue.Code != "needs_ack" {
		t.Fatalf("warnings without ack_warnings: %v", err)
	}
	set = json.RawMessage(`{"entries":[{"cidr":"203.0.113.7"}],"ack_warnings":true}`)
	res, err = reg.Invoke(ctx, me, "access.set", set, actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if out := res.Out.(AccessSetOut); out.Deadline != r.clk.now().Add(AccessWindow).Format(time.RFC3339) {
		t.Fatalf("deadline: %+v", out)
	}
	res, err = reg.Invoke(ctx, me, "access.get", json.RawMessage(`{}`), actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	g := res.Out.(AccessGetOut)
	if g.YourAddress != "203.0.113.7" || !g.AllowedPending || len(g.Pending) != 1 || g.Deadline == "" || g.ResetCommand != ResetCommand {
		t.Fatalf("access.get: %+v", g)
	}
	if _, err := reg.Invoke(ctx, me, "access.confirm", json.RawMessage(`{}`), actions.Options{}); err != nil {
		t.Fatal(err)
	}
	res, _ = reg.Invoke(ctx, me, "shield.status", json.RawMessage(`{}`), actions.Options{})
	if s := res.Out.(StatusOut); !s.Access.Enabled || s.Access.Entries != 1 || s.Access.Pending {
		t.Fatalf("status: %+v", s.Access)
	}
	if _, err := reg.Invoke(ctx, me, "access.disable", json.RawMessage(`{}`), actions.Options{}); err != nil {
		t.Fatal(err)
	}
	// Bad input is refused before anything runs.
	if _, err := reg.Invoke(ctx, me, "access.set", json.RawMessage(`{"entries":[]}`), actions.Options{}); !errors.Is(err, actions.ErrInvalidInput) {
		t.Fatalf("empty list: %v", err)
	}
}
