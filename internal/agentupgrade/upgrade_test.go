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
// whole (the old or the new one) and an upgrade.json that reads, and a start after it works. After
// every kill point the old program's start settles the file, and the next Upgrade is accepted.
func TestUpgradeSwapOrderKillPoints(t *testing.T) {
	f := newRelease(t, "0.3.0", "0.0.0")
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
		if swapped {
			continue
		}
		// Before the rename, the old program restarts under the guard: it counts nothing, cleans up, and
		// records that the swap never finished.
		if kill >= 3 {
			if _, err := os.Stat(l.Prev()); err != nil {
				t.Errorf("kill %d: .prev missing", kill)
			}
			s, acted, err := Guard(l, "0.1.0", Hooks{})
			if err != nil || !acted || s.Phase != PhaseRolledBack || s.Attempts != 0 {
				t.Errorf("kill %d: guard %+v %v %v", kill, s, acted, err)
			}
		}
		if read(t, l.Binary) != "OLD-PROGRAM" {
			t.Errorf("kill %d: the program changed", kill)
		}
		// The program starts: it settles a file the guard did not (a kill at step 2 leaves no .prev, so
		// no guard run happens at all), and the next upgrade is accepted.
		if _, _, err := Reconcile(l, "0.1.0", Hooks{}); err != nil {
			t.Errorf("kill %d: reconcile %v", kill, err)
		}
		assertNextUpgradeAccepted(t, l, f, kill)
	}
}

// assertNextUpgradeAccepted: after a cut-off upgrade nothing blocks the next one.
func assertNextUpgradeAccepted(t *testing.T, l Layout, f relFixture, kill int) {
	t.Helper()
	os.Remove(l.New())
	u := upgrader(l, f, DirSource{Dir: f.dir})
	res, err := u.Upgrade(context.Background(), Request{Version: "0.3.0"})
	if err != nil || !res.Accepted || res.To != "0.3.0" {
		t.Errorf("kill %d: the next upgrade: %+v %v", kill, res, err)
	}
}

// TestReconcileSettlesAStaleTrialAtStart: a trial whose From is this program's own version, found
// at the program's start, is a swap that did not take. The proxy state of the old program comes
// back, the leftovers go, and rolled_back is recorded.
func TestReconcileSettlesAStaleTrialAtStart(t *testing.T) {
	l := rig(t)
	write(t, filepath.Join(l.Data, ProxyStateFile), "OLD-STATE", 0o600)
	if err := Swap(l, "0.1.0", "0.2.0", "0.1.0", Hooks{Step: func(n int) error {
		if n == 4 {
			return errKill
		}
		return nil
	}}); !errors.Is(err, errKill) {
		t.Fatal(err)
	}
	write(t, filepath.Join(l.Data, ProxyStateFile), "SCRAMBLED", 0o600)
	// Another version's start touches nothing.
	if _, acted, err := Reconcile(l, "0.2.0", Hooks{}); acted || err != nil {
		t.Fatalf("another version: %v %v", acted, err)
	}
	s, acted, err := Reconcile(l, "0.1.0", Hooks{})
	if err != nil || !acted || s.Phase != PhaseRolledBack || !strings.Contains(s.Reason, "did not complete") {
		t.Fatalf("%+v %v %v", s, acted, err)
	}
	if got := read(t, filepath.Join(l.Data, ProxyStateFile)); got != "OLD-STATE" {
		t.Errorf("proxy state %q", got)
	}
	for _, p := range []string{l.Prev(), l.New(), filepath.Join(l.Data, ProxyStatePrev)} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s was left", p)
		}
	}
	if st, _, _ := ReadState(l); st.Phase != PhaseRolledBack {
		t.Errorf("stored %+v", st)
	}
	// A second start does nothing more.
	if _, acted, _ := Reconcile(l, "0.1.0", Hooks{}); acted {
		t.Error("acted twice")
	}
}

