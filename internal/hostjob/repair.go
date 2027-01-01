package hostjob

import "github.com/Docker-Hunterpedia/serverdock/internal/checks"

// Check and repair (plan 0049 D12): what root compares with the signed release, and what it
// answers the check with. Root decides; the panel only shows.

// The parts of an install that a repair compares and puts back.
const (
	PartProgram      = "program"
	PartManifest     = "release-file"
	PartWrapper      = "wrapper"
	PartUnit         = "unit"
	PartAutostart    = "autostart"
	PartKeys         = "keys"
	PartFloor        = "floor"
	PartButtonUnits  = "button-units"
	PartUpdateUnits  = "update-units"
	PartShellUnits   = "terminal-units"
	PartBuildProfile = "build-profile"
	// PartPackages is what repair.packages found: not a part of ServerDock.
	PartPackages = "packages"
)

// Part is one part of an install, named for people.
type Part struct {
	ID   string `json:"id"`
	Text string `json:"text" doc:"what it is, with its place on the server"`
}

var parts = []Part{
	{PartProgram, "ServerDock's program (/var/lib/serverdock/bin/serverdock)"},
	{PartManifest, "the signed list of the release (/var/lib/serverdock/bin)"},
	{PartWrapper, "the command /usr/local/bin/serverdock"},
	{PartUnit, "the service file /etc/systemd/system/serverdock.service"},
	{PartAutostart, "starting ServerDock with the server (serverdock.service is not enabled)"},
	{PartKeys, "the release keys (/etc/serverdock/keys)"},
	{PartFloor, "the lowest version allowed (/etc/serverdock/floor)"},
	{PartButtonUnits, "the units of the server buttons (/etc/systemd/system/serverdock-host-read*, serverdock-host-job*)"},
	{PartUpdateUnits, "the units of server updates (/etc/systemd/system/serverdock-host-update-*)"},
	{PartShellUnits, "the units of the terminal (/etc/systemd/system/serverdock-host-shell*)"},
	{PartBuildProfile, "the AppArmor profile for builds (/etc/apparmor.d)"},
	{PartPackages, "the server's unfinished packages"},
}

// ValidPart says id is one of the parts.
func ValidPart(id string) bool { return PartText(id) != "" }

// PartText is the name of a part for people, or "".
func PartText(id string) string {
	for _, p := range parts {
		if p.ID == id {
			return p.Text
		}
	}
	return ""
}

func namedParts(ids []string) []Part {
	out := []Part{}
	for _, id := range ids {
		if ValidPart(id) {
			out = append(out, Part{id, PartText(id)})
		}
	}
	return out
}

// Blocking says a part that ServerDock did not write stops the whole repair: without it
// the install cannot be put back. The other units are left alone and the rest is repaired.
func Blocking(id string) bool {
	switch id {
	case PartProgram, PartWrapper, PartUnit, PartFloor:
		return true
	}
	return false
}

// afterUpdate says a part that an update from the dashboard cannot write: it differs after
// an update that changed it, and a repair brings it up to date.
func afterUpdate(id string) bool {
	switch id {
	case PartWrapper, PartUnit, PartKeys, PartFloor, PartButtonUnits, PartUpdateUnits, PartShellUnits, PartBuildProfile:
		return true
	}
	return false
}

// The states of the server's packages.
const (
	PackagesFine        = "ok"
	PackagesInterrupted = "interrupted"
	// PackagesBroken: a package has to be installed again; `dpkg --configure -a` cannot help.
	PackagesBroken  = "broken"
	PackagesBusy    = "busy"
	PackagesUnknown = "unknown"
)

// RootCheck is the answer of the read "check.run": `doctor` as root without the parts that
// read ServerDock's data, and what a repair would act on.
type RootCheck struct {
	Results []checks.Result `json:"results"`
	// Compared: the installed files could be held against the signed release.
	Compared bool     `json:"compared"`
	Differs  []string `json:"differs"`
	Foreign  []string `json:"foreign"`
	Packages string   `json:"packages"`
	// DockerStopped: docker.service is there and not running.
	DockerStopped bool `json:"docker_stopped"`
}
