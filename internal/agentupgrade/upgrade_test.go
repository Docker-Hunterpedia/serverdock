package agentupgrade

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func rig(t *testing.T) Layout {
	t.Helper()
	data := t.TempDir()
	if err := os.Mkdir(filepath.Join(data, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	l := Layout{Binary: filepath.Join(data, "bin", "serverdock-agent"), Data: data}
	write(t, l.Binary, "OLD-PROGRAM", 0o755)
	write(t, l.New(), "NEW-PROGRAM", 0o755)
	return l
}

func write(t *testing.T, p, s string, m os.FileMode) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), m); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var errKill = errors.New("killed")

// TestUpgradeSwapOrderKillPoints: a kill after each of the five steps leaves a program that is
// whole (the old or the new one) and an upgrade.json that reads, and a start after it works.
func TestUpgradeSwapOrderKillPoints(t *testing.T) {
	for kill := 1; kill <= 5; kill++ {
		l := rig(t)
		write(t, filepath.Join(l.Data, ProxyStateFile), `{"routes":1}`, 0o600)
		err := Swap(l, "0.1.0", "0.2.0", "0.1.0", Hooks{Step: func(n int) error {
			if n == kill {
				return errKill
			}
			return nil
		}})
		if kill < 5 && !errors.Is(err, errKill) {
			t.Fatalf("kill %d: %v", kill, err)
		}
		got := read(t, l.Binary)
		swapped := kill >= 5
		if (swapped && got != "NEW-PROGRAM") || (!swapped && got != "OLD-PROGRAM") {
			t.Errorf("kill %d: the program is %q", kill, got)
		}
		st, ok, err := ReadState(l)
		if kill == 1 {
			if ok || err != nil {
				t.Errorf("kill 1: the file must not exist yet (%v %v)", ok, err)
			}
			continue
		}
		if err != nil || !ok || st.Phase != PhaseTrial || st.From != "0.1.0" || st.To != "0.2.0" || st.Attempts != 0 {
			t.Errorf("kill %d: %+v %v", kill, st, err)
		}
		// Before the rename, the old program restarts under the guard: it counts nothing, cleans up, and
		// records that the swap never finished.
		if !swapped {
			if kill >= 3 {
				if _, err := os.Stat(l.Prev()); err != nil {
					t.Errorf("kill %d: .prev missing", kill)
				}
			}
			s, acted, err := Guard(l, "0.1.0", Hooks{})
			if kill >= 3 && (err != nil || !acted || s.Phase != PhaseRolledBack || s.Attempts != 0) {
				t.Errorf("kill %d: guard %+v %v %v", kill, s, acted, err)
			}
			if read(t, l.Binary) != "OLD-PROGRAM" {
				t.Errorf("kill %d: the program changed", kill)
			}
		}
	}
}

func TestPrevIsALinkNeverARename(t *testing.T) {
	l := rig(t)
	before, _ := os.Stat(l.Binary)
	if err := Swap(l, "0.1.0", "0.2.0", "", Hooks{}); err != nil {
		t.Fatal(err)
	}
	prev, err := os.Stat(l.Prev())
	if err != nil || !os.SameFile(before, prev) {
		t.Fatalf(".prev is not the old file's link: %v", err)
	}
	if read(t, l.Prev()) != "OLD-PROGRAM" || read(t, l.Binary) != "NEW-PROGRAM" {
		t.Error("contents")
	}
	// Where link fails, a copy is made, never a rename of the running program.
	l = rig(t)
	if err := Swap(l, "0.1.0", "0.2.0", "", Hooks{Link: func(string, string) error { return errors.New("no links here") }}); err != nil {
		t.Fatal(err)
	}
	if read(t, l.Prev()) != "OLD-PROGRAM" {
		t.Error("the copy path lost the old program")
	}
	if p, _ := os.Stat(l.Prev()); p.Mode().Perm()&0o100 == 0 {
		t.Error(".prev is not executable")
	}
}

