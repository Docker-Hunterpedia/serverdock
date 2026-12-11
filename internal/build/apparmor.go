package build

import (
	_ "embed"
	"os"
	"strings"
)

// AppArmorProfile is the AppArmor profile the BuildKit container runs under where the
// kernel restricts unprivileged user namespaces (Ubuntu 23.10 and later). There,
// apparmor=unconfined is not enough: the restriction applies to unconfined processes,
// and rootlesskit fails with "fork/exec /proc/self/exe: permission denied". The profile
// is unconfined plus the `userns` permission (apparmor/serverdock-buildkit); `serverdock
// install` writes it to AppArmorProfilePath and loads it.
const (
	AppArmorProfile     = "serverdock-buildkit"
	AppArmorProfilePath = "/etc/apparmor.d/serverdock-buildkit"
	// UserNSRestrictSysctl is 1 when unprivileged user namespaces are restricted.
	UserNSRestrictSysctl = "/proc/sys/kernel/apparmor_restrict_unprivileged_userns"
)

// AppArmorProfileText is the profile's source.
//
//go:embed apparmor/serverdock-buildkit
var AppArmorProfileText string

// userNSRestricted reports whether the kernel restricts unprivileged user namespaces
// (the sysctl is world-readable; a missing file means no such restriction).
func userNSRestricted() bool {
	b, err := os.ReadFile(UserNSRestrictSysctl)
	return err == nil && strings.TrimSpace(string(b)) == "1"
}

// apparmorOpt is the BuildKit container's AppArmor security option.
func apparmorOpt(restricted bool) string {
	if restricted {
		return "apparmor=" + AppArmorProfile
	}
	return "apparmor=unconfined"
}
