package release

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// CheckReleaseVersion is the SemVer check of the release build (plan 0009 step 10a). tag is
// the git tag, "v" followed by a SemVer ("v0.1.0", "v0.1.0-rc.1"). It returns the version as
// every manifest, binary stamp and lifecycle event spells it, without the "v". It refuses
// anything else (a commit hash, "dev", or git describe output such as "v0.1.0-3-gabc1234-dirty"), a floor that is not a plain X.Y.Z, and a floor above the version:
// ParseManifest refuses the last two, so a release that fails here would fail there, later
// and with a less helpful message.
func CheckReleaseVersion(tag, floor string) (string, error) {
	if len(tag) < 2 || tag[0] != 'v' {
		return "", fmt.Errorf("release tag %q must be v followed by a version, for example v0.1.0 or v0.1.0-rc.1", tag)
	}
	version := tag[1:]
	sv, err := ParseSemVer(version)
	if err != nil {
		return "", fmt.Errorf("release tag %q: %w", tag, err)
	}
	// "git describe" output for an untagged or dirty tree looks like SemVer ("0.1.0-3-gabc1234",
	// "0.1.0-dirty"); a release is never one of those.
	if describeShaped().MatchString(version) {
		return "", fmt.Errorf("release tag %q looks like the output of git describe for a tree that is not exactly at a tag", tag)
	}
	fl, err := ParseSemVer(floor)
	if err != nil {
		return "", fmt.Errorf("build/FLOOR %q: %w", floor, err)
	}
	if len(fl.Pre) > 0 {
		return "", fmt.Errorf("build/FLOOR %q must be X.Y.Z without a pre-release part", floor)
	}
	if fl.Compare(sv) > 0 {
		return "", fmt.Errorf("build/FLOOR %s is above the release version %s, so the manifest would be refused; a release candidate needs build/FLOOR at or below 0.0.x (RELEASING.md)", floor, version)
	}
	return version, nil
}

// describeShaped matches "-dirty" and "-N-g<hex>" ("git describe --tags --always --dirty" output).
var describeShaped = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`(-dirty$)|(-[0-9]+-g[0-9a-f]{4,}(-dirty)?$)`) })

// MaxNotesBytes is below GitHub's limit for a release body (125000 characters).
const MaxNotesBytes = 100_000

// ChangelogSection returns the notes of one release from CHANGELOG.md (plan 0009 D23): the text
// between the line "## v<version>" (followed by nothing, or by a space and anything, for example
// "## v0.1.0 — 2026-12-20") and the next level-2 heading, with the surrounding blank lines removed.
// Headings inside a fenced code block do not count. It fails when the section is missing, appears
// twice, is empty, is not valid UTF-8 or is over MaxNotesBytes: the release workflow fails then,
// so a release never goes out with an empty or made-up body. The heading line itself is not part
// of the result (the release title carries the version).
func ChangelogSection(changelog []byte, version string) ([]byte, error) {
	if _, err := ParseSemVer(version); err != nil {
		return nil, fmt.Errorf("changelog: %w", err)
	}
	if bytes.ContainsRune(changelog, '\r') {
		return nil, errors.New("changelog: CHANGELOG.md has a carriage return; use line feeds only")
	}
	want := "## v" + version
	var body []string
	found, inFence, inSection := 0, false, false
	for _, line := range strings.Split(string(changelog), "\n") {
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			inFence = !inFence
		}
		if !inFence && strings.HasPrefix(line, "## ") {
			inSection = false
			if line == want || strings.HasPrefix(line, want+" ") {
				found++
				inSection = true
				continue
			}
		}
		if inSection {
			body = append(body, line)
		}
	}
	switch {
	case found == 0:
		return nil, fmt.Errorf("changelog: CHANGELOG.md has no section %q (a release needs its notes, written before the tag: plan 0009 D23)", want)
	case found > 1:
		return nil, fmt.Errorf("changelog: CHANGELOG.md has %d sections %q", found, want)
	}
	for len(body) > 0 && strings.TrimSpace(body[0]) == "" {
		body = body[1:]
	}
	for len(body) > 0 && strings.TrimSpace(body[len(body)-1]) == "" {
		body = body[:len(body)-1]
	}
	if len(body) == 0 {
		return nil, fmt.Errorf("changelog: the section %q is empty", want)
	}
	out := strings.Join(body, "\n") + "\n"
	if len(out) > MaxNotesBytes {
		return nil, fmt.Errorf("changelog: the section %q is %d bytes; the limit is %d", want, len(out), MaxNotesBytes)
	}
	if !isUTF8(out) {
		return nil, errors.New("changelog: the section is not valid UTF-8")
	}
	return []byte(out), nil
}

func isUTF8(s string) bool { return strings.ToValidUTF8(s, "") == s }
