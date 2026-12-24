package policy

import (
	"strings"
	"testing"
)

// A root that cannot be used now is left out, with its reason, and refuses every source in it;
// the others work as before. Without LeaveOut (the backup roots' rules) it fails as it did.
func TestABindRootThatCannotBeUsedIsLeftOut(t *testing.T) {
	f := host()
	f.dir("/srv/empty", 0o755, 0, 0) // the mount point of a disk that is away
	f.dir("/srv/empty/app", 0o750, selfUID, selfGID)
	roots := []string{"/srv/gone", "/srv/bind", "/srv/empty"}
	if _, err := NewBindRules(cfgFor(f, roots...)); err == nil {
		t.Fatal("accepted without LeaveOut")
	}
	cfg := cfgFor(f, roots...)
	cfg.LeaveOut = true
	r, err := NewBindRules(cfg)
	if err != nil || !r.On() || strings.Join(r.Roots(), " ") != "/srv/bind" || strings.Join(r.AllRoots(), " ") != "/srv/bind /srv/gone /srv/empty" {
		t.Fatalf("%+v %v", r, err)
	}
	if u := r.Unusable(); len(u) != 2 || !strings.Contains(u[0].Reason, "cannot be resolved") || !strings.Contains(u[1].Reason, "permission bits") {
		t.Fatalf("%+v", u)
	}
	if got, err := r.ResolveMany([]string{"/srv/bind/app"}); err != nil || got[0] != "/srv/bind/app" {
		t.Errorf("a source in a good root: %v %v", got, err)
	}
	refused := func(src string) {
		t.Helper()
		_, many := r.ResolveMany([]string{src})
		_, one := r.Resolve(src)
		for _, err := range []error{many, one, r.CheckSource(src), r.Checker()(src)} {
			if err == nil || !strings.Contains(err.Error(), "restart ServerDock") {
				t.Errorf("%s: %v", src, err)
			}
		}
	}
	refused("/srv/gone/app")
	refused("/srv/empty/app")
	// The disk comes back, or the folder is repaired, while ServerDock runs: nothing changes
	// before the next start.
	f.dir("/srv/gone", 0o750, selfUID, selfGID)
	f.dir("/srv/gone/app", 0o750, selfUID, selfGID)
	f.dir("/srv/empty", 0o750, selfUID, selfGID)
	refused("/srv/gone/app")
	refused("/srv/empty/app")

	// Only one root, and it is away: still "on", so that the message is about the disk.
	f = host()
	cfg = cfgFor(f, "/srv/gone")
	cfg.LeaveOut = true
	if r, err = NewBindRules(cfg); err != nil || !r.On() || len(r.Roots()) != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	refused("/srv/gone/app")
	if err := r.CheckSource("/srv/bind/app"); err == nil {
		t.Error("a source outside every root was accepted")
	}
}

// Contradictions are mistakes in the options, not a missing disk: they refuse the start.
func TestLeaveOutStillRefusesContradictions(t *testing.T) {
	f := host()
	for name, roots := range map[string][]string{
		"in a good root":         {"/srv/bind", "/srv/bind/away"},
		"around a good root":     {"/srv/bind/away", "/srv/bind"},
		"both missing":           {"/mnt/a", "/mnt/a/b"},
		"a missing denied path":  {"/etc/away"},
		"the data directory":     {"/var/lib/serverdock"},
		"above a denied path":    {"/var/lib"},
		"not a clean path":       {"/srv/../srv/x"},
		"in Docker's socket dir": {"/run/away"},
	} {
		cfg := cfgFor(f, roots...)
		cfg.LeaveOut = true
		if r, err := NewBindRules(cfg); err == nil {
			t.Errorf("%s: accepted, %+v", name, r)
		}
	}
	cfg := cfgFor(f, "/srv/gone")
	cfg.LeaveOut, cfg.InContainer = true, true
	if _, err := NewBindRules(cfg); err == nil {
		t.Error("accepted in a container")
	}
}
