package dockerapi

import (
	"bytes"
	"encoding/binary"
	"io"
	"strings"
	"testing"
)

func execFrame(kind byte, p string) []byte {
	h := make([]byte, 8)
	h[0] = kind
	binary.BigEndian.PutUint32(h[4:], uint32(len(p)))
	return append(h, p...)
}

// Read returns stdout only, in order, across frames; stderr is kept (capped).
func TestExecOutputDemux(t *testing.T) {
	var b bytes.Buffer
	b.Write(frame(1, "hello "))
	b.Write(frame(2, "warning: x\n"))
	b.Write(frame(1, "world"))
	b.Write(frame(2, strings.Repeat("e", 5000)))
	o := &ExecOutput{body: io.NopCloser(&b)}
	got, err := io.ReadAll(o)
	if err != nil || string(got) != "hello world" {
		t.Fatalf("%q %v", got, err)
	}
	if !strings.HasPrefix(o.Stderr(), "warning: x") || len(o.Stderr()) != 4096 {
		t.Fatalf("stderr %d", len(o.Stderr()))
	}
	// A stream cut inside a frame is an error, not a short dump.
	cut := frame(1, "abcdef")[:10]
	o = &ExecOutput{body: io.NopCloser(bytes.NewReader(cut))}
	if _, err := io.ReadAll(o); err == nil {
		t.Fatal("a cut stream read clean")
	}
	o = &ExecOutput{body: io.NopCloser(bytes.NewReader(frame(3, "x")))}
	if _, err := io.ReadAll(o); err == nil {
		t.Fatal("a bad stream type read clean")
	}
}
