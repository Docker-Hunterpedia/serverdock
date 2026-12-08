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
GOVULNCHECK_VERSION := v1.10.0

.PHONY: build test lint vuln fmt bench openapi web dev web-types e2e screens release-manifest release-install-script
# build embeds the real app when web/build exists (run `make web` first); without
# it the binary has the placeholder page and `serverdock version` says ui=placeholder.
build:
	CGO_ENABLED=0 go build $(if $(wildcard web/build/index.html),-tags spa) -trimpath -ldflags "$(LDFLAGS)" -o bin/serverdock ./cmd/serverdock
	@bin/serverdock version

test:
	go test -race ./...

lint:
	@test -z "$$(gofmt -l .)" || (gofmt -l . && exit 1)
	go vet ./...

vuln:
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

fmt:
	gofmt -w .

bench:
	bench/run.sh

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
# cd web && npx playwright install chromium webkit).
e2e:
	cd web && npx playwright test

# Preview the website's screenshots (plan 0014): builds the web UI and the binary, then runs the capture
# into a scratch folder (SCREENS_OUT, default /tmp/serverdock-screens), never into site/public/screens/.
# Local captures differ from CI in fonts and rendering: only the CI artifact `site-screens` may be committed.
SCREENS_OUT ?= /tmp/serverdock-screens
screens: web build
	cd web && npx playwright install chromium && SCREENS_OUT=$(SCREENS_OUT) npm run screens
	@echo "preview written to $(SCREENS_OUT); commit only the CI artifact (see CONTRIBUTING.md, Refresh screenshots)"

# Write the release manifest for the four artifacts in $(DIST) (serverdock-linux-amd64,
# serverdock-linux-arm64, install.sh, docker.asc) at this VERSION (X.Y.Z, no leading v) and the
# floor from build/FLOOR. It refuses while the committed release keys are placeholders.
# Sign the result with the hardware key, then check it with `serverdock verify-manifest`
# (RELEASING.md, step 10b). It depends on release-install-script: the manifest lists the stamped install.sh.
release-manifest: release-install-script
	go run ./internal/release/mkmanifest --version "$(VERSION_STAMP)" --floor "$(FLOOR)" --dir "$(DIST)"

# Write the release copy of install.sh (the security floor and both committed public keys filled in)
# and docker.asc into $(DIST). It refuses while the committed release keys are placeholders. The wrapper
# is part of the binary and carries no keys, so there is nothing to stamp in it.
release-install-script:
	mkdir -p "$(DIST)"
	go run ./internal/release/stampscript --floor "$(FLOOR)" --in build/install.sh --out "$(DIST)/install.sh"
	cp build/docker.asc "$(DIST)/docker.asc"
