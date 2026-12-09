// Package sdnotifytest is a fake systemd for tests: a notification socket that
// records every message with its arrival time and can say when the real systemd
// would have timed the start out.
package sdnotifytest

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Message is one datagram and when it arrived.
type Message struct {
	At   time.Time
	Text string
}

// Socket is a listening unixgram socket.
type Socket struct {
	Path string

	conn *net.UnixConn
	done chan struct{}
	mu   sync.Mutex
	msgs []Message
	cond chan struct{}
	seq  int
	sync map[string]chan struct{}
}

// New listens on a fresh socket under a short temporary directory and closes it
// when the test ends.
func New(t testing.TB) *Socket {
	t.Helper()
	dir, err := os.MkdirTemp("", "sdn")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "n.sock")
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	s := &Socket{Path: path, conn: conn, done: make(chan struct{}), cond: make(chan struct{}, 1), sync: map[string]chan struct{}{}}
	go s.loop()
	t.Cleanup(func() {
		conn.Close()
		<-s.done
		os.RemoveAll(dir)
	})
	return s
}

func (s *Socket) loop() {
	defer close(s.done)
	buf := make([]byte, 8192)
	for {
		n, _, err := s.conn.ReadFromUnix(buf)
		if err != nil {
			return
		}
		s.mu.Lock()
		if w, ok := s.sync[string(buf[:n])]; ok {
			delete(s.sync, string(buf[:n]))
			s.mu.Unlock()
			close(w)
			continue
		}
		s.msgs = append(s.msgs, Message{At: time.Now(), Text: string(buf[:n])})
		s.mu.Unlock()
		select {
		case s.cond <- struct{}{}:
		default:
		}
	}
}

// Sync waits until every datagram sent before the call has been read into the
// recorded list. It sends a marker datagram (never recorded) and waits for the
// reader to reach it; datagrams to one socket are read in the order they were
// queued, so everything queued earlier is in Messages when it returns. Call it
// before a count, a sleep and a recount: without it a datagram still in the kernel
// queue is counted late and looks like a message that arrived after the sleep.
func (s *Socket) Sync(t testing.TB) {
	t.Helper()
	s.mu.Lock()
	s.seq++
	marker := "\x00sdnotifytest-sync-" + strconv.Itoa(s.seq)
	w := make(chan struct{})
	s.sync[marker] = w
	s.mu.Unlock()
	c, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: s.Path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte(marker)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-w:
	case <-time.After(10 * time.Second):
		t.Fatal("sdnotifytest: the socket reader did not reach the sync marker")
	}
}

// Messages returns a copy of what arrived so far.
func (s *Socket) Messages() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Message(nil), s.msgs...)
}

// Texts is Messages without the times.
func (s *Socket) Texts() []string {
	var out []string
	for _, m := range s.Messages() {
		out = append(out, m.Text)
	}
	return out
}

// WaitFor waits until a message equal to text (or, with a trailing "*", with
// that prefix) has arrived, and returns it.
func (s *Socket) WaitFor(text string, d time.Duration) (Message, bool) {
	deadline := time.After(d)
	for {
		for _, m := range s.Messages() {
			if match(m.Text, text) {
				return m, true
			}
		}
		select {
		case <-s.cond:
		case <-deadline:
			return Message{}, false
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func match(got, want string) bool {
	if p, ok := strings.CutSuffix(want, "*"); ok {
		return strings.HasPrefix(got, p)
	}
	return got == want
}

// Extend is one EXTEND_TIMEOUT_USEC message: when it arrived and what it asked for.
type Extend struct {
	At    time.Time
	Value time.Duration
}

// Extends returns the EXTEND_TIMEOUT_USEC messages in arrival order.
func (s *Socket) Extends() []Extend {
	var out []Extend
	for _, m := range s.Messages() {
		if v, ok := strings.CutPrefix(m.Text, "EXTEND_TIMEOUT_USEC="); ok {
			var us int64
			for _, c := range v {
				us = us*10 + int64(c-'0')
			}
			out = append(out, Extend{At: m.At, Value: time.Duration(us) * time.Microsecond})
		}
	}
	return out
}

// Deadline is the moment systemd gives up on a start that never says READY:
// the later of TimeoutStartSec counted from the start and the last extension
// plus its value. An extension never shortens the deadline (plan 0009 step 1, F2).
func Deadline(start time.Time, timeoutStart time.Duration, extends []Extend) time.Time {
	d := start.Add(timeoutStart)
	for _, e := range extends {
		if t := e.At.Add(e.Value); t.After(d) {
			d = t
		}
	}
	return d
}
