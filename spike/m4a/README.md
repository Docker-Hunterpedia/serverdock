# M4a step 1 spike (plan 0006, Revision 4)

Throwaway programs that check facts V1 to V20 about Caddy v2.11.9, certmagic
v0.25.6 and Pebble v2.10.1. They are not product code, are excluded from normal
builds by the `m4aspike` tag, and are kept as a record of the evidence quoted in
the plan.

Pebble and `pebble-challtestsrv` were built from the module cache source that
`go.sum` already pins (`github.com/letsencrypt/pebble/v2 v2.10.1`), with no
download:

    GOFLAGS=-mod=mod GOPROXY=off go build -o $BIN/pebble github.com/letsencrypt/pebble/v2/cmd/pebble
    GOPROXY=off go build -o $BIN/challtestsrv github.com/letsencrypt/pebble/v2/cmd/pebble-challtestsrv
    git checkout go.mod go.sum   # -mod=mod adds an indirect line; do not keep it

`PEBBLE_CERTS` is a directory holding Pebble's test `cert.pem`, `key.pem` and
`pebble.minica.pem` (from the module's `test/certs`).

    PEBBLE_BIN=... CHALLTESTSRV_BIN=... PEBBLE_CERTS=... spike/m4a/run.sh

`results.txt` is the output of one run; `testdata/` holds goroutine dumps
(function names and counts, with local paths removed).
