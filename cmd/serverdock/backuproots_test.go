package main

import "testing"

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
