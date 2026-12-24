package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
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
		err := d.Check(filepath.Join(root, "copies"))
		if err == nil || !strings.Contains(err.Error(), "restart ServerDock") || !strings.Contains(err.Error(), root) {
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
	// Contradictions still refuse the start, a missing root's too.
	for _, c := range []struct{ backup, bind []string }{
		{[]string{good, filepath.Join(good, "copies")}, nil},
		{[]string{filepath.Join(good, "away")}, []string{good}},
		{[]string{good}, []string{good}},
	} {
		cfg.BackupRoots = c.backup
		if _, err := backupDirs(cfg, docker, binds(c.bind...)); err == nil {
			t.Errorf("%v with bind roots %v was accepted", c.backup, c.bind)
		}
	}
}

func TestAnUnusableBackupRootNeedsAttention(t *testing.T) {
	items := backupRootAttention([]targets.UnusableRoot{{Root: "/mnt/b\x1b[2J", Reason: "the path cannot be resolved"}})
	if len(items) != 1 || items[0].Code != "backup_root" || items[0].Severity != "warning" || items[0].Link != "/settings/backups/storage" ||
		!strings.Contains(items[0].Text, "/mnt/b") || strings.Contains(items[0].Text, "\x1b") || !strings.Contains(items[0].Text, "restart ServerDock") {
		t.Fatalf("%+v", items)
	}
	if got := backupRootAttention(nil); len(got) != 0 {
		t.Fatal(got)
	}
}
