package checks

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Settings of the unit that are not plain strings: durations, the syscall filter and the
// groups. Their value formats in `systemctl show` are written here from systemd's
// documented format (systemctl show prints a time span such as "2min", "1min 30s" or
// "5s"; SystemCallFilter prints a leading "~" for a deny list).
//
// TODO(needs-maintainer): none of these formats has been seen on a real host yet. A real
// `systemctl show serverdock` dump from the next spike host must replace
// testdata/systemctl-show-unverified.txt, and the parsers below must be checked against it.

type wantedTime struct {
	prop string
	want time.Duration
}

// unitWantedTimes are the unit's time settings (plan 0009's unit).
func unitWantedTimes() []wantedTime {
	return []wantedTime{
		{"TimeoutStartUSec", 120 * time.Second},
		{"TimeoutStopUSec", 60 * time.Second},
		{"RestartUSec", 5 * time.Second},
		{"StartLimitIntervalUSec", 10 * time.Minute},
	}
}

// unitExtraProps are asked for besides unitWanted: they are compared by their own rule.
func unitExtraProps() []string {
	props := []string{"SupplementaryGroups", "SystemCallFilter"}
	for _, w := range unitWantedTimes() {
		props = append(props, w.prop)
	}
	return props
}

const timeInfinity = time.Duration(1<<63 - 1)

// parseTimespan reads what systemctl show prints for a *USec property: "infinity", a
// plain number of microseconds, or units ("1min 30s", "2min", "100ms", "5s").
func parseTimespan(s string) (time.Duration, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	if s == "infinity" {
		return timeInfinity, true
	}
	if n, err := strconv.ParseUint(s, 10, 63); err == nil {
		if n > uint64(timeInfinity/time.Microsecond) {
			return timeInfinity, true
		}
		return time.Duration(n) * time.Microsecond, true
	}
	units := map[string]time.Duration{
		"us": time.Microsecond, "usec": time.Microsecond, "ms": time.Millisecond, "msec": time.Millisecond,
		"s": time.Second, "sec": time.Second, "second": time.Second, "seconds": time.Second,
		"min": time.Minute, "minute": time.Minute, "minutes": time.Minute,
		"h": time.Hour, "hr": time.Hour, "hour": time.Hour, "hours": time.Hour,
		"d": 24 * time.Hour, "day": 24 * time.Hour, "days": 24 * time.Hour,
		"w": 7 * 24 * time.Hour, "week": 7 * 24 * time.Hour, "weeks": 7 * 24 * time.Hour,
	}
	var total time.Duration
	for _, part := range strings.Fields(s) {
		i := 0
		for i < len(part) && (part[i] >= '0' && part[i] <= '9' || part[i] == '.') {
			i++
		}
		if i == 0 || i == len(part) {
			return 0, false
		}
		n, err := strconv.ParseFloat(part[:i], 64)
		u, ok := units[part[i:]]
		if err != nil || !ok || n < 0 || n > 1e9 {
			return 0, false
		}
		total += time.Duration(n * float64(u))
	}
	return total, true
}

func showTimespan(d time.Duration) string {
	if d == timeInfinity {
		return "infinity"
	}
	return d.String()
}

// syscallFilterProblem judges the SystemCallFilter= value: it must be an allow list. An
// empty value means no filter; a leading "~" means a deny list, which allows everything
// not named.
func syscallFilterProblem(v string) string {
	v = strings.TrimSpace(v)
	switch {
	case v == "":
		return "SystemCallFilter is empty: there is no system call filter, ServerDock's unit sets an allow list (@system-service)"
	case strings.HasPrefix(v, "~"):
		return "SystemCallFilter is a deny list: ServerDock's unit sets an allow list (@system-service), which allows only what it names"
	}
	return ""
}

// bannedGroup are groups that must never be put in the unit's SupplementaryGroups=,
// whatever the socket says: each grants far more than Docker access.
func bannedGroup(name string) bool {
	switch name {
	case "root", "sudo", "wheel", "adm", "disk", "shadow":
		return true
	}
	return false
}

// unitGroupsProblem compares the unit's effective SupplementaryGroups= with the Docker
// socket's group: it must name exactly that group, and nothing banned. "" is no problem
// (or nothing to compare).
func unitGroupsProblem(groups string, present bool, socketGroup string) string {
	if !present {
		return ""
	}
	names := strings.Fields(groups)
	for _, n := range names {
		if bannedGroup(n) {
			return "The service's SupplementaryGroups includes " + clean(n, 40) + ", which grants far more than Docker access."
		}
	}
	switch {
	case len(names) > 1:
		shown := make([]string, len(names))
		for i, n := range names {
			shown[i] = clean(n, 40)
		}
		return fmt.Sprintf("The service's SupplementaryGroups lists %d groups (%s). It must list only the Docker socket's group.", len(names), strings.Join(shown, ", "))
	case socketGroup == "":
		return ""
	case len(names) == 0:
		return "The service's SupplementaryGroups lists no group, so it cannot reach Docker; the Docker socket's group is " + clean(socketGroup, 40) + "."
	case names[0] != socketGroup:
		return "The service's SupplementaryGroups is " + clean(names[0], 40) + ", but the Docker socket's group is " + clean(socketGroup, 40) + "."
	}
	return ""
}
