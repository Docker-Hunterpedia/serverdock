package hostfw

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostchange"
)

func TestApplyKeep(t *testing.T) {
	f := newFake(t)
	ctx := context.Background()
	if got := f.apply(idA, rule(t, true, SSHEverybody, nil, []string{"tcp/25"})); got != "" {
		t.Fatal(got)
	}
	if !f.waiting() || !f.armed || f.loaded == "" {
		t.Fatalf("not waiting: armed %v", f.armed)
	}
	d := f.read()
	if d.State != StateWaiting || d.On {
		t.Fatalf("state %+v", d)
	}
	// The timer is armed before the rules are loaded.
	arm := slices.IndexFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "systemd-run") })
	load := slices.IndexFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "nft -j -f") })
	if arm < 0 || load < arm {
		t.Fatalf("order %d %d: %v", arm, load, f.calls)
	}
	if !f.ran("systemd-run --collect --quiet --unit=serverdock-firewall-undo --on-active=60s --timer-property=AccuracySec=100ms systemctl start serverdock-firewall.service") {
		t.Fatalf("%v", f.calls)
	}
	// A second change while one waits, another session, another id.
	if got := f.apply(idB, rule(t, true, SSHEverybody, nil, nil)); got != ReasonPending {
		t.Fatal(got)
	}
	if got := f.h.Keep(ctx, idA, "sess2"); got != ReasonSession {
		t.Fatal(got)
	}
	if got := f.h.Keep(ctx, idB, "sess1"); got != ReasonGone {
		t.Fatal(got)
	}
	if got := f.h.Keep(ctx, idA, "sess1"); got != "" {
		t.Fatal(got)
	}
	if f.waiting() || f.armed || f.loaded == "" {
		t.Fatal("not kept")
	}
	// Keep twice, and the timer after Keep: the new rules.
	if got := f.h.Keep(ctx, idA, "sess1"); got != "" {
		t.Fatal(got)
	}
	f.restore()
	d = f.read()
	if d.State != StateOn || !d.On || !slices.Equal(d.Keep, []string{"tcp/25"}) {
		t.Fatalf("%+v", d)
	}
	if !slices.Equal(d.SSHPort, []int{22}) {
		t.Fatal(d.SSHPort)
	}
}

func TestBackAndTimer(t *testing.T) {
	f := newFake(t)
	ctx := context.Background()
	if got := f.apply(idA, rule(t, true, SSHEverybody, nil, nil)); got != "" {
		t.Fatal(got)
	}
	if got := f.h.Back(ctx, idB); got != ReasonGone {
		t.Fatal(got)
	}
	if got := f.h.Back(ctx, idA); got != "" {
		t.Fatal(got)
	}
	if f.loaded != "" || f.waiting() || f.armed {
		t.Fatal("not gone back")
	}
	if got := f.h.Keep(ctx, idA, "sess1"); got != ReasonGone {
		t.Fatal(got)
	}
	// The timer.
	if got := f.apply(idB, rule(t, true, SSHEverybody, nil, nil)); got != "" {
		t.Fatal(got)
	}
	f.restore()
	if f.loaded != "" || f.read().State != StateOff {
		t.Fatal("the timer did not put the old rules back")
	}
}

func TestEarlierBootBlocksNothing(t *testing.T) {
	f := newFake(t)
	if got := f.apply(idA, rule(t, true, SSHEverybody, nil, nil)); got != "" {
		t.Fatal(got)
	}
	f.boot = "boot-2"
	if f.waiting() {
		t.Fatal("a leftover of another boot waits")
	}
}

func TestTurnOffDoesNotWait(t *testing.T) {
	f := newFake(t)
	ctx := context.Background()
	on(t, f)
	f.armed = false
	f.calls = nil
	if got := f.apply(idB, rule(t, false, SSHThese, []string{"203.0.113.7"}, nil)); got != "" {
		t.Fatal(got)
	}
	if f.loaded != "" || f.waiting() || f.armed || f.ran("systemd-run") {
		t.Fatal("turning off waited")
	}
	d := f.read()
	if d.State != StateOff || d.SSH != SSHThese || !slices.Equal(d.Address, []string{"203.0.113.7"}) {
		t.Fatalf("%+v", d)
	}
	// Off with the firewall off saves the SSH rule only.
	f.calls = nil
	if got := f.apply(idA, rule(t, false, SSHEverybody, nil, nil)); got != "" || f.ran("nft -j -f") {
		t.Fatal(got, f.calls)
	}
	_ = ctx
}

