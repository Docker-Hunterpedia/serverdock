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
		"over 64 KiB":                  {join(out("x\n"), out(a), out(a), out(a), out(a), errs("err\n"), out(a), out("tail\n"), out("next\n")), "x\nerr\n" + (a + a + a + a + a)[:maxWindowLine] + "\nnext\n"},
	} {
		var dst strings.Builder
		if err := demuxLog(&dst, bytes.NewReader(c.in)); err != nil || dst.String() != c.want {
			t.Errorf("%s: %v, %d bytes, want %d: %.120q", name, err, dst.Len(), len(c.want), strings.ReplaceAll(strings.ReplaceAll(dst.String(), strings.Repeat("a", 100), "a."), strings.Repeat("b", 100), "b."))
		}
	}
	// Much behind a first line that never ends does not wait without end.
	in := out(a)
	for range 100 {
		in = append(in, errs(strings.Repeat("e", 1000)+"\n")...)
	}
	var dst strings.Builder
	if err := demuxLog(&dst, bytes.NewReader(append(in, out("rest\n")...))); err != nil || !strings.HasPrefix(dst.String(), a+"\ne") || strings.Count(dst.String(), "\n") != 101 || strings.Contains(dst.String(), "rest") {
		t.Errorf("%v, %d lines", err, strings.Count(dst.String(), "\n"))
	}
	// A stream that breaks inside a frame still gives what came.
	dst.Reset()
	whole := join(out("x\n"), out("half a line\n"))
	if err := demuxLog(&dst, bytes.NewReader(whole[:len(whole)-4])); !errors.Is(err, io.ErrUnexpectedEOF) || dst.String() != "x\nhalf a l" {
		t.Errorf("%v %q", err, dst.String())
	}
}
