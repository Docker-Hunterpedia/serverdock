//go:build testhooks

package agentops

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func hookLog() (*slog.Logger, *bytes.Buffer) {
	var b bytes.Buffer
	return slog.New(slog.NewTextHandler(&b, nil)), &b
}

func TestACMEHookOnlyLoopbackExactURL(t *testing.T) {
	const pebble = "https://127.0.0.1:14000/dir"
	t.Setenv(acmeHookEnv, pebble)
	log, out := hookLog()
	extra := extraACMEDirectory(log)
	if extra != pebble {
		t.Fatalf("extra = %q", extra)
	}
	if !strings.Contains(out.String(), "test hook: an extra ACME directory is allowed") {
		t.Errorf("no start warning: %s", out)
	}
	if err := checkACMEDirectory(pebble, extra); err != nil {
		t.Errorf("the exact URL was refused: %v", err)
	}
	for _, other := range []string{
		"https://127.0.0.1:14001/dir", "https://127.0.0.1:14000/other", "https://localhost:14000/dir",
		"https://127.0.0.1:14000/dir?x=1", "https://acme.example.org/directory",
	} {
		if err := checkACMEDirectory(other, extra); err == nil {
			t.Errorf("%s was accepted", other)
		}
	}
	// The two Let's Encrypt directories still work.
	if err := checkACMEDirectory("https://acme-v02.api.letsencrypt.org/directory", extra); err != nil {
		t.Errorf("Let's Encrypt refused: %v", err)
	}
	for _, bad := range []string{
		"https://example.org/dir", "http://127.0.0.1:14000/dir", "https://user@127.0.0.1:14000/dir",
		"https://127.0.0.1:14000/dir?x=1", "https://127.0.0.1:14000/dir#f", "127.0.0.1:14000", "https://10.0.0.1/dir",
	} {
		t.Setenv(acmeHookEnv, bad)
		log, out := hookLog()
		if got := extraACMEDirectory(log); got != "" {
			t.Errorf("%q was accepted", bad)
		}
		if !strings.Contains(out.String(), "ignored") {
			t.Errorf("%q: no warning: %s", bad, out)
		}
	}
	for _, ok := range []string{"https://localhost:14000/dir", "https://[::1]:14000/dir"} {
		t.Setenv(acmeHookEnv, ok)
		log, _ := hookLog()
		if got := extraACMEDirectory(log); got != ok {
			t.Errorf("%q was refused", ok)
		}
	}
	t.Setenv(acmeHookEnv, "")
	log, out = hookLog()
	if got := extraACMEDirectory(log); got != "" || out.Len() != 0 {
		t.Errorf("an empty variable added %q, logged %q", got, out)
	}
}
