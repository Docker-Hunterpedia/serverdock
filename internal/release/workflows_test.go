package release

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// These tests read the repository's workflow files and the release build image. They are plain text
// checks (no YAML library): the files are written in the one style they check.

func repoFile(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func workflowFiles(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "..", ".github", "workflows", "*.yml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no workflows found: %v", err)
	}
	out := map[string]string{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.Base(f)] = string(b)
	}
	return out
}

var usesRE = regexp.MustCompile(`(?m)^\s*(?:-\s+)?uses:\s*(\S+)(.*)$`)
var pinRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+(/[A-Za-z0-9_./-]+)?@[0-9a-f]{40}$`)

// The SHA-pin check (plan 0009 step 10a, SEC): every third-party Action is pinned to a full commit id,
// with a version comment so a reviewer can tell what it is. A tag or branch can be moved; a commit cannot.
func TestWorkflowActionsArePinnedToSHA(t *testing.T) {
	n := 0
	for name, text := range workflowFiles(t) {
		for _, m := range usesRE.FindAllStringSubmatch(text, -1) {
			n++
			ref, rest := m[1], m[2]
			if strings.HasPrefix(ref, "./") {
				continue // a local action
			}
			if !pinRE.MatchString(ref) {
				t.Errorf("%s: %q is not pinned to a 40-digit commit id", name, ref)
			}
			if !regexp.MustCompile(`#\s*v?[0-9]`).MatchString(rest) {
				t.Errorf("%s: %q has no version comment (# v1.2.3)", name, ref)
			}
		}
	}
	if n < 10 {
		t.Fatalf("found only %d uses: lines; the check is not reading the workflows", n)
	}
	// The checker itself must refuse what it should.
	for _, bad := range []string{"actions/checkout@v4", "actions/checkout@main", "actions/checkout@3d3c42e", "docker://alpine:3", "actions/checkout"} {
		if pinRE.MatchString(bad) {
			t.Errorf("the pin pattern accepts %q", bad)
		}
	}
}

func TestWorkflowsHaveNoPullRequestTarget(t *testing.T) {
	for name, text := range workflowFiles(t) {
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "#") {
				continue
			}
			if strings.Contains(line, "pull_request_target") {
				t.Errorf("%s: uses pull_request_target", name)
			}
		}
	}
}

// jobBlock returns the text of one job of a workflow (from its two-space-indented name to the next one).
func jobBlock(t *testing.T, text, job string) string {
	t.Helper()
	return stripComments(jobBlockRaw(t, text, job))
}

