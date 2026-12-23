package shield

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// Own-address warnings (plan 0018 E8): access.check and access.set's ack_warnings.

type checkRig struct {
	*rig
	me Who
}

func newCheckRig(t *testing.T, peer string) *checkRig {
	t.Helper()
	r := newRig(t)
	if _, err := r.st.W.Exec(`INSERT INTO users (id, username, created_at) VALUES (1, 'admin', 1), (2, 'other', 1)`); err != nil {
		t.Fatal(err)
	}
	return &checkRig{rig: r, me: Who{UserID: 1, SessionID: "mine", Peer: netip.MustParseAddr(peer)}}
}

func (c *checkRig) session(t *testing.T, id string, user int, ipKey string, live bool) {
	t.Helper()
	now := c.clk.now().Unix()
	idle := now + 3600
	if !live {
		idle = now - 10
	}
	if _, err := c.st.W.Exec(`INSERT INTO sessions (id_hash, public_id, user_id, created_at, last_seen_at, idle_expires_at, abs_expires_at, mfa_fresh_until, ip_key, user_agent)
		VALUES (?, ?, ?, ?, ?, ?, ?, 0, ?, 'ua')`, []byte(id), id, user, now, now, idle, now+7200, ipKey); err != nil {
		t.Fatal(err)
	}
}

func (c *checkRig) known(t *testing.T, user int, ipKey string, age time.Duration) {
	t.Helper()
	if _, err := c.st.W.Exec(`INSERT INTO auth_known_ips (user_id, ip_key, last_ok_at) VALUES (?, ?, ?)`, user, ipKey, c.clk.now().Add(-age).Unix()); err != nil {
		t.Fatal(err)
	}
}

func (c *checkRig) warn(t *testing.T, cidrs ...string) map[string]string {
	t.Helper()
	_, ws := c.acc.Check(context.Background(), entries(t, c.clk.now(), cidrs...), c.me)
	out := map[string]string{}
	for _, w := range ws {
		out[w.Code] = w.Text
	}
	return out
}

func TestCheckWarnsOtherSessions(t *testing.T) {
	c := newCheckRig(t, "203.0.113.7")
	c.session(t, "mine", 1, "203.0.113.7", true)  // the requester's own session is not counted
	c.session(t, "s2", 2, "198.51.100.9", true)   // blocked
	c.session(t, "s3", 1, "192.0.2.1", true)      // blocked
	c.session(t, "s4", 2, "203.0.113.20", true)   // allowed
	c.session(t, "s5", 2, "198.51.100.10", false) // expired: not active
	got := c.warn(t, "203.0.113.0/24", "2001:db8::/32")
	if !strings.HasPrefix(got[WarnOtherSessionsBlocked], "2 other signed-in sessions come") {
		t.Fatalf("%v", got)
	}
	if _, ok := c.warn(t, "203.0.113.0/24", "198.51.100.0/24", "192.0.2.0/24", "2001:db8::/32")[WarnOtherSessionsBlocked]; ok {
		t.Fatal("warned although every session is allowed")
	}
}

func TestCheckWarnsRecentSignins(t *testing.T) {
	c := newCheckRig(t, "203.0.113.7")
	c.known(t, 1, "203.0.113.7", time.Hour)
	c.known(t, 1, "198.51.100.9", 24*time.Hour) // blocked
	c.known(t, 1, "192.0.2.4", 40*24*time.Hour) // older than 30 days: not counted
	c.known(t, 2, "192.0.2.5", time.Hour)       // another user's: not counted
	got := c.warn(t, "203.0.113.0/24", "2001:db8::/32")
	if !strings.HasPrefix(got[WarnRecentSigninsBlocked], "You signed in from 1 address in the last 30 days") {
		t.Fatalf("%v", got)
	}
}

