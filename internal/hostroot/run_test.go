package hostroot

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// socket answers one request after another with result.
func socket(t *testing.T, path string, result hostjob.Result) string {
	t.Helper()
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			if _, err := hostjob.ReadRequest(c); err == nil {
				hostjob.NewAnswer(c).Result(result)
			}
			c.Close()
		}
	}()
	return path
}

func TestPingSockets(t *testing.T) {
	dir := t.TempDir()
	good := hostjob.Result{State: hostjob.StateSucceeded}
	a, b := socket(t, dir+"/a", good), socket(t, dir+"/b", good)
	off := socket(t, dir+"/c", hostjob.Result{State: hostjob.StateRefused, Reason: hostjob.ReasonConsoleOff})
	if err := PingSockets(context.Background(), a, b); err != nil {
		t.Error(err)
	}
	for _, second := range []string{off, dir + "/none"} {
		if PingSockets(context.Background(), a, second) == nil {
			t.Errorf("%s answered", second)
		}
	}
}

// The new program is run, and asked as the agent's user with root given up.
func TestProgramRuns(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("giving up root needs root")
	}
	dir := t.TempDir()
	for _, d := range []string{filepath.Dir(dir), dir} {
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script := dir + "/p"
	text := "#!/bin/sh\ncase \"$1\" in selfcheck) echo 0.7.0 linux amd64;; ping) [ \"$(id -u):$(id -G)\" = 65534:65534 ] ;; *) exit 1;; esac\n"
	if err := os.WriteFile(script, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := SelfCheck(context.Background(), script); err != nil {
		t.Error(err)
	}
	if err := PingAs(script, 65534, 65534)(context.Background()); err != nil {
		t.Error(err)
	}
	if PingAs(script, 0, 0)(context.Background()) == nil {
		t.Error("asked as root")
	}
}

// helper.update starts at most once in 10 minutes, whether it worked or not.
func TestHelperUpdateOnceInTenMinutes(t *testing.T) {
	p := newPublished(t)
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	if got := reason(p.u.Update(context.Background(), now)); got == "" || got == hostjob.ReasonTooSoon {
		t.Errorf("nothing is published: %q", got)
	}
	p.publish("0.6.0", "0.5.0", "good", p.key)
	if got := reason(p.u.Update(context.Background(), now.Add(9*time.Minute))); got != hostjob.ReasonTooSoon || p.installed() != "" {
		t.Errorf("after 9 minutes: %q", got)
	}
	// A clock that was set back does not hold it for ever.
	if err := p.u.Update(context.Background(), now.Add(-time.Hour)); err != nil || p.installed() != "good" {
		t.Errorf("%v", err)
	}
	if err := p.u.Update(context.Background(), now.Add(-time.Hour+11*time.Minute)); err != nil {
		t.Errorf("after 11 minutes: %v", err)
	}
}

// Every name of the list is one the program can parse.
func TestCheckList(t *testing.T) {
	if err := CheckList(); err != nil {
		t.Error(err)
	}
}
