package shield

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
)

func pfx(ss ...string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(ss))
	for _, s := range ss {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

func active(ss ...string) Settings {
	if len(ss) == 0 {
		return Settings{}
	}
	return Settings{Allowlist: AllowlistState{Mode: AllowActive, Active: pfx(ss...)}}
}

func trial(act []string, pending ...string) Settings {
	return Settings{Allowlist: AllowlistState{Mode: AllowTrial, Active: pfx(act...), Pending: pfx(pending...), Deadline: time.Unix(1_000_000, 0)}}
}

func unreadable() Settings { return Settings{Allowlist: AllowlistState{Mode: AllowUnreadable}} }

func wantVerdict(t *testing.T, name string, got Verdict, weakens, tightens bool, reason string) {
	t.Helper()
	if got.Weakens != weakens || got.Tightens != tightens {
		t.Fatalf("%s: got %+v, want weakens=%v tightens=%v", name, got, weakens, tightens)
	}
	if reason != "" && !slices.Contains(got.Reasons, reason) {
		t.Fatalf("%s: reasons %v lack %q", name, got.Reasons, reason)
	}
	if !weakens && len(got.Reasons) != 0 {
		t.Fatalf("%s: reasons %v on a change that does not weaken", name, got.Reasons)
	}
}

func TestAllowlistOffToListTightens(t *testing.T) {
	wantVerdict(t, "off to trial", Classify(Settings{}, trial(nil, "203.0.113.0/24")), false, true, "")
	wantVerdict(t, "off to active", Classify(Settings{}, active("203.0.113.0/24")), false, true, "")
}

func TestListToOffWeakens(t *testing.T) {
	wantVerdict(t, "active to off", Classify(active("203.0.113.0/24"), Settings{}), true, false, ReasonAllowlistOff)
	// A trial over an empty active list is enforced now, so turning off weakens.
	wantVerdict(t, "trial to off", Classify(trial(nil, "203.0.113.0/24"), Settings{}), true, false, ReasonAllowlistOff)
	wantVerdict(t, "off to off", Classify(Settings{}, Settings{}), false, false, "")
}

func TestWiderListWeakens(t *testing.T) {
	wantVerdict(t, "added entry", Classify(active("10.0.0.0/8"), trial([]string{"10.0.0.0/8"}, "10.0.0.0/8", "192.168.0.0/16")), true, false, ReasonAllowlistWidened)
	wantVerdict(t, "bigger prefix", Classify(active("10.1.0.0/16"), trial([]string{"10.1.0.0/16"}, "10.0.0.0/8")), true, false, ReasonUnknown)
	wantVerdict(t, "other family", Classify(active("10.0.0.0/8"), trial([]string{"10.0.0.0/8"}, "2001:db8::/32")), true, false, ReasonAllowlistWidened)
}

func TestNarrowerListTightens(t *testing.T) {
	wantVerdict(t, "smaller", Classify(active("10.0.0.0/8", "192.168.0.0/16"), trial([]string{"10.0.0.0/8", "192.168.0.0/16"}, "10.0.0.0/8")), false, true, "")
	wantVerdict(t, "inside one", Classify(active("10.0.0.0/8"), trial([]string{"10.0.0.0/8"}, "10.1.2.0/24")), false, true, "")
}

// A prefix covered only by the union of several entries cannot be proved covered, so it
// weakens as "unknown" (E2, E4).
func TestUnionCoverIsUnknownSoWeakens(t *testing.T) {
	stored := active("10.0.0.0/9", "10.128.0.0/9")
	v := Classify(stored, trial([]string{"10.0.0.0/9", "10.128.0.0/9"}, "10.0.0.0/8"))
	wantVerdict(t, "union", v, true, false, ReasonUnknown)
}

func TestMappedAndUnmaskedPrefixesNormalised(t *testing.T) {
	mapped := netip.MustParsePrefix("::ffff:10.1.2.3/104") // IPv4-mapped /8 with host bits set
	stored := active("10.0.0.0/8")
	prop := trial([]string{"10.0.0.0/8"})
	prop.Allowlist.Pending = []netip.Prefix{mapped}
	wantVerdict(t, "mapped equals plain", Classify(stored, prop), false, false, "")
	unmasked := trial([]string{"10.0.0.0/8"})
	unmasked.Allowlist.Pending = []netip.Prefix{netip.MustParsePrefix("10.9.9.9/8")}
	wantVerdict(t, "unmasked equals masked", Classify(stored, unmasked), false, false, "")
	// A prefix that is not valid is a value the classifier cannot compare.
	bad := trial([]string{"10.0.0.0/8"})
	bad.Allowlist.Pending = []netip.Prefix{{}}
	wantVerdict(t, "invalid", Classify(stored, bad), true, false, ReasonUnknown)
}

func TestLabelOnlyChangeIsSame(t *testing.T) {
	a := AccessState{Active: []AccessEntry{{CIDR: "203.0.113.0/24", Label: "office"}}}
	b := AccessState{Active: []AccessEntry{{CIDR: "203.0.113.0/24", Label: "home", CreatedAt: time.Now()}}, Pending: []AccessEntry{{CIDR: "203.0.113.0/24", Label: "x"}}, Deadline: time.Unix(5000, 0)}
	now := time.Unix(1000, 0)
	wantVerdict(t, "labels", Classify(settingsOf(a, false, false, now), settingsOf(b, false, false, now)), false, false, "")
}

func TestOrderIgnored(t *testing.T) {
	wantVerdict(t, "order", Classify(active("10.0.0.0/8", "192.168.0.0/16"), trial([]string{"10.0.0.0/8", "192.168.0.0/16"}, "192.168.0.0/16", "10.0.0.0/8")), false, false, "")
}

// A list is compared with the ACTIVE list, whatever trial is pending (E4).
func TestSetComparesAgainstActive(t *testing.T) {
	stored := trial([]string{"10.0.0.0/8"}, "10.0.0.0/8", "172.16.0.0/12") // a wider trial is pending
	// The new trial is back to the active list: it admits nothing the active list did not.
	wantVerdict(t, "back to active", Classify(stored, trial([]string{"10.0.0.0/8"}, "10.0.0.0/8")), false, false, "")
	// A new trial still wider than the active list weakens, whatever the pending one was.
	wantVerdict(t, "still wider", Classify(stored, trial([]string{"10.0.0.0/8"}, "172.16.0.0/12")), true, false, ReasonAllowlistWidened)
	// Confirm: the pending list becomes the active one; compared with the old active list.
	wantVerdict(t, "confirm wider", Classify(stored, active("10.0.0.0/8", "172.16.0.0/12")), true, false, ReasonAllowlistWidened)
}

func TestLeavingUnreadableWeakens(t *testing.T) {
	wantVerdict(t, "to off", Classify(unreadable(), Settings{}), true, false, ReasonLeaveUnreadable)
	wantVerdict(t, "to list", Classify(unreadable(), trial(nil, "203.0.113.0/24")), true, false, ReasonLeaveUnreadable)
	wantVerdict(t, "stays", Classify(unreadable(), unreadable()), false, false, "")
	wantVerdict(t, "into unreadable", Classify(active("10.0.0.0/8"), unreadable()), false, true, "")
}

func TestHooksStrictOffWeakens(t *testing.T) {
	wantVerdict(t, "off", Classify(Settings{HooksStrict: true}, Settings{}), true, false, ReasonHooksSignatureOnly)
	wantVerdict(t, "on", Classify(Settings{}, Settings{HooksStrict: true}), false, true, "")
	wantVerdict(t, "same", Classify(Settings{HooksStrict: true}, Settings{HooksStrict: true}), false, false, "")
}

func ch(name string, enabled bool, target string) DeliveryChannel {
	return DeliveryChannel{Name: name, Kind: "webhook", Enabled: enabled, Target: target}
}

func TestDeliveryRules(t *testing.T) {
	base := Settings{Delivery: DeliveryState{Channels: []DeliveryChannel{ch("ops", true, "h1")}, DigestOn: true}}
	with := func(f func(d *DeliveryState)) Settings {
		s := base
		s.Delivery.Channels = slices.Clone(base.Delivery.Channels)
		f(&s.Delivery)
		return s
	}
	wantVerdict(t, "removed", Classify(base, with(func(d *DeliveryState) { d.Channels = nil })), true, false, ReasonChannelRemoved)
	wantVerdict(t, "disabled", Classify(base, with(func(d *DeliveryState) { d.Channels[0].Enabled = false })), true, false, ReasonChannelDisabled)
	wantVerdict(t, "retargeted", Classify(base, with(func(d *DeliveryState) { d.Channels[0].Target = "h2" })), true, false, ReasonChannelRetargeted)
	wantVerdict(t, "digest off", Classify(base, with(func(d *DeliveryState) { d.DigestOn = false })), true, false, ReasonDigestOff)
	wantVerdict(t, "added", Classify(base, with(func(d *DeliveryState) { d.Channels = append(d.Channels, ch("tg", true, "c")) })), false, true, "")
	wantVerdict(t, "digest on", Classify(with(func(d *DeliveryState) { d.DigestOn = false }), base), false, true, "")
	wantVerdict(t, "same", Classify(base, base), false, false, "")
	// A channel that was off delivered nothing: removing it loosens nothing.
	off := with(func(d *DeliveryState) { d.Channels[0].Enabled = false })
	wantVerdict(t, "remove a disabled one", Classify(off, with(func(d *DeliveryState) { d.Channels = nil; d.Channels = slices.Clone(d.Channels) })), false, false, "")
}

func TestEveryFieldHasARule(t *testing.T) {
	ty := reflect.TypeFor[Settings]()
	for i := 0; i < ty.NumField(); i++ {
		if r, ok := rules[ty.Field(i).Name]; !ok || r == nil {
			t.Errorf("Settings.%s has no classification rule: a field without one weakens", ty.Field(i).Name)
		}
	}
	if len(rules) != ty.NumField() {
		t.Errorf("rules has %d entries for %d fields", len(rules), ty.NumField())
	}
}

// A field without a rule weakens, with the reason "unknown", even when it is unchanged.
func TestUnknownFieldWeakensAtRunTime(t *testing.T) {
	cut := map[string]rule{}
	for k, v := range rules {
		cut[k] = v
	}
	delete(cut, "HooksStrict")
	v := classifyWith(cut, Settings{}, Settings{})
	wantVerdict(t, "no rule", v, true, false, ReasonUnknown)
	if v := classifyWith(rules, Settings{}, Settings{}); v.Weakens {
		t.Fatalf("a full table, no change: %+v", v)
	}
}

// One mutation per field, in its weakening direction and in its tightening direction.
// The test fails when a field is added to Settings without a case here.
func TestMutationPerField(t *testing.T) {
	type mutation struct {
		weaker, tighter func() (stored, proposed Settings)
	}
	cases := map[string]mutation{
		"Allowlist": {
			weaker:  func() (Settings, Settings) { return active("10.0.0.0/8"), Settings{} },
			tighter: func() (Settings, Settings) { return Settings{}, active("10.0.0.0/8") },
		},
		"HooksStrict": {
			weaker:  func() (Settings, Settings) { return Settings{HooksStrict: true}, Settings{} },
			tighter: func() (Settings, Settings) { return Settings{}, Settings{HooksStrict: true} },
		},
		"Delivery": {
			weaker: func() (Settings, Settings) {
				return Settings{Delivery: DeliveryState{DigestOn: true}}, Settings{}
			},
			tighter: func() (Settings, Settings) {
				return Settings{}, Settings{Delivery: DeliveryState{DigestOn: true}}
			},
		},
		"Guard": {
			weaker: func() (Settings, Settings) {
				return Settings{Guard: GuardView{Policy: &edgepolicy.Policy{CloudflareOnly: true}}}, Settings{}
			},
			tighter: func() (Settings, Settings) {
				return Settings{}, Settings{Guard: GuardView{Policy: &edgepolicy.Policy{CloudflareOnly: true}}}
			},
		},
	}
	ty := reflect.TypeFor[Settings]()
	for i := 0; i < ty.NumField(); i++ {
		name := ty.Field(i).Name
		m, ok := cases[name]
		if !ok {
			t.Errorf("Settings.%s has no mutation case in TestMutationPerField", name)
			continue
		}
		s, p := m.weaker()
		if v := Classify(s, p); !v.Weakens {
			t.Errorf("%s: its weakening move did not weaken: %+v", name, v)
		}
		s, p = m.tighter()
		if v := Classify(s, p); v.Weakens || !v.Tightens {
			t.Errorf("%s: its tightening move: %+v", name, v)
		}
	}
	if len(cases) != ty.NumField() {
		t.Errorf("%d cases for %d fields", len(cases), ty.NumField())
	}
}

// ---- inside the writes ----

func (r *rig) verdictRows(t *testing.T) []map[string]any {
	t.Helper()
	r.aud.mu.Lock()
	defer r.aud.mu.Unlock()
	var out []map[string]any
	for _, e := range r.aud.rows {
		if e.Action == "shield.classified" && e.Phase == audit.PhaseIntent {
			var m map[string]any
			if err := json.Unmarshal([]byte(e.ArgsJSON), &m); err != nil {
				t.Fatal(err)
			}
			out = append(out, m)
		}
	}
	return out
}

func TestWeakeningAuditCarriesReasons(t *testing.T) {
	r := newRig(t)
	r.enable(t, "203.0.113.7", "203.0.113.0/24")
	ctx := context.Background()
	if _, err := r.acc.Propose(ctx, entries(t, r.clk.now(), "203.0.113.0/24", "198.51.100.0/24"), netip.MustParseAddr("203.0.113.7")); err != nil {
		t.Fatal(err)
	}
	rows := r.verdictRows(t)
	last := rows[len(rows)-1]
	if last["op"] != "access.set" || last["weakens"] != true || !reflect.DeepEqual(last["reasons"], []any{ReasonAllowlistWidened}) {
		t.Fatalf("audit row: %v", last)
	}
	// The enabling Propose and Confirm tightened or kept: weakens false, reasons empty.
	if rows[0]["weakens"] != false || len(rows[0]["reasons"].([]any)) != 0 {
		t.Fatalf("first row: %v", rows[0])
	}
}

func TestDisableAlwaysLoud(t *testing.T) {
	r := newRig(t)
	r.enable(t, "203.0.113.7", "203.0.113.0/24")
	if _, err := r.acc.Disable(context.Background()); err != nil {
		t.Fatal(err)
	}
	ep := openEpisode(t, r, SourceProtectionWeakened, "allowlist")
	if ep.Quiet {
		t.Fatalf("turning the allowlist off must be loud: %+v", ep)
	}
	// Turning off what is already off weakens nothing, and says nothing more.
	n := countAction(r.aud.actions(), "shield.alert_opened")
	if _, err := r.acc.Disable(context.Background()); err != nil {
		t.Fatal(err)
	}
	if countAction(r.aud.actions(), "shield.alert_opened") != n {
		t.Fatal("a no-op disable raised an alert")
	}
}

func TestHooksOffAlwaysLoud(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if err := r.acc.SetHooksStrict(ctx, true); err != nil {
		t.Fatal(err)
	}
	if len(r.eps.Open()) != 0 {
		t.Fatalf("turning it on alerted: %+v", r.eps.Open())
	}
	if err := r.acc.SetHooksStrict(ctx, false); err != nil {
		t.Fatal(err)
	}
	if ep := openEpisode(t, r, SourceProtectionWeakened, "hooks_strict"); ep.Quiet {
		t.Fatalf("turning it off must be loud: %+v", ep)
	}
}

func TestWiderTrialIsQuiet(t *testing.T) {
	r := newRig(t)
	r.enable(t, "203.0.113.7", "203.0.113.0/24")
	if _, err := r.acc.Propose(context.Background(), entries(t, r.clk.now(), "203.0.113.0/24", "198.51.100.0/24"), netip.MustParseAddr("203.0.113.7")); err != nil {
		t.Fatal(err)
	}
	if ep := openEpisode(t, r, SourceProtectionWeakened, "allowlist"); !ep.Quiet {
		t.Fatalf("a wider trial from a fresh-code session is quiet: %+v", ep)
	}
}

func TestConsoleResetLoud(t *testing.T) {
	r := newRig(t)
	r.enable(t, "203.0.113.7", "203.0.113.0/24")
	if err := r.acc.Reset(context.Background(), "console"); err != nil {
		t.Fatal(err)
	}
	if ep := openEpisode(t, r, SourceAllowlistReset, ""); ep.Quiet {
		t.Fatalf("a console reset must be loud: %+v", ep)
	}
	found := false
	r.aud.mu.Lock()
	for _, e := range r.aud.rows {
		if e.Action == "access.reset" && e.Phase == audit.PhaseIntent && strings.Contains(e.ArgsJSON, `"weakens":true`) && strings.Contains(e.ArgsJSON, ReasonAllowlistOff) {
			found = true
		}
	}
	r.aud.mu.Unlock()
	if !found {
		t.Fatal("the reset's audit row lacks its verdict")
	}
}

func openEpisode(t *testing.T, r *rig, source, key string) Episode {
	t.Helper()
	for _, e := range r.eps.Open() {
		if e.Source == source && e.Key == key {
			return e
		}
	}
	t.Fatalf("no open %s/%s episode: %+v", source, key, r.eps.Open())
	return Episode{}
}

func TestQuietEpisodeEscalatesOnLoudEvent(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	var heard []Transition
	r.eps.notify = func(_ context.Context, tr Transition) { heard = append(heard, tr) }
	r.eps.EventQuiet(ctx, SourceProtectionWeakened, "allowlist", "wider list")
	r.eps.EventQuiet(ctx, SourceProtectionWeakened, "allowlist", "wider list again")
	if len(heard) != 1 || !heard[0].Opened || !heard[0].Episode.Quiet {
		t.Fatalf("quiet open: %+v", heard)
	}
	r.eps.Event(ctx, SourceProtectionWeakened, "allowlist", "The panel allowlist was turned off")
	if len(heard) != 2 || !heard[1].Escalated || heard[1].Opened || heard[1].Episode.Quiet || heard[1].Episode.Title != "The panel allowlist was turned off" {
		t.Fatalf("escalation: %+v", heard)
	}
	// Loud now: another loud event is the same episode and is not announced again.
	r.eps.Event(ctx, SourceProtectionWeakened, "allowlist", "again")
	if len(heard) != 2 {
		t.Fatalf("a second loud event announced again: %d", len(heard))
	}
	if countAction(r.aud.actions(), "shield.alert_escalated") != 1 {
		t.Fatalf("audit: %v", r.aud.actions())
	}
	// The quiet flag survives a restart; a loud one stays loud.
	r.eps.EventQuiet(ctx, SourceSignInSurge, "", "surge")
	r.reboot(t)
	for _, e := range r.eps.Open() {
		if e.Source == SourceSignInSurge && !e.Quiet || e.Source == SourceProtectionWeakened && e.Quiet {
			t.Fatalf("after restart: %+v", e)
		}
	}
}

func TestEpisodeWithoutFieldIsLoud(t *testing.T) {
	r := newRig(t)
	const old = `[{"source":"host_check","key":"ssh","title":"SSH","opened_at":"2026-12-10T09:00:00Z","last_bad":"2026-12-10T09:00:00Z"}]`
	if _, err := r.st.W.Exec(`INSERT INTO meta(key, value) VALUES (?, ?)`, MetaEpisodes, old); err != nil {
		t.Fatal(err)
	}
	r.reboot(t)
	open := r.eps.Open()
	if len(open) != 1 || open[0].Quiet {
		t.Fatalf("an episode stored without the field must be loud: %+v", open)
	}
}

// Two writes race: each verdict must match the state it replaced. Propose first, then
// Disable: the Propose widened (weakens) and the end state is off. Disable first, then
// Propose: the Propose went from off to a list (tightens) and the trial stands. Under
// -race, over many rounds.
func TestConcurrentWritesClassifiedAgainstStoredState(t *testing.T) {
	for round := range 25 {
		r := newRig(t)
		r.enable(t, "203.0.113.7", "203.0.113.0/24")
		wider := entries(t, r.clk.now(), "203.0.113.0/24", "198.51.100.0/24")
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			if _, err := r.acc.Propose(context.Background(), wider, netip.MustParseAddr("203.0.113.7")); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := r.acc.Disable(context.Background()); err != nil {
				t.Error(err)
			}
		}()
		wg.Wait()
		var widerRow, dis map[string]any
		for _, row := range r.verdictRows(t) {
			switch row["op"] {
			case "access.set":
				widerRow = row // the last one: the rig's own enabling Propose came first
			case "access.disable":
				dis = row
			}
		}
		st := r.acc.State()
		proposeFirst := len(st.Pending) == 0 && len(st.Active) == 0 // the Disable ran last and cleared the trial
		if dis["weakens"] != true {
			t.Fatalf("round %d: disable did not weaken: %v", round, dis)
		}
		if proposeFirst && widerRow["weakens"] != true {
			t.Fatalf("round %d: propose ran first but its verdict was %v", round, widerRow)
		}
		if !proposeFirst && widerRow["weakens"] != false {
			t.Fatalf("round %d: disable ran first but the propose verdict was %v", round, widerRow)
		}
	}
}

