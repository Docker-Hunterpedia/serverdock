VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
# The stamp has no leading "v" (v0.1.0 -> 0.1.0), as manifests and lifecycle events spell versions (plan 0009 D18).
# A build that is not SemVer (a commit hash, "dev") is stamped as it is and simply records no lifecycle events;
# the release build's SemVer check is step 10a.
VERSION_STAMP := $(patsubst v%,%,$(VERSION))
# The security floor (plan 0009 D3): one file, read by the build (-X main.floor) and by the
# manifest generator, so the constant in the binary and the manifest's floor line cannot differ.
FLOOR := $(shell tr -d ' \t\r\n' < build/FLOOR)
LDFLAGS := -s -w -X main.version=$(VERSION_STAMP) -X main.floor=$(FLOOR)
DIST ?= dist
comma := ,
GOVULNCHECK_VERSION := v1.10.0

.PHONY: build test lint vuln fmt bench guard-bench guard-load openapi web dev web-types e2e release-build release-manifest release-install-script release-verify release
# build embeds the real app when web/build exists (run `make web` first); without
# it the binary has the placeholder page and `serverdock version` says ui=placeholder.
# The other tags are Caddy's own release tags: its certificate library then links no Badger, MySQL or PostgreSQL
# driver, which ServerDock never opens (ADR 0036: 1.9 MB less, gzip -9).
build:
	CGO_ENABLED=0 go build -tags $(if $(wildcard web/build/index.html),spa$(comma))nobadger,nomysql,nopgx -trimpath -ldflags "$(LDFLAGS)" -o bin/serverdock ./cmd/serverdock
	@bin/serverdock version

test:
	go test -race -gcflags=modernc.org/sqlite/lib=-race=false ./...

lint:
	@test -z "$$(gofmt -l .)" || (gofmt -l . && exit 1)
	go vet ./...

# govulncheck through the narrow accepted list (.github/vuln-accepted.json; docs/security-evidence.md,
# Accepted govulncheck findings). bash for pipefail: a failed scan must fail the target.
vuln:
	bash -c 'set -euo pipefail; go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) -format json ./... | go run ./.github/scripts/vulnfilter'

fmt:
	gofmt -w .

bench:
	bench/run.sh

# The CPU gates of the app protection, with a count below what the limits allow.
guard-bench:
	go test -run '^$$' -bench 'Benchmark(GuardOff|GuardOn|GuardTenRules|GuardFull|GuardFullBanTable|RequestIDOnly)$$' -benchtime=50000x ./internal/agent/proxy
	go test -run '^$$' -bench '^BenchmarkGuardHeap$$' -benchtime=3x ./internal/agent/proxy

# The load test of the app protection (plan 0040): one process per phase, so that the
# memory of "off" can be taken from the others. Takes about five minutes.
guard-load:
	@for phase in off core full blocked; do \
		SERVERDOCK_GUARD_LOAD=$$phase go test -tags testhooks -count=1 -run '^TestGuardLoad$$' -v ./internal/agent/proxy | grep -E 'phase |FAIL|guard_load_test|^ok' || exit 1; \
	done

# Regenerate docs/api/openapi.json (the golden file TestOpenAPIGolden compares against).
openapi:
	go test ./internal/api -run TestOpenAPIGolden -update

# The single-page app (needs Node, see web/.nvmrc): web/build, gzip-twinned, size-checked.
web:
	cd web && npm ci --ignore-scripts && npm run check && npm run build

# Server plus Vite over HTTPS with a throwaway certificate (web/scripts/dev.sh).
dev:
	web/scripts/dev.sh

# Regenerate web/src/lib/api-types.ts from the OpenAPI golden.
web-types:
	cd web && npm run types

# Playwright + axe against bin/serverdock (run `make web build` first; first time:
# cd web && npx playwright install chromium webkit firefox).
e2e:
	cd web && npx playwright test

# The release targets need VERSION on the command line (make release-build VERSION=0.1.0 or 0.1.0-rc.1).
# A value from git describe (a commit, "-dirty") is never a release version.
define need_release_version
$(if $(filter command line,$(origin VERSION)),,$(error $@ needs VERSION on the command line, for example: make $@ VERSION=0.1.0))
endef
# The SemVer check of the release build (plan 0009 step 10a): the version is X.Y.Z or X.Y.Z-pre.release,
# and build/FLOOR is a plain X.Y.Z that is not above it. It prints only after the check has passed.
RELTOOL := go run ./internal/release/reltool
RELEASE_IMAGE ?= serverdock-release-build

