package agent

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestWithoutHalfLine(t *testing.T) {
	f := LogFailedLine + "\n"
	long := strings.Repeat("x", 200<<10)
	for name, c := range map[string]struct{ in, want string }{
		"nothing":                     {"", ""},
		"plain lines":                 {"one\ntwo\n", "one\ntwo\n"},
		"no end":                      {"one\ntwo", "one\ntwo"},
		"the agent's line alone":      {"one\n" + f, "one\n" + f},
		"half a line joined":          {"one\nKEY=SECR" + f, "one\n" + f},
		"joined, without its own end": {"one\nKEY=SECR" + LogFailedLine, "one\n" + f},
		"only half a line":            {"KEY=SECR" + f, f},
		"a long half":                 {"one\n" + long + f, "one\n" + f},
		"an app's words mid-stream":   {"a " + f + "b\n", "a " + f + "b\n"},
	} {
		for how, r := range map[string]io.Reader{
			"whole":     strings.NewReader(c.in),
			"by pieces": iotest.HalfReader(strings.NewReader(c.in)),
		} {
			got, err := io.ReadAll(WithoutHalfLine(r))
			if err != nil || string(got) != c.want {
				t.Errorf("%s, %s: %d bytes %.80q %v, want %.80q", name, how, len(got), got, err, c.want)
			}
		}
	}
	// Byte by byte, and with the error of a lost connection, which the caller still gets.
	lost := io.MultiReader(strings.NewReader("one\nKEY=SECR"+f), iotest.ErrReader(io.ErrUnexpectedEOF))
	got, err := io.ReadAll(WithoutHalfLine(iotest.OneByteReader(lost)))
	if string(got) != "one\n"+f || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("%q %v", got, err)
	}
	// A line beyond what is held comes out whole; every reader drops or cuts it.
	huge := strings.Repeat("h", 3<<20) + "\nlast\n"
	if got, err := io.ReadAll(WithoutHalfLine(strings.NewReader(huge))); err != nil || string(got) != huge {
		t.Errorf("%d bytes of %d, %v", len(got), len(huge), err)
	}
}