// Every change to the panel allowlist keeps step-up, whatever the verdict (E3): even a
// tightening list is refused without a fresh two-factor code.
type denySink struct{ recAudit }

func (*denySink) Denied(context.Context, audit.Entry) (bool, error) { return true, nil }

func TestAllowlistChangesAlwaysStepUp(t *testing.T) {
	r := newRig(t)
	reg := actions.New(&denySink{}, nil)
	Register(reg, Deps{Access: r.acc, Episodes: r.eps, Now: r.clk.now})
	for _, name := range []string{"access.set", "access.confirm", "access.disable", "access.set_hooks"} {
		info, ok := reg.Lookup(name)
		if !ok || !info.Sensitive || !info.SessionOnly {
			t.Errorf("%s: sensitive=%v session-only=%v", name, info.Sensitive, info.SessionOnly)
		}
	}
	stale := actions.UserSessionActor("u1", "s1", actions.RoleAdmin, actions.ScopeAdmin, r.clk.now().Add(-time.Hour)).WithPeer(netip.MustParseAddr("203.0.113.7"))
	_, err := reg.Invoke(context.Background(), stale, "access.set", json.RawMessage(`{"entries":[{"cidr":"203.0.113.7"}]}`), actions.Options{})
	var de *actions.DeniedError
	if err == nil || !errors.As(err, &de) || de.Code != "mfa_required" {
		t.Fatalf("a tightening list without a fresh code: %v", err)
	}
	if len(r.acc.State().Pending) != 0 {
		t.Fatal("the refused write changed the state")
	}
}

