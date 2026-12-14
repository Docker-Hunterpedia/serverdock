package shield

import (
	"context"
	"io/fs"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

func TestEpisodeOpensOnceClosesAfterHysteresis(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	var heard []Transition
	r.eps.notify = func(_ context.Context, tr Transition) { heard = append(heard, tr) }
	for range 5 {
		r.eps.Observe(ctx, SourceHostCheck, "updates", "System updates: warning", true)
		r.clk.add(time.Minute)
	}
	if len(heard) != 1 || !heard[0].Opened {
		t.Fatalf("opened %d times: %+v", len(heard), heard)
	}
	// Good for less than an hour, then bad again: still the same episode.
	r.eps.Observe(ctx, SourceHostCheck, "updates", "", false)
	r.clk.add(59 * time.Minute)
	r.eps.Observe(ctx, SourceHostCheck, "updates", "", false)
	r.eps.Observe(ctx, SourceHostCheck, "updates", "System updates: warning", true)
	if len(heard) != 1 || len(r.eps.Open()) != 1 {
		t.Fatalf("a short good stretch closed it: %+v", heard)
	}
	// A full hour of good closes it, once.
	r.eps.Observe(ctx, SourceHostCheck, "updates", "", false)
	r.clk.add(EpisodeQuiet)
	r.eps.Observe(ctx, SourceHostCheck, "updates", "", false)
	r.eps.Observe(ctx, SourceHostCheck, "updates", "", false)
	if len(heard) != 2 || heard[1].Opened || len(r.eps.Open()) != 0 {
		t.Fatalf("closing: %+v", heard)
	}
	// The open set is stored only on transitions, and survives a restart.
	r.eps.Observe(ctx, SourceHostCheck, "open-ports", "Open ports: warning", true)
	r.reboot(t)
	if open := r.eps.Open(); len(open) != 1 || open[0].Key != "open-ports" {
		t.Fatalf("after restart: %+v", open)
	}
	if n := countAction(r.aud.actions(), "shield.alert_opened"); n != 2 {
		t.Fatalf("audit opened rows: %d", n)
	}
}

func TestSignInSurgeEpisode(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	d := Deps{Episodes: r.eps, Surge: &Surge{}, Now: r.clk.now}
	for range SurgeThreshold - 1 {
		d.SignInFailed(ctx)
	}
	if len(r.eps.Open()) != 0 {
		t.Fatal("opened below the threshold")
	}
	d.SignInFailed(ctx)
	if open := r.eps.Open(); len(open) != 1 || open[0].Source != SourceSignInSurge {
		t.Fatalf("not opened at the threshold: %+v", open)
	}
	// The window slides: ten minutes later the count is back to zero, and an hour of
	// good (seen when somebody looks) closes it.
	r.clk.add(SurgeWindow)
	if n := d.Surge.Count(r.clk.now()); n != 0 {
		t.Fatalf("count after the window: %d", n)
	}
	status(ctx, d)
	r.clk.add(EpisodeQuiet)
	status(ctx, d)
	if len(r.eps.Open()) != 0 {
		t.Fatalf("not closed: %+v", r.eps.Open())
	}
	// Failures spread thinly never add up to a surge.
	for range 200 {
		d.SignInFailed(ctx)
		r.clk.add(15 * time.Second)
	}
	if len(r.eps.Open()) != 0 {
		t.Fatal("a slow trickle opened a surge")
	}
}

func TestSurgeRingIsLazy(t *testing.T) {
	s := &Surge{}
	t0 := time.Unix(1_800_000_000, 0)
	for i := range 10 {
		s.Add(t0.Add(time.Duration(i) * time.Minute))
	}
	if n := s.Count(t0.Add(9 * time.Minute)); n != 10 {
		t.Fatalf("got %d", n)
	}
	if n := s.Count(t0.Add(10 * time.Minute)); n != 9 {
		t.Fatalf("the oldest minute did not drop: %d", n)
	}
	if n := s.Count(t0.Add(time.Hour)); n != 0 {
		t.Fatalf("got %d", n)
	}
}

func TestAlertFieldsEscapedAndCapped(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	title := "evil\x1b[31m<script>" + strings.Repeat("é", 400) + "‮"
	r.eps.Event(ctx, SourceAllowlistReset, strings.Repeat("k", 300)+"\n", title)
	ep := r.eps.Open()[0]
	if strings.ContainsAny(ep.Title, "\x1b\n‮") || strings.ContainsAny(ep.Key, "\n") {
		t.Fatalf("control characters kept: %q / %q", ep.Title, ep.Key)
	}
	if utf8.RuneCountInString(ep.Title) > maxTitleRunes+1 || utf8.RuneCountInString(ep.Key) > 65 {
		t.Fatalf("not capped: %d / %d", utf8.RuneCountInString(ep.Title), utf8.RuneCountInString(ep.Key))
	}
	// The set is bounded.
	for i := range maxEpisodes + 10 {
		r.eps.Event(ctx, SourceHostCheck, string(rune('a'+i%26))+strings.Repeat("x", i), "t")
	}
	if n := len(r.eps.Open()); n > maxEpisodes {
		t.Fatalf("%d open episodes", n)
	}
}

func TestNoNewTimer(t *testing.T) {
	// Episodes, the surge ring and the host checks all advance when touched; none of
	// them holds a timer, a ticker or a goroutine (checked by TestNoTimer for the
	// goroutines). Here: a status read long after the last event still closes the
	// event episode, which proves the quiet hour is measured lazily.
	r := newRig(t)
	ctx := context.Background()
	r.eps.Event(ctx, SourceAllowlistReverted, "", "reverted")
	r.clk.add(3 * time.Hour)
	status(ctx, Deps{Episodes: r.eps, Now: r.clk.now})
	if len(r.eps.Open()) != 0 {
		t.Fatal("the quiet hour is not checked on read")
	}
}

// emptyFS answers "not found" for everything.
type emptyFS struct{}

func (emptyFS) ReadFile(string, int) ([]byte, error)         { return nil, fs.ErrNotExist }
func (emptyFS) ReadFileNoFollow(string, int) ([]byte, error) { return nil, fs.ErrNotExist }
func (emptyFS) ReadTailNoFollow(string, int) ([]byte, error) { return nil, fs.ErrNotExist }
func (emptyFS) HashFile(string, int64) (string, error)       { return "", fs.ErrNotExist }
func (emptyFS) Lstat(string) (checks.FileInfo, error)        { return checks.FileInfo{}, fs.ErrNotExist }
func (emptyFS) ReadDir(string) ([]string, error)             { return nil, fs.ErrNotExist }
func (emptyFS) Readlink(string) (string, error)              { return "", fs.ErrNotExist }
func (emptyFS) EvalSymlinks(string) (string, error)          { return "", fs.ErrNotExist }
func (emptyFS) FreeSpace(string) (uint64, uint64, error)     { return 0, 0, fs.ErrNotExist }
func (emptyFS) DiskSize(string) (uint64, uint64, error)      { return 0, 0, fs.ErrNotExist }

// shield.status says per open alert whether it needs action: a quiet one and a handled
// one (a trial that reverted by itself) do not; everything else does. It also says
// whether any channel would carry an alert, and that app protection is not available.
func TestStatusUrgencyAndDelivery(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	d := Deps{Episodes: r.eps, Access: r.acc, Surge: &Surge{}, Now: r.clk.now}
	for range SurgeThreshold {
		d.SignInFailed(ctx)
	}
	r.eps.Event(ctx, SourceAllowlistReverted, "", "reverted")
	r.eps.Event(ctx, SourceAllowlistReset, "", "reset")
	out := status(ctx, d)
	if out.AlertsDelivered || out.AppProtection != "not_available" {
		t.Fatalf("%+v", out)
	}
	got := map[string]StatusAlert{}
	for _, a := range out.Alerts {
		got[a.Source] = a
	}
	if a := got[SourceSignInSurge]; a.NeedsAction || a.Handled {
		t.Errorf("surge: %+v", a)
	}
	if a := got[SourceAllowlistReverted]; a.NeedsAction || !a.Handled {
		t.Errorf("reverted: %+v", a)
	}
	if a := got[SourceAllowlistReset]; !a.NeedsAction || a.Handled {
		t.Errorf("reset: %+v", a)
	}
	d.AlertsDelivered = func(context.Context) bool { return true }
	if !status(ctx, d).AlertsDelivered {
		t.Error("alerts_delivered did not follow the hook")
	}
}
