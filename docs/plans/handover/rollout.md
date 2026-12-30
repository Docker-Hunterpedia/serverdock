# Handover: plan 0062 (updating several servers, root helper on connected servers)

Branch `wip/rollout`. Work is paused. Read [the plan](../0062-rollout-to-servers.md) first.

## State

- Everything is committed. Nothing is released: the release job does not build `serverdock-host`, and it is not installed by anything.
- `go build ./...` passes.
- **The last full run of `go vet ./...` and `go test ./...` was stopped before it ran the packages that matter.** Only the touched packages were tested (below).
- `feat/phase-3a` was merged into this branch once. It has moved since (size limit 40 MB, ADR 0064; limits on what a child process says). A trial merge shows no text conflict. It was not merged and not tested.
- **Not ready to merge:** the full test run is missing, and no security review has seen the commits after `de3d902`.

## Done

- S1 (split of `internal/hostjob`): done and merged into `feat/phase-3a` earlier.
- `internal/hostbase`: the small parts of `internal/checks` that `hostjob` needs.
- `internal/hostroot` and `cmd/serverdock-host`: list by level, refusals, `on`/`off`/`status`/`uninstall`, journal user, four unit files, `read-helper` and `job-helper`. They answer `ping` and run `helper.update`. Every other listed name is refused as `unsupported`.
- Signed host manifest, `mkmanifest --host`, fetch, swap, way back, version floor.
- Agent ops `host_job`, `host_read`, `host_record`, capability `hostjob/1`, typed bounded decoders, also for the answers of `host_job` and `host_read`.
- The changes of the second and third security reviews, with tests.
- The download by `curl` without root (all ten conditions below). `internal/release/httpfetch` holds the HTTP download of the panel and the agent; the retired-key rule is in `internal/release`.

## Open review points

The third security review was "approved with required changes". All three required changes and "should" points 1 to 4 are built. Should 5 is guide text and has no guide yet:

- Removing a server in the panel does not take the level away on that server. Tell root to run `sudo serverdock-host uninstall` (or `off`) there.

The same guide must say: updating the helper needs `curl`, and does not work through a proxy.

### Conditions for parts that are not built

From the third review:

- `HostJobResult` and `HostReadResult`: strict decoders before the first caller. **Built** (`hostjob.DecodeSent`, `hostjob.DecodeReadReply`). The hub must use them.
- `uninstall` and `off` close and remove the two sockets and unit files before `userdel`, only files with our header, never on a machine with its own panel. **Built.**
- Two homes: when a panel is installed on a server that has a level, the level is refused; when that panel is uninstalled it comes back and nobody was asked. **The panel's installer must remove `host-level`. Not built.**
- `helper.update` goes through `Gate.Check` before `Updater.Update`. **Built.**

From the second review, for the move of the jobs out of `cmd/serverdock`:

- `CheckHostJob` accepts the whole table, also `terminal.set`, `folder.allow` and `repair.*`. Only `Gate.Check` refuses them. Call `Gate.Parse` (both, in this order); nothing else calls `CheckHostJob`.
- `Repeat` before the run lock and again under it, before `Begin`; `Begin` gets `Hash`.
- A "running" answer of `Repeat` goes through `Decide`: a killed helper leaves "running" behind.
- A damaged record is an empty one. For `server.restart` and `updates.install`, D9.5 must hold: no resend after 10 minutes. **Open.**
- `ping` on the job socket is answered without the run lock.

Open ticks in the plan also name: the installer writes the level before it calls `Updater.Install`, and it checks for `curl` before it writes the level.

### The ten conditions for `curl` (built; keep them true)

1. No root while downloading: user and group 65534, no other group, `Pdeathsig` SIGKILL. If root cannot be given up, there is no download.
2. `curl` gets no file (no `-o`, `-O`, `-J`, `--create-dirs`). It writes to a pipe. Root reads with its own limit, hashes while writing to a file opened with `O_EXCL|O_NOFOLLOW`, and ends the process when there is too much. stdin is `/dev/null`; stderr is cut short and goes to root's journal only.
3. Fixed path `/usr/bin/curl`. After resolving links: a regular file, owned by root, not writable by group or others, and the same for every folder above it.
4. Environment made from nothing: `LC_ALL=C`, `HOME=/nonexistent`, folder `/`. Also `--noproxy '*'`. A proxy, if ever wanted, comes from root's `agent.env`, checked.
5. `-q` first. Then `--fail --silent --show-error --location --max-redirs 5 --proto =https --proto-redir =https --tlsv1.2 --globoff --noproxy * --connect-timeout 15 --max-time N --max-filesize N --user-agent serverdock-host --url URL`. Never `-k`, `--netrc`, `--config`, `--compressed`, `--remote-*`, a cookie or a secret header.
6. https only, also for the first address. No switch in the released program.
7. Time limits from outside too (60 s for small files, 20 minutes for the program), `--max-time` a bit shorter, `--speed-limit 1024 --speed-time 60`.
8. Order: both small files, signature, floor, name and size; then the program. Exit 0 and exact size and SHA-256, else nothing is kept.
9. `curl` missing or refused: found before anything changes and before the 10-minute stamp; own reason (`no_curl`), shown in `status`. No other tool, no unchecked way. The helper in place keeps working.
10. One place, pinned: the fetcher is an interface; a test pins arguments and environment; `serverdock-host` links neither `net/http` nor `crypto/tls`.

Known limit: where root cannot become user 65534 (a user namespace that does not map that id, as in some unprivileged containers), starting `curl` is refused and nothing is downloaded. The reason shown there is the general `command_failed`, not a clear one. The maintainer asked to be told about such places; whether this needs more is open.

## Sizes (gzip)

- `serverdock-host`: 2.23 MB amd64, 2.01 MB arm64. Limit 2.5 MB.
- Slim agent: 4,261,464 bytes amd64, measured before the download code moved to `httpfetch`; not measured again.

## Tested and not tested

Tested:

- `go test` of `internal/hostroot`, `internal/hostjob`, `cmd/serverdock-host`, `internal/release`, `internal/release/httpfetch`, `internal/agentupgrade`, `internal/agentcmd`, `internal/agentops`; `go vet` of these and `cmd/serverdock`; fuzz of the decoders for 40 s (before the two new ones).
- By hand in systemd containers (Debian 12 and 13, Ubuntu 22.04, 24.04, 26.04): `on`, sockets, `ping`, refusals, a real update over https with a test authority and a throwaway key, `no_curl`, `off`, `uninstall`.

Not tested:

- A full `go vet ./...` and `go test ./...` on the final commit. As root, 8 tests of `cmd/serverdock` are known to fail.
- The end-to-end run is not a test in the repository.
- `TestCurlRunsAsNobody` needs root, so it is skipped where tests run without root.
- arm64 was built, not run. A real server was not used.

## Not built

- Moving the other jobs and reads out of `cmd/serverdock` (waits for the firewall work and for the maintainer's word).
- Release job for `serverdock-host`; `--host` of the agent installer; the units' extra protection (`Refused` has no caller yet).
- Steps S6 to S11, the guide and the CHANGELOG entry.

## Next step

1. Merge `feat/phase-3a`, then run `go vet ./...` and `go test ./...`.
2. Check the new limits on child process output against `internal/hostroot/curl.go` and `run.go`.
3. Security review of everything after `de3d902`.
4. After the firewall merge: `hostjob` will import `internal/hostfw`, which imports `internal/checks` in three files. They must use `internal/hostbase`, or `TestDeps` of `serverdock-host` fails.
