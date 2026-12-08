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
(cd web && npm ci --ignore-scripts && npm run build)

for arch in amd64 arm64; do
	GOOS=linux GOARCH=$arch CGO_ENABLED=0 go build -mod=readonly -tags spa -trimpath \
		-ldflags "-s -w -X main.version=$VERSION_STAMP -X main.floor=$FLOOR" \
		-o "$DIST/serverdock-linux-$arch" ./cmd/serverdock
done
ls -l "$DIST"
echo "built $DIST/serverdock-linux-amd64 and $DIST/serverdock-linux-arm64 in the build image"
