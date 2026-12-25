package policy

import (
	"os"
	"path/filepath"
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
