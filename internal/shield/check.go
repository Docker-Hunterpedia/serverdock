package shield

import (
	"context"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// Own-address warnings (plan 0018 E8, N-3). access.check says, before a list is saved,
// what it would do: the classifier's verdict, and warnings about people it would lock
// out. The write itself refuses with needs_ack until the warnings are acknowledged. The
// hard refusals of D9 (the requester must be on the list, Cloudflare ranges) stay as
// they are.

// Warning codes.
const (
	WarnOtherSessionsBlocked = "other_sessions_blocked"
	WarnRecentSigninsBlocked = "recent_signins_blocked"
	WarnSingleFamily         = "single_family"
	WarnExactAddressOnly     = "exact_address_only"
)

// recentSigninWindow is how far back the known sign-in addresses count (the same 30
// days the sign-in limiter remembers them for).
const recentSigninWindow = 30 * 24 * time.Hour

// Warning is one thing the admin should know before saving. Its text names counts and
// address families, never another person's address.
type Warning struct {
	Code string `json:"code" doc:"other_sessions_blocked, recent_signins_blocked, single_family or exact_address_only"`
	Text string `json:"text"`
}

// Who is the requester of a check: the user and session it runs for, and the address the
// request came from.
type Who struct {
	UserID    int64
	SessionID string // the session's public id ("" when unknown)
	Peer      netip.Addr
}

// keyBlocked reports whether a stored key (an IPv4 address, or an IPv6 /64 as the
// sign-in limiter keys it) would be refused by list. ok is false for a key that is not
// an address or a prefix (a unix-socket peer, for example): such keys are skipped.
// An IPv6 key is a /64, and it counts as blocked when the /64 is not fully contained in
// ONE list prefix (the conservative reading of E4). Loopback is never blocked.
func keyBlocked(key string, list []netip.Prefix) (blocked, ok bool) {
	var p netip.Prefix
	if strings.Contains(key, "/") {
		pp, err := netip.ParsePrefix(key)
		if err != nil {
			return false, false
		}
		p = pp
		if p.Addr().IsUnspecified() {
			return false, true // ::/64 is where the sign-in limiter files ::1
		}
	} else {
		a, err := netip.ParseAddr(key)
		if err != nil {
			return false, false
		}
		p = netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen())
	}
	n, valid := normalise(p)
	if !valid {
		return false, false
	}
	if n.Addr().IsLoopback() {
		return false, true
	}
	return !coveredByOne(n, list), true
}

// Check returns the verdict of putting entries on trial now (against the stored active
// list, under the lock) and the warnings for who. It writes nothing.
func (a *Access) Check(ctx context.Context, entries []AccessEntry, who Who) (Verdict, []Warning) {
	a.mu.Lock()
	stored := a.storedLocked()
	next := a.state
	next.Active = append([]AccessEntry(nil), a.state.Active...)
	next.Pending = entries
	next.Deadline = a.now().Add(AccessWindow)
	v := Classify(stored, settingsOf(next, false, stored.HooksStrict, a.now()))
	a.mu.Unlock()
	return v, a.warnings(ctx, entries, who)
}

func (a *Access) warnings(ctx context.Context, entries []AccessEntry, who Who) []Warning {
	list, ok := normaliseList(prefixesOf(entries))
	if !ok {
		return nil
	}
	out := []Warning{}
	if a.st != nil {
		now := a.now()
		if n := a.countBlocked(ctx, list, `SELECT ip_key FROM sessions WHERE idle_expires_at > ? AND abs_expires_at > ? AND public_id <> ?`,
			now.Unix(), now.Unix(), who.SessionID); n > 0 {
			out = append(out, Warning{Code: WarnOtherSessionsBlocked, Text: countOf(n, "other signed-in session comes", "other signed-in sessions come") +
				" from an address this list blocks. Those sessions can no longer reach the panel."})
		}
		if n := a.countBlocked(ctx, list, `SELECT ip_key FROM auth_known_ips WHERE user_id = ? AND last_ok_at > ?`,
			who.UserID, now.Add(-recentSigninWindow).Unix()); n > 0 {
			out = append(out, Warning{Code: WarnRecentSigninsBlocked, Text: "You signed in from " + countOf(n, "address", "addresses") +
				" in the last 30 days that this list blocks. You will be refused there until the list changes."})
		}
	}
	peer := who.Peer.Unmap()
	if peer.IsValid() && !peer.IsLoopback() {
		v4, v6 := false, false
		for _, p := range list {
			if p.Addr().Is4() {
				v4 = true
			} else {
				v6 = true
			}
		}
		if peer.Is6() && !v4 {
			out = append(out, Warning{Code: WarnSingleFamily, Text: "You are using IPv6 and the list has no IPv4 entry. If your browser switches to IPv4 you will be blocked."})
		} else if peer.Is4() && !v6 {
			out = append(out, Warning{Code: WarnSingleFamily, Text: "You are using IPv4 and the list has no IPv6 entry. If your browser switches to IPv6 you will be blocked."})
		}
		through, exact := 0, 0
		for _, p := range list {
			if p.Contains(peer) {
				through++
				if p.Bits() == p.Addr().BitLen() {
					exact++
				}
			}
		}
		if through > 0 && through == exact {
			out = append(out, Warning{Code: WarnExactAddressOnly, Text: "You are on the list only through your single address. If it changes you will be locked out until the trial ends or an admin runs the console reset."})
		}
	}
	return out
}

// countBlocked runs a query that returns address keys and counts those list blocks. A
// query that fails counts nothing: a warning is advice, never a gate.
func (a *Access) countBlocked(ctx context.Context, list []netip.Prefix, q string, args ...any) int {
	rows, err := a.st.R.QueryContext(ctx, q, args...)
	if err != nil {
		return 0
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var key string
		if rows.Scan(&key) != nil {
			continue
		}
		if blocked, ok := keyBlocked(key, list); ok && blocked {
			n++
		}
	}
	return n
}

func countOf(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}
