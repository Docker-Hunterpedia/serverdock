package checks

import (
	"context"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
)

// The doctor flags a missing, outdated or unloaded BuildKit profile (self-update does
// not refresh /etc/apparmor.d), and skips the check where the kernel has no restriction.
func TestDoctorChecksTheBuildKitAppArmorProfile(t *testing.T) {
	const sysctl = "1\n"
	loaded := build.AppArmorProfile + " (unconfined)\ndocker-default (enforce)\n"
	cases := []struct {
		name  string
		fs    func() *memFS
		state State
		fix   string
	}{
		{"no restriction knob", func() *memFS { return newMemFS() }, Skipped, ""},
		{"missing", func() *memFS { return newMemFS().file(build.UserNSRestrictSysctl, sysctl, 0o644, 0, 0) }, Warn, "sudo serverdock upgrade --reinstall"},
		{"outdated", func() *memFS {
			return newMemFS().file(build.UserNSRestrictSysctl, sysctl, 0o644, 0, 0).file(build.AppArmorProfilePath, "profile serverdock-buildkit flags=(unconfined) {}\n", 0o644, 0, 0)
		}, Warn, "sudo serverdock upgrade --reinstall"},
		{"current, not loaded", func() *memFS {
			return newMemFS().file(build.UserNSRestrictSysctl, sysctl, 0o644, 0, 0).file(build.AppArmorProfilePath, build.AppArmorProfileText, 0o644, 0, 0).file(apparmorLoaded, "docker-default (enforce)\n", 0o444, 0, 0)
		}, Warn, "sudo apparmor_parser -r " + build.AppArmorProfilePath},
		{"current and loaded", func() *memFS {
			return newMemFS().file(build.UserNSRestrictSysctl, sysctl, 0o644, 0, 0).file(build.AppArmorProfilePath, build.AppArmorProfileText, 0o644, 0, 0).file(apparmorLoaded, loaded, 0o444, 0, 0)
		}, Ok, ""},
		{"current, the list unreadable", func() *memFS {
			return newMemFS().file(build.UserNSRestrictSysctl, sysctl, 0o644, 0, 0).file(build.AppArmorProfilePath, build.AppArmorProfileText, 0o644, 0, 0)
		}, Ok, ""},
	}
	for _, c := range cases {
		r := &runner{ctx: context.Background(), env: Env{FS: c.fs()}}
		got := r.checkBuildKitProfile()
		if len(got) != 1 || got[0].State != c.state || got[0].Fix != c.fix || !strings.Contains(got[0].Title, "AppArmor") {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
}
