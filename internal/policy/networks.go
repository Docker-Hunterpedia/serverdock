package policy

import (
	"strconv"
	"strings"
)

// LabelProbe marks the helper of a connection test (plan 0053 D6): leftovers are removed by it.
const LabelProbe = "serverdock.probe"

// SharedNetworkProject is the serverdock.project label of a shared network.
const SharedNetworkProject = "shared"

// InternalDNSSafe reports whether an engine version keeps name lookups inside an internal
// network (CVE-2024-29018): 23.0.11 and later of 23, 25.0.5 and later of 25, or 26.0.0 and later.
func InternalDNSSafe(version string) bool {
	parts := strings.SplitN(version, ".", 3)
	if len(parts) < 3 {
		return false
	}
	patch, _, _ := strings.Cut(parts[2], "-")
	patch, _, _ = strings.Cut(patch, "+")
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	p, err3 := strconv.Atoi(patch)
	switch {
	case err1 != nil || err2 != nil || err3 != nil:
		return false
	case major >= 26:
		return true
	case major == 25:
		return minor > 0 || p >= 5
	case major == 23:
		return minor == 0 && p >= 11
	}
	return false
}
