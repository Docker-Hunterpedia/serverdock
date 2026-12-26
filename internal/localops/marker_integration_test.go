//go:build integration

package localops

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// On real Docker: a terminal's shell with a background child, and one that ignores HUP, end;
// an exec without the marker stays.
func TestEndMarkedOnDocker(t *testing.T) {
	r := start(t, "alpine:latest", nil, []string{"sleep", "600"}, "true")
	ctx := context.Background()
	execID, err := r.docker.ExecCreate(ctx, r.container, []string{"/bin/sh", "-c", `sleep 301 & sh -c 'trap "" HUP; sleep 302; true' & wait`},
		[]string{MarkerEnv + "=" + testMarker})
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = r.docker.ExecStart(ctx, execID, io.Discard, io.Discard)
	}()
	name := docker(t, "inspect", "-f", "{{.Name}}", r.container)[1:]
	docker(t, "exec", "-d", name, "sleep", "303")
	procs := func() string {
		out, _ := exec.Command("docker", "exec", name, "ps", "-o", "args").Output()
		return string(out)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if p := procs(); strings.Contains(p, "sleep 301") && strings.Contains(p, "sleep 302") && strings.Contains(p, "sleep 303") {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("the processes did not start: %s", p)
		}
	}
	if !EndMarked(ctx, r.docker, r.container, testMarker, execID, time.Minute) {
		t.Errorf("not confirmed: %s", procs())
	}
	p := procs()
	if strings.Contains(p, "sleep 301") || strings.Contains(p, "sleep 302") {
		t.Errorf("marked processes are left: %s", p)
	}
	if !strings.Contains(p, "sleep 303") {
		t.Errorf("an unmarked process was ended: %s", p)
	}
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Error("the exec did not end")
	}
}

// A program started as another user cannot be looked into (security review M1): while the
// shell lives it is ended with its session, and once the shell is gone it is not confirmed.
func TestEndMarkedAnotherUser(t *testing.T) {
	for image, as := range map[string]string{
		"alpine:latest":      "su nobody -s /bin/sh -c 'sleep %d'",
		"debian:stable-slim": "setpriv --reuid 1000 --regid 1000 --clear-groups sleep %d",
	} {
		t.Run(image, func(t *testing.T) {
			r := start(t, image, nil, []string{"sleep", "600"}, "true")
			ctx := context.Background()
			name := docker(t, "inspect", "-f", "{{.Name}}", r.container)[1:]
			// /proc only: debian:stable-slim has no ps.
			sleeps := func(n string) bool {
				return exec.Command("docker", "exec", name, "sh", "-c", `for p in /proc/[0-9]*; do tr '\0' ' ' <$p/cmdline | grep -q '^sleep `+n+` $' && exit 0; done; exit 1`).Run() == nil
			}
			waitFor := func(n string) {
				for deadline := time.Now().Add(20 * time.Second); !sleeps(n); time.Sleep(100 * time.Millisecond) {
					if time.Now().After(deadline) {
						t.Fatalf("sleep %s did not start", n)
					}
				}
			}
			// A terminal whose shell lives, with a program of another user in its session.
			execID, err := r.docker.ExecCreateTTY(ctx, r.container, []string{"/bin/sh", "-c", fmt.Sprintf(as, 311) + "; true"}, []string{MarkerEnv + "=" + testMarker})
			if err != nil {
				t.Fatal(err)
			}
			conn, err := r.docker.ExecAttachTTY(ctx, execID)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			go func() { _, _ = io.Copy(io.Discard, conn) }()
			waitFor("311")
			if !EndMarked(ctx, r.docker, r.container, testMarker, execID, 10*time.Second) || sleeps("311") {
				t.Errorf("the program in the living shell's session: still there %v", sleeps("311"))
			}
			// The shell has gone and left it behind, in no session that can be found.
			gone, err := r.docker.ExecCreate(ctx, r.container, []string{"/bin/sh", "-c", "setsid " + fmt.Sprintf(as, 312) + " >/dev/null 2>&1 &"}, []string{MarkerEnv + "=" + testMarker})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.docker.ExecStart(ctx, gone, io.Discard, io.Discard); err != nil {
				t.Fatal(err)
			}
			waitFor("312")
			if EndMarked(ctx, r.docker, r.container, testMarker, gone, 10*time.Second) {
				t.Error("confirmed although a program of another user runs:", sleeps("312"))
			}
			// The same program, older than the terminal, is none of its business.
			time.Sleep(4 * time.Second)
			plain, err := r.docker.ExecCreate(ctx, r.container, []string{"/bin/sh", "-c", "exit 0"}, []string{MarkerEnv + "=" + testMarker})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.docker.ExecStart(ctx, plain, io.Discard, io.Discard); err != nil {
				t.Fatal(err)
			}
			if !EndMarked(ctx, r.docker, r.container, testMarker, plain, time.Millisecond) {
				t.Error("a plain terminal beside an older program of another user is not confirmed")
			}
		})
	}
}

