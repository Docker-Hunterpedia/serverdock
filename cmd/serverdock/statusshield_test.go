package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/shield"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plan 0018 N-3: a ShieldDock section in `serverdock status`, read from the database
// read-only.

func shieldStatusEnv(dir string) checks.Env {
	return checks.Env{Mode: checks.ModeDoctor, FS: checks.OSFS{}, Run: fixedShow{"LoadState=loaded\nActiveState=active\nSubState=running\nResult=success\nMainPID=0\n"},
		Status: statusDatabase, Data: dir, GOOS: "linux", GOARCH: "amd64", Getenv: func(string) string { return "" }}
}

func openLive(t *testing.T) (string, *store.Store) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return dir, s
}

func setMeta(t *testing.T, s *store.Store, k, v string) {
	t.Helper()
	if _, err := s.W.Exec(`INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, k, v); err != nil {
		t.Fatal(err)
	}
}

func TestStatusShieldSectionWhileServerRuns(t *testing.T) {
	dir, s := openLive(t) // the "server": it holds the data directory's lock
	dl := time.Now().Add(3 * time.Minute).UTC().Format(time.RFC3339)
	setMeta(t, s, shield.MetaPanelAccess, `{"active":[{"cidr":"203.0.113.0/24","label":"office","created_at":"2026-12-10T09:00:00Z"}],"pending":[{"cidr":"198.51.100.0/24","label":"x","created_at":"2026-12-10T09:00:00Z"}],"deadline":"`+dl+`"}`)
	setMeta(t, s, shield.MetaHooksStrict, "1")
	setMeta(t, s, shield.MetaEpisodes, `[{"source":"sign_in_surge","key":"","title":"Many failed sign-ins","opened_at":"2026-12-10T09:00:00Z","last_bad":"2026-12-10T09:00:00Z","quiet":true},{"source":"allowlist_reset","key":"","title":"The panel allowlist was reset","opened_at":"2026-12-10T09:05:00Z","last_bad":"2026-12-10T09:05:00Z","event":true}]`)
	before := snapshotDir(t, dir)
	var out, errb bytes.Buffer
	printStatus(shieldStatusEnv(dir), false, &out, &errb)
	text := out.String()
	for _, want := range []string{"ShieldDock: Panel allowlist on trial until " + dl, "webhook deliveries must also come from an allowed address",
		"Alert (quiet, sign_in_surge): Many failed sign-ins", "Alert (needs action, allowlist_reset)", "sudo -u serverdock serverdock access reset"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	// No lock was taken or released, and nothing was written: the "server" still holds the
	// directory, and the files are as they were.
	if _, err := store.Open(context.Background(), dir); !errors.Is(err, store.ErrLocked) {
		t.Fatalf("the data directory is no longer held by the running server: %v", err)
	}
	// The -shm is shared memory that every reader of a live WAL database touches; the
	// database, the log, the lock and the file list must be as they were.
	if after := snapshotDir(t, dir); withoutShm(after) != withoutShm(before) {
		t.Fatalf("status changed the data directory:\n%s\n---\n%s", before, after)
	}
}

func withoutShm(snapshot string) string {
	var keep []string
	for _, l := range strings.Split(snapshot, "\n") {
		if strings.Contains(l, "-shm") {
			l = strings.Fields(l)[0] // the file exists; its bytes are the readers' business
		}
		keep = append(keep, l)
	}
	return strings.Join(keep, "\n")
}

func TestStatusShieldWordsPerState(t *testing.T) {
	dir, s := openLive(t)
	run := func() string {
		var out, errb bytes.Buffer
		printStatus(shieldStatusEnv(dir), false, &out, &errb)
		return out.String()
	}
	if got := run(); !strings.Contains(got, "ShieldDock: Panel allowlist off: every address can reach the sign-in page.") || !strings.Contains(got, "Alerts: none open.") || strings.Contains(got, "access reset") {
		t.Fatalf("off:\n%s", got)
	}
	setMeta(t, s, shield.MetaPanelAccess, `{"active":[{"cidr":"203.0.113.0/24","label":"","created_at":"2026-12-10T09:00:00Z"}]}`)
	if got := run(); !strings.Contains(got, "Panel allowlist on: 1 entries.") || !strings.Contains(got, "serverdock access reset") {
		t.Fatalf("active:\n%s", got)
	}
	setMeta(t, s, shield.MetaPanelAccess, `{"active":[`)
	if got := run(); !strings.Contains(got, "Panel allowlist unreadable: only an SSH tunnel reaches the panel.") || !strings.Contains(got, "serverdock access reset") {
		t.Fatalf("unreadable:\n%s", got)
	}
}

// Terminal control characters in a stored title become "?" (C0, C1, ESC, DEL).
func TestStatusShieldStripsControlChars(t *testing.T) {
	dir, s := openLive(t)
	title := "Evil\x1b]0;pwned\x07 title\x7f\u009b31m end"
	b, _ := json.Marshal([]map[string]any{{"source": "host_check\x1b[2J", "key": "k", "title": title, "opened_at": "2026-12-10T09:00:00Z", "last_bad": "2026-12-10T09:00:00Z"}})
	setMeta(t, s, shield.MetaEpisodes, string(b))
	var out, errb bytes.Buffer
	printStatus(shieldStatusEnv(dir), false, &out, &errb)
	text := out.String()
	for _, r := range text {
		if r == 0x1b || r == 0x7f || (r >= 0x80 && r <= 0x9f) || (r < 0x20 && r != '\n') {
			t.Fatalf("a control character %U reached the terminal:\n%q", r, text)
		}
	}
	// A source name is not cleaned when the episodes are decoded: the status view replaces
	// each control character with "?".
	if !strings.Contains(text, "host_check?[2J") {
		t.Fatalf("a control character in a stored field was not replaced with ?:\n%s", text)
	}
}

func TestStatusShieldJSONShape(t *testing.T) {
	dir, s := openLive(t)
	setMeta(t, s, shield.MetaPanelAccess, `{"active":[{"cidr":"203.0.113.0/24","label":"","created_at":"2026-12-10T09:00:00Z"}]}`)
	setMeta(t, s, shield.MetaEpisodes, `[{"source":"allowlist_reverted","key":"","title":"reverted","opened_at":"2026-12-10T09:00:00Z","last_bad":"2026-12-10T09:00:00Z","event":true}]`)
	var out, errb bytes.Buffer
	printStatus(shieldStatusEnv(dir), true, &out, &errb)
	var doc struct {
		Shield struct {
			Known        bool   `json:"known"`
			Allowlist    string `json:"allowlist"`
			Entries      int    `json:"entries"`
			HooksStrict  bool   `json:"hooks_strict"`
			ResetCommand string `json:"reset_command"`
			Alerts       []struct {
				Source      string `json:"source"`
				NeedsAction bool   `json:"needs_action"`
				Handled     bool   `json:"handled"`
			} `json:"alerts"`
		} `json:"shield"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	sh := doc.Shield
	if !sh.Known || sh.Allowlist != "active" || sh.Entries != 1 || sh.HooksStrict || !strings.Contains(sh.ResetCommand, "access reset") ||
		len(sh.Alerts) != 1 || sh.Alerts[0].Source != "allowlist_reverted" || sh.Alerts[0].NeedsAction || !sh.Alerts[0].Handled {
		t.Fatalf("%+v", sh)
	}
}
