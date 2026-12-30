package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

func runTool(git release.GitRunner, args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := run(args, &out, &errb, git)
	return code, out.String(), errb.String()
}

func TestCheckVersionCommand(t *testing.T) {
	dir := t.TempDir()
	floor := filepath.Join(dir, "FLOOR")
	os.WriteFile(floor, []byte("0.0.0\n"), 0o644)
	if code, out, errs := runTool(nil, "check-version", "--tag", "v0.1.0-rc.1", "--floor-file", floor); code != 0 || !strings.Contains(out, "acceptable") {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	for _, tag := range []string{"0.1.0", "dev", "v0.1.0-dirty", ""} {
		code, out, _ := runTool(nil, "check-version", "--tag", tag, "--floor-file", floor)
		if code == 0 || strings.Contains(out, "acceptable") {
			t.Errorf("%q: code %d, %q", tag, code, out)
		}
	}
	os.WriteFile(floor, []byte("0.1.0\n"), 0o644)
	if code, out, _ := runTool(nil, "check-version", "--tag", "v0.1.0-rc.1", "--floor-file", floor); code == 0 || out != "" {
		t.Fatalf("a floor above an RC passed: %d %q", code, out)
	}
	if code, _, _ := runTool(nil, "check-version"); code != 2 {
		t.Fatalf("missing flag: %d", code)
	}
	if code, _, _ := runTool(nil, "bogus"); code != 2 {
		t.Fatal("unknown command")
	}
}

func TestNotesCommandWritesOnlyWhenTheSectionExists(t *testing.T) {
	dir := t.TempDir()
	cl := filepath.Join(dir, "CHANGELOG.md")
	os.WriteFile(cl, []byte("## Unreleased\n\nx\n\n## v0.1.0 — d\n\nnotes\n"), 0o644)
	out := filepath.Join(dir, "notes.md")
	if code, _, errs := runTool(nil, "notes", "--version", "0.1.0", "--changelog", cl, "--out", out); code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	if b, _ := os.ReadFile(out); string(b) != "notes\n" {
		t.Fatalf("%q", b)
	}
	out2 := filepath.Join(dir, "none.md")
	if code, _, _ := runTool(nil, "notes", "--version", "0.2.0", "--changelog", cl, "--out", out2); code == 0 {
		t.Fatal("a missing section passed")
	}
	if _, err := os.Stat(out2); err == nil {
		t.Fatal("a notes file was written for a missing section")
	}
}

func TestNewsCommand(t *testing.T) {
	dir := t.TempDir()
	cl := filepath.Join(dir, "CHANGELOG.md")
	os.WriteFile(cl, []byte("## v0.2.0\n\n**What you get.** One thing. Another.\n\n## v0.1.0-rc.1\n\nA candidate.\n"), 0o644)
	out := filepath.Join(dir, release.NewsName)
	os.WriteFile(out+".sig", []byte("of the last release"), 0o644)
	if code, _, errs := runTool(nil, "news", "--version", "0.2.0", "--changelog", cl, "--out", out); code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	if _, err := os.Stat(out + ".sig"); err == nil {
		t.Fatal("an old signature was left")
	}
	b, _ := os.ReadFile(out)
	if v, lines, err := release.ParseNews(b); err != nil || v != "0.2.0" || len(lines) != 2 {
		t.Fatalf("%q %v", b, err)
	}
	// A version without the part has none, and a file left from another build is removed.
	if code, _, errs := runTool(nil, "news", "--version", "0.1.0-rc.1", "--changelog", cl, "--out", out); code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("an old news file was left")
	}
}

