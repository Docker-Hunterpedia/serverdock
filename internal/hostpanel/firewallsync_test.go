package hostpanel

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostfw"
	. "github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// fwSide is a rig whose firewall is on, with a helper that answers from a script.
type fwSide struct {
	*rig
	mu      sync.Mutex
	asked   []string
	answers []string // reasons, the last one repeats
	alerts  []string
	now     int64
	data    any // what a read answers
	texts   []string
}

func newFWSide(t *testing.T, answers ...string) *fwSide {
	f := &fwSide{rig: newRig(t), answers: answers, now: 1000}
	f.d.Mono = func() int64 { f.mu.Lock(); defer f.mu.Unlock(); return f.now }
	f.d.Sleep = func(ctx context.Context, _ time.Duration) error { return context.Cause(ctx) }
	f.d.FirewallPortsAlert = func(title, text string) {
		f.mu.Lock()
		f.alerts, f.texts = append(f.alerts, title), append(f.texts, text)
		f.mu.Unlock()
	}
	f.settings("on")
	f.helper(func(req Request, c net.Conn) {
		f.mu.Lock()
		reason := ""
		if len(f.answers) > 0 {
			reason = f.answers[0]
			if len(f.answers) > 1 {
				f.answers = f.answers[1:]
			}
		}
		f.asked = append(f.asked, req.Job)
		data := f.data
		f.mu.Unlock()
		if data == nil {
			data = map[string]any{}
		}
		state := StateSucceeded
		if reason != "" {
			state = StateFailed
		}
		b, _ := json.Marshal(map[string]any{"result": map[string]any{"state": state, "reason": reason, "data": data}})
		_, _ = io.WriteString(c, string(b)+"\n")
	})
	t.Cleanup(f.d.StopFirewall)
	return f
}

func (f *fwSide) settings(change string) {
	f.file(hostfw.Dir+"/"+hostfw.SettingsFile, `{"format":1,"on":true,"ssh":"everybody","addresses":[],"keep":[],"found":{"ssh":[22]},"change_id":"`+change+`"}`)
	for rel, mode := range map[string]os.FileMode{hostfw.Dir: 0o750, hostfw.Dir + "/" + hostfw.SettingsFile: 0o640} {
		if err := os.Chmod(filepath.Join(f.root, rel), mode); err != nil {
			f.t.Fatal(err)
		}
	}
}