func on(t *testing.T, f *fake) {
	t.Helper()
	if got := f.apply(idA, rule(t, true, SSHEverybody, nil, nil)); got != "" {
		t.Fatal(got)
	}
	if got := f.h.Keep(context.Background(), idA, "sess1"); got != "" {
		t.Fatal(got)
	}
}

var errKill = errors.New("killed")

// A kill after any step of apply leaves nothing applied or the timer armed.
func TestKillAtEachStepOfApply(t *testing.T) {
	for _, step := range []string{"armed", "pending", "loaded"} {
		t.Run(step, func(t *testing.T) {
			f := newFake(t)
			f.h.Hook = func(s string) error {
				if s == step {
					return errKill
				}
				return nil
			}
			f.apply(idA, rule(t, true, SSHEverybody, nil, nil))
			if f.loaded != "" && !f.armed {
				t.Fatal("applied without a way back")
			}
			// Keep cannot confirm a change whose apply did not finish.
			f.h.Hook = nil
			if got := f.h.Keep(context.Background(), idA, "sess1"); got != ReasonGone {
				t.Fatal(got)
			}
			if f.armed {
				f.restore()
				if f.loaded != "" {
					t.Fatal("the old rules did not come back")
				}
			}
			// Nothing is left that blocks the next change (systems review 4).
			if !f.armed && f.waiting() {
				t.Fatal("waits without a timer")
			}
			if f.waiting() {
				t.Fatal("still waits after the timer")
			}
			if got := f.apply(idB, rule(t, true, SSHEverybody, nil, nil)); got != "" {
				t.Fatal(got)
			}
		})
	}
}

// A Keep that was killed midway: the timer or a second Keep ends with the new rules and
// the new settings.
func TestKillAtEachStepOfKeep(t *testing.T) {
	for _, step := range []string{"moved-rules", "moved"} {
		for _, then := range []string{"timer", "keep"} {
			t.Run(step+" "+then, func(t *testing.T) {
				f := newFake(t)
				if got := f.apply(idA, rule(t, true, SSHEverybody, nil, []string{"udp/53"})); got != "" {
					t.Fatal(got)
				}
				f.h.Hook = func(s string) error {
					if s == step {
						return errKill
					}
					return nil
				}
				f.h.Keep(context.Background(), idA, "sess1")
				f.h.Hook = nil
				if then == "timer" {
					f.restore()
					f.h.recover()
				} else if got := f.h.Keep(context.Background(), idA, "sess1"); got != "" {
					t.Fatal(got)
				}
				d := f.read()
				if d.State != StateOn || !slices.Equal(d.Keep, []string{"udp/53"}) || f.waiting() {
					t.Fatalf("%+v", d)
				}
			})
		}
	}
}

func TestRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(*fake)
		want string
	}{
		"marker":    {func(f *fake) { f.write(OffMarker, "x") }, ReasonConsoleOff},
		"firewalld": {func(f *fake) { f.out["systemctl is-active firewalld.service"] = "active\n" }, ReasonOther},
		"ufw":       {func(f *fake) { f.ufw = true }, ReasonOther},
		"iface": {func(f *fake) {
			f.out["ip -4 -j route show table all"] = `[{"dst":"default","dev":"wg0","table":"51820"}]`
		}, ReasonIface},
		"iface v6": {func(f *fake) {
			f.out["ip -6 -j route show table all"] = `[{"dst":"default","dev":"br-abc"}]`
		}, ReasonIface},
		"routes unreadable": {func(f *fake) { f.fail["ip -4"] = true }, ReasonCommand},
		"sshd":              {func(f *fake) { f.fail["/usr/sbin/sshd -T"] = true }, ReasonSSHConfig},
		"foreign unit":      {func(f *fake) { f.write(UnitDir+"/"+Unit, "mine") }, ReasonForeign},
		"timer":             {func(f *fake) { f.fail["systemd-run"] = true }, ReasonCommand},
		"load":              {func(f *fake) { f.fail["nft -j -f"] = true }, ReasonCommand},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			c.set(f)
			if got := f.apply(idA, rule(t, true, SSHEverybody, nil, nil)); got != c.want {
				t.Fatalf("%q, want %q", got, c.want)
			}
			if f.loaded != "" || f.waiting() {
				t.Fatal("something was applied")
			}
		})
	}
}