func TestVerifyCommandSaysOKOnlyAfterEveryCheck(t *testing.T) {
	dir := t.TempDir()
	art := t.TempDir()
	for i, n := range release.AllowedNames() {
		os.WriteFile(filepath.Join(art, n), bytes.Repeat([]byte{byte('a' + i)}, 50+i), 0o644)
	}
	m, err := release.Generate("0.1.0", "0.0.0", art)
	if err != nil {
		t.Fatal(err)
	}
	const commit = "3333333333333333333333333333333333333333"
	draft := filepath.Join(dir, "draft")
	os.Mkdir(draft, 0o755)
	os.WriteFile(filepath.Join(draft, "serverdock-release.txt"), m, 0o644)
	os.WriteFile(filepath.Join(draft, "source-commit.txt"), []byte(commit+"\n"), 0o644)
	local := filepath.Join(dir, "serverdock-release.txt")
	os.WriteFile(local, m, 0o644)

	const fpr = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	git := func(_ string, args ...string) (string, string, error) {
		switch args[0] {
		case "cat-file":
			switch args[1] {
			case "-t":
				return "tag\n", "", nil
			case "tag":
				return "object " + commit + "\ntype commit\ntag v0.1.0\n\nrelease\n", "", nil
			default:
				return fpr + "\n", "", nil
			}
		case "verify-tag":
			return "", "[GNUPG:] GOODSIG 01 Maintainer\n[GNUPG:] VALIDSIG " + fpr + " 2026-01-01 1 0 4 0 22 8 00 " + fpr + "\n", nil
		case "status", "merge-base":
			return "", "", nil
		}
		return commit + "\n", "", nil
	}
	args := []string{"verify", "--repo", dir, "--tag", "v0.1.0", "--draft-dir", draft, "--local-manifest", local}
	if code, out, errs := runTool(git, args...); code != 0 || !strings.Contains(out, "release-verify: OK") {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	// One byte different: no OK.
	changed := append([]byte(nil), m...)
	changed[len(changed)-3] ^= 1
	os.WriteFile(local, changed, 0o644)
	if code, out, _ := runTool(git, args...); code == 0 || strings.Contains(out, "OK") {
		t.Fatalf("a changed manifest passed: %d %q", code, out)
	}
	os.WriteFile(local, m, 0o644)
	// The slim agent's manifest (plan 0032 D4) must match too, when it is given.
	aart := t.TempDir()
	for _, n := range release.AgentAllowedNames() {
		os.WriteFile(filepath.Join(aart, n), []byte("agent "+n), 0o644)
	}
	am, err := release.GenerateAgent("0.1.0", "0.0.0", aart)
	if err != nil {
		t.Fatal(err)
	}
	localAgent := filepath.Join(dir, release.AgentManifestName)
	os.WriteFile(localAgent, am, 0o644)
	withAgent := append(append([]string{}, args...), "--local-agent-manifest", localAgent)
	if code, out, _ := runTool(git, withAgent...); code == 0 || strings.Contains(out, "OK") {
		t.Fatalf("a draft without the agent manifest passed: %d %q", code, out)
	}
	os.WriteFile(filepath.Join(draft, release.AgentManifestName), am, 0o644)
	if code, out, errs := runTool(git, withAgent...); code != 0 || !strings.Contains(out, "release-verify: OK") {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	os.WriteFile(filepath.Join(draft, release.AgentManifestName), append(am[:len(am)-2:len(am)-2], 'f', '\n'), 0o644)
	if code, out, _ := runTool(git, withAgent...); code == 0 || strings.Contains(out, "OK") {
		t.Fatalf("a different agent manifest passed: %d %q", code, out)
	}
	os.WriteFile(filepath.Join(draft, release.AgentManifestName), am, 0o644)
	// The news file (plan 0054): absent on both sides is fine, else the two must be the same.
	localNews := filepath.Join(dir, release.NewsName)
	withNews := append(append([]string{}, withAgent...), "--local-news", localNews)
	if code, out, errs := runTool(git, withNews...); code != 0 || !strings.Contains(out, "release-verify: OK") {
		t.Fatalf("no news on either side: %d %q %q", code, out, errs)
	}
	os.WriteFile(localNews, []byte("news\n"), 0o644)
	if code, out, _ := runTool(git, withNews...); code == 0 || strings.Contains(out, "OK") {
		t.Fatalf("a draft without the news file passed: %d %q", code, out)
	}
	os.WriteFile(filepath.Join(draft, release.NewsName), []byte("other\n"), 0o644)
	if code, out, _ := runTool(git, withNews...); code == 0 || strings.Contains(out, "OK") {
		t.Fatalf("a different news file passed: %d %q", code, out)
	}
	os.WriteFile(filepath.Join(draft, release.NewsName), []byte("news\n"), 0o644)
	if code, out, errs := runTool(git, withNews...); code != 0 || !strings.Contains(out, "release-verify: OK") {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	bad := func(string, ...string) (string, string, error) { return "", "", errors.New("no") }
	if code, out, _ := runTool(bad, args...); code == 0 || strings.Contains(out, "OK") {
		t.Fatalf("a failing git passed: %d %q", code, out)
	}
	// A missing draft file.
	os.Remove(filepath.Join(draft, "source-commit.txt"))
	if code, out, _ := runTool(git, args...); code == 0 || strings.Contains(out, "OK") {
		t.Fatalf("a missing source-commit.txt passed: %d %q", code, out)
	}
}