// done waits for the sync that runs.
func (f *fwSide) done() []string {
	f.t.Helper()
	for range 500 {
		f.d.fw.mu.Lock()
		busy := f.d.fw.syncing
		f.d.fw.mu.Unlock()
		if !busy {
			f.mu.Lock()
			defer f.mu.Unlock()
			return slices.Clone(f.asked)
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.t.Fatal("the sync does not end")
	return nil
}

func TestSyncFollowsThePorts(t *testing.T) {
	f := newFWSide(t)
	f.d.SyncFirewall()
	if got := f.done(); len(got) != 0 {
		t.Fatalf("before the ports were sent: %v", got)
	}
	f.d.PortsSent()
	if got := f.done(); !slices.Equal(got, []string{QuickSync}) {
		t.Fatal(got)
	}
	// Two calls at once make at most one more run.
	f.d.SyncFirewall()
	f.d.SyncFirewall()
	f.d.SyncFirewall()
	if got := f.done(); len(got) < 2 || len(got) > 3 {
		t.Fatal(got)
	}
	f.waits("sess-a", 1000)
	before := len(f.done())
	f.d.SyncFirewall()
	if got := f.done(); len(got) != before {
		t.Fatalf("synced while a change waits: %v", got)
	}
}

// Any failure is tried again, and one that stays is told, until a sync succeeds (systems
// review 6).
func TestSyncFailuresAreTriedAgainAndTold(t *testing.T) {
	for _, reason := range []string{ReasonBusy, hostfw.ReasonScan, "command_failed"} {
		t.Run(reason, func(t *testing.T) {
			f := newFWSide(t, reason)
			f.d.PortsSent()
			if got := f.done(); len(got) != 1+syncRetries {
				t.Fatalf("%d tries", len(got))
			}
			f.mu.Lock()
			alerts, f2 := slices.Clone(f.alerts), f
			f2.answers = []string{""}
			f.mu.Unlock()
			if !slices.Equal(alerts, []string{alertFWPortsTitle}) {
				t.Fatalf("alerts %q", alerts)
			}
			f.d.SyncFirewall()
			f.done()
			f.mu.Lock()
			defer f.mu.Unlock()
			if !slices.Equal(f.alerts, []string{alertFWPortsTitle, ""}) {
				t.Errorf("not resolved: %q", f.alerts)
			}
		})
	}
}

func (f *fwSide) events() []string {
	f.act.mu.Lock()
	defer f.act.mu.Unlock()
	var out []string
	for _, c := range f.act.calls {
		if strings.HasPrefix(c, ActionFirewallEvent) && strings.Contains(c, EventWentBack) {
			out = append(out, c)
		}
	}
	return out
}

// The timer's side: a change that is gone and was not kept went back, one that was kept did
// not, and one that stays past its time is taken back by root.
func TestSettleChange(t *testing.T) {
	watched := func(t *testing.T) *fwSide {
		f := newFWSide(t)
		f.d.fw.ready = true
		f.waits("sess-a", 1000)
		f.d.StartFirewall(context.Background())
		return f
	}
	gone := func(f *fwSide) {
		if err := os.RemoveAll(filepath.Join(f.root, hostfw.PendingDir)); err != nil {
			f.t.Fatal(err)
		}
	}
	t.Run("gone back", func(t *testing.T) {
		f := watched(t)
		gone(f)
		f.d.settleChange(testID)
		if got := f.done(); len(f.events()) != 1 || !slices.Equal(got, []string{QuickSync}) {
			t.Fatal(f.events(), got)
		}
	})
	t.Run("kept", func(t *testing.T) {
		f := watched(t)
		gone(f)
		f.settings(testID)
		f.d.settleChange(testID)
		if got := f.done(); len(f.events()) != 0 || len(got) != 1 {
			t.Fatal(f.events(), got)
		}
	})
	t.Run("stays", func(t *testing.T) {
		f := watched(t)
		f.d.settleChange(testID)
		if got := f.done(); len(got) != 0 {
			t.Fatalf("root was asked before its time: %v", got)
		}
		f.mu.Lock()
		f.now = 1000 + 60e9 + int64(30*time.Second)
		f.mu.Unlock()
		f.d.settleChange(testID)
		if got := f.done(); !slices.Equal(got, []string{QuickSync}) || len(f.events()) != 0 {
			t.Fatal(got, f.events())
		}
	})
}

// A change that a new one replaces before its timer ran is logged then, and once.
func TestAReplacedChangeIsLogged(t *testing.T) {
	const other = "ffffffffffffffffffffffffffffffff"
	for name, c := range map[string]struct {
		kept bool
		want int
	}{"went back": {false, 1}, "kept": {true, 0}} {
		t.Run(name, func(t *testing.T) {
			f := newFWSide(t)
			f.waits("sess-a", 1000)
			f.d.StartFirewall(context.Background())
			if err := os.RemoveAll(filepath.Join(f.root, hostfw.PendingDir)); err != nil {
				t.Fatal(err)
			}
			if c.kept {
				f.settings(testID)
			}
			// The old change's timer may be running just now, and is nil then.
			f.d.fw.mu.Lock()
			f.d.fw.timer.Stop()
			f.d.fw.timer = nil
			f.d.fw.mu.Unlock()
			f.d.watchChange(other)
			f.d.settleChange(testID)
			if got := f.events(); len(got) != c.want {
				t.Fatal(got)
			}
		})
	}
}

// A job whose success is only found later, in root's record, is followed like any other.
func TestASuccessFoundLaterIsFollowed(t *testing.T) {
	f := newFWSide(t)
	f.d.fw.ready = true
	if err := f.d.end(context.Background(), jobs.Job{ID: 1}, Payload{Job: JobFirewallSet, Values: map[string]string{"state": On}}, nil); err != nil {
		t.Fatal(err)
	}
	if got := f.done(); !slices.Equal(got, []string{QuickSync}) {
		t.Fatal(got)
	}
}

// A way out through a VPN is told as what it is.
func TestSyncTellsATrustedRoute(t *testing.T) {
	f := newFWSide(t, hostfw.ReasonIface)
	f.d.PortsSent()
	f.done()
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.texts, []string{textFWIface}) {
		t.Fatal(f.texts)
	}
}

// A sync that looked at nothing, because a change waits, resolves no alert.
func TestAWaitingChangeResolvesNoAlert(t *testing.T) {
	f := newFWSide(t)
	f.d.fw.ready, f.d.fw.stale = true, true
	f.waits("sess-a", 1000)
	f.d.SyncFirewall()
	f.done()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.alerts) != 0 {
		t.Fatal(f.alerts)
	}
}