func stripComments(s string) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "#") {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

func jobBlockRaw(t *testing.T, text, job string) string {
	t.Helper()
	i := strings.Index(text, "\n  "+job+":\n")
	if i < 0 {
		t.Fatalf("no job %q", job)
	}
	rest := text[i+1:]
	if j := regexp.MustCompile(`\n  [A-Za-z0-9_-]+:\n`).FindStringIndex(rest[len(job)+4:]); j != nil {
		return rest[:len(job)+4+j[0]]
	}
	return rest
}

// The release workflows hold the least they can: no default permissions, no secret, write access only where
// the plan names it, and the jobs that attest or draft run for a pushed tag in the protected environment.
func TestReleaseWorkflowsHoldLeastPrivilege(t *testing.T) {
	wf := workflowFiles(t)
	for _, name := range []string{"release.yml", "release-preflight.yml", "release-check.yml"} {
		text, ok := wf[name]
		if !ok {
			t.Fatalf("%s is missing", name)
		}
		if !regexp.MustCompile(`(?m)^permissions: \{\}$`).MatchString(text) {
			t.Errorf("%s: the workflow must start from `permissions: {}`", name)
		}
		if strings.Contains(text, "secrets.") {
			t.Errorf("%s: a release workflow must use no secret (the token is github.token)", name)
		}
		if strings.Contains(text, "workflow_run") || strings.Contains(text, "pull_request") {
			t.Errorf("%s: must not run for pull requests or other workflows", name)
		}
		// Every ${{ }} inside a run: block is a value that could be attacker-shaped; only the matrix and
		// needs/steps outputs of this workflow, and nothing from github.event.* text fields, may be used
		// directly. The rule here: no expression at all in a run: line.
		for _, block := range runBlocks(text) {
			if strings.Contains(block, "${{") {
				t.Errorf("%s: an expression inside a run: script (pass it through env:):\n%s", name, block)
			}
		}
	}
	rel := wf["release.yml"]
	if !strings.Contains(rel, "push:\n    tags: [\"v*\"]") {
		t.Error("release.yml must be triggered by tags v*")
	}
	for _, job := range []string{"attest", "draft"} {
		b := jobBlock(t, rel, job)
		if !strings.Contains(b, "if: github.event_name == 'push' && github.ref_type == 'tag'") {
			t.Errorf("job %s must run only for a pushed tag (the dry run stops before it)", job)
		}
		if !strings.Contains(b, "environment: release") {
			t.Errorf("job %s must run in the release environment", job)
		}
	}
	if b := jobBlock(t, rel, "draft"); !strings.Contains(b, "contents: write") || strings.Contains(b, "id-token") {
		t.Error("the draft job has contents: write and nothing else of that kind")
	}
	if b := jobBlock(t, rel, "attest"); !strings.Contains(b, "id-token: write") || !strings.Contains(b, "attestations: write") || strings.Contains(b, "contents: write") {
		t.Error("the attest job has id-token and attestations, and no contents: write")
	}
	for _, job := range []string{"build", "smoke", "sbom"} {
		b := jobBlock(t, rel, job)
		if writeRE.MatchString(b) || strings.Contains(b, "environment:") {
			t.Errorf("job %s must be read-only and outside the environment", job)
		}
	}
	// gh release create appears once, in the draft job, and creates a draft; nothing publishes.
	if strings.Count(rel, "gh release create") != 1 || !strings.Contains(jobBlock(t, rel, "draft"), "gh release create \"$TAG\" \"$@\"") || !strings.Contains(rel, "set -- --draft --verify-tag") {
		t.Error("gh release create must be called once, in the draft job, with --draft and --verify-tag")
	}
	for name, text := range wf {
		if strings.HasPrefix(name, "release") && (strings.Contains(text, "gh release edit") || strings.Contains(text, "--draft=false")) {
			t.Errorf("%s publishes a release; only the maintainer publishes", name)
		}
	}
	// The preflight: contents: write in exactly one job, the one that only reads the draft.
	pre := wf["release-preflight.yml"]
	if strings.Count(stripComments(pre), "contents: write") != 1 || !strings.Contains(jobBlock(t, pre, "fetch"), "contents: write") {
		t.Error("release-preflight.yml: contents: write belongs to the fetch job only")
	}
	if strings.Contains(jobBlock(t, pre, "fetch"), "actions/checkout") {
		t.Error("the fetch job (contents: write) must not check out code")
	}
	// The reproducibility job is read-only and keeps its evidence for at most 7 days.
	rep := wf["reproducible.yml"]
	if writeRE.MatchString(stripComments(rep)) {
		t.Error("reproducible.yml must be read-only")
	}
	for name, text := range wf {
		if !strings.HasPrefix(name, "release") && name != "reproducible.yml" {
			continue
		}
		for _, m := range regexp.MustCompile(`retention-days:\s*(\d+)`).FindAllStringSubmatch(text, -1) {
			if len(m[1]) > 1 || m[1] > "7" {
				t.Errorf("%s: an artifact is kept for %s days; the limit is 7", name, m[1])
			}
		}
	}
}

// runBlocks returns the text of each `run: |` block and each one-line `run:`.
func runBlocks(text string) []string {
	var out []string
	lines := strings.Split(text, "\n")
	for i := 0; i < len(lines); i++ {
		trim := strings.TrimLeft(lines[i], " ")
		indent := len(lines[i]) - len(trim)
		if !strings.HasPrefix(trim, "run:") && !strings.HasPrefix(trim, "- run:") {
			continue
		}
		if strings.HasSuffix(trim, "|") {
			var b []string
			for j := i + 1; j < len(lines); j++ {
				if strings.TrimSpace(lines[j]) != "" && len(lines[j])-len(strings.TrimLeft(lines[j], " ")) <= indent {
					break
				}
				b = append(b, lines[j])
				i = j
			}
			out = append(out, strings.Join(b, "\n"))
		} else {
			out = append(out, trim)
		}
	}
	return out
}

// writeRE matches a permission line such as "contents: write".
var writeRE = regexp.MustCompile(`(?m)^\s+[a-z-]+: write\s*$`)

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// The build image is a trust root (plan 0009 D21 item 1): every input has a digest, Node is the version
// of web/.nvmrc, Go is the minor version of go.mod, and the toolchain never changes by itself.
func TestReleaseBuildImagePins(t *testing.T) {
	df := repoFile(t, "build/release.Dockerfile")
	from := regexp.MustCompile(`(?m)^FROM (\S+)$`).FindAllStringSubmatch(df, -1)
	if len(from) != 1 || !regexp.MustCompile(`^debian:[0-9a-z.-]+@sha256:[0-9a-f]{64}$`).MatchString(from[0][1]) {
		t.Fatalf("the base image must be one debian:<tag>@sha256:<64 hex> line: %v", from)
	}
	// Each tarball: the URL names a version, the next echo line carries a 64 digit SHA-256, and sha256sum -c checks it.
	curls := regexp.MustCompile(`https://[^\s]+\.tar\.gz`).FindAllString(df, -1)
	sums := regexp.MustCompile(`echo "([0-9a-f]{64})  /tmp/[a-z]+\.tgz" \| sha256sum -c -`).FindAllStringSubmatch(df, -1)
	if len(curls) != 2 || len(sums) != 2 {
		t.Fatalf("want two tarballs with a SHA-256 check each, have %v and %v", curls, sums)
	}
	for _, s := range sums {
		if !hex64.MatchString(s[1]) || strings.Trim(s[1], "0") == "" {
			t.Errorf("bad digest %q", s[1])
		}
	}
	for _, c := range curls {
		if !strings.HasPrefix(c, "https://go.dev/dl/") && !strings.HasPrefix(c, "https://nodejs.org/dist/") {
			t.Errorf("tarball from an unexpected host: %s", c)
		}
		if !strings.Contains(df, "--proto '=https'") {
			t.Error("curl must be limited to https")
		}
	}
	// Node equals web/.nvmrc.
	nvm := strings.TrimSpace(repoFile(t, "web/.nvmrc"))
	nvm = strings.TrimPrefix(nvm, "v")
	if !strings.Contains(df, "node-v"+nvm+"-linux-x64.tar.gz") || !strings.Contains(df, "/dist/v"+nvm+"/") {
		t.Errorf("the image's Node is not web/.nvmrc's %s", nvm)
	}
	// Go has go.mod's major.minor (go.mod says "go 1.27"; the image holds 1.27.x).
	gm := regexp.MustCompile(`(?m)^go (\d+\.\d+)(\.\d+)?$`).FindStringSubmatch(repoFile(t, "go.mod"))
	if gm == nil {
		t.Fatal("no go line in go.mod")
	}
	if !regexp.MustCompile(`https://go\.dev/dl/go` + regexp.QuoteMeta(gm[1]) + `\.\d+\.linux-amd64\.tar\.gz`).MatchString(df) {
		t.Errorf("the image's Go is not %s.x", gm[1])
	}
	for _, want := range []string{"GOTOOLCHAIN=local", "GOFLAGS=-mod=readonly", "GOWORK=off", "CGO_ENABLED=0"} {
		if !strings.Contains(df, want) {
			t.Errorf("the image does not set %s", want)
		}
	}
	// The build itself is read-only on go.mod and trimmed, and the Makefile and script use the image.
	inner := repoFile(t, "build/release-inner.sh")
	for _, want := range []string{"-mod=readonly", "-trimpath", "-tags spa", "npm ci --ignore-scripts", "main.version=$VERSION_STAMP", "main.floor=$FLOOR"} {
		if !strings.Contains(inner, want) {
			t.Errorf("release-inner.sh lacks %q", want)
		}
	}
	mk := repoFile(t, "Makefile")
	for _, want := range []string{"--platform linux/amd64", "build/release.Dockerfile", "check-version"} {
		if !strings.Contains(mk, want) {
			t.Errorf("the Makefile lacks %q", want)
		}
	}
	// The single-page app is part of the binary, so its version name must not be the build's timestamp
	// (SvelteKit's default): the config takes it from SD_WEB_VERSION, and the build script sets that to the
	// commit id, so two builds of one commit agree.
	vite := repoFile(t, "web/vite.config.ts")
	if !regexp.MustCompile(`version:\s*\{\s*name:\s*process\.env\.SD_WEB_VERSION\s*\?\?\s*'[a-z]+'\s*\}`).MatchString(vite) {
		t.Error("web/vite.config.ts must set kit version.name from process.env.SD_WEB_VERSION with a fixed fallback")
	}
	if strings.Contains(vite, "Date.now") || strings.Contains(vite, "Math.random") {
		t.Error("web/vite.config.ts must hold no timestamp or random value")
	}
	if !regexp.MustCompile(`(?m)^SD_WEB_VERSION=\$\(git rev-parse --verify HEAD\)$`).MatchString(inner) ||
		!regexp.MustCompile(`(?m)^export SD_WEB_VERSION$`).MatchString(inner) ||
		strings.Index(inner, "export SD_WEB_VERSION") > strings.Index(inner, "npm run build") {
		t.Error("release-inner.sh must set SD_WEB_VERSION to the commit id and export it before the web build")
	}
	// A release is built from a tree with no untracked file (Go records them in the binary), and release-verify
	// reads the draft from this repository whatever repository the clone's origin names.
	if !strings.Contains(mk, "git status --porcelain --untracked-files=all") || strings.Contains(mk, "--untracked-files=no") {
		t.Error("the Makefile must refuse untracked files as well as changed tracked files")
	}
	if !strings.Contains(mk, "RELEASE_REPO ?= Docker-Hunterpedia/serverdock") || !strings.Contains(mk, `-R "$(RELEASE_REPO)"`) {
		t.Error("make release-verify must pass -R $(RELEASE_REPO) to gh")
	}
	if !regexp.MustCompile(`(?m)^release-install-script:\n\t\$\(need_release_version\)\n`).MatchString(mk) {
		t.Error("release-install-script must check VERSION first")
	}
}
