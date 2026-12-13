// Package release is the format and the checks of a ServerDock release: the strict
// manifest that binds a version, a security floor and every artifact's size and SHA-256,
// the ECDSA P-256 signature over it, and the embedded key set that verifies it
// (plan 0009 D3, ADR 0017). It uses only the standard library.
package release

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// SemVer is a Semantic Version 2.0.0 without build metadata (a release never has any).
type SemVer struct {
	Major, Minor, Patch uint32
	Pre                 []string // dot-separated pre-release identifiers
}

const maxVersionLen = 64

// ParseSemVer parses "X.Y.Z" or "X.Y.Z-pre.release". It refuses a leading "v", leading
// zeros, empty identifiers, build metadata and anything over 64 bytes.
func ParseSemVer(s string) (SemVer, error) {
	var v SemVer
	if s == "" || len(s) > maxVersionLen {
		return v, errors.New("a version is 1 to 64 characters")
	}
	core, pre, hasPre := strings.Cut(s, "-")
	if strings.ContainsAny(core, "+") || strings.Contains(pre, "+") {
		return v, errors.New("build metadata (+) is not allowed in a release version")
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return v, fmt.Errorf("version %q is not MAJOR.MINOR.PATCH", s)
	}
	var n [3]uint32
	for i, p := range parts {
		x, err := parseNumeric(p)
		if err != nil {
			return v, fmt.Errorf("version %q: %w", s, err)
		}
		n[i] = x
	}
	v.Major, v.Minor, v.Patch = n[0], n[1], n[2]
	if hasPre {
		if pre == "" {
			return v, fmt.Errorf("version %q has an empty pre-release", s)
		}
		for _, id := range strings.Split(pre, ".") {
			if id == "" {
				return v, fmt.Errorf("version %q has an empty pre-release identifier", s)
			}
			for i := 0; i < len(id); i++ {
				c := id[i]
				if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-') {
					return v, fmt.Errorf("version %q: pre-release identifiers use letters, digits and hyphens only", s)
				}
			}
			if isNumeric(id) {
				if _, err := parseNumeric(id); err != nil {
					return v, fmt.Errorf("version %q: %w", s, err)
				}
			}
			v.Pre = append(v.Pre, id)
		}
	}
	return v, nil
}

func isNumeric(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// parseNumeric reads a number with no sign, no leading zero and at most 32 bits.
func parseNumeric(s string) (uint32, error) {
	if !isNumeric(s) {
		return 0, fmt.Errorf("%q is not a number", s)
	}
	if len(s) > 1 && s[0] == '0' {
		return 0, fmt.Errorf("%q has a leading zero", s)
	}
	x, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("%q is too large", s)
	}
	return uint32(x), nil
}

// String is the canonical text.
func (v SemVer) String() string {
	s := fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
	if len(v.Pre) > 0 {
		s += "-" + strings.Join(v.Pre, ".")
	}
	return s
}

// Compare orders by SemVer precedence: -1, 0 or 1. A pre-release is lower than its release.
func (v SemVer) Compare(o SemVer) int {
	for _, p := range [][2]uint32{{v.Major, o.Major}, {v.Minor, o.Minor}, {v.Patch, o.Patch}} {
		if p[0] != p[1] {
			if p[0] < p[1] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(v.Pre) == 0 && len(o.Pre) == 0:
		return 0
	case len(v.Pre) == 0:
		return 1
	case len(o.Pre) == 0:
		return -1
	}
	for i := 0; i < len(v.Pre) && i < len(o.Pre); i++ {
		a, b := v.Pre[i], o.Pre[i]
		an, bn := isNumeric(a), isNumeric(b)
		var c int
		switch {
		case an && bn:
			x, _ := strconv.ParseUint(a, 10, 32)
			y, _ := strconv.ParseUint(b, 10, 32)
			c = cmp(x, y)
		case an:
			c = -1 // numeric identifiers are lower than alphanumeric ones
		case bn:
			c = 1
		default:
			c = strings.Compare(a, b)
		}
		if c != 0 {
			return c
		}
	}
	return cmp(uint64(len(v.Pre)), uint64(len(o.Pre)))
}

func cmp(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// CompareVersions parses both and compares them.
func CompareVersions(a, b string) (int, error) {
	x, err := ParseSemVer(a)
	if err != nil {
		return 0, err
	}
	y, err := ParseSemVer(b)
	if err != nil {
		return 0, err
	}
	return x.Compare(y), nil
}
