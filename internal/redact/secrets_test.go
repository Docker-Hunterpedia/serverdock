package redact

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

const sentinel = "S3NTINEL-value-ab12"

func TestRedactorCatchesASecretAcrossAChunkBoundary(t *testing.T) {
	r := ForSecrets(sentinel)
	stream := "before " + sentinel + " after " + sentinel
	// Every single split point, then one byte at a time.
	for cut := 0; cut <= len(stream); cut++ {
		var out bytes.Buffer
		w := r.Writer(&out)
		w.Write([]byte(stream[:cut]))
		w.Write([]byte(stream[cut:]))
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if got := out.String(); strings.Contains(got, "S3NTINEL") || got != "before [redacted] after [redacted]" {
			t.Fatalf("split at %d: %q", cut, got)
		}
	}
	var out bytes.Buffer
	w := r.Writer(&out)
	for i := 0; i < len(stream); i++ {
		w.Write([]byte{stream[i]})
	}
	w.Close()
	if out.String() != "before [redacted] after [redacted]" {
		t.Errorf("byte at a time: %q", out.String())
	}
	// Nothing is held after Close, and the hold-back is bounded by the longest form.
	if got := r.Writer(&out).(*redactWriter).hold; got != r.maxForm()-1 {
		t.Errorf("hold-back %d", got)
	}
}

func TestWriterPassesThroughWithNoSecrets(t *testing.T) {
	var out bytes.Buffer
	w := ForSecrets().Writer(&out)
	w.Write([]byte("plain"))
	w.Close()
	if out.String() != "plain" {
		t.Error(out.String())
	}
	out.Reset()
	w = (*Redactor)(nil).Writer(&out)
	w.Write([]byte("plain"))
	w.Close()
	if out.String() != "plain" {
		t.Error(out.String())
	}
}

type failWriter struct{ n int }

func (f *failWriter) Write(p []byte) (int, error) { return 0, errors.New("disk full") }

func TestWriterReportsAWriteFailure(t *testing.T) {
	w := ForSecrets(sentinel).Writer(&failWriter{})
	_, err := w.Write(bytes.Repeat([]byte("x"), 100))
	if err == nil {
		t.Fatal("a failed write must be reported")
	}
	if _, err := w.Write([]byte("more")); err == nil {
		t.Error("a failed writer stays failed")
	}
}

func TestRedactorHidesLinePiecesOfMultiLineSecrets(t *testing.T) {
	key := "-----BEGIN KEY-----\nMIIEvQIBADANBgkq\r\nhkiG9w0BAQEFAASC\n-----END KEY-----"
	r := ForSecrets(key)
	for _, line := range []string{"MIIEvQIBADANBgkq", "hkiG9w0BAQEFAASC", "-----BEGIN KEY-----"} {
		if got := r.String("app printed: " + line); strings.Contains(got, line) {
			t.Errorf("line %q not hidden: %s", line, got)
		}
	}
	if got := r.String(key); got != Placeholder {
		t.Errorf("whole value: %q", got)
	}
	// A piece under 8 bytes is not redacted alone: it would match ordinary text.
	short := ForSecrets("abcdefgh\nxyz")
	if got := short.String("xyz abcdefgh"); got != "xyz "+Placeholder {
		t.Errorf("short piece: %q", got)
	}
}

func TestRedactorHidesCleanedJSONAndQuotedForms(t *testing.T) {
	v := "pa\"ss\\word<&>\x07tail\nline2-ABCDEFGH"
	r := ForSecrets(v)
	jsonB, _ := json.Marshal(v) // HTML-escaped
	jsonInner := string(jsonB[1 : len(jsonB)-1])
	q := fmt.Sprintf("%q", v)
	cleaned := "pa\"ss\\word<&>tail\nline2-ABCDEFGH" // the control byte removed
	for name, form := range map[string]string{"value": v, "json": jsonInner, "quoted": q[1 : len(q)-1], "cleaned": cleaned} {
		if got := r.String("log: " + form + " end"); got != "log: "+Placeholder+" end" {
			t.Errorf("%s form not hidden: %q", name, got)
		}
	}
	var plain bytes.Buffer
	enc := json.NewEncoder(&plain)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
	inner := strings.TrimSuffix(plain.String(), "\n")
	inner = inner[1 : len(inner)-1]
	if got := r.String(inner); got != Placeholder {
		t.Errorf("unescaped JSON form: %q", got)
	}
}

