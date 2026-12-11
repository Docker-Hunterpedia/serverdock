// Package autoupdate is the policy model of unattended app updates (plan 0021, ADR
// 0024): the version-tag grammar, the choice of the next tag, the time window, the
// weakening verdict and the policy rows. It asks no registry and starts no work: the
// daily housekeeping run finds candidates (internal/deploy) and one system job applies
// them.
package autoupdate

import (
	"strconv"
	"strings"
)

// Level is how far a policy may move a service.
type Level string

// The two levels (plan 0021 D3). A major version is never updated automatically.
const (
	LevelPatch Level = "patch"
	LevelMinor Level = "minor"
)

// Valid reports whether l is a known level.
func (l Level) Valid() bool { return l == LevelPatch || l == LevelMinor }

// maxPart bounds one numeric part, so a comparison never overflows.
const maxPart = 999_999_999

// maxTagLen is Docker's limit for a tag.
const maxTagLen = 128

// VersionTag is a tag of the form [v]N[.N[.N]][-suffix] (plan 0021 D1).
type VersionTag struct {
	Prefix string // "" or "v"
	Parts  []int  // 1 to 3 numbers
	Suffix string // "" or "-..." (matched as an exact string, never parsed)
}

// ParseVersionTag parses tag; ok is false for anything that is not a version tag
// (a floating tag, four or more parts, a leading zero, a bad suffix).
func ParseVersionTag(tag string) (VersionTag, bool) {
	var v VersionTag
	if tag == "" || len(tag) > maxTagLen {
		return v, false
	}
	rest := tag
	if rest[0] == 'v' {
		v.Prefix, rest = "v", rest[1:]
	}
	numPart := rest
	if i := strings.IndexByte(rest, '-'); i >= 0 {
		numPart, v.Suffix = rest[:i], rest[i:]
		if !validSuffix(v.Suffix) {
			return VersionTag{}, false
		}
	}
	if numPart == "" {
		return VersionTag{}, false
	}
	for _, p := range strings.Split(numPart, ".") {
		n, ok := parsePart(p)
		if !ok {
			return VersionTag{}, false
		}
		v.Parts = append(v.Parts, n)
	}
	if len(v.Parts) > 3 {
		return VersionTag{}, false
	}
	return v, true
}

func parsePart(p string) (int, bool) {
	if p == "" || len(p) > 9 || (len(p) > 1 && p[0] == '0') {
		return 0, false
	}
	for i := 0; i < len(p); i++ {
		if p[i] < '0' || p[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(p)
	if err != nil || n > maxPart {
		return 0, false
	}
	return n, true
}

// validSuffix: "-" followed by Docker tag characters.
func validSuffix(s string) bool {
	if len(s) < 2 || s[0] != '-' {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '.', c == '-':
		default:
			return false
		}
	}
	return true
}

// ValidTag reports whether s is a well-formed Docker tag (the grammar a registry's tag
// list is filtered with).
func ValidTag(s string) bool {
	if s == "" || len(s) > maxTagLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_':
		case (c == '.' || c == '-') && i > 0:
		default:
			return false
		}
	}
	return true
}

// String is the tag as written.
func (v VersionTag) String() string {
	var b strings.Builder
	b.WriteString(v.Prefix)
	for i, p := range v.Parts {
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteString(strconv.Itoa(p))
	}
	b.WriteString(v.Suffix)
	return b.String()
}

// Major is the first number.
func (v VersionTag) Major() int { return v.Parts[0] }

// SameShape: the same prefix, number of parts and suffix.
func (v VersionTag) SameShape(o VersionTag) bool {
	return v.Prefix == o.Prefix && len(v.Parts) == len(o.Parts) && v.Suffix == o.Suffix
}

// Greater: v's numbers are larger than o's (same shape assumed).
func (v VersionTag) Greater(o VersionTag) bool {
	for i := range v.Parts {
		if v.Parts[i] != o.Parts[i] {
			return v.Parts[i] > o.Parts[i]
		}
	}
	return false
}

