package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// snapshotDir records every entry's name, size, mode, mtime and content hash.
func snapshotDir(t *testing.T, dir string) string {
	t.Helper()
	var lines []string
	err := filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		line := fmt.Sprintf("%s %d %v %d", strings.TrimPrefix(p, dir), fi.Size(), fi.Mode(), fi.ModTime().UnixNano())
		if fi.Mode().IsRegular() {
			b, _ := os.ReadFile(p)
			line += fmt.Sprintf(" %x", sha256.Sum256(b))
		}
		lines = append(lines, line)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func TestDoctorReadsTheDatabaseReadOnly(t *testing.T) {
	ctx := context.Background()
	check := func(t *testing.T, dir string) checks.Result {
		t.Helper()
		env := checks.Env{Mode: checks.ModeDoctor, FS: checks.OSFS{}, DB: readDatabaseReadOnly, Data: dir,
			Getenv: func(string) string { return "" }, GOOS: "linux", GOARCH: "amd64"}
		rep := checks.Run(ctx, env)
		x, ok := rep.Result(checks.IDDatabase)
		if !ok {
			t.Fatal("no database result")
		}
		return x
	}

	t.Run("a current database: ok, and nothing in the directory changes", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "data")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		s, err := store.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		s.Close()
		before := snapshotDir(t, dir)
		x := check(t, dir)
		if x.State != checks.Ok || !strings.Contains(x.Detail, "read-only") {
			t.Fatalf("%s: %s", x.State, x.Detail)
		}
		if after := snapshotDir(t, dir); after != before {
			t.Errorf("the doctor changed the data directory:\nbefore:\n%s\nafter:\n%s", before, after)
		}
		for _, n := range []string{"serverdock.db-wal", "serverdock.db-shm"} {
			if _, err := os.Stat(filepath.Join(dir, n)); err == nil {
				t.Errorf("%s was created", n)
			}
		}
	})

	t.Run("a database from a newer ServerDock is a problem, untouched", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "data")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		s, err := store.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.W.Exec(`INSERT INTO schema_migrations (version, name, sha256, applied_at) VALUES (999, 'x', 'x', 'x')`); err != nil {
			t.Fatal(err)
		}
		s.Close()
		before := snapshotDir(t, dir)
		x := check(t, dir)
		if x.State != checks.Refuse || !strings.Contains(x.Detail, "newer") {
			t.Fatalf("%s: %s", x.State, x.Detail)
		}
		if after := snapshotDir(t, dir); after != before {
			t.Errorf("the doctor changed the data directory:\n%s\n%s", before, after)
		}
	})

	t.Run("no database is skipped and none is created", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "data")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		before := snapshotDir(t, dir)
		if x := check(t, dir); x.State != checks.Skipped {
			t.Fatalf("%s: %s", x.State, x.Detail)
		}
		if after := snapshotDir(t, dir); after != before {
			t.Errorf("a file was created:\n%s", after)
		}
	})

	t.Run("a garbage file is unknown, not ok, and is not touched", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "data")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "serverdock.db"), []byte("this is not a database at all, just text"), 0o600); err != nil {
			t.Fatal(err)
		}
		before := snapshotDir(t, dir)
		if x := check(t, dir); x.State == checks.Ok {
			t.Fatalf("a garbage file was called ok: %s", x.Detail)
		}
		if after := snapshotDir(t, dir); after != before {
			t.Errorf("the doctor changed the data directory:\n%s\n%s", before, after)
		}
	})
}

func TestMapDockerErrPermission(t *testing.T) {
	for _, err := range []error{syscall.EACCES, fmt.Errorf("dockerapi: %w", &os.PathError{Op: "dial", Path: "/var/run/docker.sock", Err: syscall.EACCES}), os.ErrPermission} {
		if !errors.Is(mapDockerErr(err), checks.ErrPermission) {
			t.Errorf("%v was not mapped to a permission error", err)
		}
	}
	other := errors.New("connection refused")
	if mapDockerErr(other) != other {
		t.Error("another error was changed")
	}
}

func TestInstallAndDoctorCommands(t *testing.T) {
	t.Run("install without --manifest and --sig is a usage error and changes nothing", func(t *testing.T) {
		var out, errb bytes.Buffer
		if code := run([]string{"install"}, &out, &errb); code != 2 {
			t.Errorf("exit %d", code)
		}
		if !strings.Contains(errb.String(), "--manifest and --sig are required") || out.Len() != 0 {
			t.Errorf("stdout %q stderr %q", out.String(), errb.String())
		}
	})
	t.Run("install --check refuses a name that cannot be skipped", func(t *testing.T) {
		for _, bad := range []string{"docker-group", "bogus"} {
			var out, errb bytes.Buffer
			if code := run([]string{"install", "--check", "--skip-check", bad}, &out, &errb); code != 2 {
				t.Errorf("%s: exit %d", bad, code)
			}
			if !strings.Contains(errb.String(), "not a check that can be skipped") {
				t.Errorf("%s: %q", bad, errb.String())
			}
		}
	})
	t.Run("unknown flags and arguments are usage errors", func(t *testing.T) {
		for _, args := range [][]string{{"install", "--check", "--bogus"}, {"install", "--check", "extra"}, {"doctor", "--bundle", "x"}, {"doctor", "extra"}} {
			var out, errb bytes.Buffer
			if code := run(args, &out, &errb); code != 2 {
				t.Errorf("%v: exit %d", args, code)
			}
		}
	})
	t.Run("install --check --json prints one report and exits with its code", func(t *testing.T) {
		var out, errb bytes.Buffer
		code := run([]string{"install", "--check", "--json", "--data", t.TempDir() + "/none"}, &out, &errb)
		var rep struct {
			Format  int    `json:"format"`
			Mode    string `json:"mode"`
			Exit    int    `json:"exit"`
			Results []struct {
				ID    string `json:"id"`
				State string `json:"state"`
			} `json:"results"`
		}
		if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
			t.Fatalf("%v\n%s", err, out.String())
		}
		if rep.Format != 1 || rep.Mode != "install-check" || rep.Exit != code || len(rep.Results) < 10 {
			t.Errorf("%+v (exit %d)", rep, code)
		}
		if code != 0 && code != 1 && code != 10 {
			t.Errorf("exit %d is not one of 0, 1, 10", code)
		}
		for _, r := range rep.Results {
			switch r.State {
			case "ok", "warn", "refuse", "unknown", "skipped":
			default:
				t.Errorf("%s has state %q", r.ID, r.State)
			}
		}
	})
	t.Run("doctor prints text with no colour", func(t *testing.T) {
		var out, errb bytes.Buffer
		code := run([]string{"doctor", "--data", t.TempDir() + "/none"}, &out, &errb)
		if code != 0 && code != 1 {
			t.Errorf("exit %d", code)
		}
		if !strings.HasPrefix(out.String(), "ServerDock doctor\n") || strings.Contains(out.String(), "\x1b") {
			t.Errorf("%q", out.String())
		}
	})
}
