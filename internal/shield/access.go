package shield

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/limits"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The panel IP allowlist (plan 0015 D9). It runs in the control plane on panel hosts
// only (never on the agent listener, which is the hub's own TLS listener). Loopback
// always passes, so the SSH tunnel always works. Off, it costs one atomic load per
// request. There is no timer: the pending list's deadline is compared on each request.

// MetaPanelAccess is the meta key of the allowlist state (JSON).
const MetaPanelAccess = "panel_access"

// MetaHooksStrict is the meta key of "webhooks must also pass the allowlist" ("1" when
// on; absent when off, the default). A key of its own, so the allowlist state keeps
// the shape older versions read.
const MetaHooksStrict = "panel_access_hooks_strict"

// AccessWindow is how long a new list is on trial before it reverts by itself.
const AccessWindow = 5 * time.Minute

// MaxAccessEntries is the most entries a list may have.
const MaxAccessEntries = 64

// ResetFileName is the file `serverdock access reset` leaves in DATA/run when a server
// holds the data directory.
const ResetFileName = "access-reset"

// AccessEntry is one allowed address range.
type AccessEntry struct {
	CIDR      string    `json:"cidr" doc:"an IPv4 or IPv6 address or range, for example 203.0.113.7/32 or 2001:db8::/48"`
	Label     string    `json:"label" doc:"what this range is, for people (at most 64 characters)"`
	CreatedAt time.Time `json:"created_at" doc:"RFC 3339"`
}

// AccessState is what is stored. An empty Active list means the allowlist is off.
type AccessState struct {
	Active   []AccessEntry `json:"active"`
	Pending  []AccessEntry `json:"pending,omitempty"`
	Deadline time.Time     `json:"deadline,omitzero"`
}

type compiled struct {
	unreadable bool
	active     []netip.Prefix
	pending    []netip.Prefix
	deadline   time.Time
	reverted   atomic.Bool // the pending list's deadline passed and that was noted
}

// Access is the allowlist.
type Access struct {
	st       *store.Store
	audit    audit.Appender
	log      *slog.Logger
	now      func() time.Time
	episodes *Episodes
	runDir   string
	hooks    bool // the server has the webhook routes

	hooksStrict atomic.Bool // webhooks must also pass the allowlist

	cur       atomic.Pointer[compiled] // nil: off
	mu        sync.Mutex               // serialises writes
	lastReset atomic.Int64             // unix nanoseconds of the last reset-file look
	onRefused atomic.Pointer[func(context.Context)]
	state     AccessState // the stored state, guarded by mu
}

// AccessDeps are what NewAccess needs.
type AccessDeps struct {
	Store    *store.Store
	Audit    audit.Appender
	Log      *slog.Logger
	Now      func() time.Time
	Episodes *Episodes
	// RunDir is DATA/run, where the console reset leaves its file.
	RunDir string
	// Hooks says the server serves the signed webhook routes (/api/v1/hooks/...): only
	// then can a delivery pass the allowlist on its signature.
	Hooks bool
}

// NewAccess loads the state at boot. Boot drops any pending list (D9): a list nobody
// confirmed before the restart is not kept. A state that cannot be read means deny,
// except loopback, until an admin fixes it from the console.
func NewAccess(ctx context.Context, d AccessDeps) *Access {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	a := &Access{st: d.Store, audit: d.Audit, log: d.Log, now: d.Now, episodes: d.Episodes, runDir: d.RunDir, hooks: d.Hooks}
	if d.Store == nil {
		return a
	}
	var strict string
	if err := d.Store.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, MetaHooksStrict).Scan(&strict); err == nil && strict == "1" {
		a.hooksStrict.Store(true)
	}
	var raw string
	err := d.Store.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, MetaPanelAccess).Scan(&raw)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return a
	case err != nil:
		d.Log.Error("shield: could not read the panel allowlist; only loopback can reach the panel until it is readable or reset", "err", err.Error())
		a.cur.Store(&compiled{unreadable: true})
		return a
	}
	var st AccessState
	c, cerr := decodeState(raw, &st)
	if cerr != nil {
		d.Log.Error("shield: the stored panel allowlist is not valid; only loopback can reach the panel until it is reset (sudo -u serverdock serverdock access reset)")
		a.cur.Store(&compiled{unreadable: true})
		return a
	}
	a.state = st
	if len(st.Pending) > 0 {
		a.state.Pending, a.state.Deadline = nil, time.Time{}
		if err := a.persist(ctx, a.state); err != nil {
			d.Log.Warn("shield: could not drop the unconfirmed panel allowlist at start", "err", err.Error())
		}
		c.pending, c.deadline = nil, time.Time{}
	}
	a.publish(c)
	return a
}

