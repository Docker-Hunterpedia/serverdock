//go:build integration

package localops

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
)

// The terminal against real Docker, through the real hub and agent protocol: a shell, its
// size, a background child, a flood, and each way of ending it, after which nothing that
// carries the marker is left in the container.

const termID = "Term_0123456789abcdefghi"

// session is the hub's side of a local agent that serves r's ops; kill stops the agent.
func (r *rig) session(t *testing.T) (s *hub.Session, kill func()) {
	t.Helper()
	quiet := slog.New(slog.DiscardHandler)
	ctx, cancel := context.WithCancel(context.Background())
	actx, akill := context.WithCancel(ctx)
	h := hub.New(ctx, quiet)
	a, b := net.Pipe()
	var wg sync.WaitGroup
	wg.Go(func() { _ = h.Attach(ctx, hub.LocalID, a, 0) })
	wg.Go(func() {
		_ = agent.Serve(actx, b, agent.Config{Logs: dockerapi.NewOwnedLogs(r.docker, r.instance), Mode: agent.ModeLocal, Ops: r.h}, 0, quiet)
	})
	t.Cleanup(func() { cancel(); wg.Wait() })
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if s, ok := h.Get(hub.LocalID); ok {
			<-s.HelloDone()
			return s, akill
		}
		if time.Now().After(deadline) {
			t.Fatal("the agent did not attach")
		}
	}
}

type term struct {
	t      *testing.T
	w      io.Writer
	r      *bufio.Reader
	buf    []byte
	out    bytes.Buffer
	execID string
}

func (x *term) frame() (byte, []byte) {
	x.t.Helper()
	typ, p, err := agentops.ReadTTYFrame(x.r, x.buf)
	if err != nil {
		x.t.Fatalf("read: %v after %q", err, x.out.String())
	}
	switch typ {
	case agentops.TTYStarted:
		x.execID = string(p)
	case agentops.TTYData:
		x.out.Write(p)
	}
	return typ, p
}

func (x *term) until(text string) {
	x.t.Helper()
	for !strings.Contains(x.out.String(), text) {
		if typ, _ := x.frame(); typ == agentops.TTYEnd {
			x.t.Fatalf("ended before %q: %q", text, x.out.String())
		}
	}
}

func (x *term) send(typ byte, p []byte) {
	x.t.Helper()
	if err := agentops.WriteTTYFrame(x.w, typ, p); err != nil {
		x.t.Fatal(err)
	}
}

// open runs script on a terminal of r's container. The result is nil when script left with err.
func (r *rig) open(t *testing.T, s *hub.Session, script func(x *term) error) (*agentops.ExecTTYResult, error) {
	t.Helper()
	var res *agentops.ExecTTYResult
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	err := s.CallDuplex(ctx, agent.OpExecTTY, agentops.ExecTTYArgs{Container: r.container, Service: 7, ID: termID},
		func(w io.Writer, br *bufio.Reader, result func() (json.RawMessage, error)) error {
			x := &term{t: t, w: w, r: br, buf: make([]byte, agentops.TTYMaxPayload)}
			// A refusal comes as the result line, with no frame before it.
			if b, err := br.Peek(1); err == nil && b[0] == '{' {
				_, err := result()
				return err
			}
			if err := script(x); err != nil {
				return err
			}
			raw, err := result()
			if err != nil {
				return err
			}
			res = &agentops.ExecTTYResult{}
			return json.Unmarshal(raw, res)
		})
	return res, err
}

// marked lists the processes in the container that carry the marker.
func (r *rig) marked(t *testing.T) string {
	t.Helper()
	out, _ := exec.Command("docker", "exec", r.container, "/bin/ash", "-c", `grep -l "SERVERDOCK_TERMINAL=`+termID+`" /proc/[0-9]*/environ 2>/dev/null; true`).CombinedOutput()
	return strings.TrimSpace(string(out))
}

func (r *rig) noneLeft(t *testing.T, after string) {
	t.Helper()
	for deadline := time.Now().Add(EndMarkedWait + 2*time.Second); ; time.Sleep(200 * time.Millisecond) {
		left := r.marked(t)
		if left == "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("after %s these still run: %s", after, left)
		}
	}
}