// The exception for a database's processes is for PostgreSQL alone: in another image a
// second program of the app's own name and user, left behind, may still run (security).
func TestEndMarkedNamesakeOfAnotherApp(t *testing.T) {
	const as = "setpriv --reuid 1000 --regid 1000 --clear-groups sleep "
	r := start(t, "debian:stable-slim", nil, []string{"sh", "-c", "exec " + as + "600"}, "true")
	ctx := context.Background()
	gone, err := r.docker.ExecCreate(ctx, r.container, []string{"/bin/sh", "-c", "setsid " + as + "313 >/dev/null 2>&1 &"}, []string{MarkerEnv + "=" + testMarker})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.docker.ExecStart(ctx, gone, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	if EndMarked(ctx, r.docker, r.container, testMarker, gone, 10*time.Second) {
		t.Error("confirmed although a program of another user runs")
	}
}

// A second database server started by hand in the terminal daemonizes: parent 1, the server's
// name, a session of its own and the server's user. It runs on, so the end is not confirmed.
func TestEndMarkedSecondServer(t *testing.T) {
	for _, c := range []struct {
		image, start, runs string
		env, ready         []string
	}{
		{"postgres:18.7-alpine",
			`gosu postgres initdb -D /tmp/second >/dev/null && gosu postgres pg_ctl -D /tmp/second -o "-p 5499 -k /tmp" -l /tmp/second.log -w start >/dev/null`,
			`gosu postgres pg_ctl -D /tmp/second status`,
			[]string{"POSTGRES_PASSWORD=throwaway-test-only"}, []string{"pg_isready", "-h", "127.0.0.1"}},
		// Without children of its own, only its title tells it from the server's processes.
		{"postgres:18.7-alpine",
			`gosu postgres initdb -D /tmp/single >/dev/null && mkfifo /tmp/hold && chown postgres /tmp/hold && (setsid gosu postgres sh -c "exec postgres --single -D /tmp/single postgres <>/tmp/hold >/tmp/single.log 2>&1" &)`,
			`sleep 1; pgrep -f -- "[p]ostgres --single"`,
			[]string{"POSTGRES_PASSWORD=throwaway-test-only"}, []string{"pg_isready", "-h", "127.0.0.1"}},
		{"redis:8.8.6-alpine",
			`setpriv --reuid redis --regid redis --clear-groups redis-server --port 6399 --daemonize yes --dir /tmp --save ""`,
			`sleep 1; redis-cli -p 6399 ping`, nil, []string{"redis-cli", "ping"}},
		{"mysql:9.7.4",
			`mkdir /tmp/second && chown mysql /tmp/second && mysqld --initialize-insecure --user=mysql --datadir=/tmp/second/d >/dev/null 2>&1 && mysqld --user=mysql --datadir=/tmp/second/d --port=3399 --socket=/tmp/second/s --mysqlx=OFF --daemonize >/dev/null 2>&1`,
			`mysqladmin -S /tmp/second/s ping`,
			[]string{"MYSQL_ROOT_PASSWORD=throwaway-test-only"}, []string{"mysqladmin", "ping", "-h", "127.0.0.1"}},
	} {
		t.Run(c.image, func(t *testing.T) {
			r := start(t, c.image, c.env, nil, c.ready...)
			ctx := context.Background()
			run := func(script string, env []string) (string, int) {
				id, err := r.docker.ExecCreate(ctx, r.container, []string{"/bin/sh", "-c", script}, env)
				if err != nil {
					t.Fatal(err)
				}
				var out bytes.Buffer
				code, err := r.docker.ExecStart(ctx, id, &out, &out)
				if err != nil {
					t.Fatal(err)
				}
				return out.String(), code
			}
			// The server itself must be older than the terminal, or its own processes count too.
			time.Sleep(5 * time.Second)
			began := time.Now()
			gone, err := r.docker.ExecCreate(ctx, r.container, []string{"/bin/sh", "-c", c.start}, []string{MarkerEnv + "=" + testMarker})
			if err != nil {
				t.Fatal(err)
			}
			if code, err := r.docker.ExecStart(ctx, gone, io.Discard, io.Discard); err != nil || code != 0 {
				t.Fatalf("the second server did not start: %d, %v", code, err)
			}
			confirmed := EndMarked(ctx, r.docker, r.container, testMarker, gone, time.Since(began)+time.Second)
			out, code := run(c.runs, nil)
			if code != 0 {
				t.Fatalf("the second server does not run after the end, so nothing is shown: %q", out)
			}
			if confirmed {
				t.Errorf("confirmed although the second server runs: %q", out)
			}
		})
	}
}
