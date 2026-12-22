# Bench image: the shipped binary on distroless, run as nonroot (uid 65532).
# Build context is the repository root:  docker build -f bench/Dockerfile .
FROM golang:1.27@sha256:205c7636d74e0ffbe3d007162df7d74f859f5a8c8322dfb9f907977686c126cf AS build
WORKDIR /src
COPY . .
ARG VERSION=bench
# No separate `go mod download`: it fetches every module in the graph, while
# `go build` only fetches the modules the binary imports. Cache mounts keep
# repeat builds fast.
# The shipped binary embeds the real app (-tags spa): web/build must exist in the
# context (CI downloads the web job's artifact; locally run `make web`), and the
# build fails unless the binary reports ui=spa.
RUN test -f web/build/index.html || { echo "web/build is missing: run 'make web' (or download the web artifact)"; exit 1; }
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -tags spa,nobadger,nomysql,nopgx -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/serverdock ./cmd/serverdock \
 && /out/serverdock version | grep -q ' ui=spa$' \
 && mkdir -p /out/data /out/debug && chmod 700 /out/debug
# The slim worker agent (plan 0032, scenario 3): same release flags, and its version must be the
# server's, so the bench never measures a stale build.
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/serverdock-agent ./cmd/serverdock-agent \
 && test "$(/out/serverdock-agent version)" = "serverdock-agent ${VERSION}" \
 && test "$(/out/serverdock version | head -n1 | cut -d' ' -f2)" = "${VERSION}"

FROM gcr.io/distroless/static:nonroot@sha256:aafe993665bf6200db38a02c11a9351e782a84b6a45e7f33b6695638c88e3931
COPY --from=build /out/serverdock /serverdock
COPY --from=build /out/serverdock-agent /serverdock-agent
# Writable data dir for the nonroot user (distroless has no usable HOME).
# ServerDock refuses to start unless DATA is 0700 and owned by the running uid. The image's data path
# is /data, so `admin reset` in a container names it: admin reset --data /data --yes (docs/security.md).
COPY --from=build --chown=65532:65532 --chmod=0700 /out/data /data
# Mount point for the debug unix socket's directory (0700, nonroot-owned): a
# named volume mounted here inherits these permissions.
COPY --from=build --chown=65532:65532 --chmod=0700 /out/debug /debug
USER 65532:65532
ENTRYPOINT ["/serverdock"]
CMD ["server", "--data", "/data"]
