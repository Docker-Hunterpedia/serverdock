package policy

import (
	"errors"
	"strconv"
	"strings"
)

// MaxObjectID is the largest id the id labels hold (^[1-9][0-9]{0,17}$).
const MaxObjectID = 999999999999999999

// ValidObjectID reports whether n can be a project or service id label.
func ValidObjectID(n int64) bool { return n >= 1 && n <= MaxObjectID }

// AppNetworkName is the app network's name for an install id (32 lowercase hex
// characters, of which the first 8 are used): serverdock-<id8>.
func AppNetworkName(instance string) string { return "serverdock-" + instance[:8] }

// ProjectNetworkName is the name of a project's network: serverdock-<install
// id[:8]>-p<project id>.
func ProjectNetworkName(instance string, project int64) string {
	return AppNetworkName(instance) + "-p" + strconv.FormatInt(project, 10)
}

// ParseProjectNetworkName returns N for a name that is exactly
// ProjectNetworkName(instance, N) with N a canonical positive id.
func ParseProjectNetworkName(instance, name string) (int64, bool) {
	rest, ok := strings.CutPrefix(name, AppNetworkName(instance)+"-p")
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(rest, 10, 64)
	if err != nil || !ValidObjectID(n) || strconv.FormatInt(n, 10) != rest {
		return 0, false
	}
	return n, true
}

// OwnNetworkName is the name of an own or shared network (plan 0053): serverdock-<install
// id[:8]>-n<network id>.
func OwnNetworkName(instance string, id int64) string {
	return AppNetworkName(instance) + "-n" + strconv.FormatInt(id, 10)
}

// ParseOwnNetworkName returns N for a name that is exactly OwnNetworkName(instance, N).
func ParseOwnNetworkName(instance, name string) (int64, bool) {
	rest, ok := strings.CutPrefix(name, AppNetworkName(instance)+"-n")
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(rest, 10, 64)
	if err != nil || !ValidObjectID(n) || strconv.FormatInt(n, 10) != rest {
		return 0, false
	}
	return n, true
}

// OffNetworkName is the name of the bridge a service without internet is on instead of the
// app network: serverdock-<install id[:8]>-off.
func OffNetworkName(instance string) string { return AppNetworkName(instance) + "-off" }

// SharedAlias is the only name a service has in a shared network. It is never the bare
// service name, and never one that could be somebody's on the internet (ADR 0056 point 3).
func SharedAlias(service, project string) string { return service + "." + project + ".internal" }

// ValidSharedAlias reports whether a is a SharedAlias of two valid names that is not a cloud
// metadata host name.
func ValidSharedAlias(a string) bool {
	rest, ok := strings.CutSuffix(a, ".internal")
	if !ok || metadataNames[a] {
		return false
	}
	service, project, ok := strings.Cut(rest, ".")
	return ok && ValidateName(service) == nil && ValidateName(project) == nil
}

// VolumePrefix is what every Docker volume name of a service starts with:
// sd-<install id[:8]>-s<service id>-.
func VolumePrefix(instance string, service int64) string {
	return "sd-" + instance[:8] + "-s" + strconv.FormatInt(service, 10) + "-"
}

// VolumeDockerName is the Docker name of a service's named volume: VolumePrefix
// followed by the short name.
func VolumeDockerName(instance string, service int64, short string) string {
	return VolumePrefix(instance, service) + short
}

// CheckVolumeDockerName requires name to be exactly VolumeDockerName(instance,
// service, x) for a short name x that passes ValidateVolumeName: a volume name
// can only name a volume of the service it is given with.
func CheckVolumeDockerName(instance string, service int64, name string) error {
	if !ValidObjectID(service) {
		return errors.New("the service must be a positive id")
	}
	short, ok := strings.CutPrefix(name, VolumePrefix(instance, service))
	if !ok || ValidateVolumeName(short) != nil {
		return errors.New("the volume name must be sd-<install>-s<service>-<name> for this service")
	}
	return nil
}

// CheckDataVolumeName is CheckVolumeDockerName that also accepts the hidden part a restore or
// an upgrade puts after the name: "...-<name>.<8 hex>" (plan 0042). The dot is refused in every
// user and Compose name, so no name a person chooses has this shape.
func CheckDataVolumeName(instance string, service int64, name string) error {
	if base, part, ok := strings.Cut(name, "."); ok {
		if !ValidVolumePart(part) || part == "" {
			return errors.New("a volume part is eight lowercase hex characters")
		}
		name = base
	}
	return CheckVolumeDockerName(instance, service, name)
}

// ValidVolumePart reports whether part is "" (the first volume of a name) or eight lowercase
// hex characters (service_volumes.part).
func ValidVolumePart(part string) bool {
	if part == "" {
		return true
	}
	if len(part) != 8 {
		return false
	}
	for _, c := range part {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
