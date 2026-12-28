package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

func TestBackupAndBindRootsDoNotNest(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"/srv/a", "/srv/a", true}, {"/srv/a/b", "/srv/a", true}, {"/srv/ab", "/srv/a", false}, {"/srv", "/srv/a", false}} {
		if got := inside(c.a, c.b); got != c.want {
			t.Errorf("%s in %s: %v", c.a, c.b, got)
		}
	}
	c, err := parseServerFlags([]string{"--backup-root", "/mnt/b", "--backup-root", "/mnt/c"}, t.Output())
	if err != nil || len(c.BackupRoots) != 2 {
		t.Fatal(c.BackupRoots, err)
	}
	if _, err := parseServerFlags([]string{"--backup-root", "relative"}, t.Output()); err == nil {
		t.Fatal("a relative root was accepted")
	}
}

// A disk that is not mounted at boot must not take every site offline: its root is left out,
// with the reason, and the others work. Only a set of roots that contradict each other
// refuses the start.
func TestABackupRootThatCannotBeUsedDoesNotStopTheStart(t *testing.T) {
	sock, _ := startFakeEngine(t, `[]`)
	docker := dockerapi.New(sock)
	defer docker.Close()
	// The rules look at every directory above a root, and /tmp is writable by others; /root is
	// refused for any root.
	above := "/srv"
	if os.Geteuid() != 0 {
		var err error
		if above, err = os.UserHomeDir(); err != nil {
			t.Fatal(err)
		}
	}
	base, err := os.MkdirTemp(above, "sd-backuproots-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	if base, err = filepath.EvalSymlinks(base); err != nil {
		t.Fatal(err)
	}
	good, open, gone := filepath.Join(base, "good"), filepath.Join(base, "open"), filepath.Join(base, "gone")
	for d, mode := range map[string]os.FileMode{good: 0o700, open: 0o755} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(d, mode); err != nil {
			t.Fatal(err)
		}
	}
	binds := func(roots ...string) *policy.BindRules {
		r, err := policy.NewBindRules(bindConfigFor(roots, t.TempDir(), sock, "", "", docker))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	cfg := serverConfig{Data: t.TempDir(), DockerSocket: sock, BackupRoots: []string{gone, good, open}}
	d, err := backupDirs(cfg, docker, binds())
	if err != nil {
		t.Fatal("the start was refused:", err)
	}
	if got := d.Roots(); len(got) != 1 || got[0] != good {
		t.Fatal(got)
	}
	if len(d.Unusable) != 2 || !strings.Contains(d.Unusable[0].Reason, "resolved") || !strings.Contains(d.Unusable[1].Reason, "other users") {
		t.Fatalf("%+v", d.Unusable)
	}
	for _, root := range []string{gone, open} {
		// Members and tokens read why a backup failed: no path and no reason in it.
		err := d.Check(filepath.Join(root, "copies"))
		if err == nil || !strings.Contains(err.Error(), "restart ServerDock") || strings.Contains(err.Error(), root) || strings.Contains(err.Error(), "users") {
			t.Error(root, err)
		}
		if err := d.Prepare(context.Background(), filepath.Join(root, "copies")); err == nil || !strings.Contains(err.Error(), "restart ServerDock") {
			t.Error(root, err)
		}
	}
	// Mounted later: still out until the next start judges it.
	if err := os.MkdirAll(filepath.Join(gone, "copies"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := d.Check(filepath.Join(gone, "copies")); err == nil {
		t.Error("a root that nobody judged was used")
	}
	if err := d.Prepare(context.Background(), filepath.Join(good, "copies")); err != nil {
		t.Error(err)
	}
	// All of them away: only the default folder is left.
	cfg.BackupRoots = []string{filepath.Join(base, "none")}
	if d, err = backupDirs(cfg, docker, binds()); err != nil || len(d.Roots()) != 0 || len(d.Unusable) != 1 {
		t.Fatal(d, err)
	}
	// A slash at the end is no mistake.
	cfg.BackupRoots = []string{good + "/", gone + "/"}
	if d, err = backupDirs(cfg, docker, binds()); err != nil || !slices.Equal(d.Roots(), []string{good, gone}) {
		t.Fatal(d, err)
	}
	// A root above the data directory does not switch the default folder off.
	cfg.BackupRoots = []string{filepath.Dir(cfg.Data)}
	if d, err = backupDirs(cfg, docker, binds()); err != nil || len(d.Unusable) != 1 {
		t.Fatal(d, err)
	}
	if err := d.Prepare(context.Background(), d.Default()); err != nil {
		t.Error("the default folder:", err)
	}
	if err := d.Check(d.Default()); err != nil {
		t.Error("the default folder:", err)
	}
	// Contradictions still refuse the start, a missing root's too.
	for _, c := range []struct{ backup, bind []string }{
		{[]string{good, filepath.Join(good, "copies")}, nil},
		{[]string{good, filepath.Join(good, "away")}, nil},
		{[]string{filepath.Join(base, "none"), filepath.Join(base, "none", "in")}, nil},
		{[]string{filepath.Join(good, "away")}, []string{good}},
		{[]string{good}, []string{good}},
	} {
		cfg.BackupRoots = c.backup
		if _, err := backupDirs(cfg, docker, binds(c.bind...)); err == nil {
			t.Errorf("%v with bind roots %v was accepted", c.backup, c.bind)
		}
	}
}

// A missing bind root is left out like a backup root, and still may not overlap one: when its
// disk is back at the next start, a container could reach the copies.
func TestABindRootThatCannotBeUsedDoesNotStopTheStart(t *testing.T) {
	sock, _ := startFakeEngine(t, `[]`)
	docker := dockerapi.New(sock)
	defer docker.Close()
	cfg := serverConfig{Data: t.TempDir(), DockerSocket: sock, BindRoots: []string{"/srv/sd-no-such-disk"}}
	rules, _, err := bindRules(cfg, docker, quietLog())
	if err != nil || !rules.On() || len(rules.Roots()) != 0 || len(rules.Unusable()) != 1 {
		t.Fatal(rules, err)
	}
	for _, backup := range []string{"/srv/sd-no-such-disk", "/srv/sd-no-such-disk/copies", "/srv"} {
		cfg.BackupRoots = []string{backup}
		if _, err := backupDirs(cfg, docker, rules); err == nil || !strings.Contains(err.Error(), "must not contain each other") {
			t.Errorf("%s: %v", backup, err)
		}
	}
	cfg.BindRoots = []string{"/srv/sd-no-such-disk", "/srv/sd-no-such-disk/in"}
	if _, _, err := bindRules(cfg, docker, quietLog()); err == nil {
		t.Error("nested roots were accepted")
	}

	items := bindRootAttention(append(rules.Unusable(), policy.UnusableRoot{Root: "/mnt/c\x1b[2J", Reason: "it is open"}))
	if len(items) != 1 || !strings.Contains(items[0].Text, "/srv/sd-no-such-disk (") || !strings.Contains(items[0].Text, "/mnt/c") || strings.Contains(items[0].Text, "\x1b") {
		t.Fatalf("%+v", items)
	}
	out := housekeeping.MaintenanceOut{Attention: items}
	stripRemote(&out, actions.TokenActor("1", actions.RoleAdmin, actions.ScopeRead))
	if s := out.Attention[0].Text; strings.Contains(s, "/srv") || strings.Contains(s, "/mnt") {
		t.Error(s)
	}
	if got := bindRootAttention(nil); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestAnUnusableBackupRootNeedsAttention(t *testing.T) {
	items := backupRootAttention([]targets.UnusableRoot{{Root: "/mnt/b\x1b[2J", Reason: "the path cannot be resolved"}, {Root: "/mnt/c", Reason: "it is open"}})
	// One line for all: the panel keys a line by its code, and two equal keys break the page.
	if len(items) != 1 || !strings.Contains(items[0].Text, "/mnt/c (it is open)") || items[0].Code != "backup_root" || items[0].Severity != "warning" || items[0].Link != "/settings/backups/storage" ||
		!strings.Contains(items[0].Text, "/mnt/b") || strings.Contains(items[0].Text, "\x1b") || !strings.Contains(items[0].Text, "restart ServerDock") {
		t.Fatalf("%+v", items)
	}
	// A read token or an MCP client learns that it is so, not where or why.
	out := housekeeping.MaintenanceOut{Attention: append([]housekeeping.AttentionOut{{Code: "other", Text: "kept"}}, items...)}
	stripRemote(&out, actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Time{}))
	if out.Attention[1].Text != items[0].Text {
		t.Error("an administrator does not see the folder")
	}
	stripRemote(&out, actions.TokenActor("1", actions.RoleAdmin, actions.ScopeRead))
	if a := out.Attention; a[0].Text != "kept" || strings.Contains(a[1].Text, "/mnt") || strings.Contains(a[1].Text, "resolved") || !strings.Contains(a[1].Text, "Settings › Backups") {
		t.Errorf("%+v", a)
	}
	if got := backupRootAttention(nil); len(got) != 0 {
		t.Fatal(got)
	}
}

// A folder allowed in the dashboard never stops a start (plan 0049 D10): one that cannot be
// used is left out with its reason.
func TestAllowedFoldersNeverStopTheStart(t *testing.T) {
	// A backup root may not be in /tmp: its own directory below the home, as above.
	above := "/srv"
	if os.Geteuid() != 0 {
		var err error
		if above, err = os.UserHomeDir(); err != nil {
			t.Fatal(err)
		}
	}
	base, err := os.MkdirTemp(above, "sd-folders-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	if base, err = filepath.EvalSymlinks(base); err != nil {
		t.Fatal(err)
	}
	sock, _ := startFakeEngine(t, `[]`)
	docker := dockerapi.New(sock)
	defer docker.Close()
	good, more := filepath.Join(base, "good"), filepath.Join(base, "more")
	bound, gone := filepath.Join(base, "bound"), filepath.Join(base, "gone")
	for _, d := range []string{good, more, bound, filepath.Join(good, "in")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	binds, err := policy.NewBindRules(bindConfigFor([]string{bound}, t.TempDir(), sock, "", "", docker))
	if err != nil {
		t.Fatal(err)
	}
	cfg := serverConfig{Data: t.TempDir(), DockerSocket: sock, AllowedFolders: []string{gone, good, bound, more}}
	d, err := backupDirs(cfg, docker, binds)
	if err != nil {
		t.Fatal(err)
	}
	why := folderProblem(d)
	if !slices.Equal(d.Roots(), []string{good, more}) || why(good) != "" || why(gone) == "" || !strings.Contains(why(bound), "used otherwise") {
		t.Errorf("%v %+v", d.Roots(), d.Unusable)
	}
	if why(filepath.Join(base, "new")) == "" {
		t.Error("a folder allowed after the start is said to be used")
	}
	// One that a --backup-root holds is used through it, and one that holds a --backup-root is left out.
	cfg.BackupRoots, cfg.AllowedFolders = []string{good}, []string{filepath.Join(good, "in"), base}
	if d, err = backupDirs(cfg, docker, binds); err != nil || !slices.Equal(d.Roots(), []string{good}) || len(d.Unusable) != 1 {
		t.Errorf("%v %+v %v", d.Roots(), d.Unusable, err)
	}
}

// A folder with a backup target in it or below it is in use; a removed target's is not.
func TestFolderInUse(t *testing.T) {
	st := storetest.Open(t)
	for i, row := range []struct{ kind, settings, removed string }{
		{"local", `{"dir":"/srv/a/copies"}`, ""},
		{"local", `{"dir":"/mnt/disk"}`, ""},
		{"local", `{"dir":"/srv/gone"}`, "2026-01-01T00:00:00Z"},
		{"s3", `{"dir":"/srv/s3"}`, ""},
		{"local", `{}`, ""},
	} {
		if _, err := st.W.Exec(`INSERT INTO backup_targets (name, kind, settings_json, marker, place_since, removed_at, created_at, updated_at)
			VALUES (?, ?, ?, 'm', 't', NULLIF(?, ''), 't', 't')`, fmt.Sprint("t", i), row.kind, row.settings, row.removed); err != nil {
			t.Fatal(err)
		}
	}
	use := folderInUse(st)
	for folder, want := range map[string]bool{"/srv/a": true, "/mnt/disk": true, "/mnt/dis": false, "/srv/gone": false, "/srv/s3": false, "/srv/a/copies/deeper": false} {
		if got, err := use(context.Background(), folder); err != nil || got != want {
			t.Errorf("%s: %v %v", folder, got, err)
		}
	}
}