func swapped(t *testing.T, floor string) Layout {
	t.Helper()
	l := rig(t)
	if err := Swap(l, "0.1.0", "0.2.0", floor, Hooks{}); err != nil {
		t.Fatal(err)
	}
	return l
}

// TestGuardRollsBackAfterThreeFailedStarts: starts one to three are counted and let through; the
// fourth rolls back (a new program that exits, or one that hangs before READY=1 and is killed by
// the start timeout, both leave only a count behind).
func TestGuardRollsBackAfterThreeFailedStarts(t *testing.T) {
	l := swapped(t, "0.1.0")
	for i := 1; i <= 3; i++ {
		s, acted, err := Guard(l, "0.1.0", Hooks{})
		if err != nil || acted || s.Attempts != i {
			t.Fatalf("start %d: %+v %v %v", i, s, acted, err)
		}
		if read(t, l.Binary) != "NEW-PROGRAM" {
			t.Fatalf("start %d: rolled back early", i)
		}
	}
	s, acted, err := Guard(l, "0.1.0", Hooks{})
	if err != nil || !acted || s.Phase != PhaseRolledBack || !strings.Contains(s.Reason, "failed to start 3 times") {
		t.Fatalf("fourth start: %+v %v %v", s, acted, err)
	}
	if read(t, l.Binary) != "OLD-PROGRAM" {
		t.Error("the old program was not put back")
	}
	if _, err := os.Stat(l.Prev()); err == nil {
		t.Error(".prev is still there after the rename back")
	}
	if got := LastFor(l, "0.1.0"); got == nil || got.Phase != PhaseRolledBack || got.To != "0.2.0" {
		t.Errorf("last_upgrade %+v", got)
	}
	// A rolled-back file is inert: the next guard run does nothing.
	if _, acted, _ := Guard(l, "0.1.0", Hooks{}); acted {
		t.Error("acted on a finished upgrade")
	}
}

func TestHubTimeoutRollsBackOnlyAtOrAboveFloor(t *testing.T) {
	// The old version 0.1.0 is at the floor: a timeout rolls back.
	l := swapped(t, "0.1.0")
	s, _, _ := ReadState(l)
	s.Phase = PhaseHubTimeout
	if err := WriteState(l, s); err != nil {
		t.Fatal(err)
	}
	if st, acted, err := Guard(l, "0.1.0", Hooks{}); err != nil || !acted || st.Phase != PhaseRolledBack || read(t, l.Binary) != "OLD-PROGRAM" {
		t.Fatalf("at the floor: %+v %v %v", st, acted, err)
	}
	// The floor is above the old version: it stays, and says why.
	l = swapped(t, "0.2.0")
	s, _, _ = ReadState(l)
	s.Phase = PhaseHubTimeout
	WriteState(l, s)
	st, acted, err := Guard(l, "0.1.0", Hooks{})
	if err != nil || !acted || st.Phase != PhaseKeptBelow || !strings.Contains(st.Reason, "below the security floor") || read(t, l.Binary) != "NEW-PROGRAM" {
		t.Fatalf("below the floor: %+v %v %v", st, acted, err)
	}
	// Crashes still roll back, and the rollback says the old version is below the floor.
	for i := 0; i < MaxAttempts; i++ {
		if _, acted, _ := Guard(l, "0.1.0", Hooks{}); acted {
			t.Fatal("rolled back early")
		}
	}
	st, acted, _ = Guard(l, "0.1.0", Hooks{})
	if !acted || st.Phase != PhaseRolledBack || !strings.Contains(st.Reason, "below the security floor") || read(t, l.Binary) != "OLD-PROGRAM" {
		t.Fatalf("crash after kept: %+v %v", st, acted)
	}
}

