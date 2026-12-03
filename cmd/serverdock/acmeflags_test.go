package main

import (
	"bytes"
	"context"
	"database/sql"
	"flag"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

func parseFlags(args ...string) (serverConfig, string, error) {
	var buf bytes.Buffer
	c, err := parseServerFlags(args, &buf)
	return c, buf.String(), err
}

func TestACMEDirectoryMustBeHTTPSExceptLoopback(t *testing.T) {
	for _, ok := range []string{
		"https://acme.example.org/directory",
		"https://acme.example.org:14000/dir",
		"http://127.0.0.1:14000/dir",
		"http://localhost:14000/dir",
		"http://[::1]:14000/dir",
	} {
		if c, _, err := parseFlags("--acme-directory", ok); err != nil || c.ACME.Directory != ok {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for name, bad := range map[string]string{
		"plain http":          "http://acme.example.org/directory",
		"loopback lookalike":  "http://localhost.example.org/dir",
		"loopback in a label": "http://127.0.0.1.example.org/dir",
		"ftp":                 "ftp://acme.example.org/dir",
		"no scheme":           "acme.example.org/dir",
		"user info":           "https://user:pw@acme.example.org/dir",
		"fragment":            "https://acme.example.org/dir#x",
		"no host":             "https:///dir",
		"file":                "file:///etc/passwd",
		"brace in path":       "https://acme.example.org/{file./etc/passwd}",
		"brace in host":       "https://{env.X}.example.org/dir",
		"open brace":          "https://acme.example.org/{",
		"close brace":         "https://acme.example.org/}",
		"a wildcard DNS name": "http://127.0.0.2.nip.io/dir",
	} {
		if _, _, err := parseFlags("--acme-directory", bad); err == nil {
			t.Errorf("%s: %q accepted", name, bad)
		}
	}
	// The same refusal at the point the server starts (a config built in code).
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second) // a server that starts anyway ends here
	defer cancel()
	if err := runServer(ctx, serverConfig{Data: newData(t), ControlSocket: shortSock(t),
		ACME: acmeFlags{Directory: "http://acme.example.org/dir"}}, quietLog(), nil); err == nil {
		t.Error("an http directory started the server")
	}
}

func TestFlagsRefuseBraces(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "ca.pem")
	for name, args := range map[string][]string{
		"panel host":             {"--panel-host", "a{b}.example.org"},
		"panel host placeholder": {"--panel-host", "{file./etc/passwd}"},
		"panel host open":        {"--panel-host", "x{.example.org"},
		"data directory":         {"--data", filepath.Join(dir, "d{x}")},
		"data directory close":   {"--data", filepath.Join(dir, "d}")},
		"acme directory":         {"--acme-directory", "https://x.example.org/{env.A}"},
		"ca root":                {"--acme-directory", "https://x.example.org/dir", "--acme-ca-root", filepath.Join(dir, "{x}.pem")},
	} {
		if c, _, err := parseFlags(args...); err == nil {
			t.Errorf("%s accepted: %+v", name, c)
		} else if strings.Count(err.Error(), "{") > 0 && len(err.Error()) > 400 {
			t.Errorf("%s: an unbounded error: %d bytes", name, len(err.Error()))
		}
	}
	if _, _, err := parseFlags("--panel-host", "panel.example.org", "--data", filepath.Join(dir, "data"), "--acme-directory", "https://x.example.org/dir", "--acme-ca-root", root); err != nil {
		t.Errorf("good values refused: %v", err)
	}
	// A config built in code goes through the same check at start.
	for name, c := range map[string]serverConfig{
		"host": {PanelHosts: []string{"a{b}"}}, "data": {Data: filepath.Join(dir, "x{y}")}, "directory": {ACME: acmeFlags{Directory: "https://x/{y}"}},
	} {
		if err := c.validate(); err == nil {
			t.Errorf("%s: validate accepted", name)
		}
	}
}

func TestACMEFlagCombinations(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "ca.pem")
	for name, args := range map[string][]string{
		"a root without a directory":    {"--acme-ca-root", root},
		"a relative root":               {"--acme-directory", "https://x.example.org/dir", "--acme-ca-root", "ca.pem"},
		"an unknown issuer":             {"--tls-issuer", "zerossl"},
		"internal issuer and directory": {"--tls-issuer", "internal", "--acme-directory", "https://x.example.org/dir"},
	} {
		if _, _, err := parseFlags(args...); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	c, _, err := parseFlags("--tls-issuer", "internal")
	if err != nil || c.ACME.Issuer != "internal" {
		t.Fatalf("%+v %v", c, err)
	}
	if s := c.ACME.spec("a@example.org"); s.Issuer != "internal" || s.Email != "a@example.org" || s.Directory != "" {
		t.Errorf("%+v", s)
	}
	c, _, _ = parseFlags("--acme-directory", "https://x.example.org/dir", "--acme-ca-root", root)
	if s := c.ACME.spec(""); s.Directory != "https://x.example.org/dir" || s.CARootFile != root || s.Issuer != "" {
		t.Errorf("%+v", s)
	}
	// Defaults: Let's Encrypt production, no flags.
	c, _, _ = parseFlags()
	if s := c.ACME.spec(""); s.Directory != "" || s.CARootFile != "" || s.Issuer != "" {
		t.Errorf("%+v", s)
	}
}

func TestACMEFlagHelp(t *testing.T) {
	_, usage, err := parseFlags("-h")
	if err == nil || err != flag.ErrHelp {
		t.Fatalf("%v", err)
	}
	for _, want := range []string{"-acme-directory", "Changing this after the panel domain has a certificate replaces the panel's certificate", "browsers that saw HSTS refuse an untrusted one",
		"every retry (after 1, 2, 2, 5, 10 ... minutes) reaches that CA", "pauses a failing name when it sees the failures", "-acme-ca-root", "-panel-host"} {
		if !strings.Contains(usage, want) {
			t.Errorf("the usage text lacks %q", want)
		}
	}
	if strings.Contains(usage, "tls-issuer") {
		t.Error("the hidden --tls-issuer is in the usage text")
	}
}

// A different ACME directory or issuer than at the last start makes boot forget which
// names "have a certificate", so the restart budget counts them again (step 8).
func TestACMEDirectoryChangeClearsObtainedMarks(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, newData(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ds := domainstore.New(st, nil)
	exec := func(q string, a ...any) {
		t.Helper()
		if _, err := st.W.ExecContext(ctx, q, a...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO domains(name, kind, cert_obtained_at, created_at) VALUES ('a.example.com', 'panel', '2026-12-01T00:00:00.000Z', 'x')`)
	obtained := func() string {
		var v sql.NullString
		if err := st.R.QueryRow(`SELECT cert_obtained_at FROM domains WHERE name = 'a.example.com'`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v.String
	}
	syncACMEDirectory(ctx, st, ds, acmeFlags{}, quietLog())
	if obtained() == "" {
		t.Fatal("the first start (default CA) cleared the mark")
	}
	syncACMEDirectory(ctx, st, ds, acmeFlags{}, quietLog())
	if obtained() == "" {
		t.Fatal("an unchanged CA cleared the mark")
	}
	syncACMEDirectory(ctx, st, ds, acmeFlags{Directory: "https://ca.example/dir"}, quietLog())
	if obtained() != "" {
		t.Fatal("a new directory left the mark")
	}
	exec(`UPDATE domains SET cert_obtained_at = '2026-12-02T00:00:00.000Z'`)
	syncACMEDirectory(ctx, st, ds, acmeFlags{Directory: "https://ca.example/dir"}, quietLog())
	if obtained() == "" {
		t.Fatal("the same new directory cleared the mark again")
	}
	syncACMEDirectory(ctx, st, ds, acmeFlags{}, quietLog()) // back to Let's Encrypt
	if obtained() != "" {
		t.Fatal("going back left the mark")
	}
}
