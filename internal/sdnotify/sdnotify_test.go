package sdnotify_test

import (
	"net"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/sdnotify"
	"github.com/Docker-Hunterpedia/serverdock/internal/sdnotify/sdnotifytest"
)

func TestNoNotifyWithoutSocket(t *testing.T) {
	t.Setenv(sdnotify.EnvSocket, "")
	n, err := sdnotify.FromEnv()
	if err != nil || n != nil {
		t.Fatalf("FromEnv() = %v, %v; want nil, nil", n, err)
	}
	// Every call on a nil notifier is a no-op, not a panic and not an error.
	if n.Enabled() || n.Ready() != nil || n.Stopping() != nil || n.Status("x") != nil || n.ExtendTimeout(time.Second) != nil {
		t.Fatal("a nil notifier must do nothing")
	}
	hb := sdnotify.StartHeartbeat(sdnotify.HeartbeatConfig{N: n, Interval: time.Millisecond, Window: time.Second, Cap: time.Second, Tail: time.Second})
	hb.RunnerReturned()
	hb.Stop()
	hb.Stop() // idempotent
}

func TestBadSocketNamesRefused(t *testing.T) {
	for _, s := range []string{"relative.sock", "x", "/ok\x00bad"} {
		if n, err := sdnotify.New(s); err == nil || n != nil {
			t.Errorf("New(%q) = %v, %v; want a refusal", s, n, err)
		}
	}
}

func TestMessagesOnAPathSocket(t *testing.T) {
	sock := sdnotifytest.New(t)
	n, err := sdnotify.New(sock.Path)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []func() error{
		func() error { return n.Status("migrating 2 of 3\nREADY=1") },
		func() error { return n.ExtendTimeout(60 * time.Second) },
		n.Ready, n.Stopping,
	} {
		if err := f(); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := sock.WaitFor("STOPPING=1", 2*time.Second); !ok {
		t.Fatalf("no STOPPING; got %q", sock.Texts())
	}
	want := []string{"STATUS=migrating 2 of 3 READY=1", "EXTEND_TIMEOUT_USEC=60000000", "READY=1", "STOPPING=1"}
	got := sock.Texts()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q want %q", got, want)
	}
	// A status can never smuggle a second assignment (no newline survives).
	if err := n.Status(strings.Repeat("x", 5000)); err != nil {
		t.Fatal(err)
	}
	if err := n.Send(strings.Repeat("y", 5000)); err == nil {
		t.Error("an over-long raw message must be refused")
	}
}

func TestAbstractNotifySocket(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("abstract unix sockets exist on Linux only")
	}
	name := "@sd-notify-test-" + strings.ReplaceAll(t.Name(), "/", "_") + time.Now().Format("150405.000000")
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: "\x00" + name[1:], Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	t.Setenv(sdnotify.EnvSocket, name)
	n, err := sdnotify.FromEnv()
	if err != nil || !n.Enabled() {
		t.Fatalf("FromEnv: %v %v", n, err)
	}
	if err := n.Ready(); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 64)
	k, _, err := conn.ReadFromUnix(buf)
	if err != nil || string(buf[:k]) != "READY=1" {
		t.Fatalf("got %q, %v", buf[:k], err)
	}
}

func TestDeadlineIsMaxOfStartTimeoutAndLastExtend(t *testing.T) {
	start := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	sec := func(s int) time.Duration { return time.Duration(s) * time.Second }
	cases := []struct {
		name string
		ext  []sdnotifytest.Extend
		want time.Time
	}{
		{"no messages: TimeoutStartSec from the start", nil, at(120)},
		{"last extend at 20 s: never shortens (step 1: timeout at 120, not 80)", []sdnotifytest.Extend{{At: at(20), Value: sec(60)}}, at(120)},
		{"last extend at 80 s: 140", []sdnotifytest.Extend{{At: at(20), Value: sec(60)}, {At: at(80), Value: sec(60)}}, at(140)},
		{"an early long extend still counts", []sdnotifytest.Extend{{At: at(10), Value: sec(300)}}, at(310)},
	}
	for _, c := range cases {
		if got := sdnotifytest.Deadline(start, sec(120), c.ext); !got.Equal(c.want) {
			t.Errorf("%s: got +%v want +%v", c.name, got.Sub(start), c.want.Sub(start))
		}
	}
}

