package agent

import (
	"context"
	"io"
	"strings"
	"testing"
)

type windowLogs struct {
	got  chan LogWindow
	full bool
}

func (w windowLogs) Logs(context.Context, string, int, io.Writer) error { panic("followed") }

func (w windowLogs) LogsWindow(_ context.Context, _ string, _ int, win LogWindow, out io.Writer) error {
	w.got <- win
	if w.full {
		return ErrLogWindowFull
	}
	_, err := io.WriteString(out, "a line\n")
	return err
}

// since, until and timestamps (plan 0047, logs/1): refused with follow or as anything but a
// whole number of seconds, before a container's log is opened.
func TestAgentLogWindow(t *testing.T) {
	src := windowLogs{got: make(chan LogWindow, 16)}
	ys := pipeAgent(t, Config{Logs: src})
	for name, fields := range map[string]string{
		"since with follow":      `"since":5,"follow":true`,
		"until, follow not said": `"until":5`,
		"a fraction":             `"until":5.5,"follow":false`,
		"a text":                 `"since":"5","follow":false`,
		"a negative number":      `"until":-1,"follow":false`,
		"until before since":     `"since":6,"until":5,"follow":false`,
		"a timestamps that is 1": `"timestamps":1,"follow":false`,
		"timestamps with follow": `"timestamps":true`,
		"a number too large":     `"until":99999999999999999999,"follow":false`,
	} {
		got := roundTrip(t, ys, []byte(`{"op":"logs","container":"c1","tail":5,`+fields+"}\n"))
		if !strings.HasPrefix(got, "serverdock-agent: ") {
			t.Errorf("%s: %q", name, got)
		}
		if len(src.got) != 0 {
			t.Fatalf("%s: the log was read: %+v", name, <-src.got)
		}
	}
	got := roundTrip(t, ys, []byte(`{"op":"logs","container":"c1","tail":5,"follow":false,"since":3,"until":5,"timestamps":true}`+"\n"))
	if got != "a line\n" {
		t.Errorf("%q", got)
	}
	if win := <-src.got; win != (LogWindow{Since: 3, Until: 5, Timestamps: true}) {
		t.Errorf("%+v", win)
	}

	full := windowLogs{got: make(chan LogWindow, 1), full: true}
	got = roundTrip(t, pipeAgent(t, Config{Logs: full}), []byte(`{"op":"logs","container":"c1","tail":5,"follow":false,"until":5}`+"\n"))
	if got != LogWindowFullLine+"\n" {
		t.Errorf("%q", got)
	}
	// A log source that cannot do it says so instead of giving the newest lines.
	got = roundTrip(t, pipeAgent(t, Config{Logs: blockingLogs{}}), []byte(`{"op":"logs","container":"c1","tail":5,"follow":false,"until":5}`+"\n"))
	if !strings.Contains(got, "not supported") {
		t.Errorf("%q", got)
	}
}
