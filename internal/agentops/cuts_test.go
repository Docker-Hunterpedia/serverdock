package agentops

import (
	"strings"
	"testing"
)

// A tool's message is cut between words: a secret cut in two would not be recognised.
func TestExecTextCutsNoWord(t *testing.T) {
	const value = "SECRET-XYZ-0123456789"
	for _, pad := range []int{170, 180, 190, 196, 200} {
		got := execText(strings.Repeat("a ", pad/2) + "key=" + value + " and more " + strings.Repeat("b ", 60))
		if len(got) > 200 || strings.Contains(got, "SECRET") && !strings.Contains(got, value) {
			t.Errorf("%d: %q", pad, got)
		}
	}
	if got := execText(strings.Repeat("x", 500)); got != "the message is too long to show" {
		t.Errorf("%q", got)
	}
	if got := execText("short message"); got != "short message" {
		t.Errorf("%q", got)
	}
	// The kept start of a long message, cut inside a word.
	var tail stderrTail
	_, _ = tail.Write([]byte("failed: " + strings.Repeat("a", 4096-20) + " key=" + value))
	if got := tail.String(); strings.Contains(got, "SECRET") || !strings.HasPrefix(got, "failed: ") {
		t.Errorf("%.40q ... %q", got, got[max(len(got)-30, 0):])
	}
}