func TestWriterOutputEqualsStringAtEverySplit(t *testing.T) {
	multi := "AAAAAAAAAA\nxyz"
	pem := "-----BEGIN KEY-----\nMIIEvQIBADANBgkq\nhkiG9w0BAQEFAASC\n-----END KEY-----"
	quoted := "pa\"ss\\word<&>\ttail-0123"
	jb, _ := json.Marshal(quoted)
	cases := map[string]struct {
		secret string
		stream string
	}{
		"multi-line, short remainder": {multi, "before " + multi + " after"},
		"pem, last line":              {pem, "x " + pem + "\nnext line"},
		"pem, one line per write":     {pem, "BEGIN\n" + pem + "\n"},
		"json form":                   {quoted, "log " + string(jb[1:len(jb)-1]) + " end"},
		"quoted form":                 {quoted, fmt.Sprintf("log %q end", quoted)},
		"value":                       {quoted, "a " + quoted + quoted + " b"},
	}
	for name, c := range cases {
		r := ForSecrets(c.secret)
		want := r.String(c.stream)
		if strings.Contains(want, "AAAAAAAAAA") && c.secret == multi {
			t.Fatalf("%s: String does not hide it: %q", name, want)
		}
		for i := 0; i <= len(c.stream); i++ {
			for j := i; j <= len(c.stream); j += 3 {
				var out bytes.Buffer
				w := r.Writer(&out)
				w.Write([]byte(c.stream[:i]))
				w.Write([]byte(c.stream[i:j]))
				w.Write([]byte(c.stream[j:]))
				w.Close()
				if out.String() != want {
					t.Fatalf("%s split %d,%d:\n got %q\nwant %q", name, i, j, out.String(), want)
				}
			}
		}
	}
}

func TestCloseTruncatedDropsWhatMayBeASecretsStart(t *testing.T) {
	r := ForSecrets(sentinel)
	var out bytes.Buffer
	w := r.Writer(&out)
	w.Write([]byte("tail of the log " + sentinel[:12])) // the source was cut inside the secret
	if err := w.CloseTruncated(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "S3NTINEL") {
		t.Errorf("a prefix of the secret was written: %q", out.String())
	}
	if !strings.HasPrefix(out.String(), "tail of") {
		t.Errorf("the log before the held-back bytes must be written: %q", out.String())
	}
}

func TestFileLines(t *testing.T) {
	long := strings.Repeat("x", 3*maxFilePiece-1) + "é" + "tail"
	content := "[db]\r\n  password = hunter2-long  \n\n         \n a: bcde\n" + long + "\n"
	got := FileLines(content)
	want := []string{"password = hunter2-long", " a: bcde"}
	if len(got) != 5 || got[0] != want[0] || got[1] != want[1] || strings.Join(got[2:], "") != long {
		t.Fatalf("%d values: %.200q", len(got), got)
	}
	for _, v := range got {
		if len(v) < minPiece || len(v) > maxFilePiece+minPiece || !utf8.ValidString(v) {
			t.Errorf("a piece of %d bytes", len(v))
		}
	}
	r := ForSecrets(got...)
	if s := r.String("read: password = hunter2-long; " + long + "."); strings.Contains(s, "hunter2") || strings.Contains(s, "xxxx") || strings.Contains(s, "tail") {
		t.Errorf("%.300q", s)
	}
	// A whole large file never becomes one value: at most a line's piece is dropped from a cut text.
	if r := ForSecrets(FileLines(strings.Repeat("key = some value of the app\n", 1000))...); r.MaxLen() > 64 {
		t.Errorf("longest %d", r.MaxLen())
	}
	if FileLines("") != nil {
		t.Error("an empty file has values")
	}
}
