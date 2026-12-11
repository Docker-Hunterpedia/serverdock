package checks

import (
	"math"
	"strconv"
	"strings"
)

// Parsers for the small /proc and /sys files system.host reads (plan 0017 D1). Each caps
// its input, never panics and reports ok=false for anything it cannot read, so the caller
// leaves the field out instead of showing 0.

const maxProcSmall = 4 << 10

func capSmall(b []byte) string {
	if len(b) > maxProcSmall {
		b = b[:maxProcSmall]
	}
	return string(b)
}

// OSName picks the display name from a parsed os-release: PRETTY_NAME, else NAME.
func (r OSRelease) OSName() string {
	if r.Pretty != "" {
		return r.Pretty
	}
	return r.Name
}

// ParseLoadavg reads the first three fields of /proc/loadavg. Exactly three finite
// numbers, each at least 0, or ok is false.
func ParseLoadavg(b []byte) (avg [3]float64, ok bool) {
	f := strings.Fields(capSmall(b))
	if len(f) < 3 {
		return avg, false
	}
	for i := 0; i < 3; i++ {
		v, err := strconv.ParseFloat(f[i], 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return [3]float64{}, false
		}
		avg[i] = v
	}
	return avg, true
}

// ParseUptime reads the first field of /proc/uptime, in seconds. Negative, not finite or
// unreadable is ok=false.
func ParseUptime(b []byte) (seconds float64, ok bool) {
	f := strings.Fields(capSmall(b))
	if len(f) < 1 {
		return 0, false
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, false
	}
	return v, true
}

// ParseCPUList counts the CPUs in a kernel list such as "0-3,6,8-9" (7 CPUs). Anything it
// cannot read, an empty list or a range that runs backwards is ok=false.
func ParseCPUList(b []byte) (n int, ok bool) {
	s := strings.TrimSpace(capSmall(b))
	if s == "" {
		return 0, false
	}
	for _, part := range strings.Split(s, ",") {
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := strconv.Atoi(lo)
		if err != nil || a < 0 || a > 1<<16 {
			return 0, false
		}
		z := a
		if isRange {
			if z, err = strconv.Atoi(hi); err != nil || z < a || z > 1<<16 {
				return 0, false
			}
		}
		n += z - a + 1
		if n > 1<<16 {
			return 0, false
		}
	}
	return n, true
}
