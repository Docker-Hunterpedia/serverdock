package hostfw

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const sdMainPID = "systemctl show --property=MainPID --value serverdock.service"

// Each way a scan comes up short. None of them may close a port (security review 1).
var shortScans = map[string]func(f *fake){
	"too many descriptors": func(f *fake) {
		old := maxFD
		maxFD = 2
		f.t.Cleanup(func() { maxFD = old })
		// A process that is listed before ServerDock's, with more descriptors than are read.
		f.listen("noisy", "/usr/bin/noisy", 100, 7001, 1000, "0.0.0.0")
		for _, n := range []string{"a", "b", "c"} {
			if err := os.Symlink("/dev/null", filepath.Join(f.root, "/proc/100/fd", n)); err != nil {
				f.t.Fatal(err)
			}
		}
	},
	"MainPID fails":    func(f *fake) { f.fail[sdMainPID] = true },
	"ssh.socket fails": func(f *fake) { f.fail["systemctl show --property=ActiveState,Listen ssh.socket"] = true },
	"tcp6 cannot be read": func(f *fake) {
		p := filepath.Join(f.root, "/proc/net/tcp6")
		_ = os.Remove(p)
		if err := os.MkdirAll(p, 0o755); err != nil {
			f.t.Fatal(err)
		}
	},
	"tcp is longer than is read": func(f *fake) { f.write("/proc/net/tcp", strings.Repeat("x", maxProc+1)) },
	"ServerDock is not running":  func(f *fake) { f.out[sdMainPID] = "0\n" },
	"none of ServerDock's sockets is found": func(f *fake) {
		if err := os.RemoveAll(filepath.Join(f.root, "/proc/800/fd")); err != nil {
			f.t.Fatal(err)
		}
	},
}

func TestAShortScanNeverClosesAnything(t *testing.T) {
	for name, cut := range shortScans {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			ctx := context.Background()
			if reason := f.apply(idA, rule(t, true, SSHEverybody, nil, nil)); reason != "" {
				t.Fatal(reason)
			}
			if reason := f.h.Keep(ctx, idA, "sess1"); reason != "" {
				t.Fatal(reason)
			}
			before := f.loaded
			if !strings.Contains(before, "8443") {
				t.Fatal("the panel's port is not in the rules")
			}
			cut(f)
			if _, reason := f.h.Sync(ctx); reason != ReasonScan {
				t.Errorf("sync: %q", reason)
			}
			if f.loaded != before {
				t.Errorf("the rules changed:\n%s", f.loaded)
			}
			if reason := f.apply(idB, rule(t, true, SSHEverybody, nil, nil)); reason != ReasonScan {
				t.Errorf("apply: %q", reason)
			}
			if slices.ContainsFunc(f.calls, func(c string) bool { return strings.Contains(c, "nft delete") }) || f.loaded != before {
				t.Error("something was closed")
			}
		})
	}
}