func decodeState(raw string, st *AccessState) (*compiled, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(st); err != nil {
		return nil, err
	}
	return compile(*st)
}

func compile(st AccessState) (*compiled, error) {
	c := &compiled{deadline: st.Deadline}
	for _, e := range st.Active {
		p, err := netip.ParsePrefix(e.CIDR)
		if err != nil {
			return nil, err
		}
		c.active = append(c.active, p.Masked())
	}
	for _, e := range st.Pending {
		p, err := netip.ParsePrefix(e.CIDR)
		if err != nil {
			return nil, err
		}
		c.pending = append(c.pending, p.Masked())
	}
	return c, nil
}

// publish makes c the live list (nil when there is nothing to enforce).
func (a *Access) publish(c *compiled) {
	if c != nil && !c.unreadable && len(c.active) == 0 && len(c.pending) == 0 {
		c = nil
	}
	a.cur.Store(c)
}

func (a *Access) persist(ctx context.Context, st AccessState) error {
	if a.st == nil {
		return nil
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return a.st.WriteTx(ctx, func(tx *sql.Tx) error {
		if len(st.Active) == 0 && len(st.Pending) == 0 {
			_, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, MetaPanelAccess)
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, MetaPanelAccess, string(b))
		return err
	})
}

// LoopbackRequest is the both-loopback rule of the panel guard (plan 0006 D14): the Host
// is a loopback name or address AND the TCP peer is loopback. A remote client that sends
// "Host: localhost" is not loopback.
func LoopbackRequest(r *http.Request) bool {
	key, ok := domains.NormaliseHost(r.Host)
	if !ok {
		return false
	}
	loopbackHost := key == "localhost"
	if !loopbackHost {
		lit := strings.TrimSuffix(strings.TrimPrefix(key, "["), "]")
		if a, err := netip.ParseAddr(lit); err == nil {
			loopbackHost = a.Unmap().IsLoopback()
		}
	}
	if !loopbackHost {
		return false
	}
	peer, ok := limits.PeerAddr(r)
	return ok && peer.IsLoopback()
}

