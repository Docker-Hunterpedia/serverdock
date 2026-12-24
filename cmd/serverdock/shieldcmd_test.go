package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

func TestConfirmRestricted(t *testing.T) {
	dir := t.TempDir()
	run := func(answer string) (bool, string, int) {
		var out bytes.Buffer
		asked := 0
		ok := confirmRestricted(dir, func(string) (string, bool) { asked++; return answer, true }, &out)
		return ok, out.String(), asked
	}
	if ok, _, asked := run("no"); !ok || asked != 0 {
		t.Fatal("no list means none")
	}
	write := func(body string) {
		if err := os.WriteFile(filepath.Join(dir, deploy.RestrictedFile), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`[]`)
	if ok, _, asked := run("no"); !ok || asked != 0 {
		t.Fatal("an empty list")
	}
	for body, want := range map[string]string{`["shop/web"]`: "shop/web", `{"broken`: "could not be checked", `null`: "could not be checked"} {
		write(body)
		for _, answer := range []string{"yes", "", "open"} {
			ok, out, asked := run(answer)
			if ok != (answer == "open") || asked != 1 || !strings.Contains(out, want) || !strings.Contains(out, "Other protection (blocks, limits, bans, headers) stops applying too.") {
				t.Errorf("%s answered %q: %v %d %s", body, answer, ok, asked, out)
			}
		}
	}
}

func TestShieldCommand(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) (int, string) {
		var out, errOut bytes.Buffer
		code := shieldCommand(append(args, "--data", dir), os.Geteuid(), &out, &errOut)
		return code, out.String() + errOut.String()
	}
	for _, bad := range [][]string{{"off", "noslash"}, {"unban", "nonsense"}, {"on", "a/b"}} {
		if code, out := run(bad...); code != 2 {
			t.Errorf("%v: %d %s", bad, code, out)
		}
	}
	db, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	// A running server holds the database: a request, not "done". It gets its name only
	// when it is whole.
	rename := renameRequest
	defer func() { renameRequest = rename }()
	renameRequest = func(from, to string) error {
		b, err := os.ReadFile(from)
		if err != nil || !strings.HasPrefix(filepath.Base(from), ".") || string(b) != `{"unban":"203.0.113.7"}` {
			t.Errorf("%s %q %v", from, b, err)
		}
		return rename(from, to)
	}
	code, out := run("unban", "203.0.113.7")
	if code != 0 || !strings.Contains(out, "Requested, not done yet") {
		t.Fatal(code, out)
	}
	files, err := os.ReadDir(filepath.Join(dir, deploy.ConsoleDir))
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	info, _ := files[0].Info()
	b, _ := os.ReadFile(filepath.Join(dir, deploy.ConsoleDir, files[0].Name()))
	if info.Mode().Perm() != 0o600 || string(b) != `{"unban":"203.0.113.7"}` {
		t.Fatal(info.Mode(), string(b))
	}
	mustSQL := func(q string) {
		if _, err := db.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	mustSQL(`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	mustSQL(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, 's', 'nginx', 'running', 60, 3, 'stop_first', 10, 10, 'x', 'x')`)
	mustSQL(`INSERT INTO app_guard(service_id, cloudflare_only, created_at, updated_at) VALUES (1, 1, 1, 1)`)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if code, out := run("off", "p/s"); code != 0 || !strings.Contains(out, "switched off") {
		t.Fatal(code, out)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, deploy.RestrictedFile)); string(b) != `[]` {
		t.Errorf("%s", b)
	}
	if code, out := run("off", "p/nothing"); code != 1 {
		t.Error(code, out)
	}
}

// Both ways back ask, and --yes does not answer.
func TestRestoreAndDowngradeAskAboutRestrictedApps(t *testing.T) {
	restricted := func(path string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(`["shop/web"]`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	arch, data := makeArchive(t), newData(t)
	restricted(filepath.Join(data, deploy.RestrictedFile))
	code, out, errs := runState(t, testPass+"\nno\n", "restore", "--data", data, "--yes", arch)
	if code != 1 || !strings.Contains(out, "shop/web") || !strings.Contains(errs, "not confirmed") {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	if _, err := os.Stat(filepath.Join(data, store.FileName)); err == nil {
		t.Fatal("restored without the word")
	}
	if code, out, errs = runState(t, testPass+"\nopen\n", "restore", "--data", data, "--yes", arch); code != 0 {
		t.Fatalf("%d %s %s", code, out, errs)
	}

	h := newHost(t)
	h.completeAt("0.3.0", "0.1.0")
	f := newUpFix(t, h)
	f.publish("0.2.0", "0.1.0", h.key)
	restricted(h.p(instData + "/" + deploy.RestrictedFile))
	h.env.Ask = nil
	code, out = h.upgrade(upgradeOpts{BaseURL: f.base, DowngradeTo: "0.2.0", Yes: true})
	if code != 1 || !strings.Contains(out, "shop/web") || len(f.ran) != 0 {
		t.Fatalf("%d\n%s", code, out)
	}
	h.env.Ask = func(string) (string, bool) { return "open", true }
	if code, out = h.upgrade(upgradeOpts{BaseURL: f.base, DowngradeTo: "0.2.0", Yes: true}); code != 0 || len(f.ran) != 1 {
		t.Fatalf("%d\n%s", code, out)
	}
}
