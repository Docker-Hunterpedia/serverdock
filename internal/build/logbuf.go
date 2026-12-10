package build

import (
	"bytes"
	"strings"
	"sync"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/bundle"
)

// Build output is untrusted (a repository's Dockerfile prints what it likes) and may
// hold secrets (a token BuildKit echoes, an app secret a RUN step prints). LogBuffer
// redacts every line before it is kept: the exact known secrets first, then the
// secret shapes (bundle.Redactor: Authorization and Bearer values, URL user info, PEM
// blocks, token=/password= values). Lines are cleaned of control characters and cut
// to MaxLine; the buffer keeps the newest MaxLog bytes.

const (
	// MaxLine is the longest line kept (after redaction).
	MaxLine = 1024
	// MaxLog is the most build output kept (the tail), live and stored.
	MaxLog = 256 << 10
	// maxPending is the longest unterminated line buffered before it is redacted and cut.
	maxPending = 16 << 10
)

// LogBuffer is an io.Writer that keeps the redacted tail of a build's output. It is
// safe for one writer and any number of readers.
type LogBuffer struct {
	rd *bundle.Redactor

	mu        sync.Mutex
	pending   []byte
	buf       []byte // the kept tail
	base      int64  // the absolute offset of buf[0] (bytes dropped from the front)
	truncated bool
	lines     []string // the last few lines, for a failure reason
}

// NewLogBuffer returns a buffer that removes secrets (and their usual encodings).
func NewLogBuffer(secrets []string) *LogBuffer {
	return &LogBuffer{rd: bundle.NewRedactor(secrets)}
}

// Write implements io.Writer. It never fails.
func (b *LogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pending = append(b.pending, p...)
	for {
		i := bytes.IndexByte(b.pending, '\n')
		if i < 0 {
			break
		}
		b.addLocked(string(b.pending[:i]))
		b.pending = b.pending[i+1:]
	}
	if len(b.pending) > maxPending {
		b.addLocked(string(b.pending))
		b.pending = b.pending[:0]
	}
	if cap(b.pending) > 4*maxPending && len(b.pending) == 0 {
		b.pending = nil
	}
	return len(p), nil
}

// Line adds one line of ServerDock's own (a stage marker), redacted like the rest.
func (b *LogBuffer) Line(s string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.addLocked(s)
}

// Flush adds a pending unterminated line.
func (b *LogBuffer) Flush() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.pending) > 0 {
		b.addLocked(string(b.pending))
		b.pending = nil
	}
}

func (b *LogBuffer) addLocked(line string) {
	line = strings.TrimRight(line, "\r")
	line = agent.CleanText(b.rd.Text(line), MaxLine)
	b.buf = append(b.buf, line...)
	b.buf = append(b.buf, '\n')
	if over := len(b.buf) - MaxLog; over > 0 {
		// Drop whole lines from the front.
		cut := over
		if j := bytes.IndexByte(b.buf[cut:], '\n'); j >= 0 {
			cut += j + 1
		}
		b.buf = append(b.buf[:0], b.buf[cut:]...)
		b.base += int64(cut)
		b.truncated = true
	}
	if line != "" {
		b.lines = append(b.lines, line)
		if len(b.lines) > 20 {
			b.lines = b.lines[len(b.lines)-20:]
		}
	}
}

// Since returns the text after the absolute offset after (0 for everything kept),
// the offset to ask from next time, and whether earlier output was dropped.
func (b *LogBuffer) Since(after int64) (text string, next int64, truncated bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	end := b.base + int64(len(b.buf))
	if after < b.base {
		after = b.base
	}
	if after > end {
		after = end
	}
	return string(b.buf[after-b.base:]), end, b.truncated
}

// Text is everything kept.
func (b *LogBuffer) Text() (string, bool) {
	t, _, tr := b.Since(0)
	return t, tr
}

// Tail returns the last n non-empty lines (for a failure reason).
func (b *LogBuffer) Tail(n int) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n > len(b.lines) {
		n = len(b.lines)
	}
	return append([]string(nil), b.lines[len(b.lines)-n:]...)
}

// Contains reports whether any kept line contains s (failure classification).
func (b *LogBuffer) Contains(s string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Contains(b.buf, []byte(s))
}

// Redact removes the known secrets and the secret shapes from s.
func (b *LogBuffer) Redact(s string) string { return b.rd.Text(s) }
