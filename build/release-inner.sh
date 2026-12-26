#!/bin/sh
# Runs inside build/release.Dockerfile's image (`make release-build`): builds the single-page app from
# the lockfile and both release binaries from the mounted source tree, into $DIST. It must stay a
# straight line of commands with no input from outside the tree except what it names: the two ldflags
# values and the output folder come in through the environment.
set -eu

: "${VERSION_STAMP:?}" "${FLOOR:?}" "${DIST:?}"
# The folder is cleared below, so its name is held to one plain word.
case $DIST in
"" | *[!A-Za-z0-9_-]*) echo "release-inner: DIST must be one plain folder name, not $DIST" >&2; exit 1 ;;
esac

# Home, caches and npm's cache live under /tmp: the container runs as the caller's uid, which has no home.
HOME=/tmp/sd-home
GOCACHE=$HOME/gocache
GOMODCACHE=$HOME/gomod
NPM_CONFIG_CACHE=$HOME/npm
export HOME GOCACHE GOMODCACHE NPM_CONFIG_CACHE
mkdir -p "$GOCACHE" "$GOMODCACHE" "$NPM_CONFIG_CACHE"

echo "build image: $(go version), node $(node --version)"

# A release must embed an app it built itself from this commit, never a leftover one (CONTRIBUTING.md).
rm -rf web/build "$DIST"
mkdir -p "$DIST"
# SvelteKit stamps a version name into the app, by default the build's timestamp, and the app is embedded in
# the binary. The commit id is used so that two builds of one commit agree whatever VERSION they are given
# (the plan's reproducibility check builds one commit twice; a VERSION-based stamp would also tie the app
# bytes to a name the tag can change). web/vite.config.ts reads SD_WEB_VERSION.
SD_WEB_VERSION=$(git rev-parse --verify HEAD)
case $SD_WEB_VERSION in *[!0-9a-f]* | "") echo "release-inner: git rev-parse HEAD did not give a commit id" >&2; exit 1 ;; esac
export SD_WEB_VERSION
(cd web && npm ci --ignore-scripts && npm run build)

# The installer that `serverdock servers install` sends to a remote host is the release's own stamped
# install.sh (plan 0032 D3): it is stamped into the embed path before the build, from the committed public
# keys and the floor, exactly as `make release-install-script` stamps dist/install.sh (which the Makefile
# then compares with it). While the committed keys are still placeholders (a dry run before the keys are
# committed) the stamp is refused and the binary embeds none: `servers install` then refuses to run.
rm -f internal/installscript/data/install.sh
if go run -mod=readonly ./internal/release/stampscript --floor "$FLOOR" --in build/install.sh --out internal/installscript/data/install.sh; then
	echo "stamped the embedded installer"
else
	rm -f internal/installscript/data/install.sh
	echo "release-inner: the release keys are placeholders: this build embeds no installer" >&2
fi

for arch in amd64 arm64; do
	GOOS=linux GOARCH=$arch CGO_ENABLED=0 go build -mod=readonly -trimpath \
		-ldflags "-s -w -X main.version=$VERSION_STAMP -X main.floor=$FLOOR" \
		-o "$DIST/serverdock-agent-linux-$arch" ./cmd/serverdock-agent
	GOOS=linux GOARCH=$arch CGO_ENABLED=0 go build -mod=readonly -tags spa,nobadger,nomysql,nopgx -trimpath \
		-ldflags "-s -w -X main.version=$VERSION_STAMP -X main.floor=$FLOOR" \
		-o "$DIST/serverdock-linux-$arch" ./cmd/serverdock
done
ls -l "$DIST"
echo "built $DIST/serverdock-linux-{amd64,arm64} and $DIST/serverdock-agent-linux-{amd64,arm64} in the build image"
