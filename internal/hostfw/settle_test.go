package hostfw

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// failAfterLoad makes cmd fail once the new rules are in the kernel.
func (f *fake) failAfterLoad(cmd string) {
	f.h.Hook = func(s string) error {
		if s == "loaded" {
			f.fail[cmd] = true
		}
		return nil
	}
}

// Without a reading that shows the old rules, the timer stays and the change waits
// (systems review 2).
func TestAFailureAfterTheLoadKeepsTheWayBack(t *testing.T) {
	for _, cmd := range []string{"nft list tables", "nft -j -f"} {
		t.Run(cmd, func(t *testing.T) {
			f := newFake(t)
			if reason := f.apply(idA, rule(t, true, SSHEverybody, nil, nil)); reason != "" {
				t.Fatal(reason)
			}
			if reason := f.h.Keep(context.Background(), idA, "sess1"); reason != "" {
				t.Fatal(reason)
			}
			f.failAfterLoad(cmd)
			if cmd == "nft -j -f" {
				// The load is done; checking it fails, and so does loading the old rules.
				f.h.Hook = func(s string) error {
					if s == "loaded" {
						f.fail["nft list tables"], f.fail[cmd] = true, true
					}
					return nil
				}
			}
			if reason := f.apply(idB, rule(t, true, SSHEverybody, nil, []string{"udp/53"})); reason != ReasonCommand {
				t.Fatal(reason)
			}
			if !f.armed || !f.waiting() {
				t.Errorf("armed %v, waiting %v", f.armed, f.waiting())
			}
		})
	}
}

func TestOffAtTheServerKeepsTheTimerWhileTheTableIsThere(t *testing.T) {
	f := newFake(t)
	if reason := f.apply(idA, rule(t, true, SSHEverybody, nil, nil)); reason != "" {
		t.Fatal(reason)
	}
	f.fail["nft delete"] = true
	if err := f.h.ConsoleOff(context.Background(), f.mark); err == nil {
		t.Fatal("no error")
	}
	if !f.armed || !f.waiting() {
		t.Errorf("armed %v, waiting %v", f.armed, f.waiting())
	}
}

// Keep stops the timer only after the kernel shows the kept rules.
func TestKeepStopsTheTimerOnlyAfterAReading(t *testing.T) {
	f := newFake(t)
	if reason := f.apply(idA, rule(t, true, SSHEverybody, nil, nil)); reason != "" {
		t.Fatal(reason)
	}
	f.fail["nft list tables"] = true
	if reason := f.h.Keep(context.Background(), idA, "sess1"); reason != ReasonCommand || !f.armed {
		t.Fatal(reason, f.armed)
	}
	delete(f.fail, "nft list tables")
	if reason := f.h.Keep(context.Background(), idA, "sess1"); reason != "" || f.armed {
		t.Fatal(reason, f.armed)
	}
}

// A change whose time has passed is taken back by whoever next looks under the lock: a lost
// timer blocks nothing.
func TestAnOverdueChangeIsTakenBack(t *testing.T) {
	for name, next := range map[string]func(f *fake) string{
		"apply": func(f *fake) string { return f.apply(idB, rule(f.t, false, SSHEverybody, nil, nil)) },
		"sync": func(f *fake) string {
			_, reason := f.h.Sync(context.Background())
			return reason
		},
		"overdue": func(f *fake) string { f.h.Overdue(context.Background()); return "" },
		"keep": func(f *fake) string {
			if reason := f.h.Keep(context.Background(), idA, "sess1"); reason != ReasonGone {
				return reason
			}
			return ""
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			now := int64(time.Hour)
			f.h.Mono = func() int64 { return now }
			if reason := f.apply(idA, rule(t, true, SSHEverybody, nil, nil)); reason != "" {
				t.Fatal(reason)
			}
			f.armed = false // the timer is lost
			now += int64(time.Duration(WaitSeconds)*time.Second + overdueAfter - time.Second)
			f.h.Overdue(context.Background())
			if !f.waiting() || f.loaded == "" {
				t.Fatal("taken back before its time")
			}
			now += int64(2 * time.Second)
			if reason := next(f); reason != "" {
				t.Fatal(reason)
			}
			if f.waiting() || f.loaded != "" {
				t.Errorf("waiting %v, loaded %q", f.waiting(), f.loaded)
			}
		})
	}
}

// Only ports that ServerDock itself holds are closed by a sync: a VPN, SSH or a container
// that is not up yet keeps its port (systems review 3).
func TestSyncNeverClosesWhatIsNotServerDocks(t *testing.T) {
	f := newFake(t)
	ctx := context.Background()
	f.wg = true
	f.out["wg show all listen-port"] = "wg0\t51820\n"
	f.listen("docker-proxy", "/usr/bin/docker-proxy", 904, 5000, 0, "0.0.0.0")
	if reason := f.apply(idA, rule(t, true, SSHEverybody, nil, nil)); reason != "" {
		t.Fatal(reason)
	}
	if reason := f.h.Keep(ctx, idA, "sess1"); reason != "" {
		t.Fatal(reason)
	}
	if !strings.Contains(f.loaded, "51820") {
		t.Fatal("WireGuard's port is not open")
	}
	f.out["wg show all listen-port"] = ""
	// The container is not up yet: its port is not listened on.
	f.unlisten(5000)
	f.out["systemctl show --property=ActiveState,Listen ssh.socket"] = "ActiveState=active\nListen=[::]:2222 (Stream)\n"
	out, reason := f.h.Sync(ctx)
	if reason != "" || len(out.Closed) != 0 {
		t.Fatal(out, reason)
	}
	s, err := f.h.settings()
	if err != nil || !slices.Contains(s.Found.Proxy, "tcp/5000") || !slices.Equal(s.Found.WireGuard, []int{51820}) || !slices.Contains(s.Found.SSH, 22) || !slices.Contains(s.Found.SSH, 2222) {
		t.Fatalf("%+v %v", s.Found, err)
	}
}

// unlisten takes the lines of port out of /proc/net/tcp.
func (f *fake) unlisten(port int) {
	f.t.Helper()
	old, err := os.ReadFile(filepath.Join(f.root, "/proc/net/tcp"))
	if err != nil {
		f.t.Fatal(err)
	}
	var keep []string
	for _, l := range strings.SplitAfter(string(old), "\n") {
		if !strings.Contains(l, fmt.Sprintf(":%04X ", port)) {
			keep = append(keep, l)
		}
	}
	f.write("/proc/net/tcp", strings.Join(keep, ""))
}

// A sync that was cut between its files and the load is made good by the next one.
func TestSyncLoadsWhatItOnlySaved(t *testing.T) {
	f := newFake(t)
	ctx := context.Background()
	if reason := f.apply(idA, rule(t, true, SSHEverybody, nil, nil)); reason != "" {
		t.Fatal(reason)
	}
	if reason := f.h.Keep(ctx, idA, "sess1"); reason != "" {
		t.Fatal(reason)
	}
	want := f.loaded
	f.loaded = strings.Replace(want, "8443", "8444", 1)
	if _, reason := f.h.Sync(ctx); reason != "" || f.loaded != want {
		t.Fatal(reason, f.loaded)
	}
}
