package uparchive

import (
	"strings"
	"testing"
)

func TestSyntaxLine(t *testing.T) {
	for head, want := range map[string]string{
		"# syntax=docker/dockerfile:1\nFROM a\n":                "# syntax=docker/dockerfile:1",
		"#!/usr/bin/env x\n#SYNTAX = frontend/own:2 \r\nFROM a": "# syntax=frontend/own:2",
		"\xef\xbb\xbf# escape=`\n# syntax=a/b\n":                "# syntax=a/b",
		"# a comment\n# syntax=a/b\n":                           "",
		"FROM a\n# syntax=a/b\n":                                "",
		"# syntax=\n":                                           "",
		"":                                                      "",
	} {
		if got := SyntaxLine([]byte(head)); got != want {
			t.Errorf("%q: %q, want %q", head, got, want)
		}
	}
	if got := SyntaxLine([]byte("# syntax=a\x1b[31m\u202e" + strings.Repeat("b", 500))); len(got) > 110 || strings.ContainsAny(got, "\x1b\u202e") {
		t.Errorf("not limited: %d %q", len(got), got)
	}
}
