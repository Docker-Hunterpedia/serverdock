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
// the plan names it, the jobs that attest or draft run for a pushed tag only, and the draft follows the one
// approval of the protected environment (ADR 0058).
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
	}
	// One approval: attest is in the environment. The draft needs it and adds no status function to its
	// condition (always(), failure()), so it cannot run when attest was rejected or failed.
	if !strings.Contains(jobBlock(t, rel, "attest"), "\n    environment: release\n") {
		t.Error("job attest must run in the release environment")
	}
	draft := jobBlock(t, rel, "draft")
	if !strings.Contains(draft, "\n    needs: [build, attest]\n") || !strings.Contains(draft, "\n    if: github.event_name == 'push' && github.ref_type == 'tag'\n") {
		t.Error("job draft must need attest and run on success only, for a pushed tag")
	}
	if strings.Contains(draft, "environment:") {
		t.Error("job draft must not ask for a second approval")
	}
	if strings.Count(stripComments(rel), "contents: write") != 1 {
		t.Error("the draft job must be the only job of release.yml with contents: write")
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
	for _, want := range []string{"-mod=readonly", "-trimpath", "-tags spa,nobadger,nomysql,nopgx", "npm ci --ignore-scripts", "main.version=$VERSION_STAMP", "main.floor=$FLOOR"} {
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

func wfText(t *testing.T, name string) string {
	t.Helper()
	return workflowFiles(t)[name]
}

// A dry run (workflow_dispatch) must get as far as the smoke tests, SEC12 and the SBOM, and a pushed tag
// must still fail closed: only the manifest step is skipped on a dry run, and it says so.
func TestReleaseDryRunSkipsOnlyTheManifest(t *testing.T) {
	rel := wfText(t, "release.yml")
	build := jobBlock(t, rel, "build")
	i := strings.Index(build, "- name: stamp install.sh and write the manifest")
	if i < 0 {
		t.Fatal("the manifest step is missing")
	}
	step := build[i:]
	if j := strings.Index(step[3:], "\n      - "); j >= 0 {
		step = step[:j+3]
	}
	if !strings.Contains(step, "if: github.event_name == 'push'") || !strings.Contains(step, "make release-manifest") {
		t.Errorf("the manifest step must run for a pushed tag only:\n%s", step)
	}
	if strings.Count(build, "if: github.event_name") != 1 {
		t.Error("the build job may skip the manifest step on a dry run and nothing else")
	}
	if !strings.Contains(build, "dry run: manifest not built (it needs the real keys)") {
		t.Error("a dry run must say that it built no manifest")
	}
	// The checksums of a dry run list the binaries only; a tag lists the manifest as well.
	if !strings.Contains(build, `if [ "$EVENT" = push ]; then`) || strings.Count(build, "SHA256SUMS") != 2 {
		t.Error("SHA256SUMS must differ between a pushed tag and a dry run")
	}
	// The smoke and SBOM jobs do not read the manifest or install.sh.
	for _, job := range []string{"smoke", "sbom"} {
		b := jobBlock(t, rel, job)
		if strings.Contains(b, "serverdock-release") || strings.Contains(b, "install.sh") || strings.Contains(b, "if: github.event_name") {
			t.Errorf("job %s must run the same on a dry run and for a tag", job)
		}
	}
	// The attest and draft jobs still stop a dry run (TestReleaseWorkflowsHoldLeastPrivilege) and a tag
	// builds the manifest, so a tag with placeholder keys fails there.
	if !strings.Contains(rel, "make release-manifest") {
		t.Error("the manifest is no longer built")
	}
	// The SBOM is built the way the binary is.
	if !strings.Contains(jobBlock(t, rel, "sbom"), "GOFLAGS='-mod=readonly -tags=spa,nobadger,nomysql,nopgx'") {
		t.Error("the SBOM must be built with -mod=readonly -tags=spa,nobadger,nomysql,nopgx, like the binary")
	}
}

// No Go build cache in the jobs that build or attest a release.
func TestReleaseJobsUseNoGoCache(t *testing.T) {
	rel := wfText(t, "release.yml")
	for _, job := range []string{"build", "smoke", "sbom"} {
		b := jobBlock(t, rel, job)
		if strings.Count(b, "actions/setup-go@") != 1 || !strings.Contains(b, "          cache: false\n") {
			t.Errorf("job %s: setup-go must have cache: false", job)
		}
	}
}

// The reproducibility check is the dearest workflow: no pull request starts it. A push to main that
// changes a build input does, as do the weekly run and a run by hand. Its version is derived from
// build/FLOOR.
func TestReproducibleTriggersAndVersion(t *testing.T) {
	rep := wfText(t, "reproducible.yml")
	if strings.Contains(stripComments(rep), "pull_request") {
		t.Error("reproducible.yml must not run for pull requests")
	}
	push := rep[strings.Index(rep, "\n  push:\n"):strings.Index(rep, "\n  workflow_dispatch:")]
	for _, p := range []string{"build/release.Dockerfile", "build/release-inner.sh", "Makefile", "go.mod", "go.sum", "web/package.json", "web/package-lock.json", "web/.nvmrc", "web/vite.config.ts"} {
		if !strings.Contains(push, `"`+p+`"`) {
			t.Errorf("a push to main must start the reproducibility check for %s", p)
		}
	}
	if !strings.Contains(rep, "cron:") {
		t.Error("the weekly run is gone")
	}
	if regexp.MustCompile(`VERSION=\d`).MatchString(rep) || !strings.Contains(rep, "tr -d ' \\t\\r\\n' < build/FLOOR") || !strings.Contains(rep, "check-version --tag") {
		t.Error("the version must come from build/FLOOR and pass check-version")
	}
}

// The preflight has an upgrade leg next to the fresh install, both without permissions, and its listener
// check wants TCP 80 and 443 and refuses UDP.
func TestPreflightHasAnUpgradeLeg(t *testing.T) {
	pre := wfText(t, "release-preflight.yml")
	b := jobBlock(t, pre, "install")
	for _, want := range []string{
		"permissions: {}",
		"leg: [fresh, upgrade]",
		"gh release list --exclude-drafts",
		"no earlier release: upgrade leg skipped",
		// The upgrade leg takes the self-update path (plan 0035): the earlier release refuses `serverdock upgrade`.
		"\"self-update\"",
		"--release-base-url http://127.0.0.1:18999",
		"/api/v1/setup/enroll",
		"/api/v1/actions/system.update",
		"/api/v1/actions/system.maintenance",
		"python3 -I - <<'PY'",
		"install -d -m 0700",
		"trap 'rm -rf \"$sd\"' EXIT",
		"sudo rm -f /var/lib/serverdock/setup-token",
		"the update job failed",
		"http.client.HTTPException",
		"strict=False",
		"the self-update rolled back",
		"is not listening on TCP $want",
		"serverdock holds a UDP socket",
		"for want in 80 443",
	} {
		if !strings.Contains(b, want) {
			t.Errorf("the install job lacks %q", want)
		}
	}
	if strings.Contains(b, "serverdock upgrade --version") || strings.Contains(b, "serverdock upgrade --") {
		t.Error("the install job must not run `serverdock upgrade` (the earlier release refuses it, and it would mutate)")
	}
	if strings.Contains(b, ": write") {
		t.Error("the install job must hold no write permission")
	}
	// A root job on a throwaway runner that handles a setup token: no tracing, no expression in a script, no
	// checkout, Go or secret, and the token only ever goes to a private file.
	if strings.Contains(b, "set -x") || strings.Contains(b, "xtrace") {
		t.Error("the install job must not trace commands")
	}
	for _, bad := range []string{"actions/checkout@", "setup-go", "secrets."} {
		if strings.Contains(b, bad) {
			t.Errorf("the install job must not use %q", bad)
		}
	}
	for _, rb := range runBlocks(b) {
		if strings.Contains(rb, "${{") {
			t.Errorf("an expression inside a run: script of the install job:\n%s", rb)
		}
	}
	for _, line := range strings.Split(b, "\n") {
		if !strings.Contains(line, "setup-token") {
			continue
		}
		if strings.Contains(line, "echo") || strings.Contains(line, "printf") {
			t.Errorf("a line names the setup token and prints: %q", line)
		}
		if !strings.Contains(line, "rm -f") && !strings.Contains(line, "test -s") && !strings.Contains(line, `"$sd/setup-token"`) {
			t.Errorf("the setup token may only be removed, tested or written to the private directory: %q", line)
		}
	}
	if strings.Contains(strings.ToLower(pre), "not here yet") || strings.Contains(pre, "gains the leg") {
		t.Error("the header still says the upgrade leg is deferred")
	}
}

// The agent legs (plan 0034 D3) run repository code as root on a throwaway runner, so their wiring is checked
// as text: no permission beyond `permissions: {}`, a checkout of a validated tag or the release commit with no
// stored credentials, every expression reaching a script only through env:, the tag regex in every step that
// uses a tag, both shapes and both legs on both runners, no new dispatch input, and the fetch job unchanged.
func TestAgentLegJobsAreWiredSafely(t *testing.T) {
	const tagRegex = `^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`
	for _, tc := range []struct{ file, ref, tagExpr string }{
		{"release-preflight.yml", "ref: ${{ steps.tag.outputs.ref }}", "${{ inputs.tag }}"},
		{"release-check.yml", "ref: ${{ github.sha }}", "${{ github.event.release.tag_name }}"},
	} {
		text := wfText(t, tc.file)
		b := jobBlock(t, text, "agent")
		// Permissions: none (if checkout ever needs it, exactly `contents: read` may replace this, in the agent jobs only).
		if !strings.Contains(b, "    permissions: {}\n") {
			t.Errorf("%s: the agent job must be `permissions: {}`", tc.file)
		}
		if writeRE.MatchString(b) || strings.Contains(b, "id-token") || strings.Contains(b, "secrets.") {
			t.Errorf("%s: the agent job holds a write permission or a secret", tc.file)
		}
		// Checkout: the workflow's only one, a validated tag or the release commit, no stored credentials.
		if strings.Count(text, "actions/checkout@") != 1 || strings.Count(b, "actions/checkout@") != 1 {
			t.Errorf("%s: the agent job must hold the workflow's only checkout", tc.file)
		}
		step := b[strings.Index(b, "actions/checkout@"):]
		if j := strings.Index(step, "\n      - "); j >= 0 {
			step = step[:j]
		}
		if !strings.Contains(step, tc.ref) || !strings.Contains(step, "persist-credentials: false") {
			t.Errorf("%s: the checkout must use %q and persist-credentials: false:\n%s", tc.file, tc.ref, step)
		}
		if tc.file == "release-preflight.yml" {
			w := strings.Index(b, `echo "ref=refs/tags/$TAG" >>"$GITHUB_OUTPUT"`)
			if w < 0 || w > strings.Index(b, "actions/checkout@") || !strings.Contains(b[:w], tagRegex) {
				t.Error("the preflight checkout ref must be refs/tags/<tag>, written by a step that checks the tag first")
			}
		}
		for _, bad := range []string{"raw.githubusercontent.com", "git fetch", "git clone", "/archive/", "head_ref", "pull_request"} {
			if strings.Contains(b, bad) {
				t.Errorf("%s: the agent job has another source for the script (%q)", tc.file, bad)
			}
		}
		// Expressions: the tag only in env:, and every step that uses the tag checks it first.
		for _, line := range strings.Split(b, "\n") {
			if strings.Contains(line, tc.tagExpr) && strings.TrimSpace(line) != "TAG: "+tc.tagExpr {
				t.Errorf("%s: the tag expression is used outside env: %q", tc.file, line)
			}
		}
		for _, rb := range runBlocks(b) {
			if strings.Contains(rb, "${{") {
				t.Errorf("%s: an expression inside a run: script", tc.file)
			}
			if strings.Contains(rb, "$TAG") && !strings.Contains(rb, tagRegex) {
				t.Errorf("%s: a step uses $TAG without checking it with the tag regex:\n%s", tc.file, rb)
			}
		}
		// The matrix and the call.
		for _, want := range []string{"runner: [ubuntu-24.04, ubuntu-24.04-arm]", "shape: [worker, edge]", "leg: [fresh, upgrade]", "timeout-minutes: 30", "fail-fast: false"} {
			if !strings.Contains(b, want) {
				t.Errorf("%s: the agent job lacks %q", tc.file, want)
			}
		}
		for _, want := range []string{
			`sh .github/scripts/agent-legs.sh "$LEG" --shape "$SHAPE" --tag "$TAG"`,
			`--work-dir "$RUNNER_TEMP"`, `--summary "$GITHUB_STEP_SUMMARY"`, `--repo "$REPO"`, "--install-sh", "--base ",
			"LEG: ${{ matrix.leg }}", "SHAPE: ${{ matrix.shape }}",
		} {
			if !strings.Contains(b, want) {
				t.Errorf("%s: the agent call lacks %q", tc.file, want)
			}
		}
		if strings.Contains(b, "set -x") || strings.Contains(b, "xtrace") {
			t.Errorf("%s: no tracing in the agent job", tc.file)
		}
	}
	// The script is the one in the repository: POSIX sh, umask first, no tracing, the first-agent constant.
	sc := repoFile(t, ".github/scripts/agent-legs.sh")
	if !strings.HasPrefix(sc, "#!/bin/sh\n") || strings.Contains(sc, "set -x") || !regexp.MustCompile(`(?m)^umask 077\nset -eu$`).MatchString(sc) || !strings.Contains(sc, "\nFIRST_AGENT=0.1.1-rc.1 ") {
		t.Error("agent-legs.sh must be POSIX sh, start with umask 077, never trace, and set FIRST_AGENT=0.1.1-rc.1")
	}
	// The preflight's fetch job is the one with contents: write, checks out nothing, and stays small.
	pre := wfText(t, "release-preflight.yml")
	f := jobBlock(t, pre, "fetch")
	if strings.Contains(f, "actions/checkout") || strings.Count(f, "uses:") != 1 || !strings.Contains(f, "contents: write") || strings.Count(f, ": write") != 1 {
		t.Error("the fetch job must stay: contents: write, no checkout, one upload step")
	}
	if !strings.Contains(jobBlock(t, pre, "agent"), "    needs: fetch\n") {
		t.Error("the preflight's agent job must need fetch")
	}
	// The release check has no way to start it by hand with another tag: no dispatch trigger, no input.
	chk := wfText(t, "release-check.yml")
	if strings.Contains(chk, "workflow_dispatch") || strings.Contains(chk, "inputs.") || strings.Contains(chk, "workflow_call") {
		t.Error("release-check.yml must have no workflow_dispatch input")
	}
	if !strings.Contains(chk, "on:\n  release:\n    types: [published]\n") {
		t.Error("release-check.yml must run only for a published release")
	}
}

// The release signer list is committed, holds no fingerprint until the maintainer adds one (so release-verify
// refuses), and every line of it is a comment or a fingerprint.
func TestReleaseSignersFileIsCommittedAndWellFormed(t *testing.T) {
	list, err := ParseSigners([]byte(repoFile(t, SignersPath)))
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Logf("the maintainer has pinned %d signer(s)", len(list))
	}
}

// RELEASING.md carries the points the reviews asked for: the next key is made encrypted and kept off the Mac
// (ADR 0017, revised 2026-12-11), the passphrase never goes on a command line, bench.txt is on the checklist,
// and the CI cost table says that its figures are estimates until they are measured.
func TestReleasingRunbookKeepsTheReviewedPoints(t *testing.T) {
	r := repoFile(t, "RELEASING.md")
	for _, want := range []string{
		"-aes-256-cbc", "delete it from the Mac", "offline and not on the Mac",
		"never typed on a command line and never put in a script",
		"examples to check against the versions of the tools",
		"upload `bench.txt` (from the step 16 VPS run) to the draft before publishing",
		"## CI cost",
		"estimate, not measured yet",
		"approval of the `release` environment **once**",
		"anything that is not Linux amd64",
		"docs/release-keys/tag-signers",
		"gpg only",
	} {
		if !strings.Contains(r, want) {
			t.Errorf("RELEASING.md lacks %q", want)
		}
	}
}

// Plan 0036 D2 item 3: the release's no-hook gate covers both shipped binaries and the
// SERVERDOCK_TESTHOOK needle; the slim agent is built with no tags at all.
func TestReleaseGateCoversBothBinariesAndTheTestHook(t *testing.T) {
	smoke := jobBlock(t, wfText(t, "release.yml"), "smoke")
	i := strings.Index(smoke, "- name: the release binary was built with exactly -tags=spa,nobadger,nomysql,nopgx")
	j := strings.Index(smoke, "- name: the slim agent binary was built with no tags")
	if i < 0 || j < i {
		t.Fatal("the smoke job lacks the full binary's gate and then the slim agent's gate")
	}
	full, slim := smoke[i:j], smoke[j:]
	if !strings.Contains(full, "-tags=spa,nobadger,nomysql,nopgx") || !strings.Contains(full, "SERVERDOCK_TESTHOOK") {
		t.Error("the full binary's gate must require exactly -tags=spa,nobadger,nomysql,nopgx and look for SERVERDOCK_TESTHOOK")
	}
	for _, want := range []string{`dist/serverdock-agent-linux-$ARCH`, `if [ -n "$tags" ]`, "SERVERDOCK_TESTHOOK", "grep -a -q -F"} {
		if !strings.Contains(slim, want) {
			t.Errorf("the slim agent's gate lacks %q", want)
		}
	}
}

// build/release.sh reads the job logs of the preflight to tell a leg that ran from one that skipped: the
// texts it looks for must be the ones the workflow and the agent script print, and its job names the matrix's.
func TestOneCommandReleaseReadsWhatThePreflightPrints(t *testing.T) {
	sh := repoFile(t, "build/release.sh")
	pre := wfText(t, "release-preflight.yml")
	legs := repoFile(t, ".github/scripts/agent-legs.sh")
	for _, c := range []struct{ inScript, in, source string }{
		{"preflight (fresh): serverdock $VERSION from the draft's assets is running on ", `preflight ($LEG): serverdock $version from the draft's assets is running on `, pre},
		{"no earlier release: upgrade leg skipped", `echo "no earlier release: upgrade leg skipped"`, pre},
		{"upgrading from v", `echo "upgrading from $prev"`, pre},
		{"agent-legs: agent upgrade leg skipped:", `say "agent upgrade leg skipped: $1"`, legs},
		{"agent-legs: upgrade leg ($shape, ", `say "upgrade leg ($SHAPE, $(uname -m)): $PREV_VER -> $VERSION held`, legs},
		{"agent-legs: ", `say() { printf '%s\n' "agent-legs: $*"; }`, legs},
		{"install ($runner, fresh)", "leg: [fresh, upgrade]", pre},
		{"agent ($runner, $shape, upgrade)", "shape: [worker, edge]", pre},
		// The jobs it expects of release-check.yml.
		{"install ($runner)", "runner: [ubuntu-24.04, ubuntu-24.04-arm]", jobBlock(t, wfText(t, "release-check.yml"), "install")},
		{"agent ($runner, ", "shape: [worker, edge]", jobBlock(t, wfText(t, "release-check.yml"), "agent")},
		// The one failure it offers to run again: a held port 80 or 443.
		{"x refused  Ports 80 and 443", `return "Ports 80 and 443"`, repoFile(t, "internal/checks/checks.go")},
		{"is held by ", `"port %d is held by %s (process %d)"`, repoFile(t, "internal/checks/ports.go")},
		{"the pre-flight checks refused (1). Nothing was installed.", `die "the pre-flight checks refused ($rc). Nothing was installed."`, repoFile(t, "build/install.sh")},
	} {
		if !strings.Contains(sh, c.inScript) {
			t.Errorf("build/release.sh lacks %q", c.inScript)
		}
		if !strings.Contains(c.source, c.in) {
			t.Errorf("the preflight no longer prints %q: change build/release.sh with it", c.in)
		}
	}
}
