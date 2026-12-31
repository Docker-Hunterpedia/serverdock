package dockerapi

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestDemuxLogKeepsALongLineTogether(t *testing.T) {
	a, b := "A"+strings.Repeat("a", logPart-1), "B"+strings.Repeat("b", logPart-1)
	out := func(s string) []byte { return frame(1, s) }
	errs := func(s string) []byte { return frame(2, s) }
	join := func(f ...[]byte) []byte { return bytes.Join(f, nil) }
	for name, c := range map[string]struct {
		in   []byte
		want string
	}{
		"short lines":                  {join(out("one\n"), errs("two\n"), out("three\n")), "one\ntwo\nthree\n"},
		"a short unended part passes":  {join(out("x\n"), out("prompt"), errs("e\n")), "x\nprompte\n"},
		"a long line in one stream":    {join(out("x\n"), out(a), out("end\n")), "x\n" + a + "end\n"},
		"the other stream between":     {join(out("x\n"), out(a), errs("err\n"), out("end\n")), "x\nerr\n" + a + "end\n"},
		"two long lines at once":       {join(out("x\n"), out(a), errs(b), out("A\n"), errs("B\n")), "x\n" + a + "A\n" + b + "B\n"},
		"the first line stays first":   {join(out(a), errs("err\n"), out("end\n"), errs("after\n")), a + "end\nerr\nafter\n"},
		"no end":                       {join(out("x\n"), out(a), errs("err\n")), "x\nerr\n" + a},
		"no end of the first":          {join(out(a), errs("err\n")), a + "\nerr\n"},
		"one unended line is the last": {join(out("x\n"), out(a), errs(b)), "x\n" + a},
		"over 64 KiB is not cut":       {join(out("x\n"), out(a), out(a), out(a), out(a), out(a), errs("err\n"), out(a), out("tail\n"), out("next\n")), "x\n" + strings.Repeat(a, 6) + "tail\nerr\nnext\n"},
		"over 64 KiB as the first":     {join(out(a), out(a), out(a), out(a), out(a), errs("err\n"), out("end\n")), strings.Repeat(a, 5) + "end\nerr\n"},
		"over 64 KiB with no end":      {join(out(a), out(a), out(a), out(a), out(a), errs("err\n")), strings.Repeat(a, 5) + "\nerr\n"},
	} {
		var dst strings.Builder
		if err := demuxLog(&dst, bytes.NewReader(c.in), false); err != nil || dst.String() != c.want {
			t.Errorf("%s: %v, %d bytes, want %d: %.120q", name, err, dst.Len(), len(c.want), strings.ReplaceAll(strings.ReplaceAll(dst.String(), strings.Repeat("a", 100), "a."), strings.Repeat("b", 100), "b."))
		}
	}
	// Much behind a first line that does not end does not wait without end: every line of
	// the other stream comes, and the long line's own parts too.
	in := out(a)
	for range 100 {
		in = append(in, errs(strings.Repeat("e", 1000)+"\n")...)
	}
	var dst strings.Builder
	if err := demuxLog(&dst, bytes.NewReader(append(in, out("rest\n")...)), false); err != nil || !strings.HasPrefix(dst.String(), a+"e") || strings.Count(dst.String(), strings.Repeat("e", 1000)+"\n") != 100 || !strings.Contains(dst.String(), "rest\n") {
		t.Errorf("%v, %d lines", err, strings.Count(dst.String(), "\n"))
	}
}

// A follow holds nothing back behind a line that never ends.
func TestDemuxLogFollowHoldsNothingBack(t *testing.T) {
	a := strings.Repeat("a", logPart)
	in := frame(1, a)
	for range 300 {
		in = append(in, frame(2, "ERROR: the database is gone\n")...)
	}
	for range 8 {
		in = append(in, frame(1, a)...)
	}
	in = append(in, frame(2, "still here\n")...)
	var dst strings.Builder
	if err := demuxLog(&dst, bytes.NewReader(in), true); err != nil {
		t.Fatal(err)
	}
	want := strings.Repeat("ERROR: the database is gone\n", 300) + strings.Repeat("a", maxWindowLine) + "\nstill here\n"
	if dst.String() != want {
		t.Errorf("%d bytes, want %d", dst.Len(), len(want))
	}
}

// After a read that broke, nothing without its end is written: the agent's own line follows
// and would pass as the end of it.
func TestDemuxLogBrokenReadWritesNothingUnended(t *testing.T) {
	a := strings.Repeat("a", logPart)
	join := func(f ...[]byte) []byte { return bytes.Join(f, nil) }
	half := frame(1, "half a line\n")
	for name, c := range map[string]struct {
		in   []byte
		want string
	}{
		"inside a frame":         {join(frame(1, "x\n"), half[:len(half)-4]), "x\n"},
		"inside a header":        {join(frame(1, "x\n"), frame(1, "key=SEC"), half[:3]), "x\n"},
		"behind a short piece":   {join(frame(1, "x\n"), frame(1, "key=SEC"), half[:12]), "x\n"},
		"inside a long line":     {join(frame(1, "x\n"), frame(1, a), frame(2, "err\n"), half[:12]), "x\nerr\n"},
		"first long, lines wait": {join(frame(1, a), frame(2, "err\n"), half[:12]), "err\n"},
		"a long line partly out": {join(frame(1, "x\n"), frame(1, a), frame(1, a), frame(1, a), frame(1, a), frame(1, a), half[:12]), "x\n" + strings.Repeat(a, 5) + "\n"},
	} {
		var dst strings.Builder
		if err := demuxLog(&dst, bytes.NewReader(c.in), false); !errors.Is(err, io.ErrUnexpectedEOF) || dst.String() != c.want {
			t.Errorf("%s: %v, %d bytes, want %d", name, err, dst.Len(), len(c.want))
		}
	}
}
