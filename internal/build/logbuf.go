package build

import (
	"bytes"
	"regexp"
	"strings"
	"sync"
	"unicode"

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
	// minKeep is the least that stays buffered when an unterminated line is cut.
	minKeep = 512
	// maxKeyLines is the most lines dropped after the BEGIN line of a private key.
	maxKeyLines = 100
)

// LogBuffer is an io.Writer that keeps the redacted tail of a build's output. It is
// safe for one writer and any number of readers.
type LogBuffer struct {
	// Tap, set before the first write, is given each line as it is kept (a builder sends
	// them on to the panel). It is called with the buffer locked.
	Tap func(line string)

	rd *bundle.Redactor
	// keep is how many bytes of a long unterminated line stay buffered when it is cut,
	// so a secret straddling the cut is still matched whole (its longest encoded form).
	keep int
	// known are the secrets rd was made from; withheld drops the build's own output.
	known    []string
	withheld bool

	mu        sync.Mutex
	pending   []byte
	buf       []byte // the kept tail
	base      int64  // the absolute offset of buf[0] (bytes dropped from the front)
	truncated bool
	keyLines  int      // lines still to drop of a private key's body
	lines     []string // the last few lines, for a failure reason

	// The commit BuildKit resolved the branch to (see WatchBranch).
	branch  string // "refs/heads/<branch>" to look for; "" when not watching
	gitStep string // "#N " of the "[internal] load git source" step
	commit  string
}

// gitResolved is BuildKit's "git ls-remote" answer inside its git source step, as the
// plain progress prints it: "#1 2.411 <sha>\trefs/heads/main". The seconds can be a little below zero ("-0.001").
var gitResolved = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^#\d+ -?[0-9.]+ ([0-9a-f]{40})\s*(refs/heads/\S+)$`)
})

// WatchBranch makes the buffer remember the commit BuildKit resolves branch to: the
// first "<sha> refs/heads/<branch>" line of the step that loads the git source. That
// step runs before any line of the repository's Dockerfile (the Dockerfile comes from
// it), so a RUN step cannot print a line that is taken instead.
func (b *LogBuffer) WatchBranch(branch string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.branch = "refs/heads/" + branch
}

// Commit returns the commit WatchBranch saw, or "".
func (b *LogBuffer) Commit() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.commit
}

func (b *LogBuffer) watchLocked(line string) {
	if b.branch == "" || b.commit != "" {
		return
	}
	if b.gitStep == "" {
		// The second is the step of a named context, which the read of serverdock.toml uses.
		for _, name := range []string{" [internal] load git source ", " [context src] "} {
			if i := strings.Index(line, name); i > 1 && line[0] == '#' {
				b.gitStep = line[:i+1]
				break
			}
		}
		return
	}
	if !strings.HasPrefix(line, b.gitStep) {
		return
	}
	if m := gitResolved().FindStringSubmatch(line); m != nil && m[2] == b.branch {
		b.commit = m[1]
	}
}

// NewLogBuffer returns a buffer that removes secrets (and their usual encodings).
func NewLogBuffer(secrets []string) *LogBuffer {
	b := &LogBuffer{}
	b.redactLocked(secrets)
	return b
}

func (b *LogBuffer) redactLocked(secrets []string) {
	b.known = append(b.known, secrets...)
	keep := 0
	for _, s := range b.known {
		keep = max(keep, 6*len(s)) // JSON or %q escapes at most multiply a byte by 6
	}
	// Never less than minKeep: a token that only its shape gives away must not be cut in two.
	b.rd, b.keep = bundle.NewRedactor(b.known), min(max(keep, minKeep), maxPending/2)
}

// minBlanked is the shortest value the redactor blanks (bundle.NewRedactor).
const minBlanked = 8

// blankable says whether a secret can be taken out of a log that is cut into lines: a short
// one is left in by the redactor, and one of several lines is never seen whole.
func blankable(s string) bool {
	return len(s) >= minBlanked && !strings.ContainsFunc(s, unicode.IsControl)
}

// AddSecrets adds values to blank from now on. When one of them cannot be blanked, the
// build's output is not kept at all, and AddSecrets says so.
func (b *LogBuffer) AddSecrets(secrets []string) (kept bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.redactLocked(secrets)
	for _, s := range secrets {
		if !blankable(s) && !b.withheld {
			b.withheld, b.pending = true, nil
			b.addLocked("== the output of this build is not kept: a build secret is shorter than 8 characters or has several lines, so it could not be blanked")
		}
	}
	return !b.withheld
}

// Withheld reports that the build's own output is not kept (a secret cannot be blanked), so
// nothing another machine says of the build may be kept either.
func (b *LogBuffer) Withheld() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.withheld
}

// Write implements io.Writer. It never fails.
func (b *LogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.withheld {
		return len(p), nil
	}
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
		// Redact the whole buffer (so a secret anywhere in it is matched), keep the
		// last b.keep raw bytes for the next round, and emit the rest.
		cut := len(b.pending) - b.keep
		red := b.rd.Text(string(b.pending))
		if b.rd.Text(string(b.pending[:cut])) == string(b.pending[:cut]) && red == string(b.pending) {
			b.addLocked(string(b.pending[:cut]))
			b.pending = append(b.pending[:0], b.pending[cut:]...)
		} else {
			// A secret is in the buffer: emit it redacted whole, never in pieces.
			b.addLocked(string(b.pending))
			b.pending = b.pending[:0]
		}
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
	// Terminal codes and control characters go BEFORE the redaction, or they would hide a
	// key from it and be removed afterwards. The known secrets go first, as written.
	line = agent.CleanLogText(bundle.StripANSI(b.rd.Exact(line)), 3*len(line))
	if b.inKeyLocked(line) {
		return
	}
	line = agent.CleanText(b.rd.Text(line), MaxLine)
	b.watchLocked(line)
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
		if b.Tap != nil {
			b.Tap(line)
		}
		b.lines = append(b.lines, line)
		if len(b.lines) > 20 {
			b.lines = b.lines[len(b.lines)-20:]
		}
	}
}

// keyBody is a line of a private key: at most one word (also empty), a header of an
// encrypted key, or the END line, each maybe after BuildKit's "#5 0.2 ", or a line that ends
// in a long base64 word ("12 | MIIE...").
var keyBody = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^(?:#\d+ -?[0-9.]+ )?\s*(?:\S*|(?:Proc-Type|DEK-Info): .*|-----END .*|.*[A-Za-z0-9+/]{40,}={0,2}\W{0,4})$`)
})

// inKeyLocked drops the body of a private key. The redactor sees one line at a time, so it
// replaces the BEGIN line and cannot know the lines below it. Certificates are not secret.
func (b *LogBuffer) inKeyLocked(line string) bool {
	if b.keyLines > 0 {
		b.keyLines--
		if strings.Contains(line, "-----END ") {
			b.keyLines = 0
		}
		// Only what a key's body looks like: an error message may merely name the BEGIN
		// line, and the lines after it must stay.
		return keyBody().MatchString(line)
	}
	if i := strings.LastIndex(line, "-----BEGIN "); i >= 0 {
		head, rest, _ := strings.Cut(line[i+len("-----BEGIN "):], "-----")
		if strings.Contains(head, "PRIVATE KEY") && !strings.Contains(rest, "-----END ") {
			b.keyLines = maxKeyLines
		}
	}
	return false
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
func (b *LogBuffer) Redact(s string) string {
	b.mu.Lock()
	rd := b.rd
	b.mu.Unlock()
	return rd.Text(s)
}
