package main

import "testing"

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/var/lib/serverdock": "/var/lib/serverdock",
		"data-1_a.b":          "data-1_a.b",
		"":                    "''",
		"/srv/my data":        "'/srv/my data'",
		"/srv/it's":           `'/srv/it'\''s'`,
		"/srv/$(id)":          "'/srv/$(id)'",
		"/srv/a;b":            "'/srv/a;b'",
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %s, want %s", in, got, want)
		}
	}
}