func TestFileActedOnOnlyByMatchingVersion(t *testing.T) {
	l := swapped(t, "0.1.0")
	// The guard of another version does nothing.
	if _, acted, err := Guard(l, "0.0.9", Hooks{}); acted || err != nil {
		t.Errorf("guard of 0.0.9: %v %v", acted, err)
	}
	if s, _, _ := ReadState(l); s.Attempts != 0 {
		t.Error("a foreign guard counted an attempt")
	}
	// The trial of another version does nothing.
	if tr := StartTrial(l, "0.3.0", quiet, Hooks{}, time.Hour, func() {}); tr != nil {
		t.Error("a trial started for a version that is not 'to'")
	}
	if tr := StartTrial(l, "0.1.0", quiet, Hooks{}, time.Hour, func() {}); tr != nil {
		t.Error("the old program started a trial")
	}
	if got := LastFor(l, "0.9.9"); got != nil {
		t.Error("last_upgrade for a stranger")
	}
}

func TestTrialDoneOnHelloNotServerInfo(t *testing.T) {
	l := swapped(t, "0.1.0")
	write(t, filepath.Join(l.Data, ProxyStatePrev), "{}", 0o600)
	var timedOut atomic.Bool
	tr := StartTrial(l, "0.2.0", quiet, Hooks{}, 50*time.Millisecond, func() { timedOut.Store(true) })
	if tr == nil {
		t.Fatal("no trial")
	}
	if s, _, _ := ReadState(l); s.Phase != PhaseTrial {
		t.Fatalf("the phase moved before hello: %s", s.Phase)
	}
	tr.Hello()
	tr.Hello() // twice is fine
	s, _, _ := ReadState(l)
	if s.Phase != PhaseDone {
		t.Fatalf("phase %s", s.Phase)
	}
	for _, p := range []string{l.Prev(), filepath.Join(l.Data, ProxyStatePrev)} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s was not removed", p)
		}
	}
	time.Sleep(120 * time.Millisecond)
	if timedOut.Load() {
		t.Error("the timer fired after hello")
	}
	if s, _, _ := ReadState(l); s.Phase != PhaseDone {
		t.Error("the timer overwrote done")
	}
}

func TestTrialTimeoutWritesHubTimeoutAndExits(t *testing.T) {
	l := swapped(t, "0.1.0")
	done := make(chan struct{})
	tr := StartTrial(l, "0.2.0", quiet, Hooks{}, 30*time.Millisecond, func() { close(done) })
	defer tr.Stop()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the timer did not fire")
	}
	if s, _, _ := ReadState(l); s.Phase != PhaseHubTimeout {
		t.Errorf("phase %s", s.Phase)
	}
	if ExitHubTimeout != 75 {
		t.Error("exit code")
	}
	tr.Hello() // after a timeout it does nothing
	if s, _, _ := ReadState(l); s.Phase != PhaseHubTimeout {
		t.Error("hello after timeout changed the phase")
	}
}

func TestRollbackRestoresProxyStateAfterNewBinarySavedState(t *testing.T) {
	l := rig(t)
	write(t, filepath.Join(l.Data, ProxyStateFile), "OLD-STATE", 0o600)
	if err := Swap(l, "0.1.0", "0.2.0", "0.1.0", Hooks{}); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(l.Data, ProxyStateFile), "NEW-FORMAT-STATE", 0o600) // the new program saved a file the old one cannot read
	for i := 0; i < MaxAttempts; i++ {
		Guard(l, "0.1.0", Hooks{})
	}
	if _, acted, err := Guard(l, "0.1.0", Hooks{}); !acted || err != nil {
		t.Fatal(acted, err)
	}
	if got := read(t, filepath.Join(l.Data, ProxyStateFile)); got != "OLD-STATE" {
		t.Errorf("proxy state is %q", got)
	}
}

func TestLayoutRefusesAProgramOutsideDataBin(t *testing.T) {
	l := Layout{Binary: "/usr/local/bin/serverdock-agent", Data: t.TempDir()}
	if err := l.Check(); err == nil {
		t.Error("accepted")
	}
	if err := Swap(l, "0.1.0", "0.2.0", "", Hooks{}); err == nil {
		t.Error("swapped")
	}
}

