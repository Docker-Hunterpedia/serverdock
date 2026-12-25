package policy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Outside judges a path an adoption reads (plan 0044, D): no bind root is needed, and the
// denied set holds directly, through a link, above and below.
func TestOutside(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"data/db", "docker/volumes", "run", "app/files"} {
		if err := os.MkdirAll(filepath.Join(dir, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := func(to, name string) string {
		p := filepath.Join(dir, name)
		if err := os.Symlink(to, p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	root := "docker"
	rules, err := NewBindRules(BindConfig{Data: filepath.Join(dir, "data"), DockerSocket: filepath.Join(dir, "run", "docker.sock"),
		DockerRootDir: func() string {
			if root == "" {
				return ""
			}
			return filepath.Join(dir, root)
		}})
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, "app/files")
	for _, p := range []string{want, link(want, "to-app")} {
		if real, err := rules.Outside(p); err != nil || real != want {
			t.Errorf("%s: %q %v", p, real, err)
		}
	}
	denied := []string{dir, "/", "/etc", "/etc/hostname", "/root", "/var", "/proc/1", "/run/docker.sock",
		filepath.Join(dir, "data"), filepath.Join(dir, "data/db"), filepath.Join(dir, "docker"), filepath.Join(dir, "docker/volumes"),
		filepath.Join(dir, "run"), link(filepath.Join(dir, "data"), "to-data"), link("/etc", "to-etc"), filepath.Join(dir, "missing"), "relative"}
	for _, p := range denied {
		if real, err := rules.Outside(p); err == nil {
			t.Errorf("%s was taken (%s)", p, real)
		}
	}
	// In a container the paths seen are not the host's: a plain folder here can be a link there.
	inside, err := NewBindRules(BindConfig{InContainer: true, DockerRootDir: func() string { return filepath.Join(dir, "docker") }})
	if err != nil {
		t.Fatal(err)
	}
	if real, err := inside.Outside(want); err == nil {
		t.Errorf("judged in a container: %s", real)
	}
	root = ""
	if _, err := rules.Outside(want); err == nil {
		t.Error("judged without knowing Docker's data directory")
	}
}

// D3-5: what Docker will follow again may not lie below a folder every user can write into.
// A fake file system: a test's own folders are below /tmp, which is one.
func TestCopyableRefusesAParentAnyoneWrites(t *testing.T) {
	f := &fakeFS{dirs: map[string]BindStat{}, files: map[string]bool{}}
	for _, p := range []string{"/", "/srv", "/srv/app", "/srv/app/data", "/srv/drop", "/srv/drop/app", "/srv/drop/app/data"} {
		f.dirs[p] = BindStat{IsDir: true, Mode: 0o755}
	}
	f.dirs["/srv/drop"] = BindStat{IsDir: true, Mode: 0o777}
	f.dirs["/srv/app/data"] = BindStat{IsDir: true, Mode: 0o777} // the folder itself may be
	rules, err := NewBindRules(BindConfig{FS: f, DockerRootDir: func() string { return "/var/lib/docker" }})
	if err != nil {
		t.Fatal(err)
	}
	if real, err := rules.Copyable("/srv/app/data"); err != nil || real != "/srv/app/data" {
		t.Errorf("%q %v", real, err)
	}
	if _, err := rules.Copyable("/srv/drop/app/data"); err == nil || !strings.Contains(err.Error(), "/srv/drop is writable by every user") {
		t.Errorf("below a world-writable folder: %v", err)
	}
}