// TestStaleTrialWedgesNothingAfterAnyKill is the regression of the wedge itself: without the
// reconcile, Upgrade refuses with "still on trial" for ever.
func TestStaleTrialWedgesNothingAfterAnyKill(t *testing.T) {
	f := newRelease(t, "0.3.0", "0.0.0")
	l := rig(t)
	if err := Swap(l, "0.1.0", "0.2.0", "", Hooks{Step: func(n int) error {
		if n == 3 {
			return errKill
		}
		return nil
	}}); !errors.Is(err, errKill) {
		t.Fatal(err)
	}
	os.Remove(l.New())
	u := upgrader(l, f, DirSource{Dir: f.dir})
	if _, err := u.Upgrade(context.Background(), Request{Version: "0.3.0"}); err == nil || !strings.Contains(err.Error(), "on trial") {
		t.Fatalf("before the reconcile the stale trial refuses: %v", err)
	}
	if _, acted, err := Reconcile(l, "0.1.0", Hooks{}); !acted || err != nil {
		t.Fatal(acted, err)
	}
	if res, err := u.Upgrade(context.Background(), Request{Version: "0.3.0"}); err != nil || !res.Accepted {
		t.Fatalf("after the reconcile: %+v %v", res, err)
	}
}

// TestRollbackKilledInsideIsFinishedByTheNextStart: a kill after the proxy state is back, or after
// the old program is the program again, leaves a file the next start settles, and the next upgrade
// is accepted.
func TestRollbackKilledInsideIsFinishedByTheNextStart(t *testing.T) {
	f := newRelease(t, "0.3.0", "0.0.0")
	for _, kill := range []int{StepRollbackProxyState, StepRollbackBinary} {
		l := rig(t)
		write(t, filepath.Join(l.Data, ProxyStateFile), "OLD-STATE", 0o600)
		if err := Swap(l, "0.1.0", "0.2.0", "0.1.0", Hooks{}); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(l.Data, ProxyStateFile), "NEW-FORMAT-STATE", 0o600)
		h := Hooks{Step: func(n int) error {
			if n == kill {
				return errKill
			}
			return nil
		}}
		for i := 0; i < MaxAttempts; i++ {
			Guard(l, "0.1.0", h)
		}
		if _, _, err := Guard(l, "0.1.0", h); !errors.Is(err, errKill) {
			t.Fatalf("kill %d: %v", kill, err)
		}
		if got := read(t, filepath.Join(l.Data, ProxyStateFile)); got != "OLD-STATE" {
			t.Errorf("kill %d: the proxy state is %q: it must be restored before the program is renamed", kill, got)
		}
		if kill == StepRollbackProxyState && read(t, l.Binary) != "NEW-PROGRAM" {
			t.Errorf("kill %d: the program was renamed before the proxy state", kill)
		}
		if kill == StepRollbackProxyState {
			// The next guard run finishes the rollback.
			if _, acted, err := Guard(l, "0.1.0", Hooks{}); !acted || err != nil {
				t.Fatalf("kill %d: the next guard: %v %v", kill, acted, err)
			}
		}
		if _, _, err := Reconcile(l, "0.1.0", Hooks{}); err != nil {
			t.Fatal(err)
		}
		if read(t, l.Binary) != "OLD-PROGRAM" {
			t.Errorf("kill %d: the program is %q", kill, read(t, l.Binary))
		}
		if st, _, _ := ReadState(l); st.Phase != PhaseRolledBack {
			t.Errorf("kill %d: %+v", kill, st)
		}
		assertNextUpgradeAccepted(t, l, f, kill)
	}
}

// TestSwapErrorBeforeTheRenameUndoesItself: a real error (not a kill) in the steps before the
// rename removes what was made, records rolled_back, and the next upgrade is accepted.
func TestSwapErrorBeforeTheRenameUndoesItself(t *testing.T) {
	f := newRelease(t, "0.3.0", "0.0.0")
	l := rig(t)
	// A proxy state that cannot be read as a file makes step 4 fail for real.
	if err := os.Mkdir(filepath.Join(l.Data, ProxyStateFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Swap(l, "0.1.0", "0.2.0", "", Hooks{}); err == nil || errors.Is(err, errKill) {
		t.Fatalf("expected a real error, got %v", err)
	}
	if read(t, l.Binary) != "OLD-PROGRAM" {
		t.Error("the program changed")
	}
	for _, p := range []string{l.Prev(), l.New(), filepath.Join(l.Data, ProxyStatePrev)} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s was left", p)
		}
	}
	if st, ok, _ := ReadState(l); !ok || st.Phase != PhaseRolledBack || st.From != "0.1.0" {
		t.Errorf("state %+v", st)
	}
	if st, err := os.Stat(filepath.Join(l.Data, ProxyStateFile)); err != nil || !st.IsDir() {
		t.Errorf("the running program's proxy state was touched: %v", err)
	}
	os.Remove(filepath.Join(l.Data, ProxyStateFile))
	assertNextUpgradeAccepted(t, l, f, 0)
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
	dir     string
	rootDir string
	keys    *release.KeySet
	key     releasetest.Key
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
	f := relFixture{dir: dir, keys: ks, key: k}
	f.rootDir = rootKeyDir(t, f)
	return f
}