func end(x *term) {
	x.send(agentops.TTYEnd, nil)
	for {
		if typ, _ := x.frame(); typ == agentops.TTYEnd {
			return
		}
	}
}

func TestIntegrationTerminal(t *testing.T) {
	r := start(t, "alpine:latest", nil, []string{"sleep", "600"}, "true")
	s, killAgent := r.session(t)

	background := func(x *term) {
		x.send(agentops.TTYResize, agentops.TTYSize{Cols: 123, Rows: 45}.Payload())
		x.send(agentops.TTYData, []byte("sleep 300 & stty size; echo mark-$((6*7))\r"))
		x.until("45 123")
		x.until("mark-42")
		if x.execID == "" || r.marked(t) == "" {
			t.Fatal("no exec id, or the marker is not seen")
		}
	}

	res, err := r.open(t, s, func(x *term) error {
		background(x)
		end(x)
		return nil
	})
	if err != nil || res == nil || !res.Ended || res.ContainerStopped {
		t.Fatalf("ended by the panel: %+v %v", res, err)
	}
	r.noneLeft(t, "the end frame")

	res, err = r.open(t, s, func(x *term) error {
		x.send(agentops.TTYData, []byte("sleep 300 & exit\r"))
		for {
			if typ, _ := x.frame(); typ == agentops.TTYEnd {
				x.send(agentops.TTYEnd, nil)
				return nil
			}
		}
	})
	if err != nil || res == nil || !res.Ended {
		t.Fatalf("exit: %+v %v", res, err)
	}
	r.noneLeft(t, "exit")

	// The panel drops the stream, as when its side of the terminal dies.
	gone := errors.New("gone")
	if _, err := r.open(t, s, func(x *term) error { background(x); return gone }); !errors.Is(err, gone) {
		t.Fatal(err)
	}
	r.noneLeft(t, "a dropped stream")

	// A flood that nobody reads: the shell waits, and memory stays.
	var before, after runtime.MemStats
	res, err = r.open(t, s, func(x *term) error {
		x.send(agentops.TTYData, []byte("yes\r"))
		x.until("y\r\ny")
		runtime.GC()
		runtime.ReadMemStats(&before)
		time.Sleep(3 * time.Second)
		runtime.GC()
		runtime.ReadMemStats(&after)
		end(x)
		return nil
	})
	if err != nil || res == nil || !res.Ended {
		t.Fatalf("flood: %+v %v", res, err)
	}
	if grown := int64(after.HeapAlloc) - int64(before.HeapAlloc); grown > 1<<20 {
		t.Errorf("a stopped reader grew the heap by %d bytes", grown)
	}
	r.noneLeft(t, "the flood")

	// A paste into a program that does not read its input, then "end" (systems A1): 100 KB,
	// and then far more than every buffer on the way holds.
	for _, frames := range []int{7, 512} {
		var took time.Duration
		notices := 0
		res, err = r.open(t, s, func(x *term) error {
			x.send(agentops.TTYData, []byte("stty raw -echo; echo go-$((1+1)); sleep 300\r"))
			x.until("go-2")
			for range frames {
				x.send(agentops.TTYData, bytes.Repeat([]byte("p"), agentops.TTYMaxPayload))
			}
			time.Sleep(500 * time.Millisecond)
			began := time.Now()
			x.send(agentops.TTYEnd, nil)
			for {
				switch typ, _ := x.frame(); typ {
				case agentops.TTYNotice:
					notices++
				case agentops.TTYEnd:
					took = time.Since(began)
					return nil
				}
			}
		})
		if err != nil || res == nil || !res.Ended || took > 15*time.Second {
			t.Fatalf("a paste of %d frames into sleep: %+v %v after %s", frames, res, err, took)
		}
		if frames > 100 && notices == 0 {
			t.Error("input was dropped and nothing said so")
		}
		t.Logf("%d frames into sleep: ended after %s, %d notices", frames, took, notices)
		r.noneLeft(t, "a paste into sleep")
	}

	// The agent stops.
	if _, err := r.open(t, s, func(x *term) error {
		background(x)
		killAgent()
		for {
			if _, _, err := agentops.ReadTTYFrame(x.r, x.buf); err != nil {
				return err
			}
		}
	}); err == nil {
		t.Fatal("no error from a killed agent")
	}
	r.noneLeft(t, "the agent stopping")

	// The container stops under the terminal.
	s, _ = r.session(t)
	res, err = r.open(t, s, func(x *term) error {
		x.until("#")
		docker(t, "stop", "-t", "1", r.container)
		for {
			if typ, _ := x.frame(); typ == agentops.TTYEnd {
				x.send(agentops.TTYEnd, nil)
				return nil
			}
		}
	})
	if err != nil || res == nil || !res.Ended || !res.ContainerStopped {
		t.Fatalf("a stopped container: %+v %v", res, err)
	}
	docker(t, "start", r.container)

	// An image without a shell.
	docker(t, "exec", r.container, "/bin/busybox", "sh", "-c", "cp /bin/busybox /bin/ash2; rm -f /bin/sh /bin/bash")
	_, err = r.open(t, s, func(x *term) error { t.Error("a terminal without a shell"); return gone })
	var oe *agent.OpError
	if !errors.As(err, &oe) || oe.Msg != agentops.MsgNoShell {
		t.Errorf("no shell: %v", err)
	}
}

