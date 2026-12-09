package release

import (
	"strings"
	"testing"
)

func TestReleaseVersionMustBeSemVer(t *testing.T) {
	good := []struct{ tag, floor, want string }{
		{"v0.1.0", "0.1.0", "0.1.0"},
		{"v0.1.0", "0.0.0", "0.1.0"},
		{"v0.1.0-rc.1", "0.0.0", "0.1.0-rc.1"},
		{"v1.2.3-beta-2.x", "1.0.0", "1.2.3-beta-2.x"},
	}
	for _, c := range good {
		got, err := CheckReleaseVersion(c.tag, c.floor)
		if err != nil || got != c.want {
			t.Errorf("%s floor %s: got %q, %v; want %q", c.tag, c.floor, got, err, c.want)
		}
	}
	bad := []struct{ tag, floor, why string }{
		{"0.1.0", "0.0.0", "needs the v"},
		{"v", "0.0.0", "empty"},
		{"", "0.0.0", "empty"},
		{"dev", "0.0.0", "not SemVer"},
		{"vdev", "0.0.0", "not SemVer"},
		{"abc1234", "0.0.0", "a commit id"},
		{"v0.1", "0.0.0", "two parts"},
		{"v0.1.0.0", "0.0.0", "four parts"},
		{"v01.1.0", "0.0.0", "leading zero"},
		{"vv0.1.0", "0.0.0", "double v"},
		{"v0.1.0+build5", "0.0.0", "build metadata"},
		{"v0.1.0-", "0.0.0", "empty pre-release"},
		{"v0.1.0-rc..1", "0.0.0", "empty identifier"},
		{"v0.1.0-dirty", "0.0.0", "git describe output"},
		{"v0.1.0-3-gabc1234", "0.0.0", "git describe output"},
		{"v0.1.0-3-gabc1234-dirty", "0.0.0", "git describe output"},
		{"v0.1.0 ", "0.0.0", "trailing space"},
		{"v0.1.0\n", "0.0.0", "line feed"},
		{"v0.1.0", "", "no floor"},
		{"v0.1.0", "0.1", "floor not SemVer"},
		{"v0.1.0", "0.1.0-rc.1", "pre-release floor"},
		{"v0.1.0-rc.1", "0.1.0", "floor above the version (build/FLOOR must be 0.0.x for an RC)"},
		{"v0.1.0", "0.2.0", "floor above the version"},
		{"v" + strings.Repeat("1", 70) + ".0.0", "0.0.0", "too long"},
	}
	for _, c := range bad {
		if got, err := CheckReleaseVersion(c.tag, c.floor); err == nil {
			t.Errorf("%q floor %q (%s) was accepted as %q", c.tag, c.floor, c.why, got)
		}
	}
	// The RC floor message says what to do.
	_, err := CheckReleaseVersion("v0.1.0-rc.1", "0.1.0")
	if err == nil || !strings.Contains(err.Error(), "RELEASING.md") {
		t.Errorf("the refusal should point to RELEASING.md: %v", err)
	}
}

const sampleChangelog = `# Changelog

## Unreleased

- something not released

## v0.1.0 — 2026-12-20

### What it is
The early usable version.

` + "```" + `
## v0.1.0 inside a code block is not a heading
` + "```" + `

### Install
Run it.


## v0.1.0-rc.2 — 2026-12-10

rc two notes

## v0.1.0-rc.1

rc one notes
`

func TestChangelogSectionExtraction(t *testing.T) {
	cl := []byte(sampleChangelog)
	cases := []struct{ version, wantStart, wantEnd, mustNot string }{
		{"0.1.0", "### What it is\n", "### Install\nRun it.\n", "rc"},
		{"0.1.0-rc.2", "rc two notes", "rc two notes\n", "rc one"},
		{"0.1.0-rc.1", "rc one notes", "rc one notes\n", "rc two"},
	}
	for _, c := range cases {
		got, err := ChangelogSection(cl, c.version)
		if err != nil {
			t.Fatalf("%s: %v", c.version, err)
		}
		s := string(got)
		if !strings.HasPrefix(s, c.wantStart) || !strings.HasSuffix(s, c.wantEnd) {
			t.Errorf("%s: wrong section:\n%q", c.version, s)
		}
		if strings.Contains(s, c.mustNot) || strings.Contains(s, "Unreleased") || strings.Contains(s, "## v0.1.0 —") {
			t.Errorf("%s: the section has text of another one:\n%q", c.version, s)
		}
		if strings.HasPrefix(s, "\n") || strings.HasSuffix(s, "\n\n") {
			t.Errorf("%s: blank lines were not trimmed: %q", c.version, s)
		}
	}
	// The code block's line stays in the body (it is not a heading).
	got, _ := ChangelogSection(cl, "0.1.0")
	if !strings.Contains(string(got), "inside a code block") {
		t.Error("a heading-looking line in a code block must stay in the section")
	}
	// Verbatim: the bytes between the heading and the next heading, nothing rewritten.
	if !strings.Contains(string(got), "### What it is\nThe early usable version.\n\n```\n## v0.1.0 inside") {
		t.Errorf("the body was changed: %q", got)
	}

	// Refusals: a missing section, an empty one, a repeated one, a prefix of another version.
	for _, c := range []struct{ name, text, version string }{
		{"missing", sampleChangelog, "0.2.0"},
		{"only unreleased", "# C\n\n## Unreleased\n\n- x\n", "0.1.0"},
		{"empty", "## v0.1.0 — d\n\n\n## v0.0.9 — d\n\nx\n", "0.1.0"},
		{"empty at the end", "## v0.1.0\n\n", "0.1.0"},
		{"twice", "## v0.1.0 — d\n\na\n\n## v0.1.0 — e\n\nb\n", "0.1.0"},
		{"a longer version is not this one", "## v0.1.0-rc.1\n\nx\n", "0.1.0"},
		{"a longer number is not this one", "## v0.1.01 — d\n\nx\n", "0.1.0"},
		{"level three heading", "### v0.1.0\n\nx\n", "0.1.0"},
		{"no v", "## 0.1.0\n\nx\n", "0.1.0"},
		{"carriage return", "## v0.1.0\r\n\r\nx\r\n", "0.1.0"},
		{"bad version", "## v0.1.0\n\nx\n", "v0.1.0"},
		{"too big", "## v0.1.0\n\n" + strings.Repeat("x", MaxNotesBytes+1) + "\n", "0.1.0"},
		{"not utf-8", "## v0.1.0\n\n\xff\xfe\n", "0.1.0"},
	} {
		if got, err := ChangelogSection([]byte(c.text), c.version); err == nil {
			t.Errorf("%s: accepted: %q", c.name, got)
		}
	}
	// The missing-section message says what to do.
	_, err := ChangelogSection([]byte("## Unreleased\n\nx\n"), "0.1.0")
	if err == nil || !strings.Contains(err.Error(), "## v0.1.0") {
		t.Errorf("the message should name the heading it looked for: %v", err)
	}
}
