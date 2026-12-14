package installscript

import (
	"os"
	"strings"
	"testing"
)

func TestStamped(t *testing.T) {
	for script, want := range map[string]bool{
		"":                                 false,
		"#!/bin/sh\nFLOOR=0.1.0\n":         true,
		"#!/bin/sh\nFLOOR=@@FLOOR@@\n":     false,
		"#!/bin/sh\nk='@@KEY_CURRENT@@'\n": false,
	} {
		if Stamped([]byte(script)) != want {
			t.Errorf("%q: want %v", script, want)
		}
	}
}

// A development checkout has no data/install.sh, and the build still compiles: Script says
// the installer is not stamped. (A checkout that has the file, from a release build, passes
// through the other branch.)
func TestScriptRefusesAnUnstampedBuild(t *testing.T) {
	b, err := Script()
	if _, serr := os.Stat("data/install.sh"); serr != nil {
		if err != ErrUnstamped || b != nil {
			t.Fatalf("no embedded file: %v", err)
		}
		return
	}
	if err == nil && !Stamped(b) {
		t.Fatal("Script returned an unstamped installer")
	}
}

// TestEmbeddedInstallerIsStampedInReleaseBuild: the release recipe stamps the embedded copy
// before the first go build, with the same tool and inputs as dist/install.sh, and the Makefile
// compares the two. The embedded file itself is gitignored, so a stray copy is never committed
// (and `git status` stays clean for the vcs.modified stamp).
func TestEmbeddedInstallerIsStampedInReleaseBuild(t *testing.T) {
	inner, err := os.ReadFile("../../build/release-inner.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(inner)
	stamp := strings.Index(s, "stampscript --floor \"$FLOOR\" --in build/install.sh --out internal/installscript/data/install.sh")
	build := strings.Index(s, "go build")
	if stamp < 0 || build < 0 || stamp > build {
		t.Fatalf("release-inner.sh must stamp the embedded installer before its first go build (stamp at %d, build at %d)", stamp, build)
	}
	mk, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mk), `cmp "$(DIST)/install.sh" internal/installscript/data/install.sh`) {
		t.Error("the Makefile must compare dist/install.sh with the embedded copy")
	}
	ign, err := os.ReadFile("../../.gitignore")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ign), "/internal/installscript/data/install.sh") {
		t.Error("the stamped copy must be gitignored")
	}
	// The script's stamp places are exactly the three the stamper fills.
	src, err := os.ReadFile("../../build/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, mark := range []string{"@@FLOOR@@", "@@KEY_CURRENT@@", "@@KEY_NEXT@@"} {
		if n := strings.Count(string(src), mark); n != 1 {
			t.Errorf("build/install.sh has %d of %s, want 1", n, mark)
		}
	}
	if n := strings.Count(string(src), "@@"); n != 6 {
		t.Errorf("build/install.sh has %d @@ marks, want exactly the three places (6 marks)", n)
	}
}
