package autoupdate

import (
	"strings"
	"testing"
)

func TestParseVersionTag(t *testing.T) {
	good := map[string]string{
		"17": "17", "17.2": "17.2", "1.27.3": "1.27.3", "v2.4.1": "v2.4.1", "17.2-alpine": "17.2-alpine",
		"1.27.3-bookworm": "1.27.3-bookworm", "0": "0", "0.5.1": "0.5.1", "17-alpine": "17-alpine", "1.2.3-rc.1": "1.2.3-rc.1",
	}
	for in, want := range good {
		v, ok := ParseVersionTag(in)
		if !ok || v.String() != want {
			t.Errorf("%q: ok %v string %q", in, ok, v.String())
		}
	}
	for _, in := range []string{"", "latest", "stable", "main", "1.2.3.4", "01.2", "1.02", "1..2", ".1", "1.", "v", "vv1", "1.2.3-", "1.2.3_x", "1.2.3+b",
		"1.2.3 -x", "V1.2", "1.2.3@sha256:abc", "1a", "-1", "1.2-x y", "9999999999.1", strings.Repeat("1", 200)} {
		if _, ok := ParseVersionTag(in); ok {
			t.Errorf("%q parsed as a version tag", in)
		}
	}
}

func FuzzVersionTag(f *testing.F) {
	for _, s := range []string{"1.2.3", "v1", "17.2-alpine", "latest", "1.2.3.4", "01", "", "-", "0.0.0-"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		v, ok := ParseVersionTag(s)
		if !ok {
			return
		}
		if v.String() != s {
			t.Fatalf("%q round-trips as %q", s, v.String())
		}
		if len(v.Parts) < 1 || len(v.Parts) > 3 {
			t.Fatalf("%q has %d parts", s, len(v.Parts))
		}
		if !ValidTag(s) {
			t.Fatalf("%q is a version tag but not a valid tag", s)
		}
		// A tag is never newer than itself.
		if v.Greater(v) {
			t.Fatal("greater than itself")
		}
		_, _ = Next(v, LevelMinor, []string{s, "1.2.3", "99.99.99"})
	})
}

func TestNext(t *testing.T) {
	tags := []string{"1.2.3-alpine", "1.2.4-alpine", "1.2.10-alpine", "1.2.9", "1.3.0-alpine", "1.9.9-alpine", "2.0.0-alpine", "latest", "1.2.3.4-alpine", "v1.2.11-alpine", "1.2.11-slim", "1.10.0-alpine", "0.9.0-alpine"}
	cur, _ := ParseVersionTag("1.2.3-alpine")
	if got, ok := Next(cur, LevelPatch, tags); !ok || got != "1.2.10-alpine" {
		t.Errorf("patch: %q %v", got, ok)
	}
	if got, ok := Next(cur, LevelMinor, tags); !ok || got != "1.10.0-alpine" {
		t.Errorf("minor: %q %v", got, ok)
	}
	if got, ok := Next(cur, LevelMinor, []string{"2.0.0-alpine", "3.1.0-alpine"}); ok {
		t.Errorf("a major was picked: %q", got)
	}
	// Major 0: minor acts as patch.
	z, _ := ParseVersionTag("0.4.1")
	if got, ok := Next(z, LevelMinor, []string{"0.4.2", "0.5.0", "0.4.9"}); !ok || got != "0.4.9" {
		t.Errorf("0.x minor: %q %v", got, ok)
	}
	// 2 parts: minor follows, patch is rebuild-only.
	p, _ := ParseVersionTag("17.2")
	if got, ok := Next(p, LevelMinor, []string{"17.3", "17.10", "18.0", "17.2"}); !ok || got != "17.10" {
		t.Errorf("17.2 minor: %q %v", got, ok)
	}
	if got, ok := Next(p, LevelPatch, []string{"17.3"}); ok {
		t.Errorf("17.2 patch picked %q", got)
	}
	// 1 part: followed by digest only.
	o, _ := ParseVersionTag("17")
	if got, ok := Next(o, LevelMinor, []string{"18", "17"}); ok {
		t.Errorf("a 1-part tag picked %q", got)
	}
	// The suffix is an exact string and the prefix counts.
	v, _ := ParseVersionTag("v2.4.1")
	if got, ok := Next(v, LevelPatch, []string{"2.4.2", "v2.4.2", "v2.4.2-rc1"}); !ok || got != "v2.4.2" {
		t.Errorf("prefix: %q %v", got, ok)
	}
}

func TestLevels(t *testing.T) {
	for tag, want := range map[string]string{"1.2.3": "patch,minor", "17.2": "patch,minor", "17": "minor", "0.4.1": "patch", "0": "minor", "17-alpine": "minor"} {
		v, _ := ParseVersionTag(tag)
		ls, _ := LevelsFor(v)
		var got []string
		for _, l := range ls {
			got = append(got, string(l))
		}
		if strings.Join(got, ",") != want {
			t.Errorf("%s offers %v, want %s", tag, got, want)
		}
	}
	v, _ := ParseVersionTag("17")
	err := CheckLevel(v, LevelPatch)
	if err == nil || !strings.Contains(err.Error(), "The tag 17 moves to new minor versions by itself") {
		t.Fatalf("patch on a 1-part tag: %v", err)
	}
	if CheckLevel(v, LevelMinor) != nil {
		t.Fatal("minor on a 1-part tag refused")
	}
	if CheckLevel(v, "major") == nil {
		t.Fatal("an unknown level was accepted")
	}
}

func TestPrefixAndMajorGuard(t *testing.T) {
	v, _ := ParseVersionTag("1.2.3")
	if MajorPrefix(v) != "1." {
		t.Fatal(MajorPrefix(v))
	}
	if PastPrefix(v, "1.5.0") || !PastPrefix(v, "10.0.0") || !PastPrefix(v, "2.0") || PastPrefix(v, "0.9") {
		t.Fatal("PastPrefix")
	}
	if !MajorDiffers("1.9.4", "2.0.0") || MajorDiffers("1.9.4", "1.10.0") || MajorDiffers("", "2.0.0") || MajorDiffers("1.9.4", "nightly") {
		t.Fatal("MajorDiffers")
	}
	if MajorDiffers("v1.9.4+b1", "1.9.5") {
		t.Fatal("a build suffix changed the major")
	}
}
