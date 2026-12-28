package checks

import (
	"slices"
	"strings"
	"testing"
)

func TestReadHostFolders(t *testing.T) {
	m := newMemFS()
	if got, err := ReadHostFolders(m, 0); err != nil || len(got) != 0 {
		t.Errorf("no list: %v %v", got, err)
	}
	m.file(HostFoldersPath, "# c\n\n/srv/b\n/mnt/a\n/srv/b\n", 0o644, 0, 0)
	if got, err := ReadHostFolders(m, 0); err != nil || !slices.Equal(got, []string{"/srv/b", "/mnt/a"}) {
		t.Errorf("%v %v", got, err)
	}
	many := ""
	for i := range MaxFolders + 1 {
		many += "/srv/" + strings.Repeat("a", i+1) + "\n"
	}
	for name, set := range map[string]func(){
		"another owner":  func() { m.file(HostFoldersPath, "/srv/b\n", 0o644, 1000, 0) },
		"others write":   func() { m.file(HostFoldersPath, "/srv/b\n", 0o666, 0, 0) },
		"a link":         func() { m.link(HostFoldersPath, "/srv/x") },
		"another folder": func() { m.file(HostFoldersPath, "/srv/b\n/etc\n", 0o644, 0, 0) },
		"spaces":         func() { m.file(HostFoldersPath, "/srv/b /etc\n", 0o644, 0, 0) },
		"too many":       func() { m.file(HostFoldersPath, many, 0o644, 0, 0) },
	} {
		set()
		if got, err := ReadHostFolders(m, 0); err == nil || len(got) != 0 {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
}

func TestFlagValues(t *testing.T) {
	env := []byte("SERVERDOCK_FLAGS=--bind-root /a -bind-root=/b --backup-root=/c bind-root /d ---bind-root /e --bind-root\n")
	if got := FlagValues(env, "bind-root"); !slices.Equal(got, []string{"/a", "/b"}) {
		t.Errorf("%v", got)
	}
	if got := FlagValues(env, "backup-root"); !slices.Equal(got, []string{"/c"}) {
		t.Errorf("%v", got)
	}
}

// The folders root allowed are no weakening of the unit; any other path still is.
func TestDoctorAllowedFolders(t *testing.T) {
	for value, want := range map[string]State{
		"/var/lib/serverdock -/srv/b":          Ok,
		"/var/lib/serverdock -/srv/b -/mnt/no": Warn,
		"/var/lib/serverdock /etc":             Warn,
		"-/srv/b":                              Warn,
	} {
		env, m, rn := doctorEnv()
		m.file(HostFoldersPath, "/srv/b\n", 0o644, 0, 0)
		rn.out = map[string]string{"systemctl show": showOutput(map[string]string{"ReadWritePaths": value})}
		expectState(t, runOK(t, env), IDUnit, want)
	}
}
