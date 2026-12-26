package redact

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// minPiece is the shortest line of a multi-line secret that is redacted on its
// own: a shorter piece would also match ordinary text. The 8-byte floor of a
// whole secret is enforced at input (env_set, services.create, registries.set),
// not here.
const minPiece = 8

// ForSecrets returns a Redactor for values held in the secret store (plan 0005,
// "The secret redactor"). Each value is expanded into the forms in which an app
// or ServerDock itself could print it, and New does the rest:
//   - the value itself;
//   - for a multi-line value, each \n or \r piece of 8 bytes or more;
//   - the value cleaned as a log body (agent.CleanLogText);
//   - the JSON-escaped form, with and without HTML escaping;
//   - the %q-escaped form.
//
// It cannot catch other transformations (base64, URL encoding, short pieces) or
// secrets an app generates itself.
func ForSecrets(values ...string) *Redactor {
	seen := make(map[string]struct{}, len(values)*4)
	var forms []string
	add := func(s string) {
		if s == "" {
			return
		}
		if _, dup := seen[s]; dup {
			return
		}
		seen[s] = struct{}{}
		forms = append(forms, s)
	}
	for _, v := range values {
		if v == "" {
			continue
		}
		add(v)
		for _, piece := range strings.FieldsFunc(v, func(r rune) bool { return r == '\n' || r == '\r' }) {
			if len(piece) >= minPiece {
				add(piece)
			}
		}
		add(agent.CleanLogText(v, len(v)))
		add(jsonInner(v, true))
		add(jsonInner(v, false))
		q := strconv.Quote(v)
		add(q[1 : len(q)-1])
	}
	return New(forms...)
}

// maxFilePiece bounds one registered piece of a secret file's line.
const maxFilePiece = 1 << 10

// FileLines are the values to hide for the text of a secret config file: its lines of 8 bytes
// or more, without the space around them, a long one in pieces of 1 KiB. The text is never one
// value: a reader that drops as much as the longest secret from a cut output would drop all.
func FileLines(content string) []string {
	var out []string
	for _, line := range strings.FieldsFunc(content, func(r rune) bool { return r == '\n' || r == '\r' }) {
		if t := strings.TrimSpace(line); t == "" {
			continue
		} else if len(t) >= minPiece {
			line = t
		}
		if len(line) < minPiece {
			continue
		}
		for len(line) >= maxFilePiece+minPiece {
			n := maxFilePiece
			for n > maxFilePiece-utf8.UTFMax && !utf8.RuneStart(line[n]) {
				n-- // never inside a character
			}
			out, line = append(out, line[:n]), line[n:]
		}
		out = append(out, line)
	}
	// A SCRAM secret stands for a password wherever it shows, also without the quotes its file
	// puts around it (plan 0042, the pooler's userlist).
	for _, f := range strings.FieldsFunc(content, func(r rune) bool { return r == '"' || r <= ' ' }) {
		if strings.HasPrefix(f, "SCRAM-SHA-256$") && len(f) <= maxFilePiece {
			out = append(out, f)
		}
	}
	return out
}

// jsonInner is v as a JSON string without the quotes.
func jsonInner(v string, escapeHTML bool) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(escapeHTML)
	if enc.Encode(v) != nil {
		return ""
	}
	s := strings.TrimSuffix(b.String(), "\n")
	return s[1 : len(s)-1]
}

// MaxLen is the length of the longest form the Redactor hides (0 when it hides
// nothing). A reader that cuts text at a limit reads this many bytes more, so a
// secret that straddles the limit is whole in the buffer it redacts.
func (r *Redactor) MaxLen() int { return r.maxForm() }

// maxForm is the length of the longest form, 0 for an empty Redactor.
func (r *Redactor) maxForm() int {
	if r == nil || len(r.values) == 0 {
		return 0
	}
	return len(r.values[0]) // New sorts longest first
}

// Writer returns a writer that redacts what is written through it before
// passing it to w. It holds back the last (longest form - 1) bytes between
// writes, so a secret split across two writes is still found; Close flushes
// them and does not close w. A nil or empty Redactor passes bytes through, and
// so does one whose values are all 1 byte long: nothing has to be held back for
// them, and the writer takes "nothing held back" as "nothing to do". No caller
// hides a value that short (policy.MinSecretLen is 8); String hides it.
func (r *Redactor) Writer(w io.Writer) Truncator {
	return &redactWriter{r: r, w: w, hold: max(r.maxForm()-1, 0)}
}

type redactWriter struct {
	r      *Redactor
	w      io.Writer
	hold   int
	pend   []byte // the last bytes written, RAW: they may be the start of a secret
	failed error
}

// Write redacts p together with the bytes held back, writes everything that
// cannot be part of a secret that is still incomplete, and holds back the rest
// unredacted. Holding the raw bytes matters: a line piece of a multi-line secret
// must not be replaced before the rest of the secret has arrived, or the whole
// value could never match.
func (rw *redactWriter) Write(p []byte) (int, error) {
	if rw.failed != nil {
		return 0, rw.failed
	}
	if rw.hold == 0 {
		if _, err := rw.w.Write(p); err != nil {
			rw.failed = err
			return 0, err
		}
		return len(p), nil
	}
	buf := string(append(rw.pend, p...))
	limit := len(buf) - rw.hold
	if limit <= 0 {
		rw.pend = append(rw.pend[:0], buf...)
		return len(p), nil
	}
	out, used := rw.r.scan(buf, limit)
	if _, err := io.WriteString(rw.w, out); err != nil {
		rw.failed = err
		return 0, err
	}
	rw.pend = append(rw.pend[:0], buf[used:]...)
	return len(p), nil
}

// Close redacts and writes the bytes held back. It never closes the underlying
// writer.
func (rw *redactWriter) Close() error {
	if rw.failed != nil {
		return rw.failed
	}
	if len(rw.pend) > 0 {
		out := rw.r.String(string(rw.pend))
		rw.pend = nil
		if _, err := io.WriteString(rw.w, out); err != nil {
			rw.failed = err
			return err
		}
	}
	return nil
}

// Truncator is a WriteCloser that can drop what it holds back.
type Truncator interface {
	io.WriteCloser
	// CloseTruncated is Close for a stream whose source was cut: the bytes held
	// back may be the start of a secret whose end was cut off, so they are
	// dropped, not written.
	CloseTruncated() error
}

// CloseTruncated drops the held-back bytes (at most the longest form - 1).
func (rw *redactWriter) CloseTruncated() error {
	rw.pend = nil
	return rw.failed
}
