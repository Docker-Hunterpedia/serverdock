package hostfw

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// kept is a fake whose firewall is on and confirmed.
func kept(t *testing.T) *fake {
	t.Helper()
	f := newFake(t)
	if reason := f.apply(idA, rule(t, true, SSHEverybody, nil, nil)); reason != "" {
		t.Fatal(reason)
	}
	if reason := f.h.Keep(context.Background(), idA, "sess1"); reason != "" {
		t.Fatal(reason)
	}
	return f
}

// after wraps the fake's programs: hit runs when cmd has run.
func (f *fake) after(prefix string, hit func()) {
	run := f.h.Sys.Run
	f.h.Sys.Run = func(ctx context.Context, argv ...string) ([]byte, error) {
		out, err := run(ctx, argv...)
		if strings.HasPrefix(strings.ReplaceAll(strings.Join(argv, " "), f.root, ""), prefix) {
			hit()
		}
		return out, err
	}
}

// A sync that could not read what it needs has failed (systems review 2, 1).
func TestSyncThatCannotReadSaysSo(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(f *fake)
		want string
	}{
		"tables":   {func(f *fake) { f.fail["nft list tables"] = true }, ReasonCommand},
		"routes":   {func(f *fake) { f.fail["ip -4"] = true }, ReasonCommand},
		"settings": {func(f *fake) { f.write(Dir+"/"+SettingsFile, "broken") }, ReasonCommand},
		"pending": {func(f *fake) {
			f.write(PendingDir+"/"+ChangeFile, "broken")
			f.fail["nft -j -f"] = true // so that it cannot be taken back either
		}, ReasonCommand},
		"trusted route": {func(f *fake) {
			f.out["ip -4 -j route show table all"] = `[{"dst":"default","dev":"wg0"}]`
		}, ReasonIface},
	} {
		t.Run(name, func(t *testing.T) {
			f := kept(t)
			c.set(f)
			if _, reason := f.h.Sync(context.Background()); reason != c.want {
				t.Fatalf("%q, want %q", reason, c.want)
			}
		})
	}
}

// `firewall off` wins also when something after the rules fails: the marker is there.
func TestOffWritesTheMarkerFirst(t *testing.T) {
	f := kept(t)
	f.fail["systemctl disable"] = true
	err := f.h.ConsoleOff(context.Background(), f.mark)
	if !errors.Is(err, ErrLeft) || errors.Is(err, ErrMarker) {
		t.Fatal(err)
	}
	if reason := f.apply(idB, rule(t, true, SSHEverybody, nil, nil)); reason != ReasonConsoleOff || f.loaded != "" {
		t.Fatalf("%q, loaded %q", reason, f.loaded)
	}
	// What could be removed was.
	if _, err := os.Lstat(f.h.Sys.P(Dir + "/" + ActiveFile)); err == nil {
		t.Error("the rules file is left")
	}
}

// A load that failed once is not said for ever (systems review 2, 4).
func TestAnOldFailureIsForgotten(t *testing.T) {
	failed := func(t *testing.T) *fake {
		f := kept(t)
		f.out["systemctl is-failed "+Unit] = "failed\n"
		f.after("systemctl reset-failed "+Unit, func() { delete(f.out, "systemctl is-failed "+Unit) })
		return f
	}
	t.Run("turned off", func(t *testing.T) {
		f := failed(t)
		if reason := f.apply(idB, rule(t, false, SSHEverybody, nil, nil)); reason != "" {
			t.Fatal(reason)
		}
		if d := f.read(); d.State != StateOff {
			t.Fatal(d.State)
		}
	})
	t.Run("off at the console", func(t *testing.T) {
		f := failed(t)
		if err := f.h.ConsoleOff(context.Background(), nil); err != nil {
			t.Fatal(err)
		}
		if d := f.read(); d.State != StateOff {
			t.Fatal(d.State)
		}
	})
	t.Run("a change kept", func(t *testing.T) {
		f := failed(t)
		if reason := f.apply(idB, rule(t, true, SSHEverybody, nil, []string{"udp/53"})); reason != "" {
			t.Fatal(reason)
		}
		if reason := f.h.Keep(context.Background(), idB, "sess1"); reason != "" {
			t.Fatal(reason)
		}
		if !f.ran("systemctl reset-failed " + Unit) {
			t.Fatal("not forgotten")
		}
	})
}

// `firewall off` puts the FORWARD policy back, after everything else.
func TestOffPutsForwardBackLast(t *testing.T) {
	f := kept(t)
	s, err := f.h.settings()
	if err != nil {
		t.Fatal(err)
	}
	s.ForwardDrop = []string{"iptables"}
	if err := f.h.writeJSON(Dir, SettingsFile, s); err != nil {
		t.Fatal(err)
	}
	f.after("iptables -P FORWARD DROP", func() {
		for _, p := range []string{filepath.Join(Dir, SettingsFile), filepath.Join(Dir, ActiveFile)} {
			if _, err := os.Lstat(f.h.Sys.P(p)); err == nil {
				t.Error("FORWARD was set before " + p + " was removed")
			}
		}
	})
	if err := f.h.ConsoleOff(context.Background(), f.mark); err != nil {
		t.Fatal(err)
	}
	if f.forward["iptables"] != "DROP" {
		t.Fatal(f.forward)
	}
}

// Without a reading after `nft delete` the timer stays.
func TestOffKeepsTheTimerWithoutAReading(t *testing.T) {
	f := newFake(t)
	if reason := f.apply(idA, rule(t, true, SSHEverybody, nil, nil)); reason != "" {
		t.Fatal(reason)
	}
	f.after("nft delete", func() { f.fail["nft list tables"] = true })
	err := f.h.ConsoleOff(context.Background(), f.mark)
	if err == nil || errors.Is(err, ErrLeft) || !f.armed || !f.waiting() {
		t.Fatalf("%v, armed %v, waiting %v", err, f.armed, f.waiting())
	}
}

// A sync whose load fails leaves the files as they were.
func TestSyncPutsTheFilesBack(t *testing.T) {
	f := kept(t)
	before, err := f.h.settings()
	if err != nil {
		t.Fatal(err)
	}
	f.listen("serverdock", "/var/lib/serverdock/bin/serverdock", 800, 9000, 998, "0.0.0.0")
	f.fail["nft -j -f"] = true
	if _, reason := f.h.Sync(context.Background()); reason != ReasonCommand {
		t.Fatal(reason)
	}
	after, err := f.h.settings()
	if err != nil || after.Rules != before.Rules || slices.Contains(after.Found.Own, "tcp/9000") {
		t.Fatalf("%+v %v", after, err)
	}
}

// A Keep that came first leaves Go back nothing to do.
func TestBackAfterKeepIsGone(t *testing.T) {
	f := newFake(t)
	ctx := context.Background()
	if reason := f.apply(idA, rule(t, true, SSHEverybody, nil, nil)); reason != "" {
		t.Fatal(reason)
	}
	run := f.h.Sys.Run
	f.h.Sys.Run = func(c context.Context, argv ...string) ([]byte, error) {
		if strings.Join(argv, " ") == "systemctl start "+Unit {
			if reason := f.h.Keep(c, idA, "sess1"); reason != "" {
				t.Fatal(reason)
			}
		}
		return run(c, argv...)
	}
	if reason := f.h.Back(ctx, idA); reason != ReasonGone {
		t.Fatal(reason)
	}
}
