package policy

import (
	"strings"
	"testing"
)

// Nested bind roots are refused at start, naming both; two spellings of one real
// path are one root.
func TestNestedBindRootsAreRefused(t *testing.T) {
	f := host()
	f.dir("/srv/bind/inner", 0o750, selfUID, selfGID)
	f.dir("/srv/other", 0o750, selfUID, selfGID)
	f.link("/srv/alias", "/srv/bind")
	for name, roots := range map[string][]string{
		"inner after outer": {"/srv/bind", "/srv/bind/inner"},
		"outer after inner": {"/srv/bind/inner", "/srv/bind"},
	} {
		_, err := NewBindRules(cfgFor(f, roots...))
		if err == nil || !strings.Contains(err.Error(), "/srv/bind") || !strings.Contains(err.Error(), "/srv/bind/inner") || !strings.Contains(err.Error(), "nested") {
			t.Errorf("%s: %v", name, err)
		}
	}
	r, err := NewBindRules(cfgFor(f, "/srv/bind", "/srv/other"))
	if err != nil || len(r.Roots()) != 2 {
		t.Fatalf("two sibling roots: %v %v", r, err)
	}
	r, err = NewBindRules(cfgFor(f, "/srv/bind", "/srv/alias"))
	if err != nil || len(r.Roots()) != 1 {
		t.Fatalf("one root spelled twice: %v %v", r, err)
	}
}

// One Docker /info read per create or save, however many sources are judged.
func TestCheckerAndResolveManyReadDockerRootOnce(t *testing.T) {
	f := host()
	f.dir("/srv/bind/a", 0o750, selfUID, selfGID).dir("/srv/bind/b", 0o750, selfUID, selfGID).dir("/srv/bind/c", 0o750, selfUID, selfGID)
	reads := 0
	cfg := cfgFor(f, "/srv/bind")
	cfg.DockerRootDir = func() string { reads++; return "/var/lib/docker" }
	r, err := NewBindRules(cfg)
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.ResolveMany([]string{"/srv/bind/a", "/srv/bind/b", "/srv/bind/c"})
	if err != nil || len(got) != 3 || got[1] != "/srv/bind/b" {
		t.Fatalf("ResolveMany: %v %v", got, err)
	}
	if reads != 1 {
		t.Errorf("ResolveMany read Docker's root %d times", reads)
	}
	reads = 0
	check := r.Checker()
	for _, s := range []string{"/srv/bind/a", "/srv/bind/b", "/srv/bind/c"} {
		if err := check(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	if reads != 1 {
		t.Errorf("Checker read Docker's root %d times", reads)
	}
	// CheckSource alone still reads it on each call (the old behaviour).
	reads = 0
	_ = r.CheckSource("/srv/bind/a")
	_ = r.CheckSource("/srv/bind/b")
	if reads != 2 {
		t.Errorf("CheckSource reads: %d", reads)
	}
	// The first refusal wins, and an unknown Docker root refuses every source.
	if _, err := r.ResolveMany([]string{"/srv/bind/a", "/srv/missing"}); err == nil {
		t.Error("a missing source was accepted")
	}
	cfg.DockerRootDir = func() string { return "" }
	r2, _ := NewBindRules(cfg)
	if _, err := r2.ResolveMany([]string{"/srv/bind/a"}); err == nil {
		t.Error("accepted while Docker's root is unknown")
	}
}

func TestNormaliseResolvesWhatExistsAndCleansWhatDoesNot(t *testing.T) {
	f := host()
	f.link("/srv/bind/link", "/srv/bind/app")
	r, err := NewBindRules(cfgFor(f, "/srv/bind"))
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Normalise("/srv/bind/link"); got != "/srv/bind/app" {
		t.Errorf("a link: %q", got)
	}
	if got := r.Normalise("/srv/gone/x"); got != "/srv/gone/x" {
		t.Errorf("a missing path: %q", got)
	}
}

const mountinfoSample = `22 28 0:21 / /sys rw,nosuid,nodev,noexec,relatime shared:7 - sysfs sysfs rw
28 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw
41 28 8:2 / /srv rw,nosuid,nodev,relatime shared:20 - ext4 /dev/sda2 rw
42 41 8:3 / /srv/data rw,nosuid,relatime shared:21 - ext4 /dev/sda3 rw
43 28 8:4 / /mnt/with\040space rw,nodev,relatime - ext4 /dev/sda4 rw
`

func TestMountOfFindsTheLongestMountAndItsOptions(t *testing.T) {
	for _, c := range []struct {
		path           string
		point          string
		noSuid, noDev  bool
		wantErrContain string
	}{
		{"/srv/bind", "/srv", true, true, ""},
		{"/srv/data/x", "/srv/data", true, false, ""},
		{"/srv", "/srv", true, true, ""},
		{"/home/u", "/", false, false, ""},
		{"/mnt/with space/x", "/mnt/with space", false, true, ""},
		{"/srvx", "/", false, false, ""}, // a prefix of the name is not a parent directory
	} {
		got, err := MountOf(strings.NewReader(mountinfoSample), c.path)
		if err != nil || got.MountPoint != c.point || got.NoSuid != c.noSuid || got.NoDev != c.noDev {
			t.Errorf("%s: %+v %v", c.path, got, err)
		}
	}
	if _, err := MountOf(strings.NewReader("garbage\n"), "/srv"); err == nil {
		t.Error("an unusable mount table gave an answer")
	}
}

func TestGroupMembersListsSupplementaryMembersOnly(t *testing.T) {
	g := "root:x:0:\nserverdock:x:1000:alice, bob\nstaff:x:50:carol\nempty:x:60:\n"
	if m := GroupMembers(strings.NewReader(g), 1000); len(m) != 2 || m[0] != "alice" || m[1] != "bob" {
		t.Errorf("group 1000: %v", m)
	}
	if m := GroupMembers(strings.NewReader(g), 60); m != nil {
		t.Errorf("an empty group: %v", m)
	}
	if m := GroupMembers(strings.NewReader(g), 999); m != nil {
		t.Errorf("no such group: %v", m)
	}
	if m := GroupMembers(strings.NewReader("bad line\n"), 0); m != nil {
		t.Errorf("a bad table: %v", m)
	}
}

// A socket path that is a link: the directory of the REAL socket is denied too, so a
// root cannot be the directory the link points into.
func TestBindRootRefusesTheRealDirectoryOfALinkedSocket(t *testing.T) {
	f := host()
	f.dir("/srv/bind/sockdir", 0o750, selfUID, selfGID)
	f.files["/srv/bind/sockdir/docker.sock"] = true
	f.link("/run/docker.sock", "/srv/bind/sockdir/docker.sock")
	f.dir("/srv/bind/other", 0o750, selfUID, selfGID)
	cfg := cfgFor(f, "/srv/bind/sockdir")
	cfg.DockerSocket = "/var/run/docker.sock"
	if _, err := NewBindRules(cfg); err == nil {
		t.Error("the directory the Docker socket link points into was accepted as a root")
	}
	// A root next to it is fine (the denied set holds only the socket's own directories).
	cfg.Roots = []string{"/srv/bind/other"}
	r, err := NewBindRules(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.CheckSource("/srv/bind/other/x"); err == nil {
		t.Log("(the source does not exist in the fake host; only the root's acceptance matters here)")
	}
}