// bash is taken where the image has it.
func TestIntegrationTerminalBash(t *testing.T) {
	r := start(t, "debian:stable-slim", nil, []string{"sleep", "600"}, "true")
	s, _ := r.session(t)
	res, err := r.open(t, s, func(x *term) error {
		x.send(agentops.TTYData, []byte("echo \"<$BASH_VERSION>\" $TERM; sleep 300 &\r"))
		x.until("> xterm-256color")
		if strings.Contains(x.out.String(), "<> ") {
			t.Error("not bash:", x.out.String())
		}
		end(x)
		return nil
	})
	if err != nil || res == nil || !res.Ended {
		t.Fatalf("%+v %v", res, err)
	}
	out, _ := exec.Command("docker", "exec", r.container, "sh", "-c", `grep -l "SERVERDOCK_TERMINAL=`+termID+`" /proc/[0-9]*/environ 2>/dev/null; true`).CombinedOutput()
	if s := strings.TrimSpace(string(out)); s != "" {
		t.Error("left:", s)
	}
}

// Restarting the app under an open terminal ends everything of it: that is said, and never
// that something may still run (systems S3). Several times, since whether the look into the
// new run confirms it is a matter of timing.
func TestIntegrationTerminalRestart(t *testing.T) {
	image := os.Getenv("SD_TEST_APP_IMAGE")
	if image == "" {
		t.Skip("SD_TEST_APP_IMAGE is not set")
	}
	r := start(t, image, nil, nil, "/bin/sh", "-c", "true")
	s, _ := r.session(t)
	for i := range 6 {
		res, err := r.open(t, s, func(x *term) error {
			x.send(agentops.TTYData, []byte("sleep 300 & echo mark-$((6*7))\r"))
			x.until("mark-42")
			docker(t, "restart", "-t", "1", r.container)
			for {
				if typ, _ := x.frame(); typ == agentops.TTYEnd {
					x.send(agentops.TTYEnd, nil)
					return nil
				}
			}
		})
		if err != nil || res == nil || !res.Ended || !res.ContainerStopped {
			t.Errorf("restart %d: %+v %v", i, res, err)
		}
	}
}

