package checks

import (
	"bytes"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
)

// IDBuildKitProfile is the doctor's check of the BuildKit container's AppArmor profile
// (internal/build/apparmor.go). Only `serverdock install` and `upgrade` write it, so a
// self-update that ships a changed profile leaves the old one in place: this check is
// how the operator learns that a reinstall is needed.
const IDBuildKitProfile = "buildkit-apparmor"

const apparmorLoaded = "/sys/kernel/security/apparmor/profiles"

func (r *runner) checkBuildKitProfile() []Result {
	res := Result{ID: IDBuildKitProfile, Title: "BuildKit AppArmor profile"}
	fsys := r.env.fs()
	if _, err := fsys.Lstat(build.UserNSRestrictSysctl); err != nil {
		res.State, res.Detail = Skipped, "This kernel cannot restrict user namespaces, so builds from Git need no AppArmor profile."
		return []Result{res}
	}
	const fix = "sudo serverdock upgrade --reinstall"
	b, err := fsys.ReadFile(build.AppArmorProfilePath, 64<<10)
	switch {
	case err != nil && isNotExist(err):
		res.State, res.Fix = Warn, fix
		res.Detail = build.AppArmorProfilePath + " is missing. Where the kernel restricts user namespaces (Ubuntu 23.10 and later), builds from Git cannot start without it."
		return []Result{res}
	case err != nil:
		res.State, res.Detail = Unknown, "Could not read "+build.AppArmorProfilePath+"."
		return []Result{res}
	case !bytes.Equal(b, []byte(build.AppArmorProfileText)):
		res.State, res.Fix = Warn, fix
		res.Detail = build.AppArmorProfilePath + " is not the profile this version of ServerDock ships (a self-update does not refresh it)."
		return []Result{res}
	}
	// Loaded? The list is readable by root only; when it cannot be read, that part is not judged.
	if loaded, err := fsys.ReadFile(apparmorLoaded, 4<<20); err == nil && !profileListed(string(loaded), build.AppArmorProfile) {
		res.State, res.Fix = Warn, "sudo apparmor_parser -r "+build.AppArmorProfilePath
		res.Detail = build.AppArmorProfilePath + " is current but not loaded, so Docker cannot use it for builds."
		return []Result{res}
	}
	res.State, res.Detail = Ok, build.AppArmorProfilePath+" is current."
	return []Result{res}
}

// profileListed reports whether the kernel's profile list ("name (mode)" per line) has name.
func profileListed(list, name string) bool {
	for _, l := range strings.Split(list, "\n") {
		if n, _, _ := strings.Cut(l, " ("); n == name {
			return true
		}
	}
	return false
}