func TestSync(t *testing.T) {
	f := newFake(t)
	ctx := context.Background()
	if out, r := f.h.Sync(ctx); r != "" || len(out.Opened) != 0 || f.ran("nft -j -f") {
		t.Fatal("synced a firewall that is off")
	}
	if got := f.apply(idA, rule(t, true, SSHEverybody, nil, nil)); got != "" {
		t.Fatal(got)
	}
	f.listen("serverdock", "/var/lib/serverdock/bin/serverdock", 800, 9000, 998, "0.0.0.0")
	if out, _ := f.h.Sync(ctx); len(out.Opened) != 0 {
		t.Fatal("synced while a change waits")
	}
	if got := f.h.Keep(ctx, idA, "sess1"); got != "" {
		t.Fatal(got)
	}
	out, r := f.h.Sync(ctx)
	if r != "" || !slices.Equal(out.Opened, []string{"tcp/9000"}) || !strings.Contains(f.loaded, "9000") {
		t.Fatal(out, r)
	}
	// Not loaded, or marked: nothing.
	f.loaded = ""
	if out, _ := f.h.Sync(ctx); len(out.Opened)+len(out.Closed) != 0 || f.loaded != "" {
		t.Fatal("synced rules that are not loaded")
	}
	// A broken sshd keeps the saved SSH ports.
	f.restore()
	f.fail["/usr/sbin/sshd -T"] = true
	f.listen("x", "/var/lib/serverdock/bin/serverdock", 800, 9001, 998, "0.0.0.0")
	if _, r := f.h.Sync(ctx); r != "" {
		t.Fatal(r)
	}
	s, _ := f.h.settings()
	if !slices.Equal(s.Found.SSH, []int{22}) {
		t.Fatal(s.Found.SSH)
	}
}

func TestStates(t *testing.T) {
	f := newFake(t)
	if d := f.read(); d.State != StateOff {
		t.Fatal(d.State)
	}
	on(t, f)
	f.loaded = ""
	if d := f.read(); d.State != StateRemoved || d.On {
		t.Fatal(d.State)
	}
	f.out["systemctl show --property=ExecMainStartTimestampMonotonic --value "+Unit] = "0\n"
	if d := f.read(); d.State != StateNotLoaded {
		t.Fatal(d.State)
	}
	f.out["systemctl is-failed "+Unit] = "failed\n"
	if d := f.read(); d.State != StateRestoreFailed {
		t.Fatal(d.State)
	}
	f.fail["nft list tables"] = true
	if d := f.read(); d.State != StateUnknown {
		t.Fatal(d.State)
	}
	delete(f.fail, "nft list tables")
	f.write(Dir+"/"+SettingsFile, "{cut")
	if d := f.read(); d.State != StateUnknown {
		t.Fatal(d.State)
	}
	f.write(OffMarker, "x")
}

func TestConsoleOffAndRemove(t *testing.T) {
	f := newFake(t)
	ctx := context.Background()
	if got := f.apply(idA, rule(t, true, SSHEverybody, nil, nil)); got != "" {
		t.Fatal(got)
	}
	if err := f.h.ConsoleOff(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if f.loaded != "" || f.waiting() || f.armed || !f.ran("systemctl disable "+Unit) {
		t.Fatal("still on")
	}
	if _, err := os.Stat(filepath.Join(f.root, Dir, ActiveFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("active.json stayed")
	}
	f.write(OffMarker, "x")
	if err := f.h.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{Dir, OffMarker, UnitDir + "/" + Unit, UnitDir + "/" + OpenUnit} {
		if _, err := os.Stat(filepath.Join(f.root, p)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal(p, "stayed")
		}
	}
}

// The files the service reads are root's, 0640 in folders of 0750; anything else is refused.
func TestForeignFiles(t *testing.T) {
	f := newFake(t)
	on(t, f)
	p := filepath.Join(f.root, Dir, SettingsFile)
	if err := os.Chmod(p, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.settings(); err == nil {
		t.Fatal("a file others can write was read")
	}
	_ = os.Remove(p)
	if err := os.Symlink("/etc/passwd", p); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.settings(); err == nil {
		t.Fatal("a link was read")
	}
}

func TestLockIsRootsAlone(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.lock")
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	release, err := hostchange.Lock(context.Background(), p, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatal(st.Mode(), err)
	}
	if _, err := hostchange.Lock(context.Background(), p, 0); err == nil {
		t.Fatal("two holders")
	}
}

func TestUnits(t *testing.T) {
	u := UnitTexts(testHeader)
	for _, want := range []string{"UMask=0077", "OnFailure=" + OpenUnit, "Before=network-pre.target shutdown.target",
		"ExecStart=/usr/bin/flock -w 300 /run/serverdock-firewall.lock /usr/sbin/nft -j -f /var/lib/serverdock-host/firewall/active.json"} {
		if !strings.Contains(u[Unit], want) {
			t.Error("missing", want)
		}
	}
	if strings.Contains(u[Unit], "RemainAfterExit") {
		t.Error("every start must run it again")
	}
}