// Plan 0038 C: a channel that no longer receives all it received weakens delivery.
func TestClassifyChannelProjects(t *testing.T) {
	ch := func(enabled bool, p ...int64) Settings {
		return Settings{Delivery: DeliveryState{DigestOn: true, Channels: []DeliveryChannel{{Name: "a", Kind: "slack", Enabled: enabled, Target: "t", Projects: p}}}}
	}
	for _, c := range []struct {
		name              string
		was, next         Settings
		weakens, tightens bool
	}{
		{"everything to one", ch(true), ch(true, 1), true, false},
		{"one fewer", ch(true, 1, 2), ch(true, 1), true, false},
		{"swapped", ch(true, 1), ch(true, 2), true, true},
		{"one more", ch(true, 1), ch(true, 1, 2), false, true},
		{"to everything", ch(true, 1), ch(true), false, true},
		{"same", ch(true, 1, 2), ch(true, 2, 1), false, false},
		{"was off", ch(false), ch(false, 1), false, false},
	} {
		v := Classify(c.was, c.next)
		if v.Weakens != c.weakens || v.Tightens != c.tightens || (c.weakens && !slices.Contains(v.Reasons, ReasonChannelNarrowed)) {
			t.Errorf("%s: %+v", c.name, v)
		}
	}
}