// An IPv6 key is a /64: blocked unless the whole /64 sits inside ONE list prefix.
func TestCheckIPv6KeyBlockedUnlessWhole64Contained(t *testing.T) {
	c := newCheckRig(t, "2001:db8:1::7")
	c.session(t, "a", 2, "2001:db8:1::/64", true) // inside the /48
	c.session(t, "b", 2, "2001:db8:2::/64", true) // outside
	got := c.warn(t, "2001:db8:1::/48", "203.0.113.0/24")
	if !strings.HasPrefix(got[WarnOtherSessionsBlocked], "1 other signed-in session comes") {
		t.Fatalf("%v", got)
	}
	// A list entry smaller than the /64 does not contain it whole: blocked.
	c2 := newCheckRig(t, "2001:db8:1::7")
	c2.session(t, "a", 2, "2001:db8:1::/64", true)
	if _, ok := c2.warn(t, "2001:db8:1::/120", "203.0.113.0/24")[WarnOtherSessionsBlocked]; !ok {
		t.Fatal("a /64 only partly inside the list was not blocked")
	}
	// Two /65 entries together cover the /64, but no ONE entry does (E4: unprovable, blocked).
	c3 := newCheckRig(t, "2001:db8:1::7")
	c3.session(t, "a", 2, "2001:db8:1::/64", true)
	if _, ok := c3.warn(t, "2001:db8:1::/65", "2001:db8:1:0:8000::/65", "203.0.113.0/24")[WarnOtherSessionsBlocked]; !ok {
		t.Fatal("a /64 covered only by a union was not blocked")
	}
}

func TestCheckSkipsNonAddressKeys(t *testing.T) {
	c := newCheckRig(t, "203.0.113.7")
	c.session(t, "a", 2, "unix-socket-peer", true)
	c.session(t, "b", 2, "", true)
	c.session(t, "c", 2, "127.0.0.1", true) // loopback always passes
	c.session(t, "d", 2, "::/64", true)     // where the limiter files ::1
	c.known(t, 1, "not an address", time.Hour)
	got := c.warn(t, "203.0.113.0/24", "2001:db8::/32")
	if _, ok := got[WarnOtherSessionsBlocked]; ok {
		t.Fatalf("%v", got)
	}
	if _, ok := got[WarnRecentSigninsBlocked]; ok {
		t.Fatalf("%v", got)
	}
}

func TestCheckWarnsSingleFamily(t *testing.T) {
	c := newCheckRig(t, "2001:db8::7")
	if _, ok := c.warn(t, "2001:db8::/32")[WarnSingleFamily]; !ok {
		t.Fatal("an IPv6 admin with an IPv6-only list")
	}
	if _, ok := c.warn(t, "2001:db8::/32", "203.0.113.0/24")[WarnSingleFamily]; ok {
		t.Fatal("warned although both families are on the list")
	}
	c4 := newCheckRig(t, "203.0.113.7")
	if !strings.Contains(c4.warn(t, "203.0.113.0/24")[WarnSingleFamily], "IPv4 and the list has no IPv6") {
		t.Fatal("an IPv4 admin with an IPv4-only list")
	}
}

func TestCheckWarnsExactAddressOnly(t *testing.T) {
	c := newCheckRig(t, "203.0.113.7")
	if _, ok := c.warn(t, "203.0.113.7", "2001:db8::/32")[WarnExactAddressOnly]; !ok {
		t.Fatal("a /32 holding only the requester")
	}
	if _, ok := c.warn(t, "203.0.113.0/24", "2001:db8::/32")[WarnExactAddressOnly]; ok {
		t.Fatal("warned although a range holds the requester")
	}
	// A /32 and a range: the range covers the requester, so it is not "only" the /32.
	if _, ok := c.warn(t, "203.0.113.7", "203.0.113.0/24", "2001:db8::/32")[WarnExactAddressOnly]; ok {
		t.Fatal("warned although a range also holds the requester")
	}
	// Loopback needs no list entry.
	lo := newCheckRig(t, "127.0.0.1")
	got := lo.warn(t, "203.0.113.7")
	if _, ok := got[WarnExactAddressOnly]; ok {
		t.Fatalf("%v", got)
	}
}