func contains(list []netip.Prefix, a netip.Addr) bool {
	a = a.Unmap()
	for _, p := range list {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// effective is the list a request is judged against right now: the pending list while
// its deadline has not passed, otherwise the active one. expired reports a pending list
// whose deadline passed.
func (c *compiled) effective(now time.Time) (list []netip.Prefix, expired bool) {
	if len(c.pending) > 0 {
		if now.Before(c.deadline) {
			return c.pending, false
		}
		return c.active, true
	}
	return c.active, false
}

// Allowed decides one request. Off, it is one atomic load.
func (a *Access) Allowed(r *http.Request) bool {
	c := a.cur.Load()
	if c == nil {
		return true
	}
	return a.allowedSlow(r, c)
}

func (a *Access) allowedSlow(r *http.Request, c *compiled) bool {
	if LoopbackRequest(r) {
		return true
	}
	// A signed webhook delivery is authenticated by its signature, and GitHub sends
	// from addresses no allowlist can name: it passes unless the admin turned on
	// "webhooks must also pass the allowlist". Only these two exact routes, never the
	// manifest callback or anything else.
	if a.hooks && !a.hooksStrict.Load() && HookDelivery(r) {
		return true
	}
	if !c.unreadable {
		list, expired := c.effective(a.now())
		if expired && c.reverted.CompareAndSwap(false, true) {
			a.noteReverted(r.Context(), c)
		}
		if len(list) == 0 {
			return true
		}
		if peer, ok := limits.PeerAddr(r); ok && contains(list, peer) {
			return true
		}
	}
	// Denied: look for the console reset's file, at most once a second.
	return a.checkResetFile(r.Context())
}

// HookDelivery reports whether r is a POST to one of the signed webhook routes, in
// its plain form: /api/v1/hooks/github, or /api/v1/hooks/<24 lowercase hex> with no
// further segment, with no escaping, "//" or "..".
func HookDelivery(r *http.Request) bool {
	if r.Method != http.MethodPost || r.URL == nil {
		return false
	}
	p := r.URL.Path
	if r.URL.EscapedPath() != p || r.URL.RawPath != "" || strings.Contains(p, "%") || strings.Contains(p, "//") || strings.Contains(p, "..") {
		return false
	}
	if p == "/api/v1/hooks/github" {
		return true
	}
	id, ok := strings.CutPrefix(p, "/api/v1/hooks/")
	if !ok || len(id) != 24 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if c := id[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// HooksStrict reports whether webhooks must also pass the allowlist.
func (a *Access) HooksStrict() bool { return a.hooksStrict.Load() }

// SetHooksStrict turns "webhooks must also pass the allowlist" on or off. The change is
// classified against the stored value under the lock (plan 0018 E1): turning it off
// weakens, and is always announced loudly (E5).
func (a *Access) SetHooksStrict(ctx context.Context, on bool) error {
	a.mu.Lock()
	stored := a.storedLocked()
	proposed := stored
	proposed.HooksStrict = on
	v := Classify(stored, proposed)
	if a.st != nil {
		err := a.st.WriteTx(ctx, func(tx *sql.Tx) error {
			if !on {
				_, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, MetaHooksStrict)
				return err
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, '1') ON CONFLICT(key) DO UPDATE SET value = excluded.value`, MetaHooksStrict)
			return err
		})
		if err != nil {
			a.mu.Unlock()
			return err
		}
	}
	a.hooksStrict.Store(on)
	a.mu.Unlock()
	a.afterChange(context.WithoutCancel(ctx), "access.set_hooks", v, false, "hooks_strict", "Webhook deliveries no longer have to come from an allowed address: a signed delivery passes on its signature.")
	return nil
}

// storedLocked is the classifier's view of the stored state. The caller holds a.mu.
func (a *Access) storedLocked() Settings {
	c := a.cur.Load()
	return settingsOf(a.state, c != nil && c.unreadable, a.hooksStrict.Load(), a.now())
}

// afterChange records the verdict of a write that just applied (audit row) and, when it
// weakens, raises the "protection weakened" alert. quiet is honoured only when the
// verdict has no unknown reason: a change the classifier could not tell is always loud
// (E5). It runs after the lock is released, with a verdict computed inside it.
func (a *Access) afterChange(ctx context.Context, op string, v Verdict, quiet bool, key, title string) {
	reasons := v.Reasons
	if reasons == nil {
		reasons = []string{}
	}
	a.auditSystem(ctx, "shield.classified", map[string]any{"op": op, "weakens": v.Weakens, "tightens": v.Tightens, "reasons": reasons})
	if !v.Weakens || a.episodes == nil || title == "" {
		return
	}
	if quiet && !v.hasUnknown() {
		a.episodes.EventQuiet(ctx, SourceProtectionWeakened, key, title)
		return
	}
	a.episodes.Event(ctx, SourceProtectionWeakened, key, title)
}

// noteReverted drops the expired pending list from the store and raises the alert
// (D11: on the first panel request after the deadline). The request is not held up:
// this runs once, in its own goroutine, and ends.
func (a *Access) noteReverted(ctx context.Context, c *compiled) {
	ctx = context.WithoutCancel(ctx)
	go a.revertNow(ctx, c)
}

// revertNow does the work of noteReverted on the caller's goroutine. Whoever calls it
// must have won c.reverted's compare-and-swap, so the alert is raised once.
func (a *Access) revertNow(ctx context.Context, c *compiled) {
	a.mu.Lock()
	if a.cur.Load() == c && len(a.state.Pending) > 0 {
		a.state.Pending, a.state.Deadline = nil, time.Time{}
		if err := a.persist(ctx, a.state); err != nil {
			a.log.Warn("shield: could not drop the expired panel allowlist", "err", err.Error())
		}
		nc, _ := compile(a.state)
		a.publish(nc)
	}
	a.mu.Unlock()
	a.auditSystem(ctx, "access.reverted", map[string]any{"reason": "not confirmed before the deadline"})
	if a.episodes != nil {
		a.episodes.Event(ctx, SourceAllowlistReverted, "", "The new panel allowlist was not confirmed in time, so the previous list is back.")
	}
}

// SweepExpired reverts a trial whose deadline passed, when no request has noticed yet
// (the daily housekeeping run calls it; there is no timer). It uses the same
// compare-and-swap as a request does, so "allowlist reverted" is raised exactly once
// whoever sees the deadline first. It reports whether it reverted.
func (a *Access) SweepExpired(ctx context.Context) bool {
	c := a.cur.Load()
	if c == nil || c.unreadable {
		return false
	}
	if _, expired := c.effective(a.now()); !expired || !c.reverted.CompareAndSwap(false, true) {
		return false
	}
	a.revertNow(context.WithoutCancel(ctx), c)
	return true
}

// Wrap is the middleware: a denied request gets 403 and nothing else runs.
func (a *Access) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.Allowed(r) {
			denyResponse(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// DeniedCode is the error code of a request from an address the list does not allow.
const DeniedCode = "ip_not_allowed"

// ResetCommand is the console command that clears the list.
const ResetCommand = "sudo -u serverdock serverdock access reset --data /var/lib/serverdock"

func denyResponse(w http.ResponseWriter, r *http.Request) {
	msg := "This panel accepts connections only from allowed addresses, and yours is not one of them. On the server, an admin can clear the list with: " + ResetCommand
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	if strings.HasPrefix(r.URL.Path, "/api/") {
		h.Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		b, _ := json.Marshal(map[string]any{"error": map[string]any{"code": DeniedCode, "message": msg}})
		_, _ = w.Write(append(b, '\n'))
		return
	}
	h.Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte(msg + "\n"))
}

// checkResetFile looks for DATA/run/access-reset (at most once a second, and only for a
// denied request). When it is there, the list is cleared, the file deleted and an audit
// row written; the request then passes.
func (a *Access) checkResetFile(ctx context.Context) bool {
	if a.runDir == "" {
		return false
	}
	now := a.now().UnixNano()
	last := a.lastReset.Load()
	if now-last < int64(time.Second) || !a.lastReset.CompareAndSwap(last, now) {
		return false
	}
	if f := a.onRefused.Load(); f != nil {
		(*f)(ctx)
	}
	p := filepath.Join(a.runDir, ResetFileName)
	st, err := os.Lstat(p)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && int(sys.Uid) != os.Geteuid() {
		a.log.Warn("shield: ignoring an access reset file that this user does not own")
		return false
	}
	if err := a.Reset(ctx, "console (reset file)"); err != nil {
		a.log.Error("shield: the console access reset failed", "err", err.Error())
		return false
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		a.log.Warn("shield: could not delete the access reset file", "err", err.Error())
	}
	return true
}

// OnRefused also calls f at a refused request, at most once a second: the other console
// requests are looked for then (plan 0040). f must not block.
func (a *Access) OnRefused(f func(context.Context)) { a.onRefused.Store(&f) }

// Reset clears the list (active and pending), with an audit row and an alert. It is the
// console's way back in, so its alert is always loud (E5).
func (a *Access) Reset(ctx context.Context, how string) error {
	ctx = context.WithoutCancel(ctx)
	a.mu.Lock()
	prev := a.state
	stored := a.storedLocked()
	proposed := stored
	proposed.Allowlist = AllowlistState{}
	v := Classify(stored, proposed)
	a.state = AccessState{Active: []AccessEntry{}}
	if err := a.persist(ctx, a.state); err != nil {
		a.state = prev
		a.mu.Unlock()
		return err
	}
	a.publish(nil)
	a.mu.Unlock()
	reasons := v.Reasons
	if reasons == nil {
		reasons = []string{}
	}
	a.auditSystem(ctx, "access.reset", map[string]any{"how": how, "entries_cleared": len(prev.Active), "weakens": v.Weakens, "reasons": reasons})
	if a.episodes != nil {
		a.episodes.Event(ctx, SourceAllowlistReset, "", "The panel allowlist was reset from the server's console.")
	}
	return nil
}

func (a *Access) auditSystem(ctx context.Context, action string, args map[string]any) {
	if a.audit == nil {
		return
	}
	b, _ := json.Marshal(args)
	_, err := audit.Execute(ctx, a.audit, a.log, redact.New(), audit.Entry{
		ActorKind: "system", ActorID: "shield", Action: action, Target: "panel", Risk: "mutate", ArgsJSON: string(b),
	}, func(context.Context) (struct{}, error) { return struct{}{}, nil })
	if err != nil {
		a.log.Warn("shield: could not write the audit rows", "action", action)
	}
}

// State returns a copy of the stored state with an expired pending list left out.
func (a *Access) State() AccessState {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := AccessState{Active: append([]AccessEntry(nil), a.state.Active...)}
	if len(a.state.Pending) > 0 && a.now().Before(a.state.Deadline) {
		st.Pending = append([]AccessEntry(nil), a.state.Pending...)
		st.Deadline = a.state.Deadline
	}
	return st
}

// Unreadable reports a stored state that could not be read (only loopback passes).
func (a *Access) Unreadable() bool {
	c := a.cur.Load()
	return c != nil && c.unreadable
}

// Errors the actions return; their text is safe to show.
var (
	ErrRequesterNotOnList = errors.New("your own address is not on the new list, so saving it would lock you out")
	ErrBehindCDN          = errors.New("you reach the panel through Cloudflare, so ServerDock sees Cloudflare's address instead of yours; an allowlist would block everyone or nobody. Reach the panel directly (or through an SSH tunnel) to set one")
	ErrPendingChanged     = errors.New("another list is on trial than the one you were shown: nothing was kept")
	ErrNoPending          = errors.New("there is no new list waiting for confirmation (it may have reverted already)")
	ErrConfirmNotAllowed  = errors.New("confirm from an address the new list allows: that proves the list lets you in")
	ErrPeerUnknown        = errors.New("could not tell your address")
	ErrStateUnreadable    = errors.New("the stored allowlist could not be read; reset it from the server's console first")
)

// ValidateEntries checks a proposed list: 1 to 64 entries, each a valid address or range
// that is not in Cloudflare's ranges, no duplicates, labels at most 64 characters. It
// returns the entries in canonical form.
func ValidateEntries(in []AccessInEntry, now time.Time, isCDN func(netip.Prefix) bool) ([]AccessEntry, error) {
	if len(in) == 0 {
		return nil, errors.New("add at least one address; to turn the allowlist off, use Turn off")
	}
	if len(in) > MaxAccessEntries {
		return nil, fmt.Errorf("at most %d entries", MaxAccessEntries)
	}
	seen := map[netip.Prefix]bool{}
	out := make([]AccessEntry, 0, len(in))
	for _, e := range in {
		s := strings.TrimSpace(e.CIDR)
		var p netip.Prefix
		var err error
		if strings.Contains(s, "/") {
			p, err = netip.ParsePrefix(s)
		} else {
			var addr netip.Addr
			addr, err = netip.ParseAddr(s)
			if err == nil {
				p = netip.PrefixFrom(addr, addr.BitLen())
			}
		}
		if err != nil || strings.Contains(s, "%") {
			return nil, fmt.Errorf("%q is not an IP address or range", agent.CleanText(s, 60))
		}
		if p.Addr().Is4In6() {
			p = netip.PrefixFrom(p.Addr().Unmap(), max(0, p.Bits()-96))
		}
		p = p.Masked()
		if p.Bits() == 0 {
			return nil, fmt.Errorf("%s allows every address; turn the allowlist off instead", p)
		}
		if isCDN != nil && isCDN(p) {
			return nil, fmt.Errorf("%s is in Cloudflare's ranges, so it would let anyone through Cloudflare in", p)
		}
		if seen[p] {
			return nil, fmt.Errorf("%s is on the list twice", p)
		}
		seen[p] = true
		label := strings.TrimSpace(e.Label)
		if len([]rune(label)) > 64 || agent.CleanText(label, 64) != label {
			return nil, errors.New("a label is at most 64 characters, with no control characters")
		}
		out = append(out, AccessEntry{CIDR: p.String(), Label: label, CreatedAt: now.UTC().Truncate(time.Second)})
	}
	return out, nil
}

// AccessInEntry is one entry as an admin types it.
type AccessInEntry struct {
	CIDR  string `json:"cidr" doc:"an IPv4 or IPv6 address, or a range in CIDR form"`
	Label string `json:"label,omitempty" doc:"what this range is, for people (at most 64 characters)"`
}

// Propose puts a new list on trial: it applies at once, for AccessWindow, and reverts by
// itself unless it is confirmed from an address it allows. The requester's own address
// must be on it. The list is compared with the stored ACTIVE list under the lock (E4); a
// list that admits more raises a quiet "protection weakened" alert, because the trial
// applies at once.
func (a *Access) Propose(ctx context.Context, entries []AccessEntry, requester netip.Addr) (time.Time, error) {
	if !requester.IsValid() {
		return time.Time{}, ErrPeerUnknown
	}
	if a.Unreadable() {
		return time.Time{}, ErrStateUnreadable
	}
	c, err := compile(AccessState{Active: entries})
	if err != nil {
		return time.Time{}, err
	}
	if !requester.IsLoopback() && !contains(c.active, requester) {
		return time.Time{}, ErrRequesterNotOnList
	}
	a.mu.Lock()
	if a.Unreadable() { // read again under the lock: the check above is only a fast refusal
		a.mu.Unlock()
		return time.Time{}, ErrStateUnreadable
	}
	stored := a.storedLocked()
	next := a.state
	next.Active = append([]AccessEntry(nil), a.state.Active...)
	next.Pending = entries
	next.Deadline = a.now().Add(AccessWindow).UTC().Truncate(time.Second)
	v := Classify(stored, settingsOf(next, false, stored.HooksStrict, a.now()))
	if err := a.persist(ctx, next); err != nil {
		a.mu.Unlock()
		return time.Time{}, err
	}
	a.state = next
	nc, _ := compile(next)
	a.publish(nc)
	a.mu.Unlock()
	a.afterChange(context.WithoutCancel(ctx), "access.set", v, true, "allowlist", "A new panel allowlist admits addresses the previous one did not. It is on trial and reverts unless it is confirmed.")
	return next.Deadline, nil
}

// Confirm makes the pending list the active one. The requester must be allowed by it.
// The verdict (the pending list against the active one) goes into the audit row; the
// alert, if any, was raised when the list was proposed.
func (a *Access) Confirm(ctx context.Context, requester netip.Addr, seen ...string) ([]AccessEntry, error) {
	if !requester.IsValid() {
		return nil, ErrPeerUnknown
	}
	a.mu.Lock()
	if len(a.state.Pending) == 0 || !a.now().Before(a.state.Deadline) {
		a.mu.Unlock()
		return nil, ErrNoPending
	}
	if len(seen) > 0 && !sameRanges(a.state.Pending, seen) {
		a.mu.Unlock()
		return nil, ErrPendingChanged
	}
	c, err := compile(AccessState{Active: a.state.Pending})
	if err != nil {
		a.mu.Unlock()
		return nil, err
	}
	if !requester.IsLoopback() && !contains(c.active, requester) {
		a.mu.Unlock()
		return nil, ErrConfirmNotAllowed
	}
	stored := a.storedLocked()
	next := AccessState{Active: a.state.Pending}
	v := Classify(stored, settingsOf(next, false, stored.HooksStrict, a.now()))
	if err := a.persist(ctx, next); err != nil {
		a.mu.Unlock()
		return nil, err
	}
	a.state = next
	a.publish(c)
	a.mu.Unlock()
	a.afterChange(context.WithoutCancel(ctx), "access.confirm", v, true, "", "") // no alert: it was raised at access.set
	return append([]AccessEntry(nil), next.Active...), nil
}

// sameRanges reports whether the entries are the ranges named.
func sameRanges(entries []AccessEntry, cidrs []string) bool {
	have := make([]string, len(entries))
	for i, e := range entries {
		have[i] = e.CIDR
	}
	want := slices.Clone(cidrs)
	slices.Sort(have)
	slices.Sort(want)
	return slices.Equal(slices.Compact(have), slices.Compact(want))
}

// Disable turns the allowlist off at once (removing a restriction cannot lock anyone
// out). It weakens whenever something was enforced, and is always announced loudly,
// whoever does it and however fresh their code (E5).
func (a *Access) Disable(ctx context.Context) (int, error) {
	a.mu.Lock()
	n := len(a.state.Active)
	stored := a.storedLocked()
	proposed := stored
	proposed.Allowlist = AllowlistState{}
	v := Classify(stored, proposed)
	next := AccessState{Active: []AccessEntry{}}
	if err := a.persist(ctx, next); err != nil {
		a.mu.Unlock()
		return 0, err
	}
	a.state = next
	a.publish(nil)
	a.mu.Unlock()
	a.afterChange(context.WithoutCancel(ctx), "access.disable", v, false, "allowlist", "The panel allowlist was turned off: every address can reach the sign-in page.")
	return n, nil
}

// WouldAllow reports whether addr is allowed by the active list and by the pending one
// (true when a list is empty: nothing restricts).
func (a *Access) WouldAllow(addr netip.Addr) (active, pending bool) {
	st := a.State()
	ca, _ := compile(AccessState{Active: st.Active})
	cp, _ := compile(AccessState{Active: st.Pending})
	active = ca == nil || len(ca.active) == 0 || (addr.IsValid() && (addr.IsLoopback() || contains(ca.active, addr)))
	pending = cp == nil || len(cp.active) == 0 || (addr.IsValid() && (addr.IsLoopback() || contains(cp.active, addr)))
	return active, pending
}