// Ending a terminal kills what runs, and must not let the next command of the line run:
// `pg_dump shop > dump.sql; dropdb shop` with the phone locked in the middle would else delete
// what was never dumped. So the end never lets a shell live on past what it waits for: no
// children before their parents, and no Ctrl-C first (the rows that catch it show why).
func TestIntegrationTerminalEndRunsNothingMore(t *testing.T) {
	r := start(t, "debian:stable-slim", nil, []string{"sleep", "600"}, "true") // bash and sh
	s, _ := r.session(t)
	const line = `sleep 300; echo NEXT > /tmp/next; echo MORE > /tmp/more`
	const loop = `for i in 1 2 3; do sleep 300; echo NEXT >> /tmp/next; done`
	// A program that catches Ctrl-C and ends normally.
	const catches = `perl -e '$SIG{INT}=sub{exit 0}; sleep 300'; echo NEXT > /tmp/next`
	// One that catches the hang-up and ends normally: what a script started may have HUP ignored,
	// and then only TERM ends the script's shell. About one time in ten, so many rounds.
	const hangup = `perl -e '$SIG{HUP}=sub{exit 0}; sleep 300'; echo NEXT > /tmp/next`
	script := func(path, body string) {
		docker(t, "exec", r.container, "sh", "-c", `printf '%s\n' "$1" > `+path, "sh", body)
	}
	script("/tmp/line.sh", line)
	script("/tmp/loop.sh", loop)
	script("/tmp/catches.sh", catches)
	script("/tmp/hangup.sh", hangup)
	rows := map[string][]string{
		"typed in bash":                  {line},
		"typed in sh":                    {"sh", line},
		"sh -c":                          {"sh -c '" + line + "'"},
		"a script, sh":                   {"sh /tmp/line.sh"},
		"a script, bash":                 {"bash /tmp/line.sh"},
		"a loop typed in bash":           {loop},
		"a loop typed in sh":             {"sh", loop},
		"a loop in a script, sh":         {"sh /tmp/loop.sh"},
		"a loop in a script, bash":       {"bash /tmp/loop.sh"},
		"catches Ctrl-C, typed in bash":  {catches},
		"catches Ctrl-C, typed in sh":    {"sh", catches},
		"catches Ctrl-C, a script, sh":   {"sh /tmp/catches.sh"},
		"catches Ctrl-C, a script, bash": {"bash /tmp/catches.sh"},
		"catches HUP, typed":             {hangup},
	}
	for i := range 10 {
		rows[fmt.Sprintf("catches HUP, a script, sh %d", i)] = []string{"sh /tmp/hangup.sh"}
		rows[fmt.Sprintf("catches HUP, a script, bash %d", i)] = []string{"bash /tmp/hangup.sh"}
	}
	for name, lines := range rows {
		if _, err := r.open(t, s, func(x *term) error {
			for _, l := range lines {
				x.send(agentops.TTYData, []byte(l+"\r"))
				time.Sleep(time.Second)
			}
			end(x)
			return nil
		}); err != nil {
			t.Fatal(name, err)
		}
		time.Sleep(time.Second)
		if out := docker(t, "exec", r.container, "sh", "-c", `grep -l "SERVERDOCK_TERMINAL=`+termID+`" /proc/[0-9]*/environ 2>/dev/null; cat /tmp/next /tmp/more 2>/dev/null; rm -f /tmp/next /tmp/more; true`); out != "" {
			t.Errorf("%s: after the end this still ran: %q", name, out)
		}
	}
}

// A database in use: its process for a client that connected after the terminal opened
// cannot be looked into, and is none of the terminal's (review S2).
func TestIntegrationTerminalBusyDatabase(t *testing.T) {
	r := start(t, "postgres:18.7-alpine", []string{"POSTGRES_PASSWORD=probe"}, nil, "pg_isready", "-h", "127.0.0.1")
	s, _ := r.session(t)
	time.Sleep(2 * time.Second) // the image restarts the server once while it sets up
	for name, finish := range map[string]func(x *term){
		"exit": func(x *term) {
			x.send(agentops.TTYData, []byte("exit\r"))
			for typ := byte(0); typ != agentops.TTYEnd; typ, _ = x.frame() {
			}
		},
		"End": end,
	} {
		res, err := r.open(t, s, func(x *term) error {
			x.send(agentops.TTYData, []byte("true\r"))
			time.Sleep(time.Second)
			docker(t, "exec", "-d", r.container, "psql", "-h", "127.0.0.1", "-U", "postgres", "-c", "select pg_sleep(30)")
			time.Sleep(time.Second)
			finish(x)
			return nil
		})
		if err != nil {
			t.Fatal(name, err)
		}
		if !res.Ended {
			t.Errorf("%s: told that a process may still run", name)
		}
	}
}
