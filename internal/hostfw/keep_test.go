package hostfw

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostchange"
)

func (f *fake) stat(path string) fs.FileInfo {
	f.t.Helper()
	st, err := os.Stat(filepath.Join(f.root, path))
	if err != nil {
		f.t.Fatal(err)
	}
	return st
}

// Keep writes no file, only renames: a full disk does not send the change back.
func TestKeepNeedsNoRoom(t *testing.T) {
	f := newFake(t)
	if got := f.apply(idA, rule(t, true, SSHEverybody, nil, []string{"udp/53"})); got != "" {
		t.Fatal(got)
	}
	rules, settings := f.stat(PendingDir+"/"+ActiveFile), f.stat(PendingDir+"/"+SettingsFile)
	if got := f.h.Keep(context.Background(), idA, "sess1"); got != "" {
		t.Fatal(got)
	}
	if !os.SameFile(rules, f.stat(Dir+"/"+ActiveFile)) || !os.SameFile(settings, f.stat(Dir+"/"+SettingsFile)) {
		t.Fatal("Keep wrote a file anew")
	}
}

// Cut after the settings moved and before the rules did: the timer ends with the old ones,
// a second Keep with the new ones.
func TestKeepCutAfterTheSettingsMoved(t *testing.T) {
	for _, then := range []string{"timer", "keep"} {
		t.Run(then, func(t *testing.T) {
			f := newFake(t)
			if got := f.apply(idA, rule(t, true, SSHEverybody, nil, []string{"udp/53"})); got != "" {
				t.Fatal(got)
			}
			f.h.Hook = func(s string) error {
				if s == "moved-settings" {
					return errKill
				}
				return nil
			}
			if got := f.h.Keep(context.Background(), idA, "sess1"); got != ReasonCommand {
				t.Fatal(got)
			}
			f.h.Hook = nil
			want := []string{"udp/53"}
			if then == "timer" {
				f.restore()
				f.h.recover()
				want = []string{}
			} else if got := f.h.Keep(context.Background(), idA, "sess1"); got != "" {
				t.Fatal(got)
			}
			if d := f.read(); d.On != (then == "keep") || !slices.Equal(d.Keep, want) || f.waiting() {
				t.Fatalf("%+v", d)
			}
		})
	}
}

// nftables is installed before the lock is taken: who holds it does not wait for apt, and
// the install waits for dpkg's own lock.
func TestNftIsInstalledBeforeTheLock(t *testing.T) {
	f := newFake(t)
	f.h.Sys.Has = func(string) bool { return false }
	unlock, err := hostchange.Lock(context.Background(), f.h.Sys.P(LockPath), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithCancel(context.Background())
	run := f.h.Sys.Run
	f.h.Sys.Run = func(c context.Context, argv ...string) ([]byte, error) {
		out, err := run(c, argv...)
		if argv[0] == "apt-get" {
			f.h.Sys.Has = func(n string) bool { return n == "nft" }
			cancel() // end the wait for the lock that follows
		}
		return out, err
	}
	got := f.h.Apply(ctx, ApplyInput{Rule: rule(t, true, SSHEverybody, nil, nil), ID: idA, Session: "sess1"})
	if got != ReasonBusy || !f.ran("apt-get -o DPkg::Lock::Timeout=300 install -y --no-install-recommends nftables") {
		t.Fatal(got, f.calls)
	}
}
