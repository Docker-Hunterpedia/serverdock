package targets

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// ownedFS is the real tree with every directory owned by root and closed to others, as a
// backup root has to be and a temporary directory is not.
type ownedFS struct{}

func (ownedFS) EvalSymlinks(p string) (string, error) { return filepath.EvalSymlinks(p) }
func (ownedFS) Exists(p string) bool                  { _, err := os.Lstat(p); return err == nil }
func (ownedFS) Stat(p string) (policy.BindStat, error) {
	st, err := os.Stat(p)
	if err != nil {
		return policy.BindStat{}, err
	}
	return policy.BindStat{IsDir: st.IsDir(), Mode: fs.FileMode(0o750)}, nil
}

func TestWhichFoldersATargetMayBe(t *testing.T) {
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data, root, outside := filepath.Join(tmp, "data"), filepath.Join(tmp, "disk"), filepath.Join(tmp, "outside")
	for _, d := range []string{data, root, outside} {
		if err := os.Mkdir(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	rules, err := policy.NewBindRules(policy.BindConfig{Roots: []string{root}, Data: data, FS: ownedFS{}, DockerRootDir: func() string { return filepath.Join(tmp, "docker") }})
	if err != nil {
		t.Fatal(err)
	}
	d := Dirs{Data: data, Rules: rules}
	for _, ok := range []string{d.Default(), filepath.Join(root, "a/b")} {
		if err := d.Prepare(context.Background(), ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{root, outside, filepath.Join(tmp, "new"), data, filepath.Join(data, "keys"), root + "x", root + "/../outside", "relative"} {
		if err := d.Prepare(context.Background(), bad); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
	if _, err := os.Stat(filepath.Join(tmp, "new")); err == nil {
		t.Error("a folder was made outside the roots")
	}
	// A link put in the way afterwards is noticed before the next use.
	link := filepath.Join(root, "a")
	if err := os.RemoveAll(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if err := d.Check(filepath.Join(root, "a")); err == nil {
		t.Error("a link was accepted")
	}
	if err := d.Prepare(context.Background(), filepath.Join(root, "a/c")); err == nil {
		t.Error("a folder was made through a link")
	}
	if _, err := os.Stat(filepath.Join(outside, "c")); err == nil {
		t.Error("written through the link")
	}
	if err := os.RemoveAll(filepath.Join(data, "backups")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(data, "backups"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, d.Default()); err != nil {
		t.Fatal(err)
	}
	if err := d.Check(d.Default()); err == nil {
		t.Error("the default folder as a link was accepted")
	}
	if (Dirs{Data: data}).Prepare(context.Background(), root) == nil {
		t.Error("without --backup-root another folder was accepted")
	}
}