# Build both release binaries (and the single-page app they embed) in the pinned build image
# build/release.Dockerfile, from this clean checkout, into $(DIST). CI and the maintainer run exactly this;
# the two results must be bit for bit the same (RELEASING.md). It needs Docker and a network; the image's
# inputs are pinned by digest and SHA-256, so the network only carries bytes that are checked.
release-build:
	$(need_release_version)
	$(RELTOOL) check-version --tag "v$(VERSION_STAMP)" --floor-file build/FLOOR
	@test -z "$$(git status --porcelain --untracked-files=all)" || { echo "release-build: the working tree has changes to tracked files or untracked files (Go records them in the binary as vcs.modified and compiles stray .go files); build a release from a clean checkout of the tag" >&2; exit 1; }
	docker build --platform linux/amd64 -f build/release.Dockerfile -t "$(RELEASE_IMAGE)" build
	docker run --rm --platform linux/amd64 --user "$$(id -u):$$(id -g)" -v "$(CURDIR):/src" -w /src \
		-e VERSION_STAMP="$(VERSION_STAMP)" -e FLOOR="$(FLOOR)" -e DIST="$(DIST)" \
		-e GIT_CONFIG_COUNT=1 -e GIT_CONFIG_KEY_0=safe.directory -e GIT_CONFIG_VALUE_0=/src \
		"$(RELEASE_IMAGE)" sh build/release-inner.sh

# The whole release in one command (RELEASING.md, "The one command"), run in your own terminal. It stops
# where only you can go on, and running it again continues. CHECK=1 only looks: no tag, no workflow.
release:
	$(need_release_version)
	bash build/release.sh $(if $(CHECK),--check) "$(VERSION)"

# Check a local rebuild against the CI draft before signing (RELEASING.md): the tag is signed by a key
# listed in docs/release-keys/tag-signers, the draft was built from the commit that the tag and this clone
# are at (an ancestor of local main; no tracked change, no untracked file), and the draft's manifest equals
# $(DIST)/serverdock-release.txt byte for byte. It needs `gh`, signed in as someone who can read the
# draft. It says OK only when every check has passed.
DRAFT_DIR ?= $(DIST)/draft
RELEASE_REPO ?= Docker-Hunterpedia/serverdock
release-verify:
	$(need_release_version)
	mkdir -p "$(DRAFT_DIR)"
	rm -f "$(DRAFT_DIR)/serverdock-news.txt"
	gh release download "v$(VERSION_STAMP)" -R "$(RELEASE_REPO)" --dir "$(DRAFT_DIR)" --clobber --pattern serverdock-release.txt --pattern serverdock-agent-release.txt --pattern serverdock-news.txt --pattern source-commit.txt
	$(RELTOOL) verify --repo . --tag "v$(VERSION_STAMP)" --draft-dir "$(DRAFT_DIR)" --local-manifest "$(DIST)/serverdock-release.txt" --local-agent-manifest "$(DIST)/serverdock-agent-release.txt" --local-news "$(DIST)/serverdock-news.txt"

# Write the release manifest for the four artifacts in $(DIST) (serverdock-linux-amd64,
# serverdock-linux-arm64, install.sh, docker.asc) at this VERSION (X.Y.Z, no leading v) and the
# floor from build/FLOOR. It refuses while the committed release keys are placeholders.
# Sign the result with a release key, then check it with `serverdock verify-manifest`
# (RELEASING.md, step 10b). It depends on release-install-script: the manifest lists the stamped install.sh.
release-manifest: release-install-script
	$(need_release_version)
	$(RELTOOL) check-version --tag "v$(VERSION_STAMP)" --floor-file build/FLOOR
	# The news file first: `make release` takes the two manifests as the sign of a finished build, so
	# they are written last.
	$(RELTOOL) news --version "$(VERSION_STAMP)" --changelog CHANGELOG.md --out "$(DIST)/serverdock-news.txt"
	go run ./internal/release/mkmanifest --version "$(VERSION_STAMP)" --floor "$(FLOOR)" --dir "$(DIST)"
	go run ./internal/release/mkmanifest --version "$(VERSION_STAMP)" --floor "$(FLOOR)" --dir "$(DIST)" --agent

# Write the release copy of install.sh (the security floor and both committed public keys filled in)
# and docker.asc into $(DIST). It refuses while the committed release keys are placeholders. The wrapper
# is part of the binary and carries no keys, so there is nothing to stamp in it.
release-install-script:
	$(need_release_version)
	mkdir -p "$(DIST)"
	go run ./internal/release/stampscript --floor "$(FLOOR)" --in build/install.sh --out "$(DIST)/install.sh"
	@# The copy embedded in the binary (stamped by build/release-inner.sh) must be this exact file.
	cmp "$(DIST)/install.sh" internal/installscript/data/install.sh
	cp build/docker.asc "$(DIST)/docker.asc"
