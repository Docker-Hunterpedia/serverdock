package build

import (
	"fmt"
	"strings"
	"testing"
)

const fakeValue = "Zz9Qfakevalue"

func TestLogBufferCleansBeforeItRedacts(t *testing.T) {
	b := NewLogBuffer(nil)
	for _, in := range []string{
		"\x1b[36mDB_PASS\x1b[0m=" + fakeValue,
		"pass\x00word=" + fakeValue,
		"pass\u200bword=" + fakeValue,
		"\x1b]0;title\x07\x1b[1mtoken\x1b[0m: " + fakeValue,
	} {
		b.Write([]byte(in + "\n"))
	}
	if got, _ := b.Text(); strings.Contains(got, fakeValue) || strings.Contains(got, "\x1b") {
		t.Fatalf("%q", got)
	}
	// A known secret that holds control characters is still matched as it was written.
	b = NewLogBuffer([]string{"known\x1b[0msecret-value"})
	b.Write([]byte("x known\x1b[0msecret-value y\n"))
	if got, _ := b.Text(); got != "x [redacted] y\n" {
		t.Fatalf("%q", got)
	}
}

func TestLogBufferChunkCutKeepsNoTail(t *testing.T) {
	token := "ghp_" + strings.Repeat("Fake0", 8)
	for off := 1; off < len(token)+4; off++ {
		b := NewLogBuffer(nil)
		// The token starts off bytes before the end of the first chunk.
		head := strings.Repeat("x ", maxPending)[:maxPending-off] + " "
		all := head + token + " end\n"
		b.Write([]byte(all[:maxPending+1]))
		b.Write([]byte(all[maxPending+1:]))
		b.Flush()
		if got, _ := b.Text(); strings.Contains(got, "Fake0") {
			t.Fatalf("offset %d leaks", off)
		}
	}
}

func TestLogBufferDropsPrivateKeyBodies(t *testing.T) {
	body := func(i int) string { return fmt.Sprintf("#5 %s MIIEfake%03d", []string{"0.2", "-0.001"}[i%2], i) }
	b := NewLogBuffer(nil)
	for _, l := range []string{"before", "#5 0.1 -----BEGIN RSA PRIVATE KEY-----", body(1), body(2), "#5 0.3 -----END RSA PRIVATE KEY-----", "after",
		"-----BEGIN CERTIFICATE-----", "certbody", "-----END CERTIFICATE-----",
		`k="-----BEGIN PRIVATE KEY-----\nabc\n-----END PRIVATE KEY-----"`, "next"} {
		b.Line(l)
	}
	got, _ := b.Text()
	for _, gone := range []string{"MIIEfake", "END RSA"} {
		if strings.Contains(got, gone) {
			t.Errorf("%q is still there: %q", gone, got)
		}
	}
	for _, want := range []string{"before", "after", "next"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is gone: %q", want, got)
		}
	}
	// A key with no end drops at most 100 lines.
	b = NewLogBuffer(nil)
	b.Line("-----BEGIN OPENSSH PRIVATE KEY-----")
	for i := range 102 {
		b.Line(body(i))
	}
	got, _ = b.Text()
	if strings.Contains(got, body(99)) || !strings.Contains(got, body(100)) {
		t.Fatalf("%q", got)
	}
}

// A line that only mentions a BEGIN line must not take the log after it along.
func TestLogBufferKeepsOrdinaryLinesAfterABeginLine(t *testing.T) {
	b := NewLogBuffer(nil)
	kept := []string{"#5 0.4 ERROR: exit code 1", "process did not complete successfully", "==> deploy failed: build"}
	b.Line("error: file must begin with -----BEGIN PRIVATE KEY-----")
	for _, l := range kept {
		b.Line(l)
	}
	for _, l := range []string{"Proc-Type: 4,ENCRYPTED", "DEK-Info: AES-128-CBC,0F", "", "  MIIEfake001", "#5 0.5 MIIEfake002", "#5 0.6 -----END PRIVATE KEY-----", "done",
		"app-1  | -----BEGIN PRIVATE KEY-----", "app-1  | " + strings.Repeat("MIIEfake", 8), `  12 | "` + strings.Repeat("MIIEfake", 8) + `==",`} {
		b.Line(l)
	}
	got, _ := b.Text()
	for _, want := range append(kept, "done") {
		if !strings.Contains(got, want) {
			t.Errorf("%q is gone: %q", want, got)
		}
	}
	for _, gone := range []string{"MIIEfake", "DEK-Info", "END PRIVATE"} {
		if strings.Contains(got, gone) {
			t.Errorf("%q is still there: %q", gone, got)
		}
	}
}

func TestLogBufferStripsCharsetCodes(t *testing.T) {
	b := NewLogBuffer(nil)
	b.Line("DB_PASS\x1b(B\x1b[m=" + fakeValue)
	if got, _ := b.Text(); strings.Contains(got, fakeValue) {
		t.Fatalf("%q", got)
	}
}