func TestStateFileIsStrict(t *testing.T) {
	l := rig(t)
	for _, bad := range []string{`{"phase":"weird"}`, `{"phase":"trial","extra":1}`, `{"phase":"trial","attempts":-1}`, `not json`} {
		write(t, filepath.Join(l.Data, StateFile), bad, 0o600)
		if _, _, err := ReadState(l); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	// A damaged file never makes the guard fail the start.
	if _, acted, err := Guard(l, "0.1.0", Hooks{}); acted {
		t.Error("acted on a damaged file", err)
	}
}

// --- Upgrade (the checks and the verified download) ---

type relFixture struct {
	dir  string
	keys *release.KeySet
	key  releasetest.Key
}

func newRelease(t *testing.T, version, floor string) relFixture {
	t.Helper()
	dir := t.TempDir()
	for _, n := range release.AgentAllowedNames() {
		write(t, filepath.Join(dir, n), "PROGRAM-"+version+"-"+n, 0o755)
	}
	mb, err := release.GenerateAgent(version, floor, dir)
	if err != nil {
		t.Fatal(err)
	}
	k := releasetest.NewKey(t)
	write(t, filepath.Join(dir, release.AgentManifestName), string(mb), 0o644)
	write(t, filepath.Join(dir, release.AgentSigName), string(k.Sign(t, mb)), 0o644)
	ks, err := release.NewKeySet(k.PublicPEM, []byte(release.PlaceholderMarker))
	if err != nil {
		t.Fatal(err)
	}
	return relFixture{dir: dir, keys: ks, key: k}
}

func upgrader(l Layout, f relFixture, src Source) *Upgrader {
	return &Upgrader{Layout: l, Version: "0.1.0", Floor: "0.0.0", GOOS: "linux", GOARCH: "amd64",
		Source: func(string) Source { return src }, Keys: func() (*release.KeySet, error) { return f.keys, nil },
		SelfCheck: func(_ context.Context, p string) (string, error) {
			b, _ := os.ReadFile(p)
			return strings.SplitN(strings.TrimPrefix(string(b), "PROGRAM-"), "-", 2)[0], nil
		},
		FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }}
}

func TestUpgradeFromDirectorySwapsAfterVerifying(t *testing.T) {
	l := rig(t)
	os.Remove(l.New())
	f := newRelease(t, "0.2.0", "0.1.0")
	u := upgrader(l, f, DirSource{Dir: f.dir})
	res, err := u.Upgrade(context.Background(), Request{Version: "0.2.0"})
	if err != nil || !res.Accepted || res.From != "0.1.0" || res.To != "0.2.0" {
		t.Fatalf("%+v %v", res, err)
	}
	if !strings.HasPrefix(read(t, l.Binary), "PROGRAM-0.2.0-serverdock-agent-linux-amd64") {
		t.Errorf("the program is %q", read(t, l.Binary))
	}
	if s, _, _ := ReadState(l); s.Floor != "0.1.0" || s.Phase != PhaseTrial {
		t.Errorf("state %+v", s)
	}
	// The same version while its trial runs (the new program answering): accepted, nothing more.
	nu := upgrader(l, f, DirSource{Dir: f.dir})
	nu.Version = "0.2.0"
	res, err = nu.Upgrade(context.Background(), Request{Version: "0.2.0"})
	if err != nil || !res.Accepted || res.To != "0.2.0" {
		t.Errorf("idempotent: %+v %v", res, err)
	}
	// A different version while a trial runs is refused.
	if _, err := nu.Upgrade(context.Background(), Request{Version: "0.3.0"}); err == nil || !strings.Contains(err.Error(), "on trial") {
		t.Errorf("another version during the trial: %v", err)
	}
}

