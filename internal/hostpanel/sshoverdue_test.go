package hostpanel

import (
	"context"
	"encoding/json"
	. "github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A change past its time refuses every job, so no job would reach the helper to end it: the
// panel then asks root once, and that read runs the way back.
func TestSSHOverdueAskedByThePanel(t *testing.T) {
	c := SSHChange{Format: SSHFormat, ID: testID, BootID: bootA, Session: "sess", Deadline: int64(time.Hour),
		New: SSHSettings{Password: SSHOff, Root: SSHOwn}, Old: SSHSettings{Password: SSHOwn, Root: SSHOwn}}
	state, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]struct {
		record string
		mono   int64
		asked  int
	}{
		"not past its time": {string(state), c.Deadline + int64(time.Second), 0},
		"past its time":     {string(state), c.Deadline + int64(2*time.Minute), 1},
		"unreadable":        {"{", 0, 1},
	} {
		r := newRig(t)
		r.file(SSHChangeFile, p.record)
		r.d.Mono = func() int64 { return p.mono }
		asked := r.helper(func(req Request, conn net.Conn) {
			// What root does when it is past its time.
			_ = os.Remove(filepath.Join(r.root, SSHChangeFile))
			_, _ = conn.Write([]byte(`{"result":{"state":"succeeded","data":{}}}` + "\n"))
		})
		got := r.d.busy(context.Background(), 0)
		if int(asked.Load()) != p.asked || (got == TextSSHDeadman) != (p.asked == 0) {
			t.Errorf("%s: asked %d, %q", name, asked.Load(), got)
		}
	}
}

// What must not start asks for each of the two: an SSH change that waits is not called the
// firewall's.
func TestSSHAndFirewallWaitingAreToldApart(t *testing.T) {
	c := SSHChange{Format: SSHFormat, ID: testID, BootID: bootA, Session: "sess", Deadline: int64(time.Hour),
		New: SSHSettings{Password: SSHOff, Root: SSHOwn}, Old: SSHSettings{Password: SSHOwn, Root: SSHOwn}}
	state, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t)
	r.d.Mono = func() int64 { return 0 }
	if r.d.SSHWaiting() {
		t.Error("nothing waits")
	}
	r.file(SSHChangeFile, string(state))
	if !r.d.SSHWaiting() || r.d.FirewallWaiting() {
		t.Errorf("ssh %v, firewall %v", r.d.SSHWaiting(), r.d.FirewallWaiting())
	}
}
