# The release build image (plan 0009 D21 item 1, ADR 0017). It is a trust root: the binaries a release
# ships are built in it, by CI and again by the maintainer from a local clone, and the two must be
# bit for bit the same. Every input is pinned:
#
#   - the Debian base by the digest of its linux/amd64 image manifest (the image index digest would
#     let the registry pick the platform). Both sides build with --platform linux/amd64; the arm64
#     binary is cross-compiled by Go (CGO_ENABLED=0), so no arm64 image is needed.
#   - Go and Node as tarballs fetched over https and checked against the SHA-256 written here.
#     The Go values are from https://go.dev/dl/?mode=json, the Node values from
#     https://nodejs.org/dist/v24.18.0/SHASUMS256.txt, both read on 2026-12-08.
#   - GOTOOLCHAIN=local (the toolchain below is the only one; go.mod's "go 1.27" is satisfied by it and
#     nothing is ever downloaded to replace it) and -mod=readonly (go.mod and go.sum are never changed).
#   - GOWORK=off: a go.work file in the tree (the tree is refused when it has untracked files, but the
#     image does not rely on that) cannot change which modules are built.
#
# Changing any digit below is a reviewed pull request (RELEASING.md, "Bumping the build image"): copy
# the new values from the same two sources and from the registry (the amd64 entry of the image index
# of debian:13-slim: `curl -H 'Accept: application/vnd.oci.image.index.v1+json' .../manifests/13-slim`),
# update web/.nvmrc together with NODE_VERSION, and run TestReleaseBuildImagePins.
#
# The apt packages are build tools that cannot change the bytes of a binary (make, git, curl, the CA
# certificates): Go and Node are the tools that do, and they are not from apt. apt checks Debian's
# signatures; a package that changed what it builds would show up as a difference in `make release-verify`.
FROM debian:13-slim@sha256:ab3b3c8c5159eebfca4376430132d53c4d425f869c765ecbe47177a030da575d

RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl git make \
 && rm -rf /var/lib/apt/lists/*

# Go 1.27.4 (any 1.27.x satisfies go.mod's "go 1.27"; CI's setup-go takes the newest 1.27.x too).
RUN curl --proto '=https' --tlsv1.2 -fsSL -o /tmp/go.tgz https://go.dev/dl/go1.27.4.linux-amd64.tar.gz \
 && echo "7226736c2339719cda28fbf3a54d71aa63bcefe376e98cef00034268dab24840  /tmp/go.tgz" | sha256sum -c - \
 && tar -C /usr/local -xzf /tmp/go.tgz \
 && rm /tmp/go.tgz

# Node 24.18.0 (web/.nvmrc).
RUN curl --proto '=https' --tlsv1.2 -fsSL -o /tmp/node.tgz https://nodejs.org/dist/v24.18.0/node-v24.18.0-linux-x64.tar.gz \
 && echo "783130984963db7ba9cbd01089eaf2c2efb055c7c1693c943174b967b3050cb8  /tmp/node.tgz" | sha256sum -c - \
 && tar -C /usr/local --strip-components=1 -xzf /tmp/node.tgz \
 && rm /tmp/node.tgz

ENV PATH=/usr/local/go/bin:/usr/local/bin:/usr/bin:/bin \
    GOTOOLCHAIN=local \
    GOFLAGS=-mod=readonly \
    GOWORK=off \
    GOTELEMETRY=off \
    CGO_ENABLED=0 \
    NPM_CONFIG_UPDATE_NOTIFIER=false \
    NPM_CONFIG_FUND=false \
    NPM_CONFIG_AUDIT=false

WORKDIR /src