// The texts say counts and families, never another person's address.
func TestWarningsNameNoOtherAddresses(t *testing.T) {
	c := newCheckRig(t, "203.0.113.7")
	c.session(t, "s2", 2, "198.51.100.99", true)
	c.known(t, 1, "192.0.2.77", time.Hour)
	_, ws := c.acc.Check(context.Background(), entries(t, c.clk.now(), "203.0.113.7"), c.me)
	if len(ws) < 3 {
		t.Fatalf("%+v", ws)
	}
	for _, w := range ws {
		for _, a := range []string{"198.51.100.99", "192.0.2.77", "198.51.100", "192.0.2"} {
			if strings.Contains(w.Text, a) {
				t.Errorf("%s names %s", w.Code, a)
			}
		}
	}
}

func TestCheckReportsTheVerdict(t *testing.T) {
	c := newCheckRig(t, "203.0.113.7")
	c.enable(t, "203.0.113.7", "203.0.113.0/24")
	v, _ := c.acc.Check(context.Background(), entries(t, c.clk.now(), "203.0.113.0/24", "198.51.100.0/24"), c.me)
	if !v.Weakens || v.Reasons[0] != ReasonAllowlistWidened {
		t.Fatalf("%+v", v)
	}
	if len(c.acc.State().Pending) != 0 {
		t.Fatal("a check wrote something")
	}
}

func checkRegistry(t *testing.T, c *checkRig) *actions.Registry {
	t.Helper()
	reg := actions.New(&denySink{}, nil)
	Register(reg, Deps{Access: c.acc, Episodes: c.eps, Now: c.clk.now})
	return reg
}

func (c *checkRig) actor(peer string) actions.Actor {
	return actions.UserSessionActor("1", "mine", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour)).WithPeer(netip.MustParseAddr(peer))
}

func TestSetNeedsAckWhileWarnings(t *testing.T) {
	c := newCheckRig(t, "203.0.113.7")
	reg := checkRegistry(t, c)
	ctx := context.Background()
	// A list holding only the requester's single address: a warning, so no save.
	_, err := reg.Invoke(ctx, c.actor("203.0.113.7"), "access.set", json.RawMessage(`{"entries":[{"cidr":"203.0.113.7"},{"cidr":"2001:db8::/32"}]}`), actions.Options{})
	var ue *actions.UserError
	if !errors.As(err, &ue) || ue.Code != "needs_ack" || !errors.Is(err, actions.ErrConflict) {
		t.Fatalf("%v", err)
	}
	if len(c.acc.State().Pending) != 0 {
		t.Fatal("the refused write changed the state")
	}
	// Acknowledged: it is saved.
	if _, err := reg.Invoke(ctx, c.actor("203.0.113.7"), "access.set", json.RawMessage(`{"entries":[{"cidr":"203.0.113.7"},{"cidr":"2001:db8::/32"}],"ack_warnings":true}`), actions.Options{}); err != nil {
		t.Fatal(err)
	}
	if len(c.acc.State().Pending) != 2 {
		t.Fatal("not saved")
	}
	// A list with no warnings needs no acknowledgement.
	c2 := newCheckRig(t, "203.0.113.7")
	reg2 := checkRegistry(t, c2)
	if _, err := reg2.Invoke(ctx, c2.actor("203.0.113.7"), "access.set", json.RawMessage(`{"entries":[{"cidr":"203.0.113.0/24"},{"cidr":"2001:db8::/32"}]}`), actions.Options{}); err != nil {
		t.Fatal(err)
	}
}

func TestCheckIsSessionOnly(t *testing.T) {
	c := newCheckRig(t, "203.0.113.7")
	reg := checkRegistry(t, c)
	info, ok := reg.Lookup("access.check")
	if !ok || !info.SessionOnly || info.Sensitive {
		t.Fatalf("%+v", info)
	}
	for name, actor := range map[string]actions.Actor{"token": actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin), "mcp": actions.MCPActor("m", actions.RoleAdmin)} {
		_, err := reg.Invoke(context.Background(), actor, "access.check", json.RawMessage(`{"entries":[{"cidr":"203.0.113.0/24"}]}`), actions.Options{})
		if !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	res, err := reg.Invoke(context.Background(), c.actor("203.0.113.7"), "access.check", json.RawMessage(`{"entries":[{"cidr":"203.0.113.7"}]}`), actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	out := res.Out.(AccessCheckOut)
	if len(out.Warnings) == 0 || out.Reasons == nil {
		t.Fatalf("%+v", out)
	}
}