// EffectiveLevel is what a policy of level l really does on tag v: for major 0 a minor
// step can break (0.4 to 0.5), so "minor" acts as "patch".
func EffectiveLevel(v VersionTag, l Level) Level {
	if v.Major() == 0 {
		return LevelPatch
	}
	return l
}

// LevelsFor lists the levels the panel offers for a tag, and the hint that explains a
// limit ("" when there is none).
func LevelsFor(v VersionTag) (levels []Level, hint string) {
	switch {
	case len(v.Parts) == 1 && v.Major() == 0:
		return []Level{LevelMinor}, "For 0.x versions, ServerDock applies patch updates only."
	case len(v.Parts) == 1:
		return []Level{LevelMinor}, "The tag " + v.String() + " moves to new minor versions by itself, so only Minor and patch updates fit it."
	case v.Major() == 0:
		return []Level{LevelPatch}, "For 0.x versions, ServerDock applies patch updates only."
	}
	return []Level{LevelPatch, LevelMinor}, ""
}

// CheckLevel refuses a level that does not fit the tag (plan 0021 D3).
func CheckLevel(v VersionTag, l Level) error {
	if !l.Valid() {
		return refusal("The level must be patch or minor.")
	}
	if l == LevelPatch && len(v.Parts) == 1 {
		return refusal("The tag " + v.String() + " moves to new minor versions by itself. Choose Minor and patch, or deploy a full version such as 17.2.")
	}
	return nil
}

// Next picks the highest tag newer than cur that the level allows, among tags (any
// strings: the ones that do not parse are ignored). ok is false when none is newer.
//
//   - patch, 3 parts: same major and minor.
//   - minor, 2 or 3 parts: same major (for major 0 as patch).
//   - 1 part, or patch on 2 parts: never a newer tag (the publisher moves the tag, or
//     only a rebuild of the same tag applies).
func Next(cur VersionTag, level Level, tags []string) (string, bool) {
	level = EffectiveLevel(cur, level)
	n := len(cur.Parts)
	if n == 1 || (n == 2 && level == LevelPatch) {
		return "", false
	}
	var best VersionTag
	bestTag := ""
	for _, t := range tags {
		c, ok := ParseVersionTag(t)
		if !ok || !cur.SameShape(c) || !c.Greater(cur) || c.Major() != cur.Major() {
			continue
		}
		if level == LevelPatch && c.Parts[1] != cur.Parts[1] {
			continue
		}
		if bestTag == "" || c.Greater(best) {
			best, bestTag = c, t
		}
	}
	return bestTag, bestTag != ""
}

// MajorPrefix is the "last=" start of a tag listing: tags are listed in lexical order,
// so the listing begins at the current major (plan 0021 D5).
func MajorPrefix(v VersionTag) string { return v.Prefix + strconv.Itoa(v.Major()) + "." }

// PastPrefix reports whether a tag in a lexically ordered listing (started at
// MajorPrefix) is beyond every tag that could share v's major followed by a dot, so
// the listing can stop.
func PastPrefix(v VersionTag, tag string) bool {
	p := MajorPrefix(v)
	return tag > p && !strings.HasPrefix(tag, p)
}

// ImageVersion parses an org.opencontainers.image.version label: ok only when it is a
// version tag (a leading "v" is allowed). The label is untrusted; callers use it only
// to refuse.
func ImageVersion(label string) (VersionTag, bool) {
	label = strings.TrimSpace(label)
	// a label may carry a build suffix after "+" (SemVer metadata): drop it
	if i := strings.IndexByte(label, '+'); i >= 0 {
		label = label[:i]
	}
	return ParseVersionTag(label)
}

// MajorDiffers reports whether two version labels both parse and have different majors.
func MajorDiffers(live, next string) bool {
	a, ok1 := ImageVersion(live)
	b, ok2 := ImageVersion(next)
	return ok1 && ok2 && a.Major() != b.Major()
}
