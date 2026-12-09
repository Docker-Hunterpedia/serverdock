// Package sdnotify speaks the small part of systemd's notification protocol that
// a Type=notify service needs: READY, STATUS, EXTEND_TIMEOUT_USEC and STOPPING.
// It uses only the standard library and keeps nothing open: every message dials the
// socket, writes one datagram and closes, so it adds no goroutine and no file
// descriptor between messages. With no NOTIFY_SOCKET (a run outside systemd) every
// call is a no-op.
package sdnotify

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// EnvSocket is the variable systemd sets to the notification socket.
const EnvSocket = "NOTIFY_SOCKET"

// maxMessage bounds one datagram. systemd reads up to 4096 bytes; STATUS text
// is cut so a message always fits.
const maxMessage = 1024

// Notifier sends notifications to one socket. The zero value and a nil
// *Notifier do nothing.
type Notifier struct {
	addr *net.UnixAddr
}

// FromEnv returns a Notifier for $NOTIFY_SOCKET, or nil when it is unset or
// empty (not supervised by systemd). A value that is not an absolute path or an
// abstract name ("@...") is refused: nothing is sent to it.
func FromEnv() (*Notifier, error) {
	return New(os.Getenv(EnvSocket))
}

// New returns a Notifier for socket: an absolute path, or "@name" for an abstract
// socket. An empty socket gives a nil Notifier and no error.
func New(socket string) (*Notifier, error) {
	if socket == "" {
		return nil, nil
	}
	if strings.ContainsRune(socket, 0) || (socket[0] != '/' && socket[0] != '@') {
		return nil, errors.New("sdnotify: NOTIFY_SOCKET must be an absolute path or an abstract name starting with @")
	}
	name := socket
	if socket[0] == '@' {
		name = "\x00" + socket[1:] // the abstract namespace
	}
	return &Notifier{addr: &net.UnixAddr{Name: name, Net: "unixgram"}}, nil
}

// Enabled reports whether messages go anywhere.
func (n *Notifier) Enabled() bool { return n != nil && n.addr != nil }

// Send writes one raw message (for example "READY=1").
func (n *Notifier) Send(msg string) error {
	if !n.Enabled() {
		return nil
	}
	if len(msg) > maxMessage {
		return fmt.Errorf("sdnotify: message of %d bytes is too long", len(msg))
	}
	c, err := net.DialUnix("unixgram", nil, n.addr)
	if err != nil {
		return fmt.Errorf("sdnotify: %w", err)
	}
	defer c.Close()
	_ = c.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.Write([]byte(msg)); err != nil {
		return fmt.Errorf("sdnotify: %w", err)
	}
	return nil
}

// Ready says the service has finished starting.
func (n *Notifier) Ready() error { return n.Send("READY=1") }

// Stopping says the service has begun to shut down.
func (n *Notifier) Stopping() error { return n.Send("STOPPING=1") }

// Status sets the free-text status line. Newlines are replaced and the text cut,
// so it cannot inject a second assignment.
func (n *Notifier) Status(text string) error {
	if !n.Enabled() {
		return nil
	}
	text = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, text)
	if len(text) > 512 {
		// Cut on a character boundary: half of a multi-byte character is not valid UTF-8.
		cut := 512
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut]
	}
	return n.Send("STATUS=" + text)
}

// ExtendTimeout asks systemd to move the start (or stop) deadline to now + d.
// systemd never shortens a deadline this way: it applies the later of the
// existing deadline and the new one.
func (n *Notifier) ExtendTimeout(d time.Duration) error {
	return n.Send("EXTEND_TIMEOUT_USEC=" + strconv.FormatInt(d.Microseconds(), 10))
}