// SSH moved to another port by hand: looking at the page starts a sync.
func TestThePageSyncsWhenSSHMoved(t *testing.T) {
	for reach, want := range map[string]int{hostfw.ReachClosed: 2, hostfw.ReachOpen: 1} {
		t.Run(reach, func(t *testing.T) {
			f := newFWSide(t)
			f.d.fw.ready = true
			data := hostfw.EmptyData(hostfw.StateOn)
			data.On = true
			data.Ports = []hostfw.Port{{Proto: "tcp", Port: 2222, Owner: hostfw.OwnerSSH, Reach: reach}}
			f.data = data
			if _, err := f.d.firewallRead(context.Background(), actions.Call{}, actions.None{}); err != nil {
				t.Fatal(err)
			}
			if got := f.done(); len(got) != want {
				t.Fatal(got)
			}
		})
	}
}

// After a sync that failed for good, looking at the page tries again, as its alert says.
func TestThePageSyncsWhenThePortsAreStale(t *testing.T) {
	f := newFWSide(t)
	f.d.fw.ready, f.d.fw.stale = true, true
	data := hostfw.EmptyData(hostfw.StateOn)
	data.On = true
	f.data = data
	if _, err := f.d.firewallRead(context.Background(), actions.Call{}, actions.None{}); err != nil {
		t.Fatal(err)
	}
	if got := f.done(); !slices.Equal(got, []string{RootReadFirewall, QuickSync}) {
		t.Fatal(got)
	}
}

// A start of ServerDock reads a firewall that should be on, and a job that is refused while
// a change waits leaves somebody watching it.
func TestStartAndRefusalFollowTheFirewall(t *testing.T) {
	f := newFWSide(t)
	var alerts []string
	f.d.FirewallAlert = func(title, _ string) { f.mu.Lock(); alerts = append(alerts, title); f.mu.Unlock() }
	f.helper(func(_ Request, c net.Conn) {
		_, _ = io.WriteString(c, `{"result":{"state":"succeeded","data":{"state":"removed"}}}`+"\n")
	})
	f.d.StartFirewall(context.Background())
	f.d.fw.wg.Wait()
	if got := f.d.FirewallState(); got != hostfw.StateRemoved || !slices.Equal(alerts, []string{alertFWTitle}) {
		t.Fatal(got, alerts)
	}
	f.waits("sess-a", 1000)
	if got := f.d.busy(context.Background(), 0); got != TextDeadman {
		t.Fatal(got)
	}
	f.d.fw.mu.Lock()
	defer f.d.fw.mu.Unlock()
	if f.d.fw.waiting != testID || f.d.fw.timer == nil {
		t.Error("nobody watches the change")
	}
}