// Plan 0047 F1: the only channel narrowed to one app is a weakening, an app taken from its
// list too; a list that names nothing any more is still a limited one.
func TestNarrowingAChannelsApps(t *testing.T) {
	ch := func(c DeliveryChannel) Settings {
		c.Name, c.Kind, c.Enabled, c.Target = "tg", "telegram", true, "t"
		return Settings{Delivery: DeliveryState{DigestOn: true, Channels: []DeliveryChannel{c}}}
	}
	all := DeliveryChannel{}
	one := DeliveryChannel{Services: []int64{1}, Limited: true}
	two := DeliveryChannel{Services: []int64{1, 2}, Limited: true}
	emptied := DeliveryChannel{Limited: true}
	for _, c := range []struct {
		name              string
		was, next         DeliveryChannel
		weakens, tightens bool
	}{
		{"everything to one app", all, one, true, false},
		{"one app fewer", two, one, true, false},
		{"one app more", one, two, false, true},
		{"one app to everything", one, all, false, true},
		{"everything to an emptied list", all, emptied, true, false},
		{"an emptied list to an app", emptied, one, false, true},
		{"an emptied list to everything", emptied, all, false, true},
		{"a project swapped for one of its apps", DeliveryChannel{Projects: []int64{1}, Limited: true}, one, true, true},
	} {
		v := Classify(ch(c.was), ch(c.next))
		if v.Weakens != c.weakens || v.Tightens != c.tightens || (c.weakens && !slices.Contains(v.Reasons, ReasonChannelNarrowed)) {
			t.Errorf("%s: %+v", c.name, v)
		}
	}
}