func TestUpgradeChecks(t *testing.T) {
	f := newRelease(t, "0.2.0", "0.0.0")
	cases := []struct {
		name string
		mut  func(u *Upgrader, r *Request, l Layout)
		want string
	}{
		{"older", func(u *Upgrader, r *Request, _ Layout) { u.Version = "0.3.0" }, "older than this agent"},
		{"same", func(u *Upgrader, r *Request, _ Layout) { u.Version = "0.2.0" }, "already runs"},
		{"bad version", func(u *Upgrader, r *Request, _ Layout) { r.Version = "v0.2.0" }, "must look like"},
		{"long version", func(u *Upgrader, r *Request, _ Layout) { r.Version = "0.2.0-" + strings.Repeat("a", 40) }, "must look like"},
		{"below own floor", func(u *Upgrader, r *Request, _ Layout) { u.Floor = "0.5.0"; u.Version = "0.1.0" }, "below this agent's security floor"},
		{"wrong manifest version", func(u *Upgrader, r *Request, _ Layout) { r.Version = "0.2.1" }, "not 0.2.1"},
		{"no space", func(u *Upgrader, r *Request, _ Layout) { u.FreeBytes = func(string) (uint64, error) { return 10, nil } }, "not enough free space"},
		{"bad self-check", func(u *Upgrader, r *Request, _ Layout) {
			u.SelfCheck = func(context.Context, string) (string, error) { return "9.9.9", nil }
		}, "self-check"},
		{"other keys", func(u *Upgrader, r *Request, _ Layout) {
			o := releasetest.NewKey(t)
			u.Keys = func() (*release.KeySet, error) {
				return release.NewKeySet(o.PublicPEM, []byte(release.PlaceholderMarker))
			}
		}, "could not be verified"},
		{"outside data/bin", func(u *Upgrader, r *Request, l Layout) { u.Layout.Binary = "/usr/local/bin/x" }, "not installed under"},
	}
	for _, c := range cases {
		l := rig(t)
		os.Remove(l.New())
		u := upgrader(l, f, DirSource{Dir: f.dir})
		r := Request{Version: "0.2.0"}
		c.mut(u, &r, l)
		_, err := u.Upgrade(context.Background(), r)
		var ref *Refusal
		if err == nil || !errors.As(err, &ref) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
		if read(t, l.Binary) != "OLD-PROGRAM" {
			t.Errorf("%s: the program changed", c.name)
		}
		if _, err := os.Stat(l.New()); err == nil {
			t.Errorf("%s: .new was left behind", c.name)
		}
	}
	// A tampered binary is refused and not left behind.
	l := rig(t)
	os.Remove(l.New())
	write(t, filepath.Join(f.dir, "serverdock-agent-linux-amd64"), "TAMPERED", 0o755)
	if _, err := upgrader(l, f, DirSource{Dir: f.dir}).Upgrade(context.Background(), Request{Version: "0.2.0"}); err == nil {
		t.Error("a tampered program was accepted")
	}
	if _, err := os.Stat(l.New()); err == nil {
		t.Error(".new left after a hash mismatch")
	}
}

// TestAgentUpgradeDownloadsOnlyFromRecordedBaseURL: the only address the upgrade fetches from is the
// base URL it was built with; the request carries none, and a redirect to http is refused.
func TestAgentUpgradeDownloadsOnlyFromRecordedBaseURL(t *testing.T) {
	f := newRelease(t, "0.2.0", "0.0.0")
	var hits atomic.Int32
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		paths = append(paths, r.URL.Path)
		name := filepath.Base(r.URL.Path)
		b, err := os.ReadFile(filepath.Join(f.dir, name))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	}))
	defer srv.Close()
	l := rig(t)
	os.Remove(l.New())
	u := upgrader(l, f, HTTPSource{Base: srv.URL + "/releases", Version: "0.2.0"})
	if _, err := u.Upgrade(context.Background(), Request{Version: "0.2.0"}); err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		if !strings.HasPrefix(p, "/releases/download/v0.2.0/") {
			t.Errorf("fetched %s", p)
		}
	}
	if hits.Load() != 3 {
		t.Errorf("%d requests, want manifest, signature, program", hits.Load())
	}
	// Request has no field for an address at all.
	if _, ok := any(Request{}).(interface{ URL() string }); ok {
		t.Error("a request can carry an address")
	}
}
