package api

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// What the route sends for long lines: the value to hide is never shown in part.
func TestLiveLongLines(t *testing.T) {
	const value = "SECRET-XYZ-0123456789"
	// As the server's cleaning: control sequences out, the value hidden, then the cut.
	clean := func(s string) string {
		s = strings.ReplaceAll(s, "\x1b[0m", "")
		return agent.CleanLogText(strings.ReplaceAll(s, value, "[hidden]"), liveLineMax)
	}
	fill := func(n int) string { return strings.Repeat("a", n) }
	noise := func(n int) string { return strings.Repeat("\x1b[0m", n/4) + fill(n%4) }
	read := func(in string) []string {
		lines := make(chan string, 64)
		readLiveLines(context.Background(), strings.NewReader(in), clean, lines)
		close(lines)
		var out []string
		for l := range lines {
			out = append(out, l)
		}
		return out
	}
	for name, c := range map[string]struct {
		line string
		// first is how the one line that is sent for it begins.
		first string
	}{
		"across the cut of what is shown":       {fill(liveLineMax-6) + value, fill(liveLineMax - 6)},
		"across the end of the buffer":          {fill(liveReadMax-6) + value + fill(100), fill(liveLineMax)},
		"behind the end of the buffer":          {fill(liveReadMax+10) + value, fill(liveLineMax)},
		"across the buffer, short once cleaned": {noise(liveReadMax-6) + value + fill(100), liveLongLine},
		"one line of three buffers":             {fill(3*liveReadMax-6) + value, fill(liveLineMax)},
		// Cleaned it is a few bytes more than is shown: the cut would keep a part of the value.
		"a little over what is shown once cleaned": {noise(liveReadMax-4104) + fill(4104-16) + value + fill(100), liveLongLine},
	} {
		// The second line is the other output's, with the same value: hidden there too.
		got := read(c.line + "\n" + "err: " + value + "\n")
		if len(got) != 2 || !strings.HasPrefix(got[0], c.first) || got[1] != "err: [hidden]" {
			t.Errorf("%s: %d lines, first %.40q..., last %.40q", name, len(got), got[0], got[len(got)-1])
		}
		for _, l := range got {
			if strings.Contains(l, value[:6]) || len(l) > liveLineMax {
				t.Errorf("%s: a line of %d bytes ending %q", name, len(l), l[max(len(l)-30, 0):])
			}
		}
	}
	// A line that exactly fills the buffer with its end is an ordinary one.
	if got := read(noise(liveReadMax-11) + "0123456789\nnext\n"); len(got) != 2 || got[1] != "next" || !strings.HasSuffix(got[0], "0123456789") {
		t.Errorf("a line as long as the buffer: %q", got)
	}
}

// Text without a line end can end anywhere: it is never shown, also before the agent's
// own line about a failed stream.
func TestLiveUnendedText(t *testing.T) {
	const half = "key=SECRET-XY"
	for in, want := range map[string][]string{
		"one\n" + half: {"one", liveNoEnd},
		"one\n" + half + agentStreamFailed + "\n": {"one", liveNoEnd, agentStreamFailed},
		"one\n" + agentStreamFailed + "\n":        {"one", agentStreamFailed},
		half:                                      {liveNoEnd},
		"one\ntwo\n":                              {"one", "two"},
		"one\n" + strings.Repeat("a", liveReadMax+5): {"one", strings.Repeat("a", liveLineMax)},
	} {
		lines := make(chan string, 8)
		readLiveLines(context.Background(), strings.NewReader(in), func(s string) string { return agent.CleanLogText(s, liveLineMax) }, lines)
		close(lines)
		var got []string
		for l := range lines {
			got = append(got, l)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%.40q: %.60q, want %.60q", in, got, want)
		}
	}
}