// rootKeyDir writes the key set a root-owned install holds: the fixture's key, by id.
func rootKeyDir(t *testing.T, f relFixture) string {
	t.Helper()
	dir := t.TempDir()
	write(t, filepath.Join(dir, f.keys.Keys[0].ID+".pem"), string(f.key.PublicPEM), 0o644)
	return dir
}

func upgrader(l Layout, f relFixture, src Source) *Upgrader {
	return &Upgrader{Layout: l, RootKeys: f.rootDir, Version: "0.1.0", Floor: "0.0.0", GOOS: "linux", GOARCH: "amd64",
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

// TestGuardCountsOnlyStartsCloseTogether (Q3): a program that is kept below the floor and is
// restarted now and then (a reboot a week) never adds up to three failures; entering the kept
// state starts the count from zero.
func TestGuardCountsOnlyStartsCloseTogether(t *testing.T) {
	l := swapped(t, "0.2.0")
	s, _, _ := ReadState(l)
	s.Phase, s.Attempts, s.LastAttemptAt = PhaseHubTimeout, 2, stamp(time.Now())
	WriteState(l, s)
	st, acted, err := Guard(l, "0.1.0", Hooks{})
	if err != nil || !acted || st.Phase != PhaseKeptBelow || st.Attempts != 0 || st.LastAttemptAt != "" {
		t.Fatalf("entering kept_below: %+v %v %v", st, acted, err)
	}
	clock := time.Now()
	h := Hooks{Now: func() time.Time { return clock }}
	for i := 0; i < 10; i++ {
		clock = clock.Add(24 * time.Hour) // a start a day: ten of them, none a failure
		if st, acted, err := Guard(l, "0.1.0", h); err != nil || acted || st.Attempts != 1 {
			t.Fatalf("start %d: %+v %v %v", i, st, acted, err)
		}
	}
	if read(t, l.Binary) != "NEW-PROGRAM" {
		t.Fatal("rolled back a healthy program")
	}
	// Starts within seconds of each other are a crash loop: the fourth rolls back.
	for i := 0; i < MaxAttempts-1; i++ {
		clock = clock.Add(3 * time.Second)
		if _, acted, _ := Guard(l, "0.1.0", h); acted {
			t.Fatalf("rolled back at %d", i)
		}
	}
	clock = clock.Add(3 * time.Second)
	if st, acted, _ := Guard(l, "0.1.0", h); !acted || st.Phase != PhaseRolledBack {
		t.Fatalf("a crash loop must roll back: %+v %v", st, acted)
	}
}

// TestTrialHelloRetriesAfterAFailedWrite (Q9): a hello whose upgrade.json write failed does not end
// the trial; the next hello records it.
func TestTrialHelloRetriesAfterAFailedWrite(t *testing.T) {
	l := swapped(t, "0.1.0")
	tr := StartTrial(l, "0.2.0", quiet, Hooks{}, time.Hour, func() {})
	defer tr.Stop()
	// A directory in the way of the temporary file makes the write fail.
	blocker := filepath.Join(l.Data, StateFile+".tmp")
	if err := os.Mkdir(blocker, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blocker, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	tr.Hello()
	if s, _, _ := ReadState(l); s.Phase != PhaseTrial {
		t.Fatalf("phase %s after a failed write", s.Phase)
	}
	if _, err := os.Stat(l.Prev()); err != nil {
		t.Error(".prev was removed although done was not recorded")
	}
	os.RemoveAll(blocker)
	tr.Hello()
	if s, _, _ := ReadState(l); s.Phase != PhaseDone {
		t.Fatalf("the retry did not record done: %s", s.Phase)
	}
}

// TestUpgradeLockIsHeldAcrossProcesses (Q8): a second Upgrader on the same data directory (the
// manual command) is refused while the first holds the lock.
func TestUpgradeLockIsHeldAcrossProcesses(t *testing.T) {
	l := rig(t)
	unlock, err := l.lock()
	if err != nil {
		t.Fatal(err)
	}
	f := newRelease(t, "0.2.0", "0.0.0")
	os.Remove(l.New())
	_, err = upgrader(l, f, DirSource{Dir: f.dir}).Upgrade(context.Background(), Request{Version: "0.2.0"})
	var ref *Refusal
	if !errors.As(err, &ref) || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("%v", err)
	}
	unlock()
	if _, err := upgrader(l, f, DirSource{Dir: f.dir}).Upgrade(context.Background(), Request{Version: "0.2.0"}); err != nil {
		t.Fatalf("after unlock: %v", err)
	}
}

// --- the root-owned key set (P1) ---

func TestAgentUpgradeRefusesRetiredKey(t *testing.T) {
	f := newRelease(t, "0.2.0", "0.0.0")
	id := f.keys.Keys[0].ID
	l := rig(t)
	os.Remove(l.New())
	u := upgrader(l, f, DirSource{Dir: f.dir})
	// The key is in the set: accepted by the check (the whole upgrade goes through).
	if _, err := u.Upgrade(context.Background(), Request{Version: "0.2.0"}); err != nil {
		t.Fatalf("a trusted key: %v", err)
	}
	for name, mut := range map[string]func(dir string){
		"retired": func(dir string) { write(t, filepath.Join(dir, RetiredName), "  "+id+" \r\n", 0o644) },
		"no file": func(dir string) { os.Remove(filepath.Join(dir, id+".pem")) },
		"wrong file": func(dir string) {
			write(t, filepath.Join(dir, id+".pem"), string(releasetest.NewKey(t).PublicPEM), 0o644)
		},
	} {
		l := rig(t)
		os.Remove(l.New())
		u := upgrader(l, f, DirSource{Dir: f.dir})
		u.RootKeys = t.TempDir()
		write(t, filepath.Join(u.RootKeys, id+".pem"), string(f.key.PublicPEM), 0o644)
		mut(u.RootKeys)
		_, err := u.Upgrade(context.Background(), Request{Version: "0.2.0"})
		var ref *Refusal
		if !errors.As(err, &ref) {
			t.Errorf("%s: %v", name, err)
		}
		if read(t, l.Binary) != "OLD-PROGRAM" {
			t.Errorf("%s: the program changed", name)
		}
	}
	// No key directory at all fails closed.
	l = rig(t)
	os.Remove(l.New())
	u = upgrader(l, f, DirSource{Dir: f.dir})
	u.RootKeys = ""
	if _, err := u.Upgrade(context.Background(), Request{Version: "0.2.0"}); err == nil {
		t.Error("no root key set was accepted")
	}
}

// TestAgentDowngradeDoesNotRetrustRetiredKey: a manual downgrade is signed by the old release's key.
// With that key retired the downgrade is refused: the program's own embedded keys do not decide.
func TestAgentDowngradeDoesNotRetrustRetiredKey(t *testing.T) {
	f := newRelease(t, "0.1.0", "0.0.0")
	l := rig(t)
	os.Remove(l.New())
	u := upgrader(l, f, DirSource{Dir: f.dir})
	u.Version = "0.2.0"
	// The embedded keys (u.Keys) still hold the key; the root set retires it.
	write(t, filepath.Join(f.rootDir, RetiredName), f.keys.Keys[0].ID+"\n", 0o644)
	_, err := u.Upgrade(context.Background(), Request{Version: "0.1.0", Downgrade: true})
	if err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("a downgrade signed by a retired key: %v", err)
	}
	if read(t, l.Binary) != "OLD-PROGRAM" {
		t.Error("the program changed")
	}
	// Without the retirement the same downgrade is accepted.
	os.Remove(filepath.Join(f.rootDir, RetiredName))
	if _, err := u.Upgrade(context.Background(), Request{Version: "0.1.0", Downgrade: true}); err != nil {
		t.Fatalf("a downgrade by hand: %v", err)
	}
}

// --- fix pass on M10c ---

// A failed directory fsync after the rename is not a failed swap: the new program is in place.
func TestSwapDirSyncFailureAfterRenameIsSuccess(t *testing.T) {
	l := rig(t)
	err := Swap(l, "0.1.0", "0.2.0", "0.1.0", Hooks{SyncDir: func(dir string) error {
		if dir == parent(l.Binary) && read(t, l.Binary) == "NEW-PROGRAM" {
			return errors.New("fsync: I/O error")
		}
		return nil
	}})
	if err != nil {
		t.Fatalf("Swap after the rename reported %v", err)
	}
	if read(t, l.Binary) != "NEW-PROGRAM" {
		t.Error("the new program is not in place")
	}
	if s, _, _ := ReadState(l); s.Phase != PhaseTrial {
		t.Errorf("phase %s", s.Phase)
	}
}

// Reconcile and Guard leave upgrade.json alone while the upgrade lock is held (an upgrade or the
// installer is at work), and act once it is free.
func TestReconcileAndGuardSkipWhileLockHeld(t *testing.T) {
	l := swapped(t, "0.1.0")
	unlock, err := l.Lock()
	if err != nil {
		t.Fatal(err)
	}
	if _, acted, err := Reconcile(l, "0.1.0", Hooks{}); acted || err != nil {
		t.Fatalf("Reconcile under the lock: %v %v", acted, err)
	}
	if _, acted, err := Guard(l, "0.1.0", Hooks{}); acted || err != nil {
		t.Fatalf("Guard under the lock: %v %v", acted, err)
	}
	if s, _, _ := ReadState(l); s.Phase != PhaseTrial || s.Attempts != 0 {
		t.Fatalf("upgrade.json changed under the lock: %+v", s)
	}
	unlock()
	if _, acted, err := Reconcile(l, "0.1.0", Hooks{}); !acted || err != nil {
		t.Fatalf("Reconcile after the lock: %v %v", acted, err)
	}
}

// The proxy-state restore is a copy: killed between the restore and the program's rename it can be
// run again, and the copy goes only after the program is back.
func TestRollbackProxyStateRestoreIsRepeatable(t *testing.T) {
	l := rig(t)
	ps, prev := filepath.Join(l.Data, ProxyStateFile), filepath.Join(l.Data, ProxyStatePrev)
	write(t, ps, "OLD-STATE", 0o600)
	if err := Swap(l, "0.1.0", "0.2.0", "0.1.0", Hooks{}); err != nil {
		t.Fatal(err)
	}
	write(t, ps, "NEW-FORMAT-STATE", 0o600)
	kill := Hooks{Step: func(n int) error {
		if n == StepRollbackProxyState {
			return errKill
		}
		return nil
	}}
	for i := 0; i < MaxAttempts; i++ {
		Guard(l, "0.1.0", Hooks{})
	}
	for i := 0; i < 2; i++ { // killed twice at the same point
		if _, _, err := Guard(l, "0.1.0", kill); !errors.Is(err, errKill) {
			t.Fatalf("run %d: %v", i, err)
		}
		if read(t, ps) != "OLD-STATE" || read(t, prev) != "OLD-STATE" || read(t, l.Binary) != "NEW-PROGRAM" {
			t.Fatalf("run %d: state %q, copy kept: %v", i, read(t, ps), read(t, prev))
		}
		write(t, ps, "NEW-FORMAT-STATE-AGAIN", 0o600) // the new program ran again in between
	}
	if _, acted, err := Guard(l, "0.1.0", Hooks{}); !acted || err != nil {
		t.Fatal(acted, err)
	}
	if read(t, ps) != "OLD-STATE" || read(t, l.Binary) != "OLD-PROGRAM" {
		t.Errorf("state %q program %q", read(t, ps), read(t, l.Binary))
	}
	if _, err := os.Stat(prev); err == nil {
		t.Error("the proxy-state copy was not removed after the rollback")
	}
}

// hub_timeout of this very version: a Hello still completes the upgrade, with no timer.
func TestTrialHubTimeoutPhaseCompletesOnHello(t *testing.T) {
	l := swapped(t, "0.1.0")
	s, _, _ := ReadState(l)
	s.Phase = PhaseHubTimeout
	if err := WriteState(l, s); err != nil {
		t.Fatal(err)
	}
	var timedOut atomic.Bool
	tr := StartTrial(l, "0.2.0", quiet, Hooks{}, 10*time.Millisecond, func() { timedOut.Store(true) })
	if tr == nil {
		t.Fatal("no trial in hub_timeout")
	}
	time.Sleep(50 * time.Millisecond)
	if timedOut.Load() {
		t.Error("a timer ran in hub_timeout")
	}
	tr.Hello()
	if s, _, _ := ReadState(l); s.Phase != PhaseDone {
		t.Errorf("phase %s", s.Phase)
	}
}
