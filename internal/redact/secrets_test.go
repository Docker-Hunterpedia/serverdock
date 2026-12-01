package redact

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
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