func TestHeartbeatWhileMigratingStopsAfter(t *testing.T) {
	sock := sdnotifytest.New(t)
	n, _ := sdnotify.New(sock.Path)
	hb := sdnotify.StartHeartbeat(sdnotify.HeartbeatConfig{N: n, Interval: 20 * time.Millisecond, Window: 200 * time.Millisecond, Cap: time.Hour, Tail: time.Hour})
	time.Sleep(150 * time.Millisecond)
	hb.RunnerReturned()
	time.Sleep(60 * time.Millisecond)
	hb.Stop()
	sock.Sync(t)
	count := len(sock.Extends())
	if count < 5 {
		t.Fatalf("expected at least 5 extensions while the runner ran, got %d", count)
	}
	for _, e := range sock.Extends() {
		if e.Value != 200*time.Millisecond {
			t.Fatalf("each extension asks for the window, got %v", e.Value)
		}
	}
	time.Sleep(100 * time.Millisecond)
	sock.Sync(t)
	if after := len(sock.Extends()); after != count {
		t.Fatalf("the heartbeat kept sending after Stop: %d then %d", count, after)
	}
}

// The heartbeat is a separate goroutine and proves liveness only, so it must end by
// itself at cap + tail even when the runner ignores its cancellation. systemd then
// gives up within the window.
func TestHeartbeatStopsAtCapEvenIfRunnerIgnoresCancel(t *testing.T) {
	sock := sdnotifytest.New(t)
	n, _ := sdnotify.New(sock.Path)
	const interval, window, capD, tail = 10 * time.Millisecond, 120 * time.Millisecond, 150 * time.Millisecond, 100 * time.Millisecond
	started := time.Now()
	hb := sdnotify.StartHeartbeat(sdnotify.HeartbeatConfig{N: n, Interval: interval, Window: window, Cap: capD, Tail: tail})
	defer hb.Stop()
	// The "runner" never returns and never looks at a context: nothing calls Stop.
	time.Sleep(capD + tail + 150*time.Millisecond)
	sock.Sync(t)
	ext := sock.Extends()
	if len(ext) == 0 {
		t.Fatal("no extensions at all")
	}
	last := ext[len(ext)-1].At
	if over := last.Sub(started) - (capD + tail); over > 40*time.Millisecond {
		t.Fatalf("an extension was sent %v after cap + tail", over)
	}
	time.Sleep(100 * time.Millisecond)
	sock.Sync(t)
	if len(sock.Extends()) != len(ext) {
		t.Fatal("the heartbeat is still sending after cap + tail")
	}
	// The fake systemd would now time the start out within one window of the last message.
	dl := sdnotifytest.Deadline(started, 50*time.Millisecond, sock.Extends())
	if dl.Sub(last) > window {
		t.Fatalf("systemd's deadline is %v after the last extension, more than the window", dl.Sub(last))
	}
}

// After the runner returns, the heartbeat's end moves to now + AfterRunner, so a start
// that hangs later (the panel never comes up) stops being extended near TimeoutStartSec
// and not at the cap + tail, which are far away here.
func TestHeartbeatEndsAfterRunnerReturnedEvenWithFarCap(t *testing.T) {
	sock := sdnotifytest.New(t)
	n, _ := sdnotify.New(sock.Path)
	const window, after = 100 * time.Millisecond, 300 * time.Millisecond
	hb := sdnotify.StartHeartbeat(sdnotify.HeartbeatConfig{N: n, Interval: 10 * time.Millisecond, Window: window, Cap: time.Hour, Tail: time.Hour, AfterRunner: after})
	defer hb.Stop()
	time.Sleep(50 * time.Millisecond)
	returned := time.Now()
	hb.RunnerReturned()
	time.Sleep(after + 400*time.Millisecond) // nothing ever says READY or calls Stop
	sock.Sync(t)
	ext := sock.Extends()
	last := ext[len(ext)-1].At
	if over := last.Sub(returned) - after; over > 150*time.Millisecond {
		t.Fatalf("the last extension came %v after the runner returned; AfterRunner is %v", last.Sub(returned), after)
	}
	time.Sleep(100 * time.Millisecond)
	sock.Sync(t)
	if len(sock.Extends()) != len(ext) {
		t.Fatal("the heartbeat is still sending after AfterRunner")
	}
}

func TestStatusCutsOnACharacterBoundary(t *testing.T) {
	sock := sdnotifytest.New(t)
	n, _ := sdnotify.New(sock.Path)
	// 511 ASCII bytes, then a 3-byte character that straddles the 512-byte limit.
	if err := n.Status(strings.Repeat("a", 511) + "€€"); err != nil {
		t.Fatal(err)
	}
	m, ok := sock.WaitFor("STATUS=*", 5*time.Second)
	if !ok {
		t.Fatal("no STATUS")
	}
	if !utf8.ValidString(m.Text) {
		t.Fatalf("STATUS is not valid UTF-8: %q", m.Text[len(m.Text)-6:])
	}
	if got := len(m.Text) - len("STATUS="); got != 511 {
		t.Fatalf("cut to %d bytes, want 511 (the whole character is dropped)", got)
	}
}
