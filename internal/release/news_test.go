package release

import (
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
)

func TestNewsRoundTripAndRefusals(t *testing.T) {
	lines := []string{"Run server tasks with buttons.", `Restore from a backup, <b>as text</b>.`}
	b, err := MarshalNews("0.3.0", lines)
	if err != nil {
		t.Fatal(err)
	}
	v, got, err := ParseNews(b)
	if err != nil || v != "0.3.0" || strings.Join(got, "|") != strings.Join(lines, "|") {
		t.Fatalf("%q %q %v", v, got, err)
	}
	head := NewsHeaderLine + "\n0.3.0\n"
	for name, bad := range map[string]string{
		"a manifest":           HeaderLine + "\n0.3.0\n- x\n",
		"no news":              head,
		"an empty line":        head + "- a\n\n- b\n",
		"an empty item":        head + "- \n",
		"a line without '- '":  head + "a\n",
		"seven lines":          head + "- a\n- b\n- c\n- d\n- e\n- f\n- g\n",
		"the same line twice":  head + "- a\n- a\n",
		"a long line":          head + "- " + strings.Repeat("a", 201) + "\n",
		"too large":            head + strings.Repeat("- a\n", 2000),
		"a control character":  head + "- a\x1b[31m\n",
		"a direction override": head + "- a\u202eb\n",
		"a carriage return":    head + "- a\r\n",
		"not ASCII":            head + "- caf\u00e9\n",
		"no final line feed":   head + "- a",
		"a version line":       head + "- version 0.3.0\n",
		"a floor line":         head + "- floor 0.0.0\n",
		"a file line":          head + "- " + newsFileLine + "\n",
		"a bare version line":  head + "version 0.3.0\n",
		"a bare file line":     head + newsFileLine + "\n",
		"a bad version":        NewsHeaderLine + "\nv0.3\n- a\n",
	} {
		if _, _, err := ParseNews([]byte(bad)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	// The other parsers refuse a news file, so it cannot pass as a manifest.
	if _, err := ParseManifest(b); err == nil {
		t.Error("the manifest parser accepted a news file")
	}
	if _, err := ParseAgentManifest(b); err == nil {
		t.Error("the agent manifest parser accepted a news file")
	}
}

// The two changelog items of the release security review: neither makes a news file.
func TestNewsRefusesManifestLines(t *testing.T) {
	for _, item := range []string{"version 0.3.0", "floor 0.0.0", newsFileLine} {
		log := "## v0.3.0\n\n**What you get.**\n\n- " + item + "\n"
		if b, err := NewsFromChangelog([]byte(log), "0.3.0"); err == nil {
			t.Errorf("%q was accepted: %q", item, b)
		}
		if _, err := MarshalNews("0.3.0", []string{item}); err == nil {
			t.Errorf("MarshalNews accepted %q", item)
		}
	}
}

const newsFileLine = "file serverdock-linux-amd64 linux amd64 54 0000000000000000000000000000000000000000000000000000000000000000"

func TestCheckNewsNeedsTheSignature(t *testing.T) {
	k, other := releasetest.NewKey(t), releasetest.NewKey(t)
	ks, err := NewKeySet(k.PublicPEM, []byte(PlaceholderMarker+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := MarshalNews("0.3.0", []string{"One thing."})
	if err != nil {
		t.Fatal(err)
	}
	if v, l, id, err := CheckNews(b, k.Sign(t, b), ks); err != nil || v != "0.3.0" || len(l) != 1 || id != ks.Keys[0].ID {
		t.Fatal(v, l, id, err)
	}
	if _, _, _, err := CheckNews(b, other.Sign(t, b), ks); err == nil {
		t.Error("another key's signature was accepted")
	}
	if _, _, _, err := CheckNews(append([]byte{}, append(b, "- More.\n"...)...), k.Sign(t, b), ks); err == nil {
		t.Error("changed text was accepted")
	}
}

func TestNewsFromChangelog(t *testing.T) {
	log := "# Changelog\n\n## v0.3.0\n\nIntro.\n\n**What you get.** Buttons for Settings \u203a Updates \u2014 see [the guide](docs/x.md). Set `a` and **b**.\n\n**Breaking changes.** None.\n\n" +
		"## v0.2.9\n\n**What you get.**\n\n- One.\n- Two.\n\nMore.\n\n## v0.2.8\n\nA release candidate.\n\n## v0.2.7\n\n**What you get.** " + strings.Repeat("long ", 60) + "\n"
	b, err := NewsFromChangelog([]byte(log), "0.3.0")
	if err != nil {
		t.Fatal(err)
	}
	if want := NewsHeaderLine + "\n0.3.0\n- Buttons for Settings > Updates - see the guide.\n- Set a and b.\n"; string(b) != want {
		t.Fatalf("%q", b)
	}
	b, err = NewsFromChangelog([]byte(log), "0.2.9")
	if err != nil || string(b) != NewsHeaderLine+"\n0.2.9\n- One.\n- Two.\n" {
		t.Fatalf("%q %v", b, err)
	}
	if b, err := NewsFromChangelog([]byte(log), "0.2.8"); b != nil || err != nil {
		t.Fatalf("a section without the part: %q %v", b, err)
	}
	if _, err := NewsFromChangelog([]byte(log), "0.2.7"); err == nil {
		t.Error("a line that does not fit was accepted")
	}
}

// The check of the news text runs where a dry run sees it: a text that does not fit must not first
// fail on a pushed tag.
func TestReleaseWorkflowChecksTheNewsInTheDryRun(t *testing.T) {
	_, step, ok := strings.Cut(repoFile(t, ".github/workflows/release.yml"), "- name: release notes from CHANGELOG.md")
	step, _, _ = strings.Cut(step, "- name:")
	if !ok || !strings.Contains(step, "reltool news --version") || strings.Contains(step, "if:") {
		t.Error("release.yml must run reltool news in the notes step, which a dry run runs too")
	}
}
