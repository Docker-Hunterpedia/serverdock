# Plan 0005 — Phase 1 M3b: service configuration

**Status:** APPROVED (2026-11-28), Revision 1 plus round-2 fixes. Step 1 implemented ([Revision 2](#revision-2-step-1-implemented)); step 2 implemented ([Revision 3](#revision-3-step-2-implemented)); step 3 implemented ([Revision 4](#revision-4-step-3-implemented), review fixes in [round 1](#revision-4-review-fixes-round-1)); step 4 implemented ([Revision 5](#revision-5-step-4-implemented), review fixes in [round 1](#revision-5-review-fixes-round-1)); step 5 implemented ([Revision 6](#revision-6-step-5-implemented), review fixes in [round 1](#revision-6-review-fixes-round-1) and [round 2](#revision-6-review-fixes-round-2)); steps 6 and 7 implemented together ([Revision 7](#revision-7-steps-6-and-7-implemented), review fixes in [Revision 7, review fixes](#revision-7-review-fixes)); steps 8 and 9 implemented together ([Revision 8](#revision-8-steps-8-and-9-implemented); reviewed, fixes in [Revision 8, review fixes](#revision-8-review-fixes)). Steps 10 to 12 implemented together on branch `m3b-b` ([Revision 9](#revision-9-steps-10-to-12-implemented); reviewed, fixes in [Revision 9, review fixes](#revision-9-review-fixes)). Steps 13 and 14 implemented together on branch `m3b-ui` ([Revision 10](#revision-10-steps-13-and-14-implemented); reviewed by `reviewer`, `accessibility` and `security`, approved after the fix round, CI green at `d3f4ed7`). **Step 15 (record and close) is done ([Revision 11](#revision-11-step-15-record-and-close), merged into `phase-1-m3b` as `4747dd6`, reviewed, fix round after it): all 15 steps are implemented and reviewed. Still open: the maintainer's manual screen-reader pass for the steps 13 and 14 screens. The final CI run on PR #15 is green at `f369736` (see the CI line at the end of Revision 11).** `reviewer`, `security` (required), `systems` (required, including the network-join decision, [Revision 1](#revision-1-review-fixes) item B1) and `footprint` approve. The maintainer accepted every recommended answer and the R3 trade-off ([answers](#questions-for-the-maintainer)). Entry gate met (2026-11-28): PR #6 (M3a) merged as `206f189`, and plan 0002 Revision 1 with the S4 re-base and the recorded CI bench (PR #7) merged as `8ad0a06`.

**Author:** planner (AI) · **Date:** 2026-11-28

**Roadmap:** Phase 1, milestone M3b of [plan 0002](0002-phase-1-mvp-solo.md). It is run order 4 and part of the **early usable version** together with M3a, M4a and M7a (plan 0002 Revision 1). It serves these roadmap items (plan 0002 Part C numbering):
- **8** "env vars & secrets (encrypted, audited reveal)": the M3b part. Secretbox exists since M2.
- **12** "private registry credentials; persistent volumes; per-project network with service DNS": all of it.
- **14** "per-app CPU/RAM limits": the M3b part. Stop-first and draining are M3a.
- **15** "deploy context variables": the M3b part.
- **17** "Docker RC in CI; Docker version-change warning": the M3b part.
- **23** "accessible, phone-usable UI": the new screens.

This plan is AI-written and not confirmed by the maintainer.

**Binding inputs:**
- **Plan 0002:**
  - phase-wide rules 1–11;
  - the M3b section, listed in [Traceability](#traceability);
  - the footprint allocation and its re-base rule;
  - Revision 1: early use is for apps with disposable or externally backed-up data until M6;
  - "M3b adds known secret-store values" to redaction.
- **Plan 0004:** the notes for plan 0005, and the M3b follow-ups in Revisions 8, 10, 17 and 21, listed in [Traceability](#plan-0004-hand-offs--where).
- **[`docs/security.md`](../security.md) Draft 4:**
  - the A4 rows "Planned (M3b)";
  - the accepted risks: no per-container limits until M3b, N13, deploy logs holding app credentials, and registry hosts checked only cosmetically;
  - the A6 row "Secrets in logs".
- **[Research 06](../research/06-docker-pre28-unpublished-ports.md):** the Docker < 28 warning and the `nat-unprotected` refusal.
- **ADRs:**
  - 0004 (with addendum A), 0008, 0009 and 0010;
  - [0011](../decisions/0011-footprint-ceiling.md): tripwires S2 80 MB and S4 50 MB;
  - [0012](../decisions/0012-docker-client-and-op-protocol.md).
- **The M3a code at `5eded76`:**
  - `internal/secretbox`;
  - `internal/policy`: `CheckCreate`, refs, addresses;
  - `internal/deploy`: snapshot v1, `BuildCreate`, the runner, `restoreOld`, the boot pass `interrupted.go`, the reconciler, deploy logs;
  - `internal/agentops`;
  - `internal/agent`: `MaxRequestLine` is 64 KiB, and request lines are encoded with `json.Marshal`;
  - `internal/agent/dockerapi`: `NetworkEnsure`, `Client.Info`;
  - `internal/actions`: `system.docker` calls `dockerapi.Client.Info` directly;
  - `internal/redact`: `redact.New`;
  - migrations 0001–0004.
- **Maintainer decisions** of 2026-11-27.
- **The M3a CI bench on PR #6** (2026-11-28; median of per-run medians), the M3b baseline:
  - **S2 live watcher 54.0 MB;**
  - **S4 46.5 MB;**
  - idle CPU 0.00 %;
  - binary 20.0 MB gzip.

## Revision 1 (review fixes)

Each round-1 item and where it landed:

| # | Finding | Where it landed |
|---|---|---|
| **B1** | A candidate that joins the project network only after its health gate cannot reach `db` by name while it is checked. Apps that connect at start would fail every deploy. | **Decision: the candidate joins the project network at create time, with its service alias.** The reason is in [Per-project network](#per-project-network-and-service-dns). The `attach` stage and the `network_connect` op are dropped. `CheckCreate` allows two endpoints. Goal 5 is reworded. `TestCandidateReachesPeersByNameDuringItsHealthGate` is added in step 9. |
| 1 | SQLite cannot `ADD COLUMN … UNIQUE` | `projects.subnet` is a plain column. The partial unique index `projects_subnet` covers rows `WHERE subnet IS NOT NULL`. |
| 2 | Mounts, limits and no-new-privileges were read at run time | These are now frozen in snapshot v2 at enqueue, for deploy, redeploy and rollback. The effective strategy and `timeout_s` are computed from the recorded mounts. The runner builds only from the snapshot. `pending_changes` compares against the active snapshot. Tests are in step 7. |
| 3 | Attach failure under stop-first; boot-pass rule; kill -9 at attach | There is no attach stage any more. A project-network failure is a create failure: blue-green removes the candidate; stop-first goes through `restoreOld` and ends `app_safe` yes or `previous_version_down`. There is no new stage, so `interrupted.go` gets no new rule. The old container keeps its project endpoint (tested). Step 9 adds blue-green and stop-first variants and kill -9 at `start` with two networks. |
| 4 | `env_set` pointer rules | No new version when the set equals the current one. When it equals the live version, the service points back at the live version. `applied` means "current is live". A mismatched `base_version` returns 409. |
| 5 | Project network pool and races | Each project gets the first free /25 of `10.250.0.0/16`, in one `WriteTx` with `UPDATE … WHERE subnet IS NULL`. The plan says what happens when nothing is free. `meta.project_pool` and the /18 pool are dropped; `--project-pool` stays only as an escape hatch. The network is removed only after `deleteRows` actually deleted the project row (decided in the same transaction, removed after it commits). Ensure re-runs once on not-found. A 409 means inspect and compare. A new resync rule, `reconciler.remove_network`. An overlap refuses only that project. A race test covers delete versus a new service. |
| 6 | `delete_volumes` | Order: containers → volumes → rows. `delete_volumes` travels in the payload, and Delete again asks again. A volume in use is reported "kept: in use". Detached rows are kept with `detached_at`. `volume_remove` checks the service id. `volume_ensure` refuses any driver other than `local`. `CheckCreateAgent` ties the volume's `s<id>` to the container's service label. |
| 7 | OOM | `services.last_oom_at`, written from the `oom` event at most once a minute per service. The claim that inspect can recover a missed OOM is dropped (step 2 confirms `OOMKilled` is cleared on restart). The plan states that an OOM during an events gap can be missed. The "was restarted" wording is fixed. |
| 8 | `admin reset` with a wrong key | Refused with app ciphertexts and a missing **or wrong** key unless `--forget-app-secrets`. The `LoadOrCreate` messages are reworded. The `env_lost` flag. `ON DELETE RESTRICT` on `env_version_id`. Env is loaded `WHERE id = ? AND service_id = ?`. |
| 9 | There is no `info` op | The control plane's direct `dockerapi.Client.Info` is the one source of host facts. `system.docker` is marked changed. The version is parsed leniently. A failed `Info` never fails a resync. Recovery steps for a `nat-unprotected` M3a network. |
| 10 | Redactor | Built on `redact.New`, streaming with hold-back. It also covers line pieces of multi-line secrets and the cleaned, JSON-escaped and `%q` forms. Redaction runs before truncation. It fails closed. A failed `AuditRead` intent returns no log. Each case has a test. The sentinel wording is fixed. |
| 11 | Env cap definition | The cap is the exact byte length of the `json.Marshal` request encoding (HTML escaping on). It is enforced at `env_set` and `services.create`, and the agent measures the same thing. A worst-case test checks against `agent.MaxRequestLine`. Memory per deploy is stated. |
| 12 | Bind mounts | A denied set of real paths, with ancestors refused. The check applies to resolved sources. Overlapping sources are refused. The resolved path is sent, and the agent re-resolves it. Refused when ServerDock runs in a container. Owner and "other"-bit rules. Printable paths only. `nosuid` and recursive read-only are documented. The accepted risk is rewritten. A new A5 row. |
| 13 | `keep` and the secret flag | `keep` requires `secret: true`. The flag comes from the decrypted document. |
| 14 | New service with env | `services.create` (changed) takes `env`, with values tagged `sd:"secret"`, in one transaction. A sentinel covers its audit rows. Deploy now falls back to `services.deploy`. |
| 15 | Rollback env and write tokens | A `write` token may roll back only to the current env version; otherwise `admin` is needed, checked in the enqueue transaction. The dialog warns. |
| 16 | Admin can read every secret | New accepted risk. QM3b-11 (fresh 2FA, no tokens, for `set_source`, image changes through `update` and rollback to another repository on services with a bind mount). |
| 17 | Footprint | Full S4 after step 4; QUICK S4 and a goroutine diff in step 4. `footprint` reviews steps 4, 7, 10 and 11, with S2 checks in 10 and 11. An events-filter test. Methods for S10 and S11. `deploys.log` peak. Per-job cost × 2 workers. SPA chunk sizes. RC CI triggers, with only stable required. QM3b-10 becomes a note. |
| NITs | — | AAD `service_env_versions/<service_id>/v<version>`, so there is no insert-then-seal; registries AAD by host. CHECK constraints. More registry ranges, and refusal if any resolved address is blocked; loopback needs the flag only. Env values out of agent errors. Container-name DNS. Isolation "with Docker's firewall rules on". Blue-green DNS in architecture.md. Queued M3a jobs keep their `timeout_s`. QM3b-6 amends plan 0002's exit item. Env and registry actions are registered only in step 7. Tagging all values secret is harmless. `docker network rm` is accepted. Reviews list matched to the steps. security.md updates in step 15. Docker Hub `serveraddress` checked in step 2. |

## Revision 2 (step 1 implemented)

**Step 1 is done on PR #15** (`phase-1-m3b`). The commits are:
- `b3aa838`: schema 0005, snapshot v2, secretbox columns, key rules;
- `4a53969`: collision-free ports for the kill -9 test;
- `d8c4527`: round-1 review fixes;
- `c4a54f0`: round-2 fix (honest decline message, trigger existence check).

### Implementation notes
- **Schema 0005** is the plan's SQL plus three amendments, all approved in review:
  - **`services.env_lost`** is its own column, `INTEGER NOT NULL DEFAULT 0 CHECK (env_lost IN (0,1))`.
    - Round 1 B1 (`systems`, `reviewer`) found that writing `env_lost` into `needs_attention` would overwrite `versions_kept` and `previous_version_down`. Those are safety flags. The slot also holds `delete_confirm_again`, a hint that every enqueue clears.
    - `--forget-app-secrets` sets `env_version_id = NULL, env_lost = 1` and never touches `needs_attention`.
    - The data model, the key section and the `services.get` row above are amended to match.
  - **Two triggers** refuse an `env_version_id` that is not a version of the same service: `services_env_version_own_insert` and `services_env_version_own_update` (`BEFORE UPDATE OF env_version_id`). NULL is allowed.
    - Consequence for step 7: `services.create` with `env` must insert the service, then the version, then set the pointer with an UPDATE, in one transaction.
  - A test asserts that both triggers and `service_env_versions_immutable` exist, on a fresh database and on `v5.db`. A later migration that rebuilds `services` and drops one of them fails loudly.
- **`v5.db`** is generated by `TestGenerateV5Fixture` (`go test ./internal/store -run TestGenerateV5Fixture -update-v5`). It copies `v4.db`, runs the real migrations, inserts rows with plain SQL, then runs `VACUUM INTO`.
- **Secretbox:**
  - `Columns()` is split into `AdminColumns()` and `AppColumns()`. `Columns()` is their union.
  - `CheckKey` returns KeyOK, KeyMissing, KeyWrong or KeyUnusable.
  - **When no key id is recorded**, `CheckKey` and `LoadOrCreate` compare the key file's id with the header key id of one stored ciphertext (`SQLMeta.CiphertextKeyID`, bytes 1–4). A mismatch is KeyWrong, so a wrong key is never adopted (a `security` round-1 finding).
  - `admin reset` keeps the recorded id when the key is KeyOK.
  - An unusable key file (mode 0644, wrong size, a symlink) refuses both the reset and the start when app ciphertexts exist, with or without `--forget-app-secrets`.
- **`admin reset`:**
  - The app-secrets check runs before the "Type reset" prompt, so the operator sees what would be lost before confirming. A running server's lock now fails before the prompt.
  - Because of that, `store.Open` runs first and may already have applied pending migrations, with its verified backup. Both decline messages now claim only what is true: "not confirmed; the reset was not done (no sign-in data, tokens or app secrets were changed)" (round 2, `reviewer` and `systems`).
- **Snapshot v2:** `SnapshotVersion = 2`; `ParseSnapshot` reads v1 as v2. Validate also refuses the same volume at two targets.
- **`policy` shape checks:**
  - `ValidateVolumeName`, `ValidateMountTarget`, `ValidateBindSourceShape`, `ValidateMemoryMB` and `ValidateCPUsMilli`.
  - A bind source with `,` or `:` is refused.
  - The real-path rules come in a later step.
- **The flaky kill -9 port (seen on PR #8):**
  - `testbin.ReserveAddrs(t, n)` returns n distinct loopback ports and keeps their listeners open until `release()`. It refuses a duplicate. `testbin.FreeAddrs(t, n)` reserves the ports together and then releases them. `FreeAddr` is removed, and its callers use `FreeAddrs`.
  - The kill -9 test reserves the server's two ports and the app's public port in two reservations that are open at the same time, so the three can never coincide.
  - **Limit:** the server binds a seeded service's public port at boot, not at the deploy's switch. So all three ports are released together just before the first server starts. A short window remains in which another process's `:0` bind or outbound connection could take one. It no longer comes from ServerDock's own port picker.
  - Test: `internal/testbin/ports_test.go`.

### Results (local, at `c4a54f0`)
- `go build ./...` passes. `go vet ./...` is clean with default, `-tags integration` and `-tags testhooks`.
- `go test -race -count=1 ./...`: 24 of 24 packages ok.
- `-tags integration`: `internal/store`, `internal/deploy`, `internal/auth` and `internal/secretbox` are ok.
- All 15 tests named in step 1 exist and pass.
- Migrations fresh, from `v4.db`, and `v5.db` opening: 14 tests pass.
- `go test -race -count=50 ./internal/testbin` is ok.
- The kill -9 suite with `-race -count=3` (`SD_TEST_APP_IMAGE` set): 60 of 60 subtests pass, with no port collision.
- **QUICK S4 (scenario 4, one run each, from a clean worktree with temporary `vendor/` and cgroup shims, none committed):**
  - 48.9 MB at `4a53969`;
  - 49.3 MB and 49.4 MB at `c4a54f0`;
  - 50.1 MB on a re-run of `4a53969`.

  Idle CPU was 0.01 % and the binary 20.0 MB gzip -9. All gates pass.
  - The same commit varied by 1.2 MB, so these runs show noise on this machine, not a change. Step 1 adds no S4 path, no background work and no dependency.
  - The local numbers sit near the 50 MB tripwire for any commit. The CI bench (46.5 MB at M3a) stays the reference. The full S4 is due after step 4, as planned.

### Verdicts
| Reviewer | Round 1 (`d8c4527` fixes) | Round 2 (`c4a54f0` fix) |
|---|---|---|
| `reviewer` | REVISE (B1) | REVISE (decline wording), then **APPROVE** |
| `security` (required) | **APPROVE**; fix-now items: wrong key with no recorded id, the cross-service pointer, an unusable-key reset test | **APPROVE** (decline wording was a nit) |
| `systems` (required) | REVISE (B1; S1 trigger; S2 step-7 hand-off) | **APPROVE** (D1, decline wording, fixed in `c4a54f0`) |
| `footprint` | **APPROVE** (no S4 path, no background work, no new dependencies) | — |

### Follow-ups
- **Step 7:**
  - Re-check `services.env_lost` when a deploy runs, so a deploy queued before a forget fails closed. Add a test for it.
  - Refuse a snapshot whose `env_version_id` does not belong to the deploy's service.
  - `services.create` with `env` must insert the service, then the version, then set the pointer (because of the triggers).
  - A TODO in `internal/auth/adminreset.go` marks the spot.
- **Footprint:** check that the no-package-init test covers `policy`, `deploy` and `secretbox`.
- **Env version pruning:** env versions pile up with each save. Pruning, keeping those referenced by kept deploys, goes to a later step or to M8 cleanup.
- **Later migrations** that rebuild `services` must recreate the two `services_env_version_own_*` triggers. The existence test enforces this.

## Revision 3 (step 2 implemented)

**Step 2 is done on PR #15.** The commits are:
- `af02dbb`: dockerapi client methods and fake-daemon tests;
- `7525725`: integration tests;
- `8c68f89`: ADR 0012 addendum A;
- `1c3290d` and `5125cf4`: review fixes;
- `fb0b5a0`: test note;
- `7ed773c`: design-text amendments in this plan.

Before step 2, `origin/main` was merged in (`ccf06fd`: the scoped CI and `site/`).

### What step 2 built
- **Volumes:** `VolumeCreate` uses the local driver, requires labels and is idempotent. `VolumeInspect`. `VolumeRemove` never forces; a volume in use comes back as `ErrConflict`.
- **`NetworkRemove`:** inspects, then deletes by the full id (Docker matches id prefixes). It never forces. The Engine's 403 "has active endpoints" maps to `ErrConflict`.
- **`ProjectNetworkEnsure`:** an internal bridge, an explicit subnet and our labels.
  - It refuses a foreign network, another subnet, another driver, a non-internal network or a gateway mode other than `nat`.
  - A 409 on create leads to inspect and compare. A 409 followed by a 404 is `ErrConflict` ("changed while it was being created"). `NetworkEnsure` got the same fix.
- **Labels in the network list:** `NetworkSubnet.Labels`.
- **`ImagePullAuth`:** `X-Registry-Auth` on that request only, base64url and ≤ 4 KiB. The value is scrubbed in every encoded form (as-is, cleaned, JSON, `%q`, URL, the decoded `auth` field, base64 of `user:pass`) from error bodies, stream error lines and status lines, before cleaning and truncation. The client refuses redirects.
- **`Facts(ctx)`:** version, `DaemonAPIVersion` (the daemon's maximum, not the negotiated API), `MemTotal`, `NCPU`, `DockerRootDir`. Also `ParseEngineVersion` and `Pre28`, which read leniently.
- **`CreateSpec`:** `Env`, `Mounts` (with `BindOptions.Propagation`), `Memory`, `MemorySwap`, `NanoCpus`, `SecurityOpt`, and endpoint `Aliases`, for two endpoints at create.
  - The M3a create body is byte-identical (golden test).
  - `ContainerCreate` scrubs Env values of 4 bytes or more, in every form, from error text.
  - Nothing new reaches Docker before step 4: `policy.CheckCreate` still refuses the new fields.
- **Network creates set `gateway_mode_ipv4` and `_ipv6` to `nat` explicitly when the negotiated API is ≥ 1.48 (Engine 28).** Below that, the body is byte-identical. Without this, a `daemon.json` `default-network-opts` of `nat-unprotected` would make ServerDock refuse a network it had just created, and the recovery would loop.
- **The `nat-unprotected` refusal:** `ErrGatewayMode` (it also matches `ErrNetworkSettings`).
  - The message is ≤ 240 bytes: network, option, value, the exposure, and the docs pointer.
  - The recovery steps are in [architecture.md, Gateway mode recovery](../architecture.md#gateway-mode-recovery). They cover the `daemon.json` step first, quoted ids, that `docker rm -f` keeps named volumes, and the downtime.
  - `gateway_mode_ipv6` is ignored when IPv6 is off.
  - The boot pass no longer appends "running apps are not affected" for this cause, because those apps are exposed.
- **No load-time work in `dockerapi`:** its 7 package-level regexps are now hand-written validators, checked against the old patterns. The no-package-init test now covers `agent/dockerapi` and `agent/proxy`, and `policy` is on its "must" list. That answers the step 1 follow-up: `policy`, `deploy` and `secretbox` were already covered.
- **ADR 0012 addendum A** is accepted.

### Departures from the plan text, all approved
1. **`Facts` instead of extending `Info`.** `Info` is used by the agent and the actions interface, so step 7 switches to `Facts` and makes `Info` and `DataRoot` thin wrappers or removes them. The design text above is amended.
2. **`NetworkRemove` inspects first and deletes by full id.**
3. **Env scrubbing in the client already** (the plan had it in step 3). The threshold is 4 bytes; secrets are at least 8 bytes by input rule. Step 3 still owns the agent-level `TestCreateErrorsNeverEchoEnvValues`. The design text above is qualified.
4. **`ProjectNetworkEnsure` sets no Gateway, IPRange or `enable_icc`.** ICC on is what in-project DNS needs.
5. **The explicit `nat` mode at create, and the short error with the steps in the docs** (review fixes).
6. **A `pickSubnet25` test helper** for /25 overlap.

### Recorded findings (Docker 29.10.0, API 1.57; record tests in `integration_m3b_test.go`)
- **(a) Docker clears `OOMKilled` on restart.** Consequence for step 10, amended above: with `unless-stopped`, an OOM-killed candidate restarts within about 100 ms. So the health gate records `RestartCount` at its start and fails when it grows. The reason is `oom` only if an `oom` event for that container id arrived during the gate. Inspect stays as a backstop.
- **(b) A container on an internal network reaches host listeners on 0.0.0.0 through the gateway, but not outside addresses.** It has no default route. This is no host reach beyond B10's app-network gateway. ServerDock's own listeners are unaffected: the control socket is a unix socket and the agent listener uses mTLS. The real risk is third-party host listeners, such as a Docker TCP API. `security.md` B10 gains the project-network path and that example **in step 15**.
- **(c) A stopped container keeps both endpoints, and its alias resolves again after a restart.**
- **Cross-project isolation holds.** Project A's container cannot reach project B's container at B's app-network address or at B's project-network address. A peer on B's network can.
- **A network can be removed while only stopped containers reference it.** If it is then recreated under the same name, starting those containers fails ("network <old id> not found"). The design text above is amended: ServerDock never removes a project network while any container labelled `serverdock.project=N` exists, in any state. The accepted manual `docker network rm` case ends `previous_version_down` until a redeploy.
- **The Docker Hub `serveraddress`** is `https://index.docker.io/v1/` (the daemon's `IndexServerAddress`). It was **not verified with real Hub credentials**; step 6 keeps that note.
- **Service DNS on hosts with a search domain** (this caused the first CI failure):
  - On the CI runner, busybox `nslookup` on an internal-only network tried `peer.<search domain>`, got SERVFAIL from Docker's resolver (no upstream there) and failed. `--dns-option ndots:0` did not change it.
  - **busybox `nslookup` applies the search list itself, so it does not show how apps resolve.** Measured separately (Docker 29.10.0, a simulated search domain `example.invalid`): `getent hosts peer` resolves on **musl (Alpine)** and on **glibc (Debian)**, with a client that is internal-only and with one on both networks. Docker writes `ndots:0` into the container's resolv.conf, so real resolvers try the bare name first.
  - **Decision (`systems` and `reviewer`): no `DnsSearch` or `DnsOptions` on created containers.** Step 9's `TestServicesResolveEachOtherByName` must run on a host with a search domain, **without** `--dns-search .`, with a client on both networks, using one glibc and one musl image. If it fails, step 9 brings `DnsSearch: ["."]` back as a plan amendment with its cost stated: it drops the host search list and needs a new `CheckCreate` field. The step 2 tests keep `--dns-search .` only because their busybox clients are internal-only, and a code comment says so.

### Results
- **Local, at the head:**
  - `go build ./...` passes; `go vet` is clean with default, `integration` and `testhooks`.
  - `go test -race -count=1 ./...`: 24 of 24 packages ok.
  - dockerapi integration, run 3 times: 86 passed, 0 failed, 0 skipped each time.
  - All four named tests pass: `TestPullSendsRegistryAuthOnlyOnThatRequest`, `TestPullErrorNeverEchoesTheAuthHeader`, `TestNetworkEnsureRefusesNatUnprotected`, `TestInfoParsesVersionsLeniently`.
- **CI:**
  - `integration` failed on `8c68f89` (the search-domain issue above) and is fixed in `5125cf4`.
  - The `e2e` failures on superseded commits were cancelled runs.
  - bench-gate fails on a draft by design.
- **Binary** (`-trimpath -ldflags "-s -w"`, against `ccf06fd`): +45,056 bytes raw, **+18,424 bytes gzip -9** (19.79 MB).
- **QUICK S4** (scenario 4, one run each, from a clean worktree with temporary `vendor/` and cgroup shims, never committed):
  - `8c68f89`: 49.7 and 49.8 MB.
  - Alternating A/B: `ccf06fd` 50.0, `8c68f89` 49.9, `ccf06fd` 49.1, `8c68f89` 49.1 MB.
  - `5125cf4`: 49.3 and **50.5** MB.
  - Idle CPU was 0.01 % in every run, and all gates pass.
  - The 50.5 MB reading crosses the local 50 MB tripwire, which is a warning. The same commit varies by more than 1 MB on this machine, and step 1 code alone read 50.1 MB. The A/B pairs show no step 2 delta, and step 2 adds no S4 path, goroutine, timer or load-time work.
  - This machine reads about 2.5–3.5 MB above CI. The CI bench is the reference, and the full S4 after step 4 decides.
- **The RC leg was not run.** Downloading a second Docker engine was refused in this session. The newest RC (29.10.0-rc.2) is also older than the stable engine tested. **Step 12's first RC run must include `integration_m3b_test.go` and its record tests**, and its summary must say so when the test channel's newest build is older than stable. Until then, the findings above count as recorded on 29.10.0 stable only.

### Verdicts
| Reviewer | Round 1 (`8c68f89`) | Round 2 (`5125cf4`) |
|---|---|---|
| `reviewer` | REVISE (in-use network was not `ErrConflict`) | **APPROVE**, with F1–F3 recorded here |
| `security` (required) | REVISE (a scrub after cleaning and truncation leaked; the refusal text was cut off and claimed apps were unaffected; ADR wording) | **APPROVE** |
| `systems` | REVISE (gateway-mode default loop; text cut off; in-use network; Revision 3 content) | **APPROVE**, with this revision's content |
| `footprint` | REVISE (package-level regexps; test coverage) | **APPROVE** |

### Follow-ups
- **Kept from step 1** (not done now):
  - step 7: the run-time `env_lost` re-check; refuse a cross-service env version; create order (service, version, then pointer);
  - env version pruning.
  - *(Closed: the no-package-init coverage of `policy`, `deploy` and `secretbox` is confirmed.)*
- **Step 3:**
  - `volume_remove` and `network_remove` check the instance label and `serverdock.service` or `serverdock.project` before calling the client. `security` checks this in the step 3 review.
  - Avoid a second inspect race in `network_remove`: pass the checked id, or check labels in one inspect.
  - Default-deny network options; at least refuse `com.docker.network.bridge.trusted_host_interfaces`. Step 3 or step 9.
  - Record the daemon-wide `allow-direct-routing` in N13.
  - Replace the boot pass's message-text match for the gateway-mode cause (and `NetworkRemove`'s 403 match) with a distinct agent error code when the protocol changes. Keep the integration test that pins the Engine text.
- **Step 4 policy:**
  - `SecurityOpt` exactly `no-new-privileges:true`;
  - `MemorySwap` equal to `Memory`, never -1 (it is `omitempty`);
  - `Mount.Type` only `volume` or `bind`, with an allowlisted bind source and `rprivate` propagation;
  - the volume's `s<id>` tied to the container's own service label.
- **Step 7:** call `Facts` only, at events reconnect; make `Info` and `DataRoot` wrappers or remove them.
- **Step 8:** detect a missing project network after a create failure with `NetworkInspect`, not by message (a 404 also means a missing image).
- **Step 9:**
  - never remove a project network while a labelled container exists;
  - the DNS test as decided above;
  - `TestOtherProjectsCannotResolveOrReach` asserts both addresses;
  - document that host firewall rules written for a bridge name don't cover the per-project bridges.
- **Step 10:** the OOM gate design above.
- **Step 12:** the RC entry runs `integration_m3b_test.go` with the record tests, as above.
- **Step 15:**
  - `security.md` B10: the project-network gateway path and the Docker TCP API example.
  - `security.md` N13: `allow-direct-routing`.
- **Not in a plan step yet:**
  - `internal/agent` has a load-time `regexp.MustCompile` (`protocol.go`) and `reflect.TypeOf` (`v1.go`), so it is not yet in the no-package-init test.
  - The test's new `ParenExpr` skip also lets `(f)()` through; narrow it to conversions.

## Revision 4 (step 3 implemented)

**Step 3 is done on PR #15.** The commits are:
- `d1cbe15`: `dockerapi` `NetworkRemoveIf`, the project-network option check, `ValidRegistryAuth`;
- `efcced8`: the four agent ops, the pull `auth`, the bind re-resolve, the agent-level env scrub, and their tests;
- `5fd6ac1`: the integration test against a real daemon.

### What step 3 built
- **`volume_ensure {name, service}`.**
  - The Docker name must be exactly `sd-<install id[:8]>-s<service>-<short>`, with `<short>` passing `ValidateVolumeName`. A name of another service, another install, or a prefix lookalike (`s70` for `s7`) is `policy`.
  - An existing or new volume must be the `local` driver, with no options and exactly three `serverdock.*` labels (`managed=1`, our instance, `service=<id>`). A dropped, extra or differing `serverdock.*` label gives `refused_unowned`. Labels outside the `serverdock.` namespace are ignored (the client keeps only ours), so a foreign label beside our three does not make a volume foreign. *(Round 1 item 14: this is the chosen meaning; the first text said "exactly our three labels".)* Nothing is changed on a refusal.
  - Docker's create is idempotent, so the agent inspects first, then creates, then checks the volume it got back. `created` is true only when the inspect said not found.
- **`volume_remove {name, service}`.** The same name and ownership checks, then `VolumeRemove` (`force=0`). In use is `conflict`; missing is `not_found`.
- **`project_network_ensure {name, subnet, project}`.**
  - The name must be `serverdock-<id8>-p<project>` and the subnet a canonical IPv4 /25. Docker is not called otherwise.
  - A 409 on create leads to inspect and compare inside the client (step 2). The agent maps the refusals (foreign labels, another subnet, not internal, another driver, gateway mode) to `conflict`.
  - **Default-deny network options (step 2 follow-up):** the client now refuses an existing project network that carries any option outside an allowlist: the two gateway modes, `enable_icc`, and the `enable_ipv4` and `enable_ipv6` that Docker records on every network (read from a real 29.10.0 network). This covers `trusted_host_interfaces`, `host_binding_ipv4`, a masquerade switch and anything a daemon-wide `default-network-opts` adds. It is `ErrNetworkSettings`, so `conflict` on the wire.
- **`network_remove {name}`.**
  - Only a name that is exactly `serverdock-<id8>-p<N>` with a canonical N.
  - **One inspect (step 2 follow-up):** `dockerapi.NetworkRemoveIf` inspects once, runs the agent's check on that inspection, and deletes by the id it inspected. The check requires `managed=1`, our instance and `serverdock.project` equal to N (`refused_unowned` otherwise).
  - **It lists the project's containers in every state and refuses (`conflict`) when any exist** (the Revision 3 rule that ServerDock never removes a project network while a labelled container exists). It is never forced.
- **Pull auth.** `image_pull` takes an optional `auth`. It is checked with `ValidRegistryAuth` (base64url, at most 4 KiB) and refused with a fixed message, never echoing the value. It goes to `ImagePullAuth`, which sends it on that one request and scrubs it from every error. `Client.ImagePullAuth` is new; `ImagePull` calls it with `""`, so no caller changed.
- **Bind re-resolve at create.** For each `bind` mount the agent checks the source shape, runs `EvalSymlinks`, requires an existing directory, checks the shape of the resolved path, calls the new `Deps.CheckBindSource(resolved)` and puts the resolved path in a copy of the mounts. `CheckCreate` and Docker get the same bytes. **With no hook set (the default, and what `cmd/serverdock` wires today), a create with a bind mount is refused**, so bind mounts stay off until step 4 and step 8 give the hook its rules.
- **Env values out of errors, at the agent.** The `container_create` handler used the policy hook's own error text. It now uses the text the client returns, in which every env value has been removed in every encoded form. (Step 2 had added the client scrub; this closes the last path that bypassed it.)
- **Error mapping:** the new ops use the existing `fail` mapping unchanged.
- **Op table:** four new `LocalOnly` v1 ops with timeouts of 3 × 45 s for ensure and network removal and 2 × 45 s for volume removal. `TestRemoteOKAllowlistIsHelloAndLogs` and the table rule test still pass unchanged.

### Departures and choices to confirm
1. **`service` and `project` are JSON integers** in the new op arguments (the labels they become are decimal strings).
2. *(Superseded by round 1: the helpers now live in `policy`.)* **The name helpers live in `agentops`** (`VolumeName`, `ProjectNetworkName`), next to `NetworkName`. Step 4's `CheckCreateAgent` checks of `s<N>` and the project endpoint need the same parse and may use or copy them.
3. **The default-deny option check covers the app network and project networks** (maintainer decision of 2026-12-01, round 1; see the review fixes below). An MTU of 68 to 65535 is allowed on both, and the refusal points to recovery steps in `architecture.md`. *(The first version of this revision said the project network only. That was wrong: the check was already in `NetworkEnsure`, and no test showed it.)*
4. **No `Info`/`Facts` change.** Step 7 owns that.

### Results (local, macOS arm64, Docker 29.9.3 client)
- `go build ./...` passes. `go vet ./...` is clean with default, `integration` and `testhooks`.
- `go test -race -count=1 ./...`: 24 of 24 packages ok.
- Tests named in step 3, all present and passing: every op; `TestVolumeEnsureRefusesForeignDriverOrOptions`; `TestVolumeRemoveChecksTheServiceID`; `TestProjectNetworkEnsure409InspectsAndCompares`; `TestNetworkRemoveNeverForces`; `TestPullAuthNeverInAgentLogsOrErrors`; `TestCreateErrorsNeverEchoEnvValues`; `TestAgentSendsTheReResolvedBindPath`; `TestRemoteAgentServesNoNewOp`. goleak runs in the package's `TestMain`.
  - Extra tests: bad names and service ids; the project network's bad arguments and what it refuses to adopt; `NetworkRemove` touches only our project networks and keeps the network while any container of the project exists in each state; one inspect per removal; strict decoding of the four ops; `NetworkRemoveIf`; the option check; `ValidRegistryAuth`.
  - Three mutations were checked to fail the tests: using the policy hook's raw error, skipping the container check in `network_remove`, and not replacing the bind source.
- Integration (real Docker 29.10.0): `TestIntegrationVolumeAndProjectNetworkOps` passes, with and without an image for the in-use volume part; the `dockerapi` integration suite passes (`-tags integration -race`). The Docker RC was not run (as in step 2).
- **QUICK S4** (scenario 4, one run each; the bench ran from clean worktrees with `vendor/` and `web/build` added and no shims, none committed):

  | Commit | S4 VmRSS median |
  |---|---|
  | `289cbef` (base) | 48.7, 48.9 MB |
  | `5fd6ac1` (step 3) | 48.0, 50.6, 48.7 MB |

  - Idle CPU 0.01 % in every run; all gates pass.
  - The same commit varies by 2.6 MB, so no step 3 delta is visible. Step 3 adds no S4 path: the ops are request-scoped, with no goroutine, timer, cache, regexp or load-time work. Raw binary 50,987,168 bytes for both; **gzip -9 +4,519 bytes** in the bench image build (`-tags spa`, vendor). *(Round 1 correction: the cross-built figure for linux/amd64 is in the review fixes below.)*

### Follow-ups
- **Step 4:** plug `Deps.CheckBindSource` (the bind roots and denied set) into the agent wiring in `cmd/serverdock`, and add the agent's check that a `volume` mount's `s<N>` equals the container's service label and that the project endpoint number equals the project label. Until then `CheckCreateAgent` refuses mounts and a second endpoint, so the hook is not reached in production.
- **Step 8:** the Storage flows call `volume_ensure` and `volume_remove` with the names from `VolumeName`.
- **Step 9:** the runner calls `project_network_ensure` and `network_remove`. A create between `network_remove`'s container list and its delete is not blocked by the agent; the control plane must serialise a project's delete with its deploys (the step 9 race test).
- **Still open from Revision 3, not done here:**
  - the distinct agent error code for the gateway-mode cause (a protocol change; the boot pass and the `NetworkRemove` 403 match still read message text);
  - `security.md` B10 and N13 (`allow-direct-routing`), step 15;
  - `trusted_host_interfaces` on the M3a app network (*superseded by round 1: the check covers the app network too*).

### Open questions
*(Round 1: question 1, the option check on the M3a app network, was decided by the maintainer on 2026-12-01: keep it, allow an MTU, give recovery steps. Question 2 is answered below.)*
1. **Decided:** the app network is checked like project networks, with an MTU allowed and recovery steps.
2. **Accepted by `security` (round 1):** `volume_remove` inspects by name and deletes by name. Docker has no volume id, so a volume replaced between the two calls could be removed. It needs access to Docker, is never forced, and no id-based API exists. Step 8 serialises volume operations per service.

### Reviews required for step 3
`reviewer`, `security` (required), `systems`, `footprint`. `accessibility` is not needed (no UI).

## Revision 4, review fixes (round 1)

Verdicts on `5fd6ac1`: `footprint` APPROVE; `reviewer`, `security` and `systems` REVISE. Commits: `bdc14b0` (network options, removal, timeout), `a1a93b9` (policy helpers, auth, mount types), and this text.

**Maintainer decision (2026-12-01): keep the option check on the M3a app network, and do it properly.** `security` recommended it; `systems` and `reviewer` preferred removing it until step 9. The check was already in `NetworkEnsure` (no test failed without it, which the reviewer showed).

| # | Item | Done |
|---|---|---|
| 1 | MTU | `com.docker.network.driver.mtu` is allowed on both networks when it is a canonical integer from 68 to 65535. Anything else (`67`, `65536`, `big`, `+1500`, `1500 `, empty) is refused. |
| 2 | Recovery steps | The refusal ends with `docs/architecture.md#network-option-recovery` (new section; `dockerapi.OptionsDocs`), at most 240 bytes with the longest name and option. The boot `NetProblem` reason keeps the pointer and, like the gateway mode, does not say running apps are unaffected (`TestBootNetworkOptionReasonKeepsTheDocsPointer`). |
| 3 | Tests | `TestAppNetworkRefusesOptionsItDoesNotSet` (ten cases; removing the check fails it) and `TestMTUIsAcceptedOnTheAppNetworkAndOnProjectNetworks`. Real Docker 29.10.0: `TestIntegrationNetworkOptionsDefaultDenyAndMTU`. |
| 4 | Remove a just-created network | After a successful create, a failing check removes the network by the id Docker answered with (never forced, best effort). A network that already existed, or one found after a 409, is never removed. Fake-daemon test `TestNetworkCreatedByThisCallIsRemovedWhenItsCheckFails` (app network, project network, and the "existed" negative). **Not confirmed on a real daemon:** that a `default-network-opts` entry shows up in `Options`. Changing it needs a daemon restart, and a second engine could not be started here. The integration test pins that `-o` options, including the MTU, are reported in `Options`, and Docker's documentation says `default-network-opts` sets the same options. |
| 5 | Texts | Departure 3 and the open questions above, the volume-label wording (item 14), ADR 0012 (the "cannot make a fresh install refuse its own network" claim is replaced by the true statement and the removal rule), and `CHANGELOG.md` (an upgrade note). |
| 6 | `volume_remove` timeout | `VolumeRemove` has its own 5 minute timeout (`dockerapi.VolumeRemoveTimeout`, a client field in tests); the op budget is 6 minutes. **Recorded for step 8: a `timeout` from `volume_remove` means the state is unknown.** Inspect again, treat `not_found` as removed, and never show "kept" for it. |
| 7 | Helpers in `policy` | `VolumeDockerName`, `CheckVolumeDockerName`, `ProjectNetworkName`, `ParseProjectNetworkName`, `AppNetworkName`, `ValidObjectID`, with tests; `agentops` calls them and no longer has its own (`agentops.NetworkName` stays, as before). |
| 8 | `Created` | `VolumeResult.Created` is documented as advisory: it never drives cleanup or rollback. |
| 9 | Unchecked removal | `dockerapi.NetworkRemove` is deleted. `NetworkRemoveIf` needs a check (nil is refused before Docker is called, `TestNetworkRemoveNeedsACheck`). |
| 10 | Plan text | Step 9 gets the per-project RW lock; step 4 gets the volume ownership check before Docker at create; step 8 gets the service lock for volume operations and the unlabelled-volume recovery text. **For M6 backups:** restoring an older database resets `sqlite_sequence`, so project and service ids can be reused and an old volume of the same name could be adopted by a new service. A restore must list `sd-` volumes and either keep the id sequence ahead of every volume's `serverdock.service` or refuse to adopt. |
| 11 | Bind wording | The `resolveBinds` comment, the A5 row and the "Accepted" paragraph now say Docker mounts by path at every start, so the window runs from the re-resolve to any later start. Step 4 requires the owner and mode rules on every ancestor from the root (and each source) up to `/`. |
| 12 | Mount types | `resolveBinds` refuses any type other than `volume` and `bind` (`TestCreateRefusesAnyMountTypeButVolumeAndBind`). For step 4: `Propagation` may only be `rprivate` or unset, and a `volume` mount must name an ensured `sd-<id8>-s<N>-` volume (in the step 4 list). |
| 13 | Auth tied to the registry | The agent decodes the auth, takes `serveraddress`, normalises it (scheme, path, case; `index.docker.io`, `registry-1.docker.io` and `docker.io` are one) and requires it to equal the reference's host (no host is Docker Hub). A missing `serveraddress` is `invalid`; another registry is `policy`. Neither echoes the value. `TestPullAuthIsTiedToTheImagesRegistry` (eight accepted forms, seven refused, and no refused credential reaches Docker). |
| 14 | "Exactly three labels" | **Chosen: reword.** The client keeps only `serverdock.*` labels, so the rule counts those. A foreign label beside them is ignored (`TestVolumeOwnershipCountsOnlyServerdockLabels`); an extra `serverdock.*` label refuses. |
| 15 | Accepted risk | The `volume_remove` inspect-then-delete-by-name window is **ACCEPTED by `security`** (it needs Docker access, is never forced, and Docker has no id-based volume API). Step 8 serialises volume operations per service. |
| 16 | Test cleanup | The unused `forms[4]` is gone. |
| 17 | Binary size | Measured with `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" ./cmd/serverdock`, go1.27.4, at `289cbef` and at `a1a93b9`: raw 54,567,072 to 54,603,936 bytes (**+36,864**), gzip -9 19,708,959 to 19,723,657 bytes (**+14,698**). The footprint figure for `5fd6ac1` was +32,768 and +14,184; the rest is the option check, the removal of a created network, the auth check and the policy helpers. No dependency, goroutine, timer or load-time work was added. |

### Results (local)
- `go build ./...` passes. `go vet ./...` is clean with default, `integration` and `testhooks`.
- `go test -race -count=1 ./...`: all packages ok.
- Integration on Docker 29.10.0: `TestIntegrationNetworkOptionsDefaultDenyAndMTU`, `TestIntegrationNetworkEnsureRefusesNatUnprotected` and `TestIntegrationVolumeAndProjectNetworkOps` pass.

### Follow-ups added
- **Step 4:** the items in its list above (volume ownership before Docker at create; ancestors; `Propagation`; wiring `CheckBindSource`).
- **Step 8:** the service lock, the timeout rule (item 6), the unlabelled-volume recovery text.
- **Step 9:** the per-project RW lock.
- **M6:** the `sqlite_sequence` note (item 10).

## Revision 5 (step 4 implemented)

**Step 4 is done on PR #15.** The commits are:
- `94b2e4f`: `CheckCreate` additions, env rules and cap;
- `73b5482`: bind rules, registry address checks;
- `74f2218`: `BuildCreate` and the worst-case request test;
- `f87da29`: the agent's volume ownership check before create; the bind hook plugged in `cmd/serverdock`;
- `d691d61`: test-only fix, the integration subnet pickers (CI run 46717135990) tolerate a network removed between `network ls` and `network inspect`.

### What step 4 built
- **`policy.CheckCreate`** (`create.go`, `create_m3b.go`), default-deny on each new leaf, in both processes:
  - **Env**: optional on the agent; when present, strings `NAME=value`, valid names, no duplicates, the four `SD_` names exactly once and no other `SD_` name (any case), `SD_ENV=production`, `SD_DEPLOY_ID` equal to the deploy label, valid values, at most 100 user variables, encoded size at most 24 KiB.
  - **Mounts**: 1 to 10, keys `Type`, `Source`, `Target`, optional `ReadOnly` and `BindOptions`. `volume`: name must pass `CheckVolumeDockerName` for the container's own `serverdock.service` label, no `BindOptions`, no repeats. `bind`: source shape rules; `BindOptions` only `{Propagation: "rprivate"}`. Targets pass the target rule and are unique. No `VolumeOptions`, `TmpfsOptions`, `Consistency` or `CreateMountpoint`.
  - **Memory and MemorySwap** set together and equal, at least 32 MiB. **NanoCpus** at least 5x10^7 in steps of 5x10^7. **SecurityOpt** exactly `["no-new-privileges:true"]`.
  - **Second endpoint**: at most one besides the app network, named `serverdock-<id8>-p<N>` with N equal to the project label, only `Aliases`, exactly one alias that passes `ValidateName`.
  - **Exact mode (control plane only)**: `CreateExpect.Exact` (`ExactCreate`) carries what the builder built (env list, mounts, limits, option, endpoint and alias); the body must equal it. The agent leaves it nil.
  - A create body that is not valid UTF-8 is refused (`encoding/json` would read bad bytes as U+FFFD).
  - `ValidateMemoryAgainstHost` and `ValidateCPUsAgainstHost` take the host totals (steps 7 and 8 call them).
- **`policy` env rules** (`env.go`): `ValidateEnvName`, `ValidateEnvValue`, `ValidateEnvVar` (secrets at least 8 bytes), `ValidateEnvSet` (count, duplicates, cap with the context variables at their maximum length), `EnvEncodedSize` (the `json.Marshal` length of the array).
- **Bind rules** (`bind.go`, `bindfs_unix.go`): `NewBindRules` (once, at start), `CheckSource` (the agent hook), `Resolve` (control plane), `CheckBindOverlap`, `RunningInContainer`. Denied set as in the design, with `/` denied as itself only. Docker's data root is asked for on each check; while it is unknown every source is refused. The roots are judged against the denied set again on each check, so a Docker root that becomes known later cannot leave a root that contains it. The filesystem sits behind `BindFS` so owners and modes are tested with a fake.
- **`CheckRegistryAddrs`** (`registryaddr.go`): refuses if any address is blocked; loopback needs `AllowLoopback` only; `AllowPrivate` covers RFC 1918, CGNAT, ULA, 198.18.0.0/15 and the host's own addresses (`HostInterfaceAddrs`, read per call, no cache). Mapped, compatible and NAT64 forms are judged as what they embed.
- **`deploy.BuildCreate`**: new `CreateInput` fields `Instance`, `Env`, `FQDN`, `Commit`, `Mounts`, `MemoryMB`, `CPUsMilli`, `NoNewPrivileges`, `ProjectNetwork`. It runs the control-plane check with `Exact`.
- **Agent**: `container_create` inspects each `volume` mount and runs the ownership check (local driver, no options, our three labels, this service) before Docker is called; a missing volume is `not_found` (Docker would create it unlabelled). `cmd/serverdock` plugs `Deps.CheckBindSource` through `bindSourceCheck`.

### Departures and choices to confirm
1. **"Any other permission bit" on roots and sources, write bits on ancestors.** The design says a root and every ancestor up to `/` may have no "other" bit. `/` is 0755 on every host, so that cannot hold for ancestors. Implemented: the root or source itself may have **no other bit at all** (`chmod o-rwx`); each ancestor must not be **other-writable** (a sticky bit does not excuse it). Both: owned by root or ServerDock's user, and not group-writable unless the group is root's or ServerDock's own. `reviewer` and `security` to confirm; the leaf rule is the strict reading.
2. **Context variables are always appended by `BuildCreate`.** So from step 4 every created container gets `SD_DEPLOY_ID`, `SD_ENV=production`, `SD_FQDN=` and `SD_COMMIT=`, before the env UI exists. The agent accepts a body with no `Env` (M3a bodies), but a body with `Env` must carry all four.
3. **No `--bind-root` flag yet** (step 8). `cmd/serverdock` builds `BindRules` with no roots, so the hook is the policy's and refuses every source with "no bind root is configured".
4. **Overlap rule is a pure function** (`CheckBindOverlap(candidate, existing)`). Collecting `existing` (other services, queued and running deploys) belongs to the save and check stages, which are **step 8** (see its entry).
5. **`allow_private` host addresses and `HostInterfaceAddrs`** exist, but nothing resolves a registry yet (step 6).
6. A missing volume at create is `not_found`, not `policy`.

### Tests
All named tests exist and pass: `TestWorstCaseCreateRequestFitsTheRequestLine` (env array 24,576 bytes, request line 49,383 of 65,536), `TestBindRootRefusesAncestorsOfDeniedPaths`, `TestBindSourceUnderRootStillRefusesDataAndDockerRoot`, `TestOverlappingBindSourcesRefused`, `TestBindRootRefusedInAContainer`, `TestBindRootOwnerAndModeRules`, `TestBindPathRules`, `TestEnvRules`, `TestRegistryAddrRefusedIfAnyAddressIsBlocked`, `TestLoopbackRegistryNeedsTheFlagNotAllowPrivate`.
- Fixtures: about 150 refusals in `m3bRefusals` (each applied to the agent with and without label expectations and to the control plane), including a project endpoint whose number differs from the label, two aliases and a volume `s<N>` that differs from the service label. Exact-mode tests refuse every deviation from the built list. Error texts are tested not to echo env values or sources.
- Agent: `TestCreateChecksVolumeOwnershipBeforeDocker` (eleven cases, none reaches Docker), `TestCreateRefusesBindPropagationOtherThanRprivate`; `cmd/serverdock`: `TestBindSourceCheckIsPluggedAndRefusesWithoutRoots`.
- Mutations checked to fail the tests: other-write, leaf other bits, group-write, owner, the ancestor-of-denied rule, the late root check, propagation, volume service tie, "any blocked address", and loopback via `allow_private`.
- **Fuzzers**, 20 s each, local, no failures: `FuzzCheckCreate` (about 841k execs; it now also requires that an accepted body decodes into the full schema with unknown fields refused and re-encodes identically), `FuzzBindPath` (879k), `FuzzMountTarget` (885k), `FuzzEnvName` (804k), `FuzzEnvValue` (308k).
- Build commands (go1.27.4, macOS arm64):
  - `go build ./...`
  - `go vet ./...`, `go vet -tags integration ./...`, `go vet -tags testhooks ./...`: clean
  - `go test -race -count=1 ./...`: all 24 packages ok
  - `go test -tags integration ./internal/agentops ./internal/deploy -count=1`: ok (Docker 29.9.3)
  - fuzz: `go test ./internal/policy -run '^$' -fuzz '^FuzzX$' -fuzztime 20s`
  - `TestIntegrationRecordInternalGatewayAndHost` was not run in this pass (known local failure, left for CI).

### Footprint (local, macOS arm64, Docker Desktop; informational, CI is the reference)
Base `34ba310` against head `d691d61`, each from a clean worktree with `vendor/` and `web/build` added and no shims:

| Run | base | head |
|---|---|---|
| QUICK S4, pair 1 | 48.0 MB | 48.4 MB |
| QUICK S4, pair 2 | 50.7 MB | 50.9 MB |
| **Full S4** (`SCENARIOS=4 bench/run.sh`, 3 runs, 120 s warm-up, 300 s idle) | per-run 48.2, 47.2, 50.9; **median 48.2 MB** | per-run 51.1, 49.0, 45.8; **median 49.0 MB** |

- Idle CPU 0.01 % in every run; all gates pass. The run type is "informational" (Docker Desktop helper path). The two builds differ by +0.2 to +0.8 MB while one build varies by 5 MB between runs, so no step 4 delta is visible. Step 4 adds no S4 path: the new code runs only inside requests, with no goroutine, timer, cache or load-time work (`sync.OnceValue` for the few prefixes).
- **Idle goroutine diff** (`bench/idle-memory.sh`, S2 shape, 60 s window): 28 goroutines at base and at head; RssAnon flat at 13.0 to 13.1 MB. The one stack difference is a blocked read in a debug-socket handler (7 against 6 `poll` waits plus one `syscall.read`), the dump's own connection.
- Binary (`-tags spa -trimpath`, bench image): raw 51.0 to 51.1 MB, gzip -9 17.96 to 17.98 MB (about +20 KB).

### Follow-ups
- **Step 7:** the runner builds `CreateInput` from the snapshot (env, mounts; limits stay zero until step 10).
- **Step 10** (not step 7): `ValidateMemoryAgainstHost` and `ValidateCPUsAgainstHost` are called at `set_resources` and at the check stage, with `Facts`; `TestLimitsRefusedAboveTheHost` covers both.
- **Step 8:** `--bind-root`, the startup log of the roots, the `existing` list for `CheckBindOverlap`, the `volume_ensure` before create, and the docs and items listed in its entry (`from step 4`).
- **Step 6:** the resolver calls `CheckRegistryAddrs` with `HostInterfaceAddrs`.
- The unix-only `bindfs_unix.go` has an `!unix` stub that refuses every bind.

### Reviews required for step 4
`reviewer`, `security` (required), `footprint`.

## Revision 5, review fixes (round 1)

Verdicts on `d691d61` and the Revision 5 text: `footprint` APPROVE (conditional on the CI S4 staying within the 46.7 MB baseline, tripwire 50 MB); `reviewer` REVISE (plan text only, the mutations re-ran and the code is correct); `security` REVISE (small code fixes; it **accepts** departure 1 for ancestors).

| # | Item | Done |
|---|---|---|
| 1 | **Medium: the container can open its own mount root.** A root container can `chmod o+rx` its mount root and leave a setuid file or an `mknod` device node (`CAP_MKNOD` is a default capability; no `CapDrop` is allowed) for host users. | `CheckSource` now runs the strict leaf rule on the matched root **on every check** (no "other" bits; group bits only for group 0 or ServerDock's group; no POSIX ACL), not only in `NewBindRules`. A source equal to a root is refused, so a directory the container cannot `chmod` always sits between host users and the bind contents. Tests: `TestRootItselfIsRefusedAsASource`, and the owner and mode table (root opened to other users, to a foreign group, or given an ACL after start). The two cases that accepted the root as a source were flipped. Mountinfo `nosuid,nodev` check: step 8 (below). |
| 2 | **Medium: control and debug socket directories.** `--control-socket` and `--debug-socket` can lie outside DATA; their 0700 ServerDock-owned directory passed every rule, and a container could reach the control plane without Caddy and with a trusted `X-Forwarded-For`. | `BindConfig` has `ControlSocket` and `DebugSocket`; the `path.Dir` of each is denied like the Docker socket's. `cmd/serverdock` passes both from `cfg`. Test: `TestBindRootRefusesTheControlAndDebugSocketDirectories` (a root holding either directory is refused; the directory is never a source). |
| 3 | **Low: POSIX ACLs.** | `BindStat.HasACL`; every chain check (root, ancestors, source) refuses it. The real filesystem reads `system.posix_acl_access` with `getxattr` on Linux (`bindfs_linux.go`: no attribute or no xattr support means none; any other error means "cannot be checked" and the path is refused). Off Linux the attribute is not read (`bindfs_nolinux.go`; bind mounts are for Linux hosts). Fake-FS tests for the root, an ancestor and a source; `TestOSBindFSReportsOwnerModeAndNoACL`. |
| 4 | **Low: the group rule trusts ServerDock's effective gid.** | **Chosen: document, not refuse.** Refusing group-write for every non-root group would also refuse the usual non-root layout (own user, own group). `BindConfig.UID/GID` is documented, and step 8's docs say ServerDock's group must be private to it: every member can write wherever the rules accept ServerDock's group. |
| 5 | **Carry-forward: `existing` and `CheckRegistryAddrs`.** | Step 8's entry now lists what `existing` must include (the same service's running deploy, kept and stopped containers, queued deploys of every service; a rollback re-runs the check stage) and gets `TestOverlapSeesQueuedAndRunningDeploysAndKeptContainers`. Step 6's entry gets the 6to4, Teredo and `fec0::/10` hardening. |
| 6 | **Reviewer, plan text.** | The step 4 hand-offs are folded into steps 6, 8, 10 and 15 as "**from step 4:**". Departure 4 and the follow-ups now agree: step 8 owns `existing`. `ValidateMemoryAgainstHost` and `ValidateCPUsAgainstHost` go to **step 10** (`set_resources` and the check stage), and the follow-up for step 7 says limits stay zero until then. The bind-root docs (`nosuid,nodev`, `o-rwx`, private group, no ACL) are in step 8's entry; the security.md A5 wording is in step 15. |
| 7 | **Footprint: binary.** | `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" ./cmd/serverdock`, go1.27.4, no `spa` tag, at base `34ba310` and after these fixes (`8ceefe5`): raw 54,603,936 to 54,669,472 bytes (**+65,536**), gzip -9 19,723,679 to 19,751,022 bytes (**+27,343**). Before the fixes the figures were +57,344 and +24,297. |
| 8 | **Footprint: one `/info` per bind mount.** | `CheckSource` calls Docker's `/info` once per bind mount, up to 10 per create. Plan text now; the code (read once per create in `resolveBinds`, pass it in) is in step 8. Each call is bounded at 5 s and request-scoped. |
| 9 | **Footprint: the `nopkginit` guard.** | **Pushback: it exists.** `internal/auth/nopkginit_test.go`, `TestNoPackageLevelWorkInNewPackages`, has run since M2 and lists `secretbox`, `deploy`, `agentops`, `policy`, `agent/dockerapi` and `agent/proxy` (a content search for the word `nopkginit` finds nothing because only the file name has it). It passes with the step 4 code. Nothing was added. |

### Results (local, after the fixes)
- `go build ./...`; `go vet ./...`, `-tags integration`, `-tags testhooks`; `go test -race -count=1 ./...`; the five fuzzers, 20 s each. All pass locally: build, vet with the three tags (and `GOOS=linux go vet` for the Linux-only file), `go test -race -count=1 ./...` (every package ok), and `FuzzCheckCreate`, `FuzzBindPath`, `FuzzMountTarget`, `FuzzEnvName` and `FuzzEnvValue` for 10 s each with no failure. CI is the reference.
- Not re-measured: S4 (the fixes add no S4 path; the binary delta is in item 7).

### Follow-ups added
- **Step 8:** the mountinfo check, `DockerRootDir` once per create, the `existing` list, the docs (items above).
- **Step 6:** the 6to4, Teredo and `fec0::/10` forms.
- **Step 10:** the host-limit helpers.

## Revision 6 (step 5 implemented)

**Step 5 is done on PR #15** (not marked ready, not merged). The commits are:
- `583b09b`: plan text only, the step 4 review notes folded into step 8;
- `aa121e2`: `redact.ForSecrets` and its writer, the `AuditRead` flag;
- `a732f33`: the env store, the three actions, `secretsFor`, the redaction wiring, and their tests.

### What step 5 built
- **`redact.ForSecrets(values...)`** (`internal/redact/secrets.go`) expands each value into: itself; each `\n` or `\r` piece of 8 bytes or more; `agent.CleanLogText`; the JSON-escaped form (with and without HTML escaping); the `%q` form. It calls `New`. `(*Redactor).Writer(w)` holds back (longest form - 1) bytes across writes, reports a write failure, and `Close` flushes without closing `w`. `MaxLen()` is new (a reader that cuts text reads that many bytes past its cap).
- **`AuditRead`** on `actions.Def` (and `Info`). A read with it gets an intent row first and an outcome row after; if the intent cannot be written it does not run and returns nothing; no 2FA; tokens keep their scope. `Register` panics unless `Risk` is `Read`. Nothing uses it yet: `deploys.log` gets it in step 7.
- **Env store** (`internal/deploy/env.go`): one JSON document per version, `{"v":1,"vars":[{name,value,secret}]}`, sealed with AAD `service_env_versions/<service>/v<version>`; read `WHERE id = ? AND service_id = ?`. `names_json` is written for display and never read.
- **`services.env_set`** (mutate, admin; `Value` tagged `sd:"secret"`): `base_version` must equal the current number (409 "changed since you opened them; reload"); `keep` needs `secret: true`, no value, and a secret of that name in the current document; the cap and rules run on the resolved values; the pointer rules 1 to 3; the new number is `MAX(version)+1`; `env_lost` is cleared; pruning runs in the same transaction (newest 20, the current version, every version a queued, running or active deploy references).
- **`services.env_get`** (read, write scope): names, the document's secret flag, plain values only, current and live version numbers, `applied`, `lost`. A secret entry has two fields, name and flag.
- **`services.env_reveal`** (read, admin, `Sensitive`): the existing Sensitive flow gives fresh 2FA, no tokens or MCP, intent row first. The response is `no-store` through the API layer's existing header.
- **`RegisterEnvActions`** exists and is tested, and **nothing in `cmd/serverdock` calls it** (no registration, no OpenAPI, no route). Step 7 registers it.
- **`secretsFor`** is `(*deploy.Secrets).For(ctx, deployID)`: the secret variables of the snapshot's env version and of the service's current version, plus the registry passwords stored for the image's host (no host means the three Docker Hub names `docker.io`, `index.docker.io`, `registry-1.docker.io`). Plain variables are not hidden. Any failure is `ErrSecretsUnavailable` ("secrets unavailable") with no cause.
- **Redaction wiring** (an optional hook, nil keeps M3a behaviour; step 7 sets it):
  - `DeployLogs.Secrets`: `Keep` redacts the header and the container output through the streaming writer, and with unavailable secrets writes no file ("log not kept: secrets unavailable"); `ReadRedacted` reads past the cap by the longest form, redacts, then cuts, and refuses with `ErrSecretsUnavailable` (also when no hook is set; it never falls back to the raw text).
  - `RunnerConfig.Secrets`: `run.opText` (the agent-error text in reasons and details) redacts BEFORE its 240-byte cut, and `recordFinal` and `recordRetry` redact before the 512 and 256 cuts. With unavailable secrets they use a fixed text that names the stage.

### Departures and choices to confirm
1. **Redaction sites.** The plan says "redaction everywhere" in step 7. Step 5 wires the places its named tests need: the stage and reason text built from agent errors in `rundeploy.go`, `stopfirst.go` and `switch.go`, the end-of-deploy writes, the log keep and the log read. **Not yet wired** (step 7): `opText` in `delete.go`, `reconcileactions.go` and `restart.go` (package-level, no run), the `jobs.error` column, the reconciler's keep path, and the `deploys.log` action itself.
2. **Registry password format and host key.** `secretsFor` assumes the registry secret plaintext is the password as-is, with AAD `registries/<host>/secret`, and that a Docker Hub credential is stored under one of the three names above. **Step 6 must match this or change `secretsFor`.**
3. **`env_set` details the plan leaves open.** The set is compared as a set (order does not matter, so a reorder alone writes nothing). A save that empties a service whose live deploy has no variables points at none (`env_version_id` NULL) and writes no version. An empty save on an `env_lost` service writes an empty version, which clears the flag.
4. **`keep` with a value is refused**, and `keep` of a name that is plain in the current version is refused (it would otherwise demote or invent a secret).
5. **`AuditRead` rows for a failed outcome write** behave as for Sensitive reads: the result comes back with `audit.ErrAuditOutcome`.
6. **The `names_json` column** is written but never read by any code; the test that tampers with it drops the immutability trigger for that test only.

### Tests
All named tests exist and pass: `TestEnvSetEqualToCurrentWritesNothing`, `TestEnvSetEqualToLivePointsBack`, `TestEnvSetBaseVersionMismatchIs409`, `TestEnvSetKeepRefusedUnlessTheNewEntryIsSecret`, `TestSecretFlagComesFromTheDecryptedDocument`, `TestEnvGetNeverReturnsSecretValuesOrLengths`, `TestRevealWritesTheIntentFirstAndRevealsNothingWhenThatFails`, `TestRevealNeedsFreshTwoFactorAndDeniesTokensAndMCP`, `TestRedactorCatchesASecretAcrossAChunkBoundary` (every split point and one byte at a time), `TestRedactorHidesLinePiecesOfMultiLineSecrets`, `TestRedactorHidesCleanedJSONAndQuotedForms`, `TestReasonsRedactedBeforeTruncation` (it first proves that without redaction the 240-byte cut falls inside the secret), `TestSecretsForFailureKeepsNoLogAndRefusesTheRead`, `TestRegisterRefusesAuditReadOnANonRead`, `TestAuditReadIntentFailureReturnsNoLog`.
- Extra: permissions of the three actions; rules refuse without echoing values; ciphertext sealed for its service and version only, and a wrong key answers generically; `env_lost` cleared and pruning keeps the live and current versions; `secretsFor` coverage (snapshot version, current version, registry by host, Hub aliases, wrong key, no key); log redaction across the copy buffer's edges and before the read cut; the writer's failure and pass-through.
- **The sentinel test** (`TestEnvSecretsNeverReachTheDatabaseBytesAuditRowsLogsOrReads`): a plain value, a secret value and a registry password are planted. The secret and the registry password are in none of: the database bytes (WAL included), the gzip deploy-log file (decompressed too), the server log, any action output or error (including four refused calls), and the reasons. The plain value is not in the database bytes or the server log, and may be in a deploy log. The wider suite (`jobs.payload_json`, `deploys.get`, OpenAPI) belongs to step 7 as planned.
- Mutations checked to fail the tests: keep allowed for a plain entry; `names_json` deciding the flag; the read cut before redaction; `opText` without redaction; no pointer-back.
- The `nopkginit` guard caught one package-level `actions.Unavailable` call in the first version; it is a function now.

### Results (local, macOS arm64, go1.27.4)
- `go build ./...`; `go vet ./...`, `-tags integration`, `-tags testhooks`: clean.
- `go test -race -count=1 ./...`: every package ok.
- Integration tests were not re-run (no Docker path changed).

### Footprint (informational)
- `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" ./cmd/serverdock`, no `spa` tag, base `0413096` against head `a732f33`: raw 54,669,472 to 54,685,856 bytes (**+16,384**), gzip -9 19,751,028 to 19,751,811 bytes (**+783**). The env and redaction code is linked only where something calls it: the env actions are not registered, so the linker drops them.
- No new dependency, goroutine, timer, cache or load-time work. Decryption happens per call and nothing is cached. S4 was not re-run (no S4 path changed; the plan names none for step 5).

### Follow-ups
- **Step 6:** match the registry secret format and host key (departure 2).
- **Step 7:** register the actions; set `DeployLogs.Secrets` and `RunnerConfig.Secrets` from `Secrets.For`; give `deploys.log` `AuditRead` and `ReadRedacted` (503 "the log cannot be shown safely right now" on `ErrSecretsUnavailable`); redact the remaining `opText` sites and `jobs.error`; the run-time `env_lost` re-check and the cross-service env version refusal (from step 1).
- **Open question:** `Secrets.For` decrypts every version it needs on each call (a deploy that fails and retries calls it once per run, a log read once). The cost is small; say if a per-run reuse across `Keep` and the runner is wanted.

### Reviews required for step 5
`reviewer`, `security` (required). Not required: `systems`, `footprint`, `accessibility` (no UI, no background work).

## Revision 6, review fixes (round 1)

Verdicts on `75d0026`: `reviewer` and `security` REVISE. Each reproduced real leaks; none is reachable today because nothing is registered and both hooks are nil.

| # | Item | Done |
|---|---|---|
| 1 | **Keep's cap cut leaked a secret prefix.** `LimitReader` cut the raw source, and `Close` then flushed the held-back bytes. | `Writer` returns a `Truncator`: `CloseTruncated()` drops the held-back bytes. Keep probes for a cut first and calls it when the source was cut. The header no longer goes through a writer: `writeHead` takes the Redactor and cleans, redacts, then cuts each field and stage line. `TestKeepCutAtTheCapNeverLeavesAPrefixOfASecret` puts a secret at every offset from fully inside to fully outside the cap. |
| 2 | **The streaming writer leaked the short pieces of a multi-line secret.** | The held-back bytes stay raw. `Write` scans `pend+p`, writes up to `len-hold` extended to the end of any match that crosses it, and holds the rest unredacted. `String` uses the same scanner (leftmost, longest first, no rescan of replaced text; a first-byte table built in `New`). `TestWriterOutputEqualsStringAtEverySplit` runs every split into three chunks for multi-line, PEM, JSON and `%q` secrets. |
| 3 | **Cleaning after redaction rebuilt secrets.** | `cleanRedactCut` (clean with a 1 MiB cap, redact, cut) is used by `run.opText`, `writeHead`, and `safeMsg` (clean, redact; the cut comes after). `read()` cleans, redacts, then cuts. `TestControlCharactersInASecretDoNotRebuildItAfterRedaction` covers BEL, U+202E, U+200B and NUL in a log read, `opText` and `safeMsg`. **Limit:** the kept file holds the raw container bytes with the exact secret redacted; a copy with a control character inside is caught on read (clean first) but not on disk. |
| 4 | **Honest state.** | `run.redactor()` loads under `context.WithTimeout(context.WithoutCancel(jobCtx), 5s)`. `TestSafeMsgRedactsAndFailsClosed` checks a cancelled job context still gives the real reason. |
| 5 | **Sentinel test.** | The existing test scans the database files with the store open (WAL included), then closed. New `TestSecretsNeverReachTheDatabaseThroughARealFailingRun` runs a real failing deploy (secret straddling the 240-byte cut, plus a copy with a control character) and scans the database open and closed. `jobs.error` is covered by that scan; the full suite stays in step 7 (entry updated). |
| 6 | **Test passing for the wrong reason.** | The plain value is 19 bytes, each case asserts the keep rule's own message, and `TestResolveKeepRefusesANonSecretEntryByItself` makes `resolveKeep`'s checks independent of `Validate`'s. Removing `!old.Secret`, either `!v.Secret`, or the `Validate` case now fails a test. |
| 7 | **Untested paths.** | `TestSafeMsgRedactsAndFailsClosed` (fails if `safeMsg` returns the text unredacted) and `TestKeepHeaderHoldsNoSecretFromTheReasonTheNoteOrAStageDetail` (fails with a nil Redactor in the header). |
| 8 | **Truncation flag.** | `ReadRedacted` sets `truncated` when the read filled its limit, or the redacted text is over the cap (`TestReadRedactedSaysTruncatedWhenTheReadHitItsLimit`). `[redacted]` is 10 bytes, so a kept file can slightly exceed `LogMaxBytes`; the cut marker stays. |
| 9 | **Plan text.** | The step 6 and step 7 entries carry "**from step 5:**" items (the registry plaintext, AAD and host form, the 8-byte minimum; the remaining `opText` sites, `jobs.error`, the reconciler keep path, `AuditRead` and `ReadRedacted` on `deploys.log`, the two hooks, restricting the raw `Read`). **Threat model note (informational):** an admin token can compare the different `env_set` notices ("No changes." against "Saved") to test a guess of a live secret without the reveal gate; each guess is audited and creates a version. **Decided (`security`):** `Secrets.For` keeps decrypting on every call, with no cache wider than one run. The runner may reuse its run's Redactor for the log keep; `ReadRedacted` stays fresh. |
| 10 | **Agent cut.** | Recorded in the step 7 entry (above). |

### Results (local)
- `go build ./...`; `go vet ./...`, `-tags integration`, `-tags testhooks`; `go test -race -count=1 ./...`: all clean and ok (every package) after the fixes.
- Mutations checked to fail the tests: `Close` in place of `CloseTruncated`; a nil Redactor in the header; `safeMsg` unredacted; redact before clean in `read()`; the truncation flag without the limit hit; redaction removed from `opText` and `safeMsg` (the real-run test).

## Revision 6, review fixes (round 2)

`security` APPROVE; `reviewer` REVISE (one leak, one test gap).

| # | Item | Done |
|---|---|---|
| A | **`read()` cut the tail before redaction.** `CleanLogBytes(b, len(b))` turns each lone invalid byte (1 byte) into U+FFFD (3 bytes) and stops at its cap, so the tail was cut before the redactor saw it. | The cap is `3*len(b)`, which the clean cannot reach. `TestReadRedactedLoneInvalidBytesDoNotCutTheTailBeforeRedaction` (a short file, and one longer than the read's room, with invalid bytes before a secret at the end) asserts no prefix of the secret and the right `truncated` flag; setting the cap back to `len(b)` fails it. **The other callers are safe:** `cleanRedactCut` and `safeMsg` clean with `cleanWide` (1 MiB); their inputs are an agent message of at most 512 bytes, a header field or a stage line of about 1 KiB at most, and a failure message built from a few such pieces, so even tripled they stay far below the cap. |
| B | **`TestSafeMsgRedactsAndFailsClosed` passed without `context.WithoutCancel`.** | The stub returns `ctx.Err()` under a cancelled context; removing `WithoutCancel` in `redactor()` now fails the test. |
| C | **Plan text.** | Below. |

### Limits and hand-offs recorded (from `security`)
- **On-disk control-character copy (extends the limit in round 1, item 3).** At the Keep cut, `CloseTruncated` drops only the last (longest form - 1) bytes. If control characters make a copy of a secret longer than that, its leading part is written raw, and a prefix of it can show on read when the copy straddles the cap.
- **Step 15 (`docs/security.md` accepted risks):** kept deploy-log files (mode 0600) are sensitive in backups, because redaction is exact-match only and a transformed copy of a secret stays on disk.
- **Step 7 (footprint entry):** the `deploys.log` peak measurement includes a PEM-heavy case. Many secrets that share a long prefix make `scan` cost about forms x prefix x bytes.

## Revision 7 (steps 6 and 7 implemented)

**Steps 6 and 7 are done together on PR #15** (not marked ready, not merged), as one batch for one combined review. The commits, in order:
- `02e50ab`: `CheckRegistryAddrs` judges 6to4, Teredo and site-local forms (the step 4 hand-off);
- `6e02e0b`: step 6, registry credentials (built, not registered);
- `3006f65`: step 7, the frozen snapshot, env at the check stage, the rollback rules, `services.create` with env;
- `171e3c1`: step 7, redaction everywhere and the audited, redacted `deploys.log`;
- `3b9ff71`: step 7, registration, OpenAPI and web types, route matrix, wiring tests;
- `0311ac7`: the registry integration test also checks env, limits and no-new-privileges at the real agent;
- `3db200b`: the three fuzzers, the `RegistryKey` fix they found, the changelog notes and this text;
- `ae6c6d1`: `main` merged into the branch (the PR had a conflict in `site/public/screens/manifest.json`, so CI did not run on the next push; the merge commit has no trailer lines);
- the commit after it: `deploys.log` and `Secrets` fixes found by the first CI run (departure 11), then "Refresh screenshots (run 46758927971)" (the manifest only: no image changed).

### What step 6 built
- **`policy.CheckRegistryAddrs`** also judges the IPv4 addresses a **6to4** (`2002::/16`) or **Teredo** (`2001::/32`: the server's, and the client's with every bit flipped) address carries, each as an address of its own (so a tunnel form of loopback, private, metadata or this host's own address is refused or needs the same option as the plain one), and treats the deprecated site-local `fec0::/10` as private (`allow_private`).
- **`policy.RegistryKey(host)`** (`registryhost.go`): the host exactly as `ParseRef` reads it from a reference, lowercase and with its port; the three Docker Hub names are one key, `docker.io`. It refuses a scheme, a path, a tag, spaces and a name that is not a registry (no dot, port or `localhost`).
- **`registries.list`** (read, `write`), **`registries.set`** and **`registries.delete`** (mutate, `admin`), `internal/deploy/registries.go`. The secret is the **bare password**, sealed with the AAD `registries/<host>/secret`; `Secrets.For` reads it back the same way (`TestRegistryStoreMatchesWhatSecretsForHides`). `registries.set` enforces the 8-byte minimum (2048 at most; a username of 1 to 128 printable characters without `:`; no control or format characters), refuses a credential whose `X-Registry-Auth` header would not fit the agent's 4 KiB, resolves the host and checks every address with the row's `allow_private` and `--allow-loopback-registry` before it stores anything, and never returns the password or its length (`registries.list` has `has_secret`). `keep_secret` keeps the stored password (the username may change); without it a set with no secret stores an anonymous entry.
- **`RegistryResolver`** (`ForPull(ctx, ref)`): for each pull it parses the reference, takes the host's key, reads the row, resolves the host (5 s bound; a failed lookup is a **transient** `RegistryError`), checks every address with `policy.HostInterfaceAddrs()`, opens the secret and builds `{"username","password","serveraddress"}` (the host as the key says; Docker Hub `https://index.docker.io/v1/`, recorded in Revision 3). **A credential is built only for the host of the reference being pulled**, so a digest pull of a rollback uses the current row for the digest's host (`TestRollbackByDigestUsesTheCurrentCredential`). Docker Hub is not resolved (a fixed public service; the daemon connects to its own built-in endpoint). A host with no row is still resolved and checked, with `allow_private` false.
- **The runner** takes `RunnerConfig.Registries` and passes the header on that one `image_pull` through `RunnerOps.ImagePullAuth` (`ImagePull` is gone from the interface; the agent's own host check from step 3 still applies). A refusal is a `policy` failure; a failed lookup is `pull_failed` with a retry.
- **A pull that the registry refuses for missing or wrong credentials is no longer retried.** Docker reports it as `status 500`, which `transientPull` took for a registry fault, so a wrong password was tried three times (some registries lock the account). `authDeniedRe` is checked first (`TestPullAuthDeniedIsNotRetried`). This was found by `TestPrivateRegistryDeployWithAuth`.

### What step 7 built
- **Snapshot v2 is frozen at enqueue** (`snapfreeze.go`) for deploy, redeploy and rollback. The env version, the mounts (the non-detached `service_volumes` rows), `memory_mb`, `cpus_milli` and `no_new_privileges` are read when the deploy is queued; the effective strategy is stop-first when any recorded mount is writable (`strategy_forced` when the service's setting was blue-green), and `jobs.timeout_s` follows it. The enqueue transaction reads the configuration again and refuses with a 409 when it changed ("the service's variables, storage or limits were changed while this deploy was being queued") or when the variables were lost meanwhile (`TestEnqueueRefusesAConfigurationThatChangedUnderIt`).
  - **Redeploy** takes the service's current env version, mounts and limits and the live deploy's image, port and health. **Rollback** takes the target's env version (and the strategy *setting* it was made from) and the service's mounts and limits now.
  - **Rollback rules:** a pruned target version is a 409; `env_lost` refuses deploy, redeploy and rollback; a `write` token may roll back only to a deploy that ran the service's **current** env version (checked in the enqueue transaction, with the repository and port rules); an admin may go to any.
- **The runner builds only from the snapshot.** At the check stage `loadEnv` reads `services.env_lost` again (a deploy queued before an `admin reset --forget-app-secrets` fails closed with `env_lost`), then decrypts the snapshot's version `WHERE id = ? AND service_id = ?` (gone, pruned or another service's: `env_gone`; cannot be opened: `env_unreadable`, no cause in the text), and `BuildCreate` gets the variables, the four context variables, the memory and CPU limits and no-new-privileges from the snapshot. **A snapshot that records mounts is refused (`not_supported`) until step 8 runs them**, rather than started without them. `services.set_volumes` does not exist yet, so nothing writes `service_volumes` but the tests.
- **`services.create`** takes `env` (the same rules as `env_set`, no `keep`); the service, version 1 and the pointer are written in one transaction (`TestCreateWithEnvIsOneTransaction` makes the version insert fail and finds no service and no project left).
- **`services.get` and `services.list`** gain `pending_changes` (what differs between the service now and the **live deploy's snapshot**: `environment`, `storage`, `memory`, `cpus`, `no_new_privileges`), `effective_strategy` and `env_lost`. All three are `omitempty`, so the web mocks still type-check. `deploys.get` gains `config` (env version number, forced strategy, mounts, limits).
- **Redaction everywhere** (`clean with max(1 MiB, 3*len)`, redact, then cut):
  - `cleanRedactCut` and `safeMsg` use `wideCap(len) = max(cleanWide, 3*len)`;
  - the remaining `opText` sites are gone: delete and the reconciler's container actions use `serviceOpText` with `Secrets.ForService` (the secrets of the service's current and live env versions and of the registries of its images); restart uses `run.opText`, whose redactor falls back to the live deploy's id (a restart has no deploy of its own);
  - **`jobs.error`**: the error a run returns is `run.errText`, the failure's message through `safeMsg` (so a message that did not come through `opText` is covered too);
  - the reconciler's keep path is `DeployLogs.Keep`, which redacts through `DeployLogs.Secrets`; `TestKeptLogOfAnOrphanIsRedacted` removes an orphan through `removeContainer`;
  - **both Secrets hooks are set from `Secrets.For`** in `cmd/serverdock`, and `ServiceSecrets` from `Secrets.ForService`;
  - the raw `DeployLogs.Read` is **unexported** (`readUnredacted`): nothing outside `deploylog.go` and its tests can show a log without the redaction.
- **`deploys.log`** is `AuditRead` (intent row before the read, outcome after; no log when the intent cannot be written; target `<project>/<service>#<number>`), reads through `ReadRedacted`, and answers 503 "the log cannot be shown safely right now" on `ErrSecretsUnavailable` (also with no hook). With no log root it still says "Deploy logs are not kept on this server".
- **Registered** in `cmd/serverdock`: `services.env_get`, `env_set`, `env_reveal`, `registries.list`, `set`, `delete`. OpenAPI and `web/src/lib/api-types.ts` are regenerated (`make openapi`, `make web-types`).

### Departures and choices to confirm
1. **Docker Hub is stored under `docker.io` only.** `registries.set` maps `index.docker.io` and `registry-1.docker.io` to it. `Secrets.For` still reads all three names, so a row made another way is hidden too.
2. **The host key keeps the port as written** (`reg:443` and `reg` are two keys), exactly as `Secrets.For` looks it up. Host names are not case-sensitive (`GHCR.io` is `ghcr.io`).
3. **Docker Hub is not resolved or address-checked.** A host with no row is resolved and checked with `allow_private` false: an M3a install with a registry on a private address now needs a row (`CHANGELOG.md`, upgrade note).
4. **A set whose host cannot be looked up is refused (503)**, and one with a blocked address is refused (400); nothing is stored either way. The pull checks again.
5. **Limits and no-new-privileges reach the container in step 7** (the snapshot carries them and `BuildCreate` already built them); the host-total checks and `set_resources` are step 10. Mounts do not (see above).
6. **New failure codes** `env_lost`, `env_gone`, `env_unreadable`, `not_supported`.
7. **`ReadRedacted` with no log root returns `ErrNoLog`** (the "not kept on this server" message), with a root and no hook `ErrSecretsUnavailable` (503).
8. **`internal/redact/redact.go`**: the scanner builds its result once (`Grow` at the first match) and returns the input itself when nothing matched; `read()` skips its second clean when the text is already under the cap. This is the footprint change below.
9. **`deploy.run`'s `x.deploy` integration helper now finishes the job** it runs (the next deploy of the service was never picked).
10. **The agent's 512-byte cut of `OpError.Msg` (step 5 hand-off):** the agent has no secret list, so it cannot clean, redact and cut. **Accepted** as a limit: a secret split by that cut leaves its start in the text the server receives. The agent's own scrub of env values (steps 2 and 3) covers `container_create`, and the auth scrub covers pull and registry errors. Nothing here changes unless the review says so.

11. **`Secrets.For` and `ForService` read two fields of the snapshot (`json_extract` of `env_version_id` and `image_ref`), not `ParseSnapshot`.** What to hide must not depend on the rest of the snapshot passing every check; a snapshot that is not JSON still fails closed. The service's own image is used only when the snapshot names none. **`ReadRedacted` looks for the log file before it gathers any secret**: a deploy with no log is told "no log" (not 503), whatever its record holds. Both came from the first CI run: the Playwright suite seeds deploys with a snapshot of only `image_ref` (`web/e2e/seed.ts`) and one log file, and `deploys.log` answered 503 for them (23 failures in `e2e-ui`). With the change the seeded specs pass locally (`deploy-detail*.spec.ts`, `services.spec.ts`); `TestSecretsForReadsOnlyWhatItNeedsFromTheSnapshot` and `TestDeployLogWithoutAFileSaysSoWhateverTheSecrets` pin it.

### Tests
- Step 6 (all named tests exist): `TestRegistrySecretNeverReturnedOrLogged`, `TestPrivateAddressNeedsAllowPrivate`, `TestPullRechecksTheAddressAtEachPull`, `TestPullSendsCredentialsOnlyForTheMatchingHost`, `TestRollbackByDigestUsesTheCurrentCredential`; integration `TestPrivateRegistryDeployWithAuth` (a real `registry:2` with htpasswd, no credential, a wrong one, the right one; the container's env, memory, CPU and `no-new-privileges` are read back with `docker inspect`). Extra: the rules never echo the credential, the store matches what `Secrets.For` hides, the header limits, the 6to4/Teredo/site-local fixtures, `TestPullAuthDeniedIsNotRetried`.
- Step 7 (all named tests exist): `TestRedeployTakesTheCurrentEnvVersion`, `TestRollbackTakesTheTargetsEnvVersion`, `TestRollbackToBlueGreenIsStopFirstWhenTheServiceHasAWritableVolume`, `TestSetVolumesAfterEnqueueDoesNotChangeTheQueuedDeploy`, `TestTimeoutDerivedFromTheEffectiveStrategy`, `TestQueuedM3aJobKeepsItsTimeout`, `TestWriteTokenRollbackToAnotherEnvVersionNeedsAdmin`, `TestEnvLostRefusesDeployRedeployRollback`, `TestPendingChangesComparesWithTheActiveSnapshot`, `TestContextVariablesAreSetAndCannotBeOverridden`, `TestCreateWithEnvIsOneTransaction`, `TestAppSecretsNeverLeakThroughDeployReads`, `TestServicesCreateAuditRowsHoldNoEnvValues`, `TestDeployLogReadIsAudited`, `TestKeptLogOfAnOrphanIsRedacted`; the `deploys.log` peak is `TestDeployLogReadPeak`. Extra: a pruned version, lost, gone and foreign versions at run time, a snapshot with mounts, the enqueue-time compare, the service-scoped error texts, `cleanRedactCut` at the wide cap, and the registered flags and a log read on the real server.
- **The sentinel test** plants a plain value, a secret value and a registry password and drives a **real failing run**: three attempts (a transient failure, so `recordRetry` runs; its detail is caught while it exists), then the final failure (`recordFinal`, `jobs.error`); a second deploy whose candidate exits with the values in its output and whose log is kept. The secret and the password are in none of: the `deploys.get`, `deploys.list`, `deploys.log`, `services.*`, `env_get` and `registries.list` outputs, the audit rows, `jobs`, `deploys` and `deploy_stages` text, the deploy-log files (decompressed too), the server log, or the database bytes (open, WAL included, and closed). The plain value is not in the database bytes or the audit rows.
- Route matrix: `env_get`, `env_set`, `registries.list|set|delete` with the plan's scopes; the generic matrix covers every registered action (`env_reveal` is Sensitive: no token, fresh two-factor; it is asserted without running it).
- Fuzzers (seeds run in CI): `FuzzRegistryKey`, `FuzzCheckRegistryAddrs`, `FuzzRegistrySetIn` (new); `FuzzEnvName` and `FuzzEnvValue` are unchanged.
- Mutations checked to fail the tests: `errText` returning `f.msg`; a fixed `cleanWide` in `wideCap`; `deploys.log` reading unredacted.

### Results (local, macOS arm64, go1.27.4, Docker Desktop 29.9.3)
- `go build ./...`; `go vet ./...`, `-tags integration`, `-tags testhooks`: clean.
- `go test -race -count=1 ./...`: every package ok (24 of 24).
- The new deploy tests were also run five times each under `-race` (about 114 s): no flake.
- Integration, Docker 29.9.3 (Docker Desktop), `SD_TEST_APP_IMAGE=busybox:1`: **`TestPrivateRegistryDeployWithAuth` passes** (the registry runs on the daemon's host network, because the daemon of Docker Desktop cannot reach the Mac's loopback). The existing `TestIntegrationAuthenticatedPull` and `TestStalledPullFails` fail on this Mac for the same reason, with or without these changes (checked on `86f0c9e`); they run on Linux CI. No other integration test was changed.
- Fuzzers, 90 s each locally (not the 5 minutes the test plan asks for; the seeds run in CI): `FuzzCheckRegistryAddrs`, `FuzzRegistrySetIn` and `FuzzRegistryKey` pass. **`FuzzRegistryKey` found a bug in its first run** (`"A"`: `ParseRef` reads an uppercase first component as a host, so `RegistryKey` accepted it and gave the key `a`, which is not a fixed point); the key is now judged in its lowercase form, `"A"` is a seed.
- The `nopkginit` guard (`TestNoPackageLevelWorkInNewPackages`) covers `deploy` and `policy` and passes.
- Mutations checked to fail the tests are listed under Tests.
- **CI on the head of the batch** (draft PR #15): `lint-test`, `integration` (Linux, real Docker, including `TestPrivateRegistryDeployWithAuth`), `e2e-docker`, `e2e-ui` (3 shards), `web`, `build` (amd64, arm64) and `screens` pass; `screens-capture` is skipped (fast path: the manifest matches). `bench-gate` fails because the PR is a draft, by design. The first run of the batch failed 23 Playwright cases (departure 11). The `site` workflow fails in `npm audit (deploy lockfile)`, as on the commits before this batch (not touched here).
- `docs/api/openapi.json` and `web/src/lib/api-types.ts` regenerated; `npm run check`, `npm run check:e2e` and `npm run build` pass (JavaScript 41.5 KB first load, 115.1 KB total gzip, unchanged). **The committed screenshots are stale** (`node site/scripts/screens.mjs state`): `docs/api/openapi.json` and `web/src` are inputs of their hash, although no view changed.

### Footprint
- **Binary**, `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" ./cmd/serverdock`, go1.27.4, base `86f0c9e` against head (`3b9ff71`; later commits change tests and text only): raw 54,694,048 to 54,927,520 bytes (**+233,472**, +0.43 %), gzip -9 19,752,104 to 19,819,279 bytes (**+67,175**). The env, registry and snapshot code are linked now that the actions are registered.
- **No new dependency, goroutine, timer, cache or load-time work.** Decryption and the registry lookup run per call or per pull. The remote agent's op table and the remote Caddy config are unchanged (the golden tests pass).
- **S4 and S2 were not re-run:** the plan names S4 only for steps 1 to 4 and S2 for steps 10 and 11, and no agent-mode code changed. The CI bench is the reference.
- **`deploys.log` read** (`TestDeployLogReadPeak`, 1 MiB log, 100 secrets of 40 bytes, so 500 forms; live heap sampled every 100 microseconds, collector on): **+5.2 MiB** for ordinary text (allocation of the whole call 5.1 MiB), **+6.5 MiB** PEM-heavy (100 secrets sharing a 1.7 KiB, 25-line prefix, 700 near-matches in the log: 45 ms), **+9.1 MiB** for a log of lone invalid bytes (the clean grows each from 1 to 3 bytes; allocation 12.4 MiB). With the two-read cap that is at most about 10, 13 and 18 MiB, transient. The plan estimated 3.5 MiB per read. Before the change below the same reads measured +7.5 / +5.4 / +11.3 MiB. The change: the redactor builds its result once (`Grow` at the first match) and returns the input itself when nothing matched, and `read()` skips its second clean when the text is under the cap.
- Per deploy job: the env (at most 200 KiB) is decrypted once at the check stage and once for the redactor; nothing is cached.

### Follow-ups
- **Step 8:** the runner runs the snapshot's mounts (`volume_ensure`, bind resolution; today it refuses them), `set_volumes` writes the rows; the deploy-log and delete flows use `delete_volumes`.
- **Step 10:** `set_resources`, the host-total checks (`ValidateMemoryAgainstHost`, `ValidateCPUsAgainstHost`) at save and at the check stage.
- **Step 13/14:** the UI reads `pending_changes`, `effective_strategy`, `env_lost` and `deploys.get`'s `config`.
- **Step 15:** `docs/security.md`: the accepted limit on the agent's 512-byte cut, the daemon-side resolution leftovers, the per-install registry rule; the screenshots refresh (below).
- **Screenshots:** `docs/api/openapi.json` and `web/src/lib/api-types.ts` changed, so the `screens` check reports stale. The committed images are refreshed from the CI artifact of this branch's run (`CONTRIBUTING.md`, "Refresh screenshots"), not from a local capture.

### Open questions
1. **`deploys.log` peak.** One read measures about 5 MiB of live heap for an ordinary 1 MiB log (the plan estimated 3.5 MiB; with the two-read cap that is about 10 MiB, transient), 6.5 MiB PEM-heavy, 9 MiB for a log of invalid bytes. Accept, or stream the redaction (the writer already exists) to hold fewer copies?
2. **A failed lookup in `registries.set` refuses the save (503).** Should an admin be able to save a host that does not resolve yet (the pull would still refuse until it does)?
3. **A snapshot with mounts is refused at the check stage until step 8.** Nothing can create one today; say if you would rather the runner ignore it.
4. **`services.list` reads each service's mounts** (one more query per service). It is not polled; say if a single query for all services is wanted.

### Reviews required for steps 6 and 7
`reviewer`, `security` (required), `systems` (required for step 7; step 6 `systems` too), `footprint` (the `deploys.log` peak). Not required: `accessibility` (no UI).

## Revision 7, review fixes

`systems` and `security` returned REVISE on `5afd9bd`.

| # | Item | Done |
|---|---|---|
| S1 | **`services.list` deadlocked the reader pool** (two connections): it kept its cursor open and `out` ran `loadFrozen` for each row. | `serviceCols` carries `env_version_id` and the joined version number, `frozen` is built from the row (`frozenOf`), and the mounts of every service are read in ONE query (`loadAllMounts`) after the list's cursor is closed. `get` reads its one service's mounts (`loadMounts`). `out` returns its error. `TestServicesListNeverNeedsASecondReaderWhileItsCursorIsOpen`: eight concurrent lists, and a list while another cursor is open. |
| SEC1 | **The redaction and registry hooks failed open, and their wiring was untested.** | `NewRunner` panics when `Box` is set and `Secrets`, `ServiceSecrets` or `Registries` is nil; `NewReconciler` (new `Box` field) when `ServiceSecrets` is nil (`TestRunnerAndReconcilerRefuseAKeyWithoutTheirHooks`). The fake engine of `cmd/serverdock` answers `/info` and `images/create`; `TestServerRedactsAndChecksRegistriesInARealDeploy` runs a real deploy through the real server whose pull is refused with the app's secret in Docker's message (the deploy's reason and `jobs.error` show `[redacted]`, one attempt), and an image on an unknown private address (a `policy` failure naming `allow_private`, no request to Docker). `DeployLogs.Secrets` is covered by the read test of Revision 7 (no hook is a 503). |
| 1 | Log-read slot taken too late. | `read` takes the slot, then gathers the secrets; `TestBusyLogReadNeverCallsSecrets`. |
| 2 | `Facts` hand-off (`Info` and `DataRoot` as wrappers over `Facts`). | **Moved to step 10**, which reads host facts for `set_resources` and the engine checks. |
| 3 | Re-checks with no test. | A `testhooks` seam (`seam("enqueue")`, between the request's read and its enqueue transaction) and `TestEnqueueTransactionRechecksWhatTheRequestRead` (deploy, redeploy, rollback; lost; the write token's env rule after an `env_set`). Removing `tokenRules(..., cur.envID)` from the transaction fails it. CI runs the deploy package with `-tags testhooks`. |
| 4 | `loadEnv` ran two queries. | One: `services.env_lost` LEFT JOIN the version (`id = ? AND service_id = s.id`). |
| 5 | The mounts check came after the pull. | It is the first thing the run does (`TestSnapshotWithMountsIsRefused...` asserts no pull). |
| 6 | The registry key was computed in three places. | `policy.RegistryKeyOfRef`; `registries.set`, the resolver and `Secrets` call it; `Secrets` still also reads the legacy Hub names. |
| 7 | Retry count not asserted. | `TestPrivateRegistryDeployWithAuth` asserts the wrong password is not retryable and `jobs.attempt` is 1. |
| 8 | A sub-case never failed. | The "hook that fails" cases are a hook returning `ErrSecretsUnavailable` and the real `Secrets` with the wrong key, both with a log file present (503), and without one ("no log"). |
| 9 | Plan text. | The fuzzers also ran a full 300 s each in the review, with no failure. The `ae6c6d1` merge commit has trailers; only a stray `# Conflicts` block is in it, left as is (PR #15 is squash-merged). The `deploys.log` budget row and the step 15 `docs/security.md` list are updated. |
| 10 | Rulings. | `registries.set` keeps the 503 on a lookup failure. Mounts are refused until step 8. The `services.list` mounts query is folded into one (S1). |

## Revision 8 (steps 8 and 9 implemented)

**Steps 8 and 9 are done together on PR #15** (not marked ready, not merged), as one batch for one combined review. The commits, in order (all after `2febe79`):
- `f7beb06`: step 8, `--bind-root`, nested roots refused, one Docker root read per create, the `nosuid,nodev` and group warnings;
- `804fda0`: step 8, `services.set_volumes`, the snapshot's mounts at the check stage, the overlap rule's `existing` set;
- `5c99f18`: step 8, `services.delete` with `delete_volumes`;
- `a65a459`: step 8, the docs (bind-root section, A5 row) and a changelog note;
- `d19b32b`: step 8, integration tests and the kill -9 case with a volume;
- `5a6cebf`: step 9, the agent inspects the project network before it creates a container;
- `f317dd7`: step 9, per-project networks, service DNS, the project lock, `reconciler.remove_network`, docs;
- `80a6a65`: step 9, integration tests and the kill -9 case with two networks;
- `e11a747`: OpenAPI and web types regenerated (`dns_name` is `omitempty`);
- `6952792`: QM3b-11, which no step named (departure 9);
- the commit with this text.

### What step 8 built
- **`--bind-root DIR`** (repeatable, absolute) in `cmd/serverdock`. One function (`bindConfig`) builds the `policy.BindConfig` from the flags, **carrying both socket paths** (`TestBindConfigCarriesTheRootsAndBothSockets` also starts a real server with a root that holds the control or the debug socket's directory and finds it refused). The startup log says "bind mounts are off" or lists the real roots. **Nested roots are refused** at start, naming both (two spellings of one real path are one root). A root is still refused while ServerDock runs in a container.
- **Warnings at start (not refusals):** a root whose filesystem is not mounted `nosuid,nodev` (read from `/proc/self/mountinfo`, `policy.MountOf`), and ServerDock's group having other members in `/etc/group` (`policy.GroupMembers`). A file that cannot be read is a warning of its own, never a silent pass (`TestBindRootMustBeNosuidNodevOrWarns`).
- **One `/info` read per create or save.** `BindRules.Checker()` and `ResolveMany` read Docker's data root once; the agent's new `Deps.BindCheck` is asked once per create (it replaces the per-mount hook in production; `CheckBindSource` stays for tests). `TestCheckerAndResolveManyReadDockerRootOnce`, `TestBindCheckRunsOncePerCreate`.
- **`services.set_volumes`** (admin, mutate, **`Sensitive`**): the complete list (at most 10). Shapes are checked at the boundary; a bind entry needs a bind root and passes `ResolveMany`; the overlap rule runs **inside the write transaction**. A removed entry keeps its row with `detached_at` (the Docker volume is never touched); the same name or path reattaches the same row (every attached row is detached first, then the wanted ones return, so a swap of two targets never meets the unique index). `services.get` and `list` show `volumes` (the attached ones).
- **`existing` for the overlap rule** (`bindSources`, `volumes.go`): every other service's current list; the queued, running and live deploys of every service (their snapshots); and the deploys of every container of this install that Docker lists, in any state (a stopped candidate or old version kept for the resync). Each recorded path is **resolved afresh** (`BindRules.Normalise`: its real path if it exists, else cleaned). A snapshot that cannot be read refuses (fail closed). The same service's other records may name the **same** path (departure 1).
- **The runner runs the mounts.** The `not_supported` refusal is gone (the code and its test too). At the check stage, under the service lock: bind sources are resolved and judged and the overlap rule is applied (a rollback runs the same check stage), **before any volume is made**; then `volume_ensure` for each named volume; then `BuildCreate` gets `Instance` and the final mounts (a volume by its Docker name, a bind by its real path). A deploy that records a bind while no root is configured fails before the pull. A volume that is not ServerDock's (`refused_unowned`) fails the deploy with the recovery text (never adopted: `docker volume rm <name>` or another name); Docker not answering is transient and retried.
- **`services.delete` takes `delete_volumes`** (`ServiceDeleteIn`; default false), carried **only in the job's payload**, so a "delete again" asks again (`TestDeleteAgainAsksForDeleteVolumesAgain`). Order: route away, containers, **volumes (the detached ones too)**, logs, rows. A volume in use is kept ("volume ... kept: in use by another container") and the delete finishes; a timeout from `volume_remove` is **unknown**: it is asked again, `not_found` then means removed, a conflict means in use, and a second timeout fails the delete with the rows kept and the service flagged (never "kept" for an unknown outcome). Bind host directories are never touched.
- **Docs:** the bind-root section and the volumes section in `docs/architecture.md`; the A5 row in `docs/security.md`; a changelog note.

### What step 9 built
- **Locks** (`locks.go`): `ProjectLocks`, a reader/writer lock per project with no goroutine and no timer (a channel closed and replaced at each release; a waiting writer holds new readers back). The **order is project, then service, then allocator, then route**, written at the top of `locks.go`; the `testhooks` checker knows four ranks and a project lock held by many goroutines at once.
- **`ProjectNets`** (`projectnet.go`): the /25 is the **first free /25 of `10.250.0.0/16`** (or `--project-pool`, validated: canonical, /16 to /25, private space) that overlaps no host interface or route, no Docker network, the app network or another project, chosen in **one `WriteTx`** (Docker's list and the host's ranges are read just before it) and recorded with `UPDATE ... WHERE subnet IS NULL`; the partial unique index is the backstop, with one retry. The recorded range is checked against the host and Docker at every deploy (its own network and bridge excluded); an overlap or "no free range" refuses **that project only**, with the plan's wording.
- **The runner:** the shared project lock is taken at the start of a deploy job and released once its container exists; the check stage ensures the network (`project_network_ensure`); `BuildCreate` joins it with the service name as the alias. The agent now **inspects the project network before it creates** (it must exist, carry managed, this install and this project, and be internal) and answers a missing one with a fixed `not_found` that the control plane acts on (`IsProjectNetworkMissing`); a 404 from Docker's create is classified by inspecting again, so a missing image is never mistaken for it. A miss is ensured **once** and the create sent once more. Any other refusal is `start_failed` (no new stage; the boot pass has no new rule).
- **The delete flow** takes the project lock exclusively first, then the service's. `deleteRows` reports from inside its transaction whether the project row went; only then, after the commit and still under the locks, the network is removed (never forced; a network that cannot be removed is left and logged; `not_found` is done because the exclusive lock is held).
- **`reconciler.remove_network`** (destructive, admin, `ConsoleOnly`, `System` reason as in the plan) and its resync rule (end of the full resync): the networks are listed from Docker **before** the project rows are read; only a network named exactly `serverdock-<id8>-p<N>` with the managed and instance labels and `serverdock.project` = N whose project has no row is a candidate; the project's lock is taken with `TryLock` and a busy project is skipped; the action checks again that the row is absent; if the list or the query fails the rule is skipped. It is listed under "Unattended destructive actions" in `docs/security.md` (the list is now four entries).
- **Docs:** the blue-green DNS note, the project-network section and the host-firewall note in `docs/architecture.md`; the security entry above; a changelog note. `services.get` and `list` show `dns_name`.

### Departures and choices to confirm
1. **The overlap rule lets the same service's OTHER records name the same path.** The plan says `existing` includes "the same service's running deploy (blue-green old against new)", and `policy.CheckBindOverlap` refuses an equal path, so every redeploy of a service with a bind mount would have been refused. The rule is: equal to a path of the same service's own live, running, queued or container-kept deploys is fine (the same directory carried over; blue-green old and new are read-only by construction, and a writable bind makes the deploy stop-first); a path **above or below** one of them is refused; another service's record is refused in every case, equal included.
2. **The `nosuid,nodev` check warns, it does not refuse** ("warn (or refuse)"): refusing would keep bind mounts off on most hosts whose roots sit on an ordinary mount. `security` to confirm.
3. *(Amended by review fix A: the delete takes no project lock until its end.)* **The shared project lock is taken at the start of the job, before the service lock**, and released after the create, not "from `project_network_ensure`". The plan's order is project, then service, and a job takes its service lock first thing; taking the project lock later would reverse the order. The cost: a delete of a sibling service waits for another service's pull. `systems` to confirm.
4. *(Resolved by review fix B: the result is kept on the job and read by `services.delete_result`.)* **The per-volume sentences of a delete are in the action's output and the server log, not in the audit outcome row.** An audit outcome row holds only `result` and `error` (and the runner drops a job's output), so "the output and the audit outcome say ..." is true of the output only. A kept volume does not fail the delete. Follow-up for step 14 if the dialog must show it after the fact (it needs somewhere to keep it).
5. **`services.get` and `list` gain `volumes` and `dns_name`** (both `omitempty`), which the plan's table does not list, so a client can read the list it sets; `services.delete` gets its own input type (`delete_volumes`). OpenAPI and web types are regenerated.
6. **The agent inspects the project network at create** and a fixed not_found message tells the control plane to ensure it again. The plan's design text says the agent does this, but steps 3 and 4 had not built it. It also answers the Revision 3 hand-off (detect a missing network by an inspect, not by Docker's message).
7. **`set_volumes` needs Docker's container list for a bind entry** (the overlap rule counts containers kept for the resync): with no lister or no answer nothing is saved (503).
8. **The unique-index retry of the allocation cannot be reached** under the single writer; it is the backstop the plan asks for. `TestProjectSubnetUniqueIndexForcesTheRetry` pins the index, not the retry.
9. **QM3b-11 is implemented here.** No step of the plan carries it, and bind mounts go live in step 8. For a service with an attached bind mount, `services.set_source`, a new tag through `services.update` and a rollback to another repository are refused inside the action unless a signed-in user with fresh two-factor asks; tokens and MCP are denied without a two-factor prompt they could not answer (`bindGate`, `volumes.go`). The refusal is a denial returned from inside the action, so the audit rows are the intent and an error outcome, not a `denied` row. Say if you would rather have it in a later step.
10. **`--project-pool` is validated to /16 to /25** (at most 512 networks to scan).
11. **A busybox test app** gains `/cgi-bin/data` and `/cgi-bin/peer?name=<host>` instead of the plan's `-resolve` flags (the image is busybox; the health path `/cgi-bin/peer?name=db` is healthy only if `db` resolves and answers). The kill suites give every scenario's server a `--project-pool` of its own (as they already give it an `--app-subnet`): see the open question on two installs.

### Tests
**Step 8** (all named tests exist and pass): `TestWritableVolumeForcesStopFirst`, `TestReadOnlyVolumeAllowsBlueGreen`, `TestBindRefusedWithoutABindRoot` (the action, and `TestBindMountFailsWithoutABindRoot` in the runner), `TestSetVolumesNeedsFreshTwoFactorAndDeniesTokens`, `TestRemovingAVolumeEntryKeepsTheDataAndTheRow`, `TestReaddingTheNameReattaches`, **`TestOverlapSeesQueuedAndRunningDeploysAndKeptContainers`** (save time: another service's list, a queued and a running deploy, the same service's live deploy above and below, a live deploy of another service, a container that only Docker's list names, a recorded path that is now a link, an unreadable snapshot, Docker not answering) with **`TestOverlapAtTheCheckStageSeesEverySource`** and **`TestRollbackRerunsTheOverlapCheck`** for the check stage, `TestBindRootMustBeNosuidNodevOrWarns`, `TestDeleteKeepsVolumesByDefault`, `TestDeleteVolumesIncludesDetachedOnes`, `TestDeleteAgainAsksForDeleteVolumesAgain`, `TestVolumeInUseIsReportedKeptAndTheDeleteFinishes`; integration `TestDataSurvivesARedeploy`, `TestVolumeTriggersStopFirstUnderLoad` (maintenance 503 only, zero Caddy loads), `TestBindMountUnderATempRoot` (the real rules and filesystem), `TestKillNineStopFirstWithAVolume`.
- Extras: nested roots, the Docker root read once, `Normalise`, mountinfo and group parsing, `BindCheck` once per create, `TestBindConfigCarriesTheRootsAndBothSockets`, `TestBindRootFlagIsRepeatableAndAbsolute`, bad set_volumes entries, the unlabelled volume's recovery text, a transient volume failure retried, a refused bind leaves no volume behind, an unowned volume at delete, `TestVolumeRemoveTimeoutIsUnknownNeverKept`, the QM3b-11 pair (`TestImageChangesOfAServiceWithABindMountNeedFreshTwoFactor`, `TestRollbackToAnotherRepositoryOfAServiceWithABindMountNeedsFreshTwoFactor`).

**Step 9** (all named tests exist and pass): `TestCandidateReachesPeersByNameDuringItsHealthGate`, `TestProjectSubnetAllocationIsAtomic` (40 projects, three asks each, at once), `TestNoFreeSubnetRefusesOnlyThatProject`, `TestOverlapRefusesOnlyTheAffectedProject`, `TestMissingProjectNetworkIsEnsuredOnceAtCreate`, `TestStartFailureFromTheProjectNetworkKeepsTheOldServingBlueGreen`, `TestStartFailureFromTheProjectNetworkRestoresTheOldStopFirst`, `TestRestoredOldContainerKeepsItsProjectEndpoint` (real Docker), kill -9 at `start` with two networks (`TestKillNineAtStartWithTwoNetworks`, both strategies, `start:before` and `start:after`), `TestDeleteOfLastServiceRacesANewServiceDeploy` (`testhooks`: the delete stops at two seams; a deploy of a new service in the same project **waits** for it, a new project's deploy does not), `TestResyncRemovesAnOrphanProjectNetworkWithoutForce`, `TestRemoveNetworkIsSystemOnlyAndListed`, and the integration tests `TestServicesResolveEachOtherByName` (a musl and a glibc client on both networks, with a search domain, no `--dns-search`), `TestOtherProjectsCannotResolveOrReach` (the name, the project address and the app-network address, with a same-project control), `TestUnhealthyCandidateLeavesTheNameWhenRemoved`, blue-green under load with the project network (`TestBlueGreenWithProjectNetworkUnderLoad`: zero non-2xx, zero Caddy loads).
- Extras: the pool flag, `firstFree25`, the project lock (shared, exclusive, waiting writer, context), the lock-order checker with the project rank, `TestDeployWaitsForTheProjectLockBeforeItEnsuresTheNetwork`, the agent's inspect refusals and 404 classification, the network removed only with the last service and left when it cannot be removed, the orphan rule's skips (busy project, failed list, failed project query, the exact name and label rules), the action's re-check, a real-daemon ensure-again at create.
- **Mutations checked to fail the tests** (each by editing the code, running the named tests, restoring it): step 8: each of the six sources of `existing` dropped one at a time (other services' lists; queued and running deploys; the live deploy; the container ids; the same-service exception removed or widened); at the check stage the container ids and the overlap call; the unlabelled-volume mapping; the delete query without the detached rows; `remove` always off; the "already gone" and timeout rules; the payload flag forced; the `Binds` guard (it **survives**: the early refusal before the pull covers it, so it is defence in depth); the sockets dropped from `BindConfig`; the nested-root check; `BindCheck` unused; `Checker` reading Docker's root per source; QM3b-11 at `set_source`, at `update`, at the rollback and the token branch. Step 9: the allocation ignoring other projects' ranges; `ProjectNetwork` forced false (unit and integration); the ensure-again removed and made unbounded; `projectGone` always true; the shared project lock removed from the deploy; the delete's exclusive project lock removed (`TestDeleteOfLastServiceRacesANewServiceDeploy` fails); the resync's `TryLock` removed; the orphan rule without the project test, without the instance label; the action without its re-check.

### Results (local, Linux amd64, Docker 29.9.3, go1.27.0)
Commands, from the repository root, each at the head before this text (the plan text and the changelog change no code):
- `go build ./...` and `gofmt -l .`: clean. `go vet ./...`, `go vet -tags integration ./...`, `go vet -tags testhooks ./...`: clean.
- `go test -race -count=1 ./...`: **every package ok except three that failed once on a busy machine** (all packages ran at once under `-race`): `TestAdminResetWithTheKeyNeverTouchesAppSecrets` ("server not ready"), `TestEachMethodHonoursItsDeadlineOnAHangingHeader/ContainerPorts` (took 7.1 s) and `TestPullThatKeepsMakingProgressIsNotStalled`. Each passes alone, and `go test -race -count=1 ./cmd/serverdock ./internal/agent/dockerapi ./internal/agentops` then passes in full (82 s, 14 s, 11 s). Earlier in the batch `TestAllocationFailsTransientlyWhenDockerIsUnreachable`, `TestLoadCounterWithTheRealApplier` and `TestDummyHashWithin20PercentOfARealOne` failed once the same way and passed on the next run.
- `go test -race -tags testhooks -count=1 ./internal/deploy` (what CI runs, with the lock-order checker): **ok** (143 s; 431 tests).
- Integration, Docker 29.9.3 (Linux), a local `registry:2` and the test app image built from `internal/agent/dockerapi/testdata/app` (`SD_TEST_APP_IMAGE=127.0.0.1:5000/sd-testapp:1`): `go test -race -tags integration -count=1 ./internal/agent/dockerapi/... ./internal/agentops/... ./internal/deploy/...`: **ok, ok, ok** (55 s, 16 s, 306 s; 94, 91 and 453 tests in those packages with the tag). `go test -race -tags integration -count=1 -timeout 15m -v -run 'TestKillNine' ./cmd/serverdock`: **ok** (68 s): `TestKillNineBlueGreen` (9 stages), `TestKillNineStopFirst` (11), `TestKillNineStopFirstWithAVolume` (5) and `TestKillNineAtStartWithTwoNetworks` (2 stages x 2 strategies), all passing.
- Web: `cd web && npm ci --ignore-scripts && npm run check && npm run check:e2e && npm run build`: pass (JavaScript 41.7 KB first load, 115.6 KB total gzip; the previous figures were 41.5 and 115.1 KB, built with another Node version, and no source file of the SPA changed). `make openapi` and `make web-types` were run. `node site/scripts/screens.mjs state` says **stale=true**: the committed screenshots are refreshed from the CI artifact of this branch's run.
- **Not run here:** `TestDaemonRestartKeepsRoutesCorrect` (it restarts the daemon), the Docker RC leg, Playwright, `govulncheck`, S2 and S4.

### Footprint
- **Binary**, `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o <out> ./cmd/serverdock`, go1.27.0, no `spa` tag: base `2febe79` **54,919,328 bytes raw, 19,855,934 bytes gzip -9**; head **55,091,360 raw (+172,032, +0.31 %), 19,917,869 gzip -9 (+61,935)**.
- No new dependency. No new goroutine, timer, ticker or cache: `ProjectLocks` waits on a channel against the caller's context; the allocation, the overlap check, the orphan rule and every Docker call run inside a request, a job or the existing full resync. The orphan rule adds **one `GET /networks` and one `SELECT` per full resync** (each events (re)connect). No package-level work (`TestNoPackageLevelWorkInNewPackages` passes). Agent mode is unchanged: the new agent code is in the local-only ops.
- S2 and S4 were not re-run (the plan names S2 for steps 10 and 11 and no S4 path changed).

### Follow-ups
- **Step 10:** `Facts`, `set_resources`, the host-total checks (unchanged).
- **Step 13/14:** the Storage screen (volumes, detached ones, the delete dialog and its "kept: in use" result needs somewhere to read it from, departure 4), the Network card (`dns_name`), the bind-mounts-off notice, the QM3b-11 prompts (`mfa_required`).
- **Step 15:** `security.md`: the A5 row is in (step 8); add the accepted risks the plan lists, B10's project-network path, N13's `allow-direct-routing`, the two-installs allocation note below; the screenshots are stale (`docs/api/openapi.json` and `web/src` changed) and are refreshed from the CI artifact of this branch's run, not from a local capture.
- **M6:** the `sqlite_sequence` note (Revision 4, item 10) stands.
- **Not done, named earlier:** the distinct agent error code for the gateway-mode cause (Revision 3); `TestDaemonRestartKeepsRoutesCorrect` (the CI step that restarts the daemon) was not run locally.

### Open questions
1. **Two ServerDock installs on one Docker host that deploy their first service at the same moment can pick the same /25** (each avoids what exists when it looks; the window is the time between its allocation and its `project_network_ensure`). The loser's project then keeps a range Docker refuses, and a project's range is never changed. Reliable detection and re-allocation (clear a range whose network was never created, once) is possible; say if it is wanted now. The same race exists for the app subnet at first start (`--app-subnet` is the answer there, `--project-pool` here).
2. *(Closed by review fix A.)* **A delete holds a worker while it waits for the project's lock** (departure 3), up to the longest pull or health gate of a sibling. Accept?
3. *(Closed by review fix B: `services.delete_result`.)* **The delete's per-volume result** is not stored anywhere (departure 4). Where should step 14 read it from?
4. **Flaky tests seen while running the whole suite at once on a busy machine** (they pass alone and in their own package): `TestAllocationFailsTransientlyWhenDockerIsUnreachable` (retries every 10 ms), `TestLoadCounterWithTheRealApplier`, `TestAdminResetWithTheKeyNeverTouchesAppSecrets` ("server not ready" after 18 s), `TestEachMethodHonoursItsDeadlineOnAHangingHeader`, `TestPullThatKeepsMakingProgressIsNotStalled` and `TestDummyHashWithin20PercentOfARealOne`. None touches this batch's code; they are timing-dependent. `TestAResyncRequestMadeWhileTheStreamIsDownIsKept` is flaky too, and **was already flaky at `2febe79`** (`systems` reproduced it there). Nothing was skipped or loosened.

### Reviews required for steps 8 and 9
`reviewer`; `security` (required; the bind rules and the overlap rule, QM3b-11, the unattended action, the delete's volume removal); `systems` (required for both: the lock order and the shared lock's reach (departure 3), the allocation, the failure paths at create, the resync rule). `footprint` is not required by the plan for these steps (the numbers are above). `accessibility`: not needed (no screen).

CI: the steps 8–9 commits and their review fixes are green on draft PR #15 at `dfe5d24` (run 46793268243: `lint-test`, `integration`, `e2e-docker`, `e2e-ui` 1–3, `e2e`, `web`, `build` amd64/arm64, `screens` pass; `bench-gate` fails on a draft by design; the `site` workflow fails in `npm audit (deploy lockfile)` on advisory GHSA-37g9-w4hg-h9qr for `ws` pinned by `wrangler`, which this PR does not touch). Reviews: `reviewer` APPROVED, `security` APPROVE, `systems` APPROVE after the fix round. `systems`' re-review found that `TestProjectLockWaitEndsWithTheContext` could hang when its writer goroutine ran first; the reader is now taken first, and `set_volumes` uses one clock for both reads (the follow-up commit after `dfe5d24`). The 'project lock at the delete's start' mutation is still caught only by the package timeout (a fail-fast assertion was tried and did not shorten it); `systems` rated that acceptable.

## Revision 8, review fixes

`reviewer` CHANGES NEEDED, `security` REVISE and `systems` REVISE on `aad01c0`. All of the following were done in one round (HEAD was `6bddf30` when it started: the approved UI mockups and the refreshed screenshot manifest were merged in).

| Item | Done |
|---|---|
| **A** (reviewer 1, systems 1, High): the delete held the project lock exclusively for its whole run, so a slow volume removal held up every sibling's deploy | The delete takes **no project lock while it works**. After `deleteRows` reports that the project row went, it lets go of its service lock (idempotent: the service is gone) and takes the project's lock exclusively, on an uncancelled context bounded by `SwitchBound`, to remove the network; a lock that cannot be had leaves the network to the resync rule. Order stays project, then service; `not_found` still counts as done only under the exclusive lock. Deploys keep the shared lock from the job's start. `TestDeleteOfLastServiceRacesANewServiceDeploy` is rewritten (a sibling's deploy does **not** wait and the network stays; a deploy that holds the project's lock makes the removal wait), `TestSlowVolumeRemovalDoesNotBlockASiblingsDeploy` is new; the lock comments, `docs/architecture.md` and the step 9 text are amended. Mutation: the exclusive lock taken at the delete's start again makes the slow-removal test fail. |
| **B** (reviewer 2): the per-volume result was not readable | Migration 0005 (unreleased) gains a nullable `jobs.result TEXT` (`CHECK length <= 4096`); `v5.db` is regenerated (`TestGenerateV5Fixture -update-v5`; `TestJobsResultColumn` checks the column on the fixture and on a fresh database). The delete job writes one sentence per volume when it ends, **also when it fails** ("removed", "kept: in use ...", "kept: not ServerDock's ...", "kept: delete_volumes off", "unknown: Docker did not confirm it"), cut to 4 KiB. The read is the new `services.delete_result {job}` (read, admin) by the job number `services.delete` answered with: the smallest read, since the service's rows are gone and no job-status read existed. The step 8 and UI item 4 texts say where the result lives. **M4a's `v6.db` fixture (and its migration number) must be regenerated after this merges into the M4a branch.** |
| **C** (reviewer 3): a failed re-ensure after the stop-first gap was retryable | `start()` clears `retry` for that failure when the old version was stopped (`stopSent` or `gap`); the deploy ends `start_failed` and `restoreOld` starts the old container. `TestReEnsureFailureAfterTheStopFirstGapIsNotRetried` (one attempt, old running, app_safe yes). |
| **D** (reviewer 4, security Medium 2): `services.deploy` with an `image_ref` skipped the QM3b-11 gate | `bindGate` runs in `queueDeploy`'s enqueue transaction whenever the image differs from the one the request read, so a bind added meanwhile is seen (the frozen-configuration check of the same transaction answers a concurrent add first, also fail closed: `TestDeployWithAnImageRefSeesABindAddedDuringTheRequest`). The security probe is `TestDeployWithAnImageRefGoesThroughTheBindGate`; `services.deploy` is in `TestImageChangesOfAServiceWithABindMountNeedFreshTwoFactor`. The QM3b-11 text (architecture.md, this plan) lists the action, and says that the in-action `DeniedError` stays: the audit is the intent and an error outcome. |
| **E** (reviewer 5): `volume_remove` timeout left the service marked unknown | It is not marked (the outcome of one volume says nothing about the service's containers). Test assertion in `TestVolumeRemoveTimeoutIsUnknownNeverKept`. |
| **F** (security Medium 1): the overlap set judged the typed path re-resolved now, so a retargeted link hid the mounted directory | A bind path must be **its own real path**: `set_volumes` and the check stage refuse one that resolves elsewhere ("not a real path"), so the recorded path is the mounted path. `bindSources` keeps both the recorded path and what it resolves to now. Regression tests: `TestRetargetedLinkCannotHideTheMountedPath`, `TestBindMountMustBeItsOwnRealPath`. |
| **G** (security lows) | (1) The agent **refuses** a source that is not its own real path instead of swapping it (`TestAgentSendsTheReResolvedBindPath` now has the link case). (2) The directory of each socket's real path is denied too (`TestBindRootRefusesTheRealDirectoryOfALinkedSocket`). (3) The start warns when `/etc/group` lists members of gid 0 other than root (`TestBindRootMustBeNosuidNodevOrWarns`). (4) The plan 0009 hand-off (systemd hardening, `/proc/1/mountinfo`) is in "Notes this plan hands to later plans". (5) **For step 15's `security.md` accepted risks:** QM3b-11 does not cover a mutable tag that is re-pushed and then redeployed (the same reference, no image change), an admin `env_set` of `LD_PRELOAD` and its kin, or a token's `set_source` before a bind mount exists; deviation 2 (the `nosuid,nodev` check warns and does not refuse); and the edge that a container whose deploy row is gone is skipped by the overlap rule (relevant to M6 restores). **Step 13/14** shows the `nosuid,nodev` warning (and the group warnings) in the host facts UI. |
| **H** (systems 2): a range taken before its network existed stuck the project forever | In `Ensure`, if the overlap check fails and the project's own network is **absent** from the list just read, the range is cleared (`UPDATE ... WHERE id = ? AND subnet = ?`) and chosen again, once per `Ensure`; when the network exists the refusal stands, and its text says a project keeps its range and `--project-pool` applies only to projects without one. `TestProjectRangeTakenBeforeItsNetworkExistedIsChosenAgain` (a foreign network on the recorded range). This closes open question 1 of Revision 8. |
| **I** (systems 3): filesystem resolution inside the write transaction | `set_volumes` reads the raw recorded rows and resolves outside the transaction (`bindRaw`, `resolveSeen`); inside it reads the raw rows again and refuses "changed while this was being saved; try again" when they differ. The bind-root docs say a root should be on a local filesystem. |
| **J** (systems 4): a just-failed kept candidate missing from `existing` | The deploys query also takes any deploy that finished in the last five minutes (`recentFinish`). |
| **K** (systems 5): the text said `reconciler.remove_network` takes the project lock | It does not; the resync does (`TryLock`), and the action re-checks that the row is absent (ids are never reused). Text and comments fixed; no code change. |
| **L**: flaky tests | Recorded in Revision 8's open questions, including `TestAResyncRequestMadeWhileTheStreamIsDownIsKept` (flaky at `2febe79` too). Nothing was skipped or loosened. |

### Results (local, Linux amd64, Docker 29.9.3, go1.27.0)
At the head of the round (Docker 29.9.3, local `registry:2`, the test app image):
- `gofmt -l`, `go vet ./...`, `go vet -tags integration ./...`, `go vet -tags testhooks ./...`: clean.
- `go test -race -tags testhooks -count=1 ./internal/deploy`: **ok** (148 s).
- `go test -race -count=1 ./internal/policy ./internal/agentops ./cmd/serverdock ./internal/jobs ./internal/store ./internal/api ./internal/actions`: **all ok**.
- `go test -race -tags integration -count=1 ./internal/agent/dockerapi/... ./internal/agentops/... ./internal/deploy/...`: **ok, ok, ok** (54 s, 16 s, 302 s). `go test -race -tags integration -count=1 -timeout 15m -v -run 'TestKillNine' ./cmd/serverdock`: **ok** (63 s; all four suites).
- `make openapi` and `make web-types` run; `npm run check`, `npm run check:e2e` and `npm run build` pass (41.7 KB first load, 115.6 KB total gzip). The screenshots are stale again (OpenAPI changed): refresh them from the CI artifact.
- **Mutations re-applied and failing the tests:** the `bindGate` dropped from `services.deploy`; the project lock taken at the delete's start (`TestSlowVolumeRemovalDoesNotBlockASiblingsDeploy` deadlocks and fails by timeout); the re-ensure made retryable; the real-path refusal dropped at save, at the check stage and in the agent; the socket's real directory not denied; `MarkUnknown` back; the own-network test of the range reset removed; the five-minute window moved.

## Revision 9 (steps 10 to 12 implemented)

**Steps 10, 11 and 12 are done together on branch `m3b-b`** (based on `phase-1-m3b` at `d6e5ad8`; not pushed). The commits, in order:
- `f18ea9c`: step 10, `Info` and `DataRoot` share `Facts`' two readers; `TestEventsFilterUnchanged`;
- `3a0ffd8`: step 10, `set_resources`, the check-stage host check, the OOM tracker and the gate, `deploy.Engine` (the host facts), and, because they share that type, the code of step 11 (`system.docker`, `system.docker_ack`, the pre-28 log line); OpenAPI and web types regenerated;
- `72650ce`: step 11's tests, the step 10 integration tests, `docs/architecture.md`, a changelog note;
- `507ed9c`: step 12, the CI job, its trigger script, the amended exit wording and the release checklist;
- `d938cf7`: the private-registry integration test gets host totals;
- the commit with this text.

### What step 10 built
- **`services.set_resources`** (admin, mutate, not Sensitive): `memory_mb?`, `cpus_milli?`, `no_new_privileges`, the complete set (an omitted limit is removed). Shapes are checked at the boundary (at least 32 MB / 50 and steps of 50, at most 2^30 MB / 1024 CPUs so nothing overflows). Memory and CPUs are checked against Docker's totals with `policy.ValidateMemoryAgainstHost` and `ValidateCPUsAgainstHost`, **at save and again at the check stage** (`checkHostLimits`, before any Docker work of the deploy). Without limits nobody asks Docker. When the totals cannot be had: a save answers 503; a deploy with a limit fails closed (a transient Docker failure is retried; a server with no source is a `policy` failure).
- **Limits come from the snapshot** (frozen at enqueue, as built in step 1 to 7); the new action only writes the service row. `services.get` and `list` show `memory_mb`, `cpus_milli`, `no_new_privileges`, `last_oom_at` and `oom` (below); `pending_changes` already named them.
- **OOM, in memory and without a timer.** `OOMTracker` (`oom.go`): the reconciler's events callback calls `Note` (a mutex, nothing that waits); the reconciler's own loop calls `Flush` at the top of `drain`, writing `services.last_oom_at` in one transaction. The coalescing timestamp per service (decided in `Note`) allows one write per service per minute. The map is bounded (4,096), dropped by `deleteRows` (`Forget`) and by a `Flush` that finds no row. Container ids an `oom` event was seen for are a ring of 64.
- **The health gate** records `RestartCount` at `confirm` and fails when it grows: reason `oom`, naming the limit ("the new version ran out of memory (its memory limit is 256 MB)"; with no limit: "...it has no memory limit, so the host ran short"), only if the tracker saw an `oom` event for that container id; otherwise `exited` ("keeps crashing (it restarted N time(s)...)"). The old `OOMKilled` check stays as the backstop (it now also names the limit).
- **The Overview entry:** `services.get` and `list` set `oom {at, memory_mb}` only while it shows (`OOMEntry`: under 24 h old and no deploy of the service has succeeded since, decided when read); `last_oom_at` is always shown as the fact. The web `attentionOf` gains "A process in shop/api ran out of memory at 2026-11-22 14:02 UTC (memory limit 256 MB)." (no claim of a restart).

### What step 11 built
- **`deploy.Engine`** (`engine.go`): `Observe` reads `dockerapi.Client.Facts` on every successful events (re)connect (called by the reconciler after the stream opens, before the resync); the facts live in memory. `Facts(ctx)` is what `set_resources` and the check stage use: the stored value, or, when no read has worked yet, one read made now. A failed read is logged (once per connection) and never fails the resync (`TestFailedInfoNeverFailsTheResync`).
- **`meta.docker_engine_version`** is the acknowledged version, recorded silently (`INSERT OR IGNORE`) on the first run. `system.docker` adds `acknowledged`, `pre_28`, `version_unrecognised`, `changed`, `mem_total_mb`, `ncpu` (and still answers, `available: false`, with the remembered values when Docker does not). **`system.docker_ack`** (admin, mutate, audited, target `docker_engine`) takes the `version` being acknowledged and answers 409 if the engine is no longer that version.
- **Log lines:** the pre-28 warning (research 06 wording, "may", pointing at N13) once per distinct version; the baseline on the first run (Info); a change (Warn) once per version; the acknowledgement (Info). An unrecognised string logs an Info line and makes no pre-28 claim.
- `dockerapi`: `Info`, `DataRoot` and `Facts` share `readVersion` and `readInfo` (the Revision 7 hand-off).

### What step 12 built
- **Job `integration-rc`** in `.github/workflows/ci.yml`: stops and purges the runner's `moby-*`, `docker-*`, `containerd*` and `runc` packages (and fails if any is left), removes any Docker apt source, downloads Docker's key and uses it **only if its primary fingerprint is `9DC858229FC7DD38854AE2D88D81803C0EBFCD88`** (checked here against the real key), adds the `test` channel, installs `docker-ce`, `docker-ce-cli`, `containerd.io` and `docker-buildx-plugin`, records `docker version` and the engine kind in the job summary (and says so, with a warning annotation, when the newest build is older than the runner's own stable engine), then runs the same three test commands as `integration` (the packages, the kill -9 suite, the daemon restart test). `continue-on-error: true`; never a required check.
- **Triggers** (`.github/scripts/docker-rc-needed.sh`, tested by `docker-rc-needed_test.sh`, run in `lint-test`): the nightly schedule and manual dispatch; a push to `release/**` or a PR into one (`release/**` is added to the workflow's push branches); a PR that changes `internal/agent/dockerapi`, `internal/agentops`, `ci.yml` or the script. Any doubt (unknown base) runs it.
- Plan 0002's M3b exit wording is amended (RC leg green **or** a written Docker-bug note, read by the maintainer); `CONTRIBUTING.md` gets a "Release checklist" with that line (none existed) and a paragraph on the job.

### Departures and choices to confirm
1. **`Info` and `DataRoot` are not wrappers over `Facts`; they share its two readers.** A wrapper would read both endpoints per call (a bind create would read `/version` too).
2. **The RC is its own job, not a second entry of an `integration` matrix.** A matrix renames the check (`integration (stable)`), which would break a required check named `integration`; a separate job leaves it untouched. The cost is about 40 lines of duplicated steps (a comment says to keep them in step).
3. **UI deferred to step 14:** the Overview Server card (versions, the standing pre-28 warning), the "version changed" entry with **Acknowledge**, and the Resources form. The API for all of them is built. Only the OOM entry in `attentionOf` (text in the existing list) and its Playwright assertion are in this batch; **the Playwright spec was not run** (no browsers here), and the committed screenshots are stale (`openapi.json` and `web/src` changed): refresh from the CI artifact.
4. **`system.docker_ack` requires `version`** (the one shown), so a change that came after is never acknowledged unseen.
5. **`Engine.Facts` reads once on demand** when no connect-time read has worked (request-scoped, no timer), so a deploy or a save after a start with Docker down still works.
6. **The OOM id list is a ring of 64**, not a per-gate registration: no lifecycle to leak.
7. **`last_oom_at` is the event's own time** when it is not in the future, else now.
8. **The commit message of `3a0ffd8`** says the system.docker half is in the next commit; it is in `3a0ffd8` (history is not rewritten).
9. **`release/**` push trigger** applies to every job of `ci.yml`, not only the RC.
10. The RC job needs `go == true` too (a docs-only PR into a release branch skips it).

### Tests
**Step 10** (named, all exist and pass): `TestLimitsRefusedAboveTheHost` (save, check stage, no source, unreadable host, clearing needs no Docker), `TestLimitsFrozenAtEnqueue`, `TestNoNewPrivilegesSwitch`, `TestOOMDuringTheHealthGateNamesTheLimit` (event seen, no event, another container's event, no limit, flag backstop, a restart before the gate), `TestOOMEventWritesAtMostOncePerServicePerMinute`, `TestOOMEntryHiddenAfterADeployOr24h`, `TestOOMCoalesceMapPrunedOnServiceDelete`, `TestEventsFilterUnchanged`; integration `TestOOMIsReported` (the real event writes `last_oom_at`; a candidate that eats its 32 MB fails `oom` naming it; stable over 6 runs) and `TestCPULimitShowsInTheCgroup` (CPU quota 0.5, memory limit, `NoNewPrivs` read from the kernel; a limit above the real host is refused). **Step 11:** `TestFirstRunRecordsTheEngineSilently`, `TestEngineChangeRaisesNeedsAttentionUntilAcknowledged`, `TestEngineChangeSeenAfterADaemonRestart`, `TestPre28WarningOnlyBelow28AndNeverOnAnUnknownFormat`, `TestFailedInfoNeverFailsTheResync`, `TestAckIsAdminAndAudited`.
- Extras: `TestSetResourcesNeedsAdminAndIsAudited`, `TestOOMEventReachesTheDatabaseThroughTheReconciler`, `TestOOMEventTimeIsTheEventsUnlessItIsInTheFuture`, `TestOOMTrackerIsBoundedAndNilSafe`, `TestOOMEntryRule`, `TestSystemDockerShowsWhatIsRemembered`, `TestInfoDataRootAndFactsReadOnlyWhatTheyNeed`, the route matrix's inputs, `docker-rc-needed_test.sh` (19 cases).
- **Mutations checked to fail the tests** (each by editing the code, running the named tests, restoring it): the OOM write not coalesced; limits read from the service row instead of the snapshot; the host check skipped at the check stage; skipped at `set_resources`; a failed read failing the resync; `system.docker_ack` with read scope (no admin); `oom` reason without the event; the gate ignoring `RestartCount` growth; the baseline always 0; the delete not pruning the tracker; `oom` dropped from the events filter; the entry ignoring a later successful deploy; an ack of any version; the pre-28 warning on an unknown format. **Survives:** `INSERT OR IGNORE` changed to `OR REPLACE` for the first-run record: the `!ok` branch that guards it already prevents an overwrite, so it only matters if two processes race (defence in depth, like step 8's `Binds` guard).

### Results (local, Linux amd64, Docker 29.9.3, go1.27.0; the base is `d6e5ad8`)
Commands from the repository root, with `SD_TEST_APP_IMAGE=127.0.0.1:5000/sd-testapp:1` for the integration ones:
- `gofmt -l .`: clean. `go vet ./...`, `go vet -tags integration ./...`, `go vet -tags testhooks ./...`: clean.
- `go test -race -count=1 ./...` (at `507ed9c`): every package ok **except one data race inside a test of `internal/jobs`** (`TestRetryableErrorAfterCancelIsNotRequeued`, a variable of the test itself; that package is not touched by this batch, and the test passes with `-race -count=5` alone).
- `go test -race -tags testhooks -count=1 ./internal/deploy` (what CI runs): **ok** (147 s).
- `go test -race -tags integration -count=1 ./internal/agent/dockerapi/... ./internal/agentops/... ./internal/deploy/...`: at `507ed9c` three failures: `TestPrivateRegistryDeployWithAuth` (**mine**: its snapshot carries limits and its runner had no host totals; fixed in `d938cf7`), and `TestIntegrationRecordStoppedContainerKeepsItsEndpoints` and `TestDeleteRemovesOnlyLabelledContainers` (a container that vanished and a subnet overlap: another agent was using the same Docker daemon at the time). Re-run alone after the fix, with `-run 'TestPrivateRegistryDeployWithAuth|TestDeleteRemovesOnlyLabelledContainers|TestOOMIsReported|TestCPULimit'` and `-run TestIntegrationRecordStoppedContainerKeepsItsEndpoints`: **ok**. `agentops` was ok in the second full run. **A full green run of the whole integration command in one go was not achieved on this shared daemon** (the daemon was also restarted once during the work).
- `go test -race -tags integration -count=1 -timeout 15m -v -run TestKillNine ./cmd/serverdock`: **ok** (60 s; blue-green, stop-first, with a volume, two networks).
- `TestOOMIsReported` passed 6 of 6 runs in a row (`-count=6`).
- Web: `make openapi`, `make web-types`, then `cd web && npm ci --ignore-scripts && npm run check && npm run check:e2e && npm run build`: pass (JavaScript 41.7 KB first load, 115.7 KB total gzip). **Playwright was not run** (no browsers here), so the new Overview assertion is untested; the committed screenshots are stale.
- `.github/scripts/docker-rc-needed_test.sh`: 19 of 19. `ci.yml` parses as YAML. **Not run here:** the RC job, `TestDaemonRestartKeepsRoutesCorrect`, `govulncheck`, full S4.

### Footprint
- **Binary**, `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o <out> ./cmd/serverdock`, no `spa` tag: base `d6e5ad8` **55,091,360 bytes raw, 19,917,610 gzip -9**; head `507ed9c` (the later commits change tests and docs only) **55,177,376 raw (+86,016, +0.16 %), 19,939,641 gzip -9 (+22,031)**.
- No new dependency, goroutine, timer or cache. The new work runs in the reconciler's existing loop (`Flush`, `Observe`) or inside a request or job. Per events (re)connect: two GETs (`/version`, `/info`). The tracker's maps are bounded.
- **S2 idle (informational; CI is the reference).** `bench/idle-memory.sh` cannot run here (it needs cgroup v2 and an in-container Go build; this host has cgroup v1 and no module access in the builder). Instead the two binaries (`-tags spa`, base `d6e5ad8` and head `d938cf7`) ran on the host with the real Docker socket (so the events watcher is connected and `Observe` ran), 45 s warm-up, no sign-in: **goroutines 32 at base and 32 at head** (the same count by the debug socket's dump and `goroutines` in `/debug/mem`); **RssAnon 10,024 kB at base and 10,056 kB at head** (three samples 5 s apart, each flat); VmRSS 52.8 and 53.6 MB (file-backed pages, the binary is 86 KB larger). Not the CI S2 number, and one run each.

### Unverified until CI runs (the RC job could not run here)
- The `apt-get purge` of the runner's packages and the install on the runner's Ubuntu; that the runner user can reach the new daemon's socket afterwards; the key and the `test` channel's `noble` suite (checked from here: the key's fingerprint is right, and `noble/test` holds 29.10.0~rc.2, 29.10.0 and 29.10.1, so today the newest build is 29.10.1, the same as stable's newest, and the "older than stable" note would not fire).
- How a job-level `continue-on-error` is shown on the check list (the workflow run is not failed; whether the job's own check shows red is a GitHub display matter), and that the RC passes `integration_m3b_test.go`'s record tests (the first run must be read, Revision 3).
- The YAML parses, and the script and its test pass here; `actionlint` was not available, so the workflow was read carefully instead.
- Branch protection was not changed (it cannot be from here): `integration` is untouched and `integration-rc` is non-blocking inside the workflow.

### Follow-ups
- **Step 14:** the Server card, Acknowledge, the Resources form (with the host totals from `system.docker` and the kernel warning), the Settings text; screenshots from the CI artifact.
- A gate that sees `RestartCount` grow before the `oom` event reaches the control plane would say "keeps crashing" (the event leaves Docker before the restart, which waits about 100 ms, so this is rare; not measured).
- The RC job's steps duplicate `integration`'s; a shared script would remove that.
- The shared local registry now holds `sd-m3b-oom` tags (the OOM test pushes one per run).

### Open questions
1. Is the standing pre-28 warning and Acknowledge acceptable in step 14 (departure 3) rather than here?
2. Should the RC also run on pushes to `main` that touch the Docker paths (now: the PR and the nightly cover them)?

### Reviews required for steps 10 to 12
`reviewer`; `security` (the acknowledgement action, the apt key pin and the purge, nothing logged beyond engine versions); `systems` (the events callback and the flush on the reconciler's loop, the gate's use of `RestartCount`, fail-closed host checks); `footprint` (S2 idle goroutines and RSS, the binary). `accessibility`: not needed for the one text entry in an existing list; step 14 needs it.

CI: steps 10–12 and their review fixes are green on draft PR #15 at `695fdc8` (run 46800494069): `lint-test`, `integration`, **`integration-rc`**, `e2e-docker`, `e2e-ui` 1–3, `e2e`, `web`, `build` amd64/arm64 and `screens` pass; `bench-gate` fails on a draft by design. **First RC runs:** `integration-rc` replaced the runner's stable Docker 29.4.2 with **29.10.1** from Docker's test channel and passed the integration, kill -9 and daemon-restart suites (runs 46796473234 at `b2d375d` and 46800494069). Reviews: `reviewer` APPROVED and `systems` APPROVE after the fix round; `security` APPROVE (its Low and two hardening notes are fixed: exactly one `pub` key, `cache: false`, `no_new_privileges` required) and `footprint` APPROVE on the batch. The `site` workflow fails in `npm audit (deploy lockfile)` on GHSA-37g9-w4hg-h9qr (`ws`, pinned by `wrangler`), which this PR does not touch.

## Revision 9, review fixes

`reviewer` (CHANGES NEEDED), `systems` (REVISE), `security` (APPROVE, one Low and two notes) and `footprint` (APPROVE) reviewed `m3b-b` as merged into `phase-1-m3b` (`b2d375d`). One round, on `phase-1-m3b`.

| # | Item | Done |
|---|---|---|
| 1 (reviewer 1, systems 4) | **The OOM entry named the live version's limit, not the killed container's.** | `services.last_oom_deploy_id` (nullable, `REFERENCES deploys ON DELETE SET NULL`, in the unreleased migration 0005; `v5.db` regenerated with `TestGenerateV5Fixture -update-v5`). The event's `serverdock.deploy` label is kept with the pending write and stored only if that deploy is the service's own. `services.get` and `list` `oom` now carries `deploy` (the number), `live` and `memory_mb` **from that deploy's snapshot**; with no deploy (no label, pruned, another service's) `deploy` and `memory_mb` are absent and a reader must say nothing about a limit. The web entry says "(the live version, memory limit 256 MB)", "(deploy #3, not the live version, no memory limit)" or nothing. `TestOOMEntryNamesTheKilledDeploysLimit` (live, a candidate with its own limit, the old blue-green container, no deploy, another service's deploy, a deleted deploy), `TestOOMFlushKeepsTheDeployAndRequeuesAFailedWrite`. **M4a's `v6.db` (and its migration number) must be regenerated after this merges into the M4a branch.** |
| 2 (reviewer 2, systems 2) | Engine facts could describe a replaced engine after a failed read. | `Engine` has a `stale` flag set by a failed `Observe`; `Facts` and `Status` read once more on demand while it (or "never read") holds, no timer, and fall back to the last facts if that fails. `EngineSource.Status` and `Ack` take the live version the caller just read: the flags (`pre_28`, `changed`, `version_unrecognised`) are computed for **the version shown**, and an ack names that version. `system.docker` shows `st.Version`. `TestStaleFactsNeverDescribeAReplacedEngine` (27.5.1 to 29.10.0 with a failed `/info`: no old warning next to the new version, an ack of the old version is a 409, an ack of the shown one works, one read then none) and a reworked `TestSystemDockerShowsWhatIsRemembered`. |
| 3 (reviewer 3, systems 1) | `Observe` ran before the first resync, so a hung `/info` delayed the start gate by up to 12 s. | It now runs after the first resync and the buffered events, once the stream is up. `TestBlockedFactsReadNeverDelaysTheStartGate` (the reader blocks; the gate opens and the state loads within 3 s). |
| 4 (reviewer 4) | `DataRoot` returned the cleaned path, which can name another directory. | `DataRoot` returns Docker's path byte for byte; only `HostFacts.DockerRootDir` is cleaned. `TestDataRootIsTheRawPath`. |
| 5 (reviewer 5) | No test for a restart between `confirm` and the gate's first look. | `TestRestartBetweenConfirmAndTheFirstGateLookCounts` (taking the baseline at the first look instead of at `confirm` fails it). |
| 6 (systems 3) | The gate could see `RestartCount` grow before the `oom` event arrived and say "crashing". | The first time the count grew with no event, the gate skips one round and decides on the next look (`grewWaited`); `TestOOMEventArrivingAfterTheRestartIsSeenStillCountsAsOOM` (the event arrives after the look that saw the growth: `oom`; never: a crash). |
| 7 (systems 5) | `Flush` dropped a batch whose write failed. | The batch is put back unless a newer event for the service arrived (`requeueLocked`); the coalescing timestamps stay, so a retry is not a second write. Covered by the test of item 1. |
| 8 (systems 6) | The second `confirm` (before the switch) reset the restart baseline. | It keeps it: a count above the baseline fails the deploy before traffic moves ("before switching traffic: ..." naming the limit when the event was seen, with one interval for a late event). `TestRestartAfterTheGateFailsBeforeTheSwitch`. |
| 9 (systems 7, 8, reviewer nit) | A `MemTotal` or `NCPU` of 0 was accepted; a full tracker map ignored new services; the id ring held duplicates. | `Facts` fails on a total of 0 (`TestInfoParsesVersionsLeniently` and a table). A full map first drops entries older than the coalescing window. The ring holds each container id once (`TestOOMRingDedupsAndAFullMapPrunesOldEntries`). |
| 10 (security L1, I1, reviewer 6) | CI. | The RC job requires **exactly one `pub` record** in the downloaded key file besides the fingerprint check, and `setup-go` has `cache: false` there. `CONTRIBUTING.md`: `ci:full` also runs the RC, and a release-checklist line: if the release branch's last push skipped the RC, run `workflow_dispatch` on it. |
| 11 (security I2) | `no_new_privileges` could be left out and read as `false`. | The input is `*bool` with no `omitempty`, and `Validate` refuses an absent or null value ("no_new_privileges is required"); the schema lists it nullable, so the **doc string says REQUIRED**. `TestSetResourcesRefusesAMissingNoNewPrivileges`. **No web code calls `set_resources` yet; the UI must always send it.** |
| 12 | Race in `internal/jobs` `TestRetryableErrorAfterCancelIsNotRequeued`. | The runner callback uses the job's own id (`j.ID`). Test-only; passes `-race -count=20`. |
| 13 | Notes. | (a) `TestServerRecordsTheAppSubnetAtFirstStartOnly` (`cmd/serverdock`) fails on a shared Docker host when other installs' bridges hold `10.250.x` (it chooses the first free /24); it is environment-dependent and fails the same way at `d6e5ad8`. (b) The per-minute coalescing means a second OOM inside the minute is not recorded, so a **candidate OOM right after a live-version OOM can be hidden for up to a minute** (`last_oom_deploy_id` names the first). (c) If the first-run `INSERT` of the baseline version fails, a version change at that same connection is absorbed as the baseline (the write is retried at the next connection; nothing is lost but the one notice). |

### API changes of this round (for the UI)
- `services.get` / `list`: `oom` gains `deploy` and `live`; `memory_mb` there now means **the killed deploy's** limit and is only meaningful when `deploy` is set.
- `services.set_resources`: `no_new_privileges` is required (nullable in the schema, refused when absent or null).
- `system.docker`: `engine` is the version the flags describe (the live one when Docker answers).
- `system.docker_ack`: unchanged input (`version`).
- Regenerated: `docs/api/openapi.json`, `web/src/lib/api-types.ts`. `web/src/lib/services.ts` (`attentionOf`) and the Playwright assertion changed for the new `oom` fields.

### Results (local, Linux amd64, Docker 29.9.3, go1.27.0)
- `gofmt -l .` clean; `go vet ./...`, `-tags integration`, `-tags testhooks`: clean.
- `go test -race -tags testhooks -count=1 ./internal/deploy`: **ok** (177 s). `go test -race -count=1 ./internal/deploy ./internal/actions ./internal/jobs`: ok. An earlier run of the first batch (`./internal/actions ./internal/agent/dockerapi ./internal/jobs ./internal/store ./internal/api ./internal/agentops ./internal/hub ./cmd/serverdock`) was ok **except** `TestServerRecordsTheAppSubnetAtFirstStartOnly` (item 13a, environment). Two engine tests were timing-dependent after `Observe` moved past the resync and were fixed (they now wait for the read); `-race -count=15` of them passes.
- Integration, `SD_TEST_APP_IMAGE=127.0.0.1:5000/sd-testapp:1`: `go test -race -tags integration -count=1 ./internal/agent/dockerapi/... ./internal/agentops/... ./internal/deploy/...`: **ok, ok, ok in one pass** (61 s, 18 s, 342 s). `go test -race -tags integration -count=1 -timeout 15m -v -run TestKillNine ./cmd/serverdock`: **ok** (75 s).
- `bash .github/scripts/docker-rc-needed_test.sh`: all passed; `ci.yml` parses. `make openapi`, `make web-types`, `cd web && npm run check && npm run check:e2e && npm run build`: pass (41.7 KB first load, 115.7 KB total). Playwright not run (no browsers here).

### Mutations (each by editing the code, running the named tests, restoring it)
The OOM limit read from the live snapshot (`TestOOMEntryNamesTheKilledDeploysLimit`); `Observe` before the resync (`TestBlockedFactsReadNeverDelaysTheStartGate`); `Flush` dropping a failed write; no stale re-read (`TestStaleFactsNeverDescribeAReplacedEngine`); the baseline not taken at `confirm`; no wait for a late `oom` event; the second `confirm` resetting the baseline; `DataRoot` returning the cleaned path; an absent `no_new_privileges` accepted; zero totals accepted; `system.docker` flags from the stored instead of the shown version. **All caught** (the first run of the `Observe` mutation survived because the test only waited 15 s against the 12 s read bound; the test now allows 3 s).

## Revision 10 (steps 13 and 14 implemented)

**Steps 13 and 14 are done together on branch `m3b-ui`** (based on `phase-1-m3b` at `b2d375d`, then merged with `phase-1-m3b` at `f7b1e09`; not pushed). They follow the approved mockups (`docs/design/m3b-*.html`) and the build spec in `docs/design/README.md` ("M3b mockups"). The commits, in order: the test app's `/cgi-bin/env` (`a18bf26`); the web UI for both steps with the step 13 tests; the merge of the backend fix round; the step 14 tests, the docker flows and the test fixes; the commit with this text.

### What was built, per screen
- **Service > Environment** (`environment/+page.svelte`, `lib/EnvEditor.svelte`, `lib/env.ts`). The sub-navigation is Deploys · Environment · Settings. Rows: a table from 1024 px and cards below (a visible label for every cell). A saved variable's name is read-only; a new row's name is an input in a plain cell. A new secret is `type=password` while Secret is ticked (`autocomplete=new-password`); **Show typed values** shows only what was typed in new rows. A saved secret shows "Hidden" with **Replace** (empty password input, focus into it; **Keep the saved value** returns focus to Replace) and **Reveal**. Reveal asks for a fresh code (the shared step-up dialog, "to show NAME"), shows a read-only field with **Copy**, says "Value shown" or "Copied" in the page's one persistent `role="status"` region, never moves focus, and **Hide** clears the region. The Reveal and Hide button is one DOM node, so focus is on Reveal again after Hide without being moved. Errors: a summary linked to each field (bad name, `SD_`, short secret, too many, too large), `aria-invalid` and `aria-describedby` on the field, typed input kept. Save sends `base_version`; a 409 keeps the input, says which versions, and offers **Reload variables…** (asks first, default focus Cancel, "Typed secrets cannot be recovered", focus to the status afterwards) and **Copy my changes (secrets not included)** (names and plain values only, announces "Copied", per the accessibility condition). After a save: "Saved as version N. Deploy to apply." with **Deploy now** (`services.redeploy` when something is live, else `services.deploy`; the consequence is its description), or "Saved. These are the variables the live deploy #N already runs" when the pointer went back. Also: not deployed yet, empty state (hint and docs link, Save off with its reason), `env_lost` banner, the read-only "Set by ServerDock" table, and "Saved, not deployed yet: ..." from `pending_changes` on the service page.
- **New service**: an optional **Environment variables** disclosure, sent in `services.create`; it opens by itself when a field inside it has an error (also for a server refusal that names a variable).
- **Settings > Resources** (`lib/ResourcesForm.svelte`): memory in MB and CPUs (`inputmode=decimal`, steps of 0.05) with the host's totals from `system.docker`, the no-memory-limit warning as the field's description, and the **No new privileges** switch (its name does not include On/Off). `services.set_resources` always sends `no_new_privileges`; an empty limit is omitted (removed). **Network** (read-only, from `dns_name`). **Strategy**: forced stop-first when a saved mount is writable: Blue-green is `aria-disabled` with the reason as its description, and any click or arrow key that checks it is undone at once (the saved setting is not changed). **Storage** (`lib/StorageForm.svelte`): the mounts table with word-plus-symbol states ("Added, not saved", "Removed, not saved", "Saved, applies at next deploy", "Attached", "Detached, data kept"), Add volume and Add bind mount as their own forms (Enter never submits Save storage), **Save storage (asks for a code)** through the step-up dialog, the three notices, a leave-page confirmation (and the browser's own warning on reload or close) while rows are unsaved, and **Deploy now** after a save.
- **Delete service**: the existing typed-name dialog (see departure 1) now lists the volumes, has "Also delete these volumes and their data" (unchecked; the warning is a `role="status"` paragraph and the checkbox's description; the title and the confirm button name the heavier consequence), the danger style, and sends `delete_volumes` only when ticked. After the delete the Services list reads `services.delete_result` by job number (on load and on Refresh) and shows the server's per-volume sentences ("kept: in use", "kept", "removed"); focus goes to the page status.
- **Settings > Registries** (`settings/registries/+page.svelte`, `lib/SettingsNav.svelte`; a tab beside Security): empty, filled (word-plus-symbol columns), Add, Edit (host read-only; the password stays unless **Replace the saved password** is ticked, then the field appears and takes focus; sent as `keep_secret`), errors (summary plus the server's words on the field), the private-address text always present as the checkbox's description and stronger when ticked, Delete with a confirmation (danger style, default focus Cancel, focus to the status after).
- **Overview**: the **Server** card (engine and API version, memory, CPUs, "Docker 28.0 or later" or the standing pre-28 warning), the "Docker changed from X to Y" entry with **Acknowledge** (`system.docker_ack` with the engine version shown; focus to the "Needs attention" heading), and the OOM entry (`attentionOf`, with the deploy and "live version or candidate" fields of the backend fix round). **Services list**: a Memory column ("256 MB limit", "No limit", and "ran out of memory <time>" from `last_oom_at`).
- **Roll back** (service page and Deploy detail, `lib/rollback.ts`): names the environment version the rollback runs; warns when it differs from the current one, and when the target ran with no variables while some are saved now; says so when it could not check. **Deploy detail** gains environment version, memory, CPUs, no new privileges, mounts and "forced by a writable mount", and the OOM reason with a link to Settings.
- **Step-up dialog** (shared): the typed code is kept on an error and selected, so typing replaces it.
- **Test app**: `internal/agent/dockerapi/testdata/app` gets `/cgi-bin/env?name=NAME` (the container's own variable, read from PID 1: busybox httpd clears a CGI script's environment). The plan said `/env/<name>`; the app's other endpoints are under `/cgi-bin/`.

### Departures and choices to confirm
1. **The delete dialog keeps the typed-name field.** The mockup's delete dialogs show no typed confirmation ("as today"), but today's dialog has one and its tests; removing a safety step is not a UI decision. The confirm button is "Delete service" without volumes (as before) and "Delete shop/api, keep volumes" or "Delete shop/api and its volumes" with them.
2. **Detached volumes are not listed by the API.** The Storage table and the delete dialog show the ones removed by a save made in this visit (kept in memory, never stored); after a reload they are not shown, but "Also delete these volumes" still deletes them (the server's rule). **Follow-up (backend):** a list of detached volumes (for example `detached_volumes` on `services.get`).
3. **Bind roots are not in the API.** "Add bind mount" is always offered, with a hint; a refusal "Bind mounts are off on this server" turns the form into the "off" note and drops the added bind rows. **Follow-up (backend):** a `bind_roots` or `binds_enabled` fact on `system.docker`.
4. **The `nosuid,nodev` host-fact warning is not shown**: no API exposes it (the warning is a log line). **Follow-up (backend):** put it, and the group warnings, in `system.docker`.
5. **`system.docker_ack` is not in `docs/api/openapi.json`** (it is registered only when the engine is known), so its output type is written by hand in `lib/services.ts`. **Follow-up (backend):** list it in the spec.
6. **The write-token rollback refusal dialog is not built**: every SPA session is an admin session, so it cannot arise there. A refused rollback shows the server's message in the alert.
7. **The step-up dialog's "too many attempts" state keeps its existing form** (the countdown banner and status; no red field error): an existing test and rule (A2) say the wait is not a code error. The mockup draws the field invalid; kept the existing behaviour, but the typed code is now kept.
8. **A multi-line paste into a one-line value field is refused** with a message (a field would drop the line breaks and change the value silently). A saved plain value that has line breaks is shown in a text area. **Follow-up:** multi-line new values (for example a text area) if wanted.
9. **The Deploy detail does not show a variable count** ("Version 6, 4 variables" in the mockup): `deploys.get` returns only the version.
10. **"Detached" and "Attached" are inferred**: Attached when the live deploy runs the mount (compared with its `config.mounts` when `pending_changes` names storage), otherwise "Saved, applies at next deploy".
11. **The forced-strategy fact** uses `effective_strategy` when the API sends it, else "a saved writable mount forces it" (the API omits it for a service with no live deploy).
12. **The kept-volume sentence of the mockup ("adding a volume with the same name to a new service reattaches it") is not used**: a volume's Docker name includes the service's id, so a new service would not reattach it. The result shows the server's own sentences.

### Tests and results (local, Linux amd64, go1.27.0, Node 22.23, `@playwright/test` 1.65.1 with the preinstalled Chromium headless shell through `E2E_CHROMIUM=/opt/pw-browsers/chromium_headless_shell`, `--trace off`)
- New: `web/e2e/environment.spec.ts` (22 tests), `web/e2e/settings-m3b.spec.ts` (24), `web/e2e/m3b.docker.spec.ts` (2, real containers: a saved plain variable and a secret reach the app through `/cgi-bin/env` after Deploy now and the secret is never on the page; a 64 MB memory limit, 0.5 CPU and a volume are used by the next deploys, stop-first is forced, a delete with the box unticked keeps the volume and the Services list says so). Changed: `services.spec.ts` (a second `details` on New service), `security.spec.ts` (two tabs), `StepUpDialog` behaviour (code kept).
- Covered: every screen state of steps 13 and 14 listed above, zero axe violations in each, Reveal needs the step-up, Hide returns focus to Reveal, a DOM scan (markup, text, fields, history state, storage) finds no secret value before Reveal and none after Hide or a save, no requests while idle (Environment, Registries), keyboard-only paths (Reveal, add and save, resources), 44 px targets and no horizontal scroll at 320 px, no CSP violations (the shared fixture fails every test on one), dialogs name the target and consequence with default focus on Cancel and Escape closing them.
- `cd web && npm ci --ignore-scripts && npm run check && npm run check:e2e && npm run build`: pass (svelte-check 0 errors and warnings; the JavaScript budget line below).
- `E2E_SET=ui` with the projects desktop, phone-390, phone-320, zoom-200, dark, reduced-motion and forced-colors: **2,088 passed, 85 skipped (existing skips), 18 failed at first**; after fixing them (a test that reused a one-time code, an assertion on a visually hidden header, the Security tab count, the second `details` on New service) the failing tests passed in all seven projects (`--repeat-each=2`). One existing test, `service-detail.spec.ts` "a dialog open at browser Back is closed and acts on nothing", failed once in forced-colors in the full run and once each in phone-320 and forced-colors in a repeat run with "API 502 on deploys.list" (a request aborted by the Back navigation): it passes otherwise and passed before this work; treat as a flake to watch (the flaky report will count it).
- `E2E_SET=docker --workers=1` (docker-desktop and docker-phone): **22 passed** (the existing 9 and the 2 new, in both projects).
- **WebKit was not run** (no WebKit build here): the eighth project needs CI. `go vet ./web/` and `go test ./web/` pass. `make web-types` was not needed (the merge brought the regenerated types).

### Chunk sizes (JavaScript, gzip -9 bytes; "own" is the route's page chunk, "all" is everything the route loads)
| Route | before: own / all | after: own / all |
|---|---|---|
| /login | 1,550 / 44,336 | 1,555 / 44,548 |
| /setup | 4,250 / 49,691 | 4,263 / 49,986 |
| Overview `/` (shell layout) | 3,738 / 55,279 | 4,941 / 57,417 |
| /services | 2,286 / 53,827 | 2,995 / 55,471 |
| /services/new | 4,995 / 55,826 | 5,592 / 62,478 |
| service page (Deploys) | 2,011 / 61,688 | 1,819 / 64,227 |
| service Environment (new) | n/a | 4,597 / 73,430 |
| service Settings | 6,522 / 67,100 | 13,716 / 76,175 |
| deploy detail | 8,039 / 58,138 | 8,618 / 60,506 |
| Settings > Security | 7,201 / 58,683 | 7,182 / 59,490 |
| Settings > Registries (new) | n/a | 4,842 / 58,905 |
Whole app: first load **41.7 KB to 42.1 KB**, total **115.7 KB to 143.7 KB** gzip (budget 250 KB). No new dependency; no timer or polling was added (the Services list and Overview ask on load and Refresh only; the delete result is read on load and Refresh).

### Footprint
No Go code changed except the test app image (one 10-line script in `testdata`). The server is untouched; the binary embeds 28 KB more gzip of JavaScript.

### Follow-ups and open questions
- Backend follow-ups: departures 2, 3, 4, 5.
- The screenshots are stale (`web/src` changed): refresh from the CI artifact (not done here).
- A manual screen-reader pass for steps 13 and 14 is the maintainer's (Test plan).
- Open: is the unchanged "too many attempts" step-up state (departure 7) acceptable against the mockup?

### Reviews required for steps 13 and 14
`reviewer`; `accessibility` (required: every screen, the live regions, focus moves, Replace and Reveal, the forced radio, the leave dialog); `security` (required for step 13: no secret value before Reveal, in history state or storage; the reveal path and its step-up; the paste refusal; the clipboard use); `systems` and `footprint` not required (no background work; sizes above).

CI: steps 13–14 and their review fixes are green on draft PR #15 at `d3f4ed7` (run 46815866109): `lint-test`, `integration`, `integration-rc`, `e2e-docker`, `e2e-ui` 1–3 (all 8 Playwright projects, webkit included), `e2e`, `web`, `build` amd64/arm64 and `screens` pass; `bench-gate` fails on a draft by design. Screenshots refreshed from runs 46807666551 and 46813126614. Reviews: `reviewer` APPROVED, `accessibility` APPROVE, `security` APPROVE after the fix round; the orchestrator then made `system.docker`'s `bind_warnings` admin-only (security re-review N-L1, `efed8dc`). Two CI-only fixes on the way: `TestFailingAppDoesNotAffectAnother` takes three distinct ports (`9ae0fa9`), and the browser install is one plain step with apt network timeouts and a 40-minute e2e-ui job limit (`d3f4ed7`; an earlier bounded-retry attempt failed against a slow apt mirror).

## Revision 10, review fixes

One fix round after the `reviewer`, `accessibility` and `security` reviews of steps 13 and 14, on `phase-1-m3b`. Backend changes are request-time reads only (no background work).

| Item | Done |
|---|---|
| 1. `detached_volumes` (reviewer 1, security L2) | `services.get` lists the service's detached named volumes (`service_volumes` rows with `detached_at` set; `ServiceOut.DetachedVolumes`, name and target; test in `volumes_test.go`, including a reattached volume leaving the list). The Storage table and the delete dialog read it; `ctx.detached` is gone. The dialog lists every volume the delete removes (current and detached) and offers the checkbox when only detached ones exist. |
| 2. Host facts (reviewer 3 and 4) | `system.docker` gains `binds_enabled` and `bind_warnings` (what the start already computed, kept in memory: `actions.Deps.BindFacts`, set in `cmd/serverdock/server.go`; `TestSystemDockerShowsTheBindFactsOnlyWhenTheServerKnowsThem`). The Overview Server card shows the warnings; the Storage form shows "Bind mounts are off on this server" from the start (the refusal at save stays as the fallback). |
| 3. OpenAPI (reviewer 5) | The golden-spec test registers `system.docker_ack` with a stub `EngineSource`; `make openapi` and `make web-types` regenerated; the hand-written `DockerAckOutput` is now the generated type. |
| 4. No record (reviewer 2, accessibility M2) | When `deploys.get` has no `config`, Deploy detail says "Not recorded for this deploy" for memory, CPU, no new privileges and mounts; the environment row and the rollback warning say "ran with no variables of its own" and claim no cause. |
| 5. Delete result (reviewer 6) | The result is said in the status region (and stays on the page); an empty status is never focused; the `.catch(() => undefined)` in the test is gone. |
| 6. Per-volume sentences (reviewer 7) | Shown in every final state, failed and cancelled included (test with a mocked failed result). |
| 7. Unknown mount state (reviewer 8) | When `deploys.get` fails while storage changes are pending, a mount says "Unknown: could not check it against the live deploy". |
| 8. Acknowledge with no services (accessibility M1) | If the "Needs attention" heading is gone, focus goes to the status; tested. |
| 9. Accessibility lows | The list string has no bare "○" (words only); the focus on `#env-live` is commented as deliberate; the no-memory warning (and its description link) shows only while the memory field is empty; a click on the forced Blue-green radio says why in the status, and the radio and its label have a disabled look; the lost-variables banner heading is an h3; the racy `expect(acked)` is an `expect.poll`. |
| 10. Security lows | A shown value and typed secret values are cleared on `pagehide` and on a `willUnload` navigation; `autocomplete="off"` on the revealed text area; Remove forgets a shown value; a clipboard-history hint sits with the secret Copy (the setup page's wording); the SPA's HTML is served `Cache-Control: no-store` (`internal/api/spa.go`; the two tests that pinned `no-cache` for the page now pin `no-store`; assets and `version.json` are unchanged), so Back does not restore a page with a shown value. |
| 11. Mockups and build spec | `docs/design/m3b-dialogs-overview.html` (the kept-volume result) and `m3b-environment-reveal.html` (the "too many attempts" state) and the README build spec match what was built (departures 7 and 12). |
| 12. Follow-up | **Multi-line value entry** (a text area, for PEM and JSON secrets) is a planned usability follow-up; departure 8 (the paste refusal) is accepted until then. |

## Revision 11 (step 15: record and close)

**Step 15 is done on branch `m3b-close`** (from `phase-1-m3b` at `257865e`; merged into `phase-1-m3b` as `4747dd6`, then a fix round on the same branch after the step 15 reviews). With it all 15 steps are implemented and reviewed (steps 8 to 14 have their review-fix sections; the step 15 reviews are done with the fix round). **Still open:** the maintainer's manual screen-reader pass for the steps 13 and 14 screens. The final CI run on PR #15 is green at `f369736`. The commits:
- `35c4ebf`: `docs/security.md` (Draft 5), `docs/architecture.md`, the roadmap and plan 0002's M3b status;
- `445eed9`: the measurements, the footprint paragraph of `docs/architecture.md` and this revision;
- **the fix round** (after the reviews of `reviewer`, `security`, `systems` and `footprint`; commits on the same branch after merging `phase-1-m3b` at `2d9ea43`): the site status kept at "next" until PR #15 merges, review-status corrections, the RC record (four runs), `docs/security.md` and `docs/architecture.md` text corrections, the missed criteria and follow-ups below, and two comments (`dockerapi.go`, `idleconn_test.go`) that explain `374e4d4`.

### What was done (the step's list, item by item)
- **`docs/security.md` (Draft 5, M3b close-out):**
  - **Row 154** (registry SSRF) is closed for what ServerDock can check, with the leftovers: DNS rebinding after the check, the token `realm`, blob redirects, a daemon-side `HTTPS_PROXY` or `registry-mirrors`, a name only the daemon resolves, credentials per install and per exact host, the Docker Hub `serveraddress` not verified with real credentials.
  - **Row 128** (host exhaustion): memory and CPU limits and OOM reports are built; limits off by default and no disk quota are the accepted risk. **Row 177** (system actor): `reconciler.remove_network` is system-only with the route-matrix 404. The A6 "Secrets in logs" row, row 124 (the allowlist) and the N13 row (row 153) are updated.
  - **Asset 11**: volumes and bind directories, not backed up until M6, the kept deploy-log files in backups.
  - **A5 bind row** now names the container-created swap (a root container can `chmod` its own mount root, leave a setuid file or `mknod`), the overlap rule as the defence, the `nosuid,nodev` advice (warn, not refuse) and the private-group requirement (warn).
  - **Accepted risks** ("Added by M3b" and the amended M3a bullets): limits off by default and no disk quota; deploy logs narrowed, not clean; kept log files sensitive in backups and a control-character copy of a secret staying on disk (Revision 6, round 2); read-time redaction not covering pruned env versions and the agent's 512-byte cut of `OpError.Msg` (Revision 7 review); Docker holds env in clear; the bind swap window and its actor, and the QM3b-11 gaps (re-pushed mutable tag, `LD_PRELOAD`, a token's `set_source` before a bind exists, the `nosuid,nodev` warning, a container whose deploy row is gone; Revision 8, G(5)); registry leftovers; project-network reach (the gateway path and the Docker TCP API example, the host firewall rule that names one bridge, a manual `docker network rm`, two installs allocating at once); B1's early resolution (R3); an admin reads every secret; OOM report gaps (Revision 9, 13b and 13c); volumes not backed up and the 10 s stop of an interrupted candidate.
  - **N13** with its warning (the pre-28 log line, `system.docker`, the Overview card), the `nat-unprotected` refusal and the daemon-wide `allow-direct-routing`.
  - **Unattended list**: `reconciler.remove_network` was already listed by step 9 with its guards (verified: `TestEveryUnattendedDestructiveActionIsListedInTheThreatModel` passes in `internal/actions`); no change was needed.
  - **New sections**: "M3b surface" and "M3b close-out status" (built, hand-offs, still open). **The plan 0012 hand-off**: MCP never gets `env_get`, `env_reveal` or `deploys.log`; plans 0009 (bind roots, mountinfo, `doctor`), 0010, 0011, 0007 and 0008 are in the same list.
- **`docs/architecture.md`:** project networks and blue-green DNS and volumes were already in (steps 8 and 9); added "Environment variables, secrets and registry credentials (M3b)" (env versions, the redactor, registry credentials, engine checks), the RC's first results, the Footprint paragraph, and two stale M3a sentences. **Background work is unchanged in its table:** checked with a diff of non-test Go code since `8ad0a06` (no ticker, goroutine or `AfterFunc`); the one new `time.NewTimer` is a wait of one health interval inside a deploy job (`restarted`, waiting for an `oom` event), now listed with the other bounded waits.
- **Roadmap and plan 0002:** M3b status "implemented, merge pending"; the boxes are not ticked until the merge.
- **Release note on service DNS after the next deploy:** `CHANGELOG.md` already carries it from step 9 ("An existing service joins the project network at its next deploy; nothing changes for a running one before that"); checked, not changed.

### Measurements
**CI (the gate numbers).** The full bench was dispatched on `phase-1-m3b` at `257865e`: **run 46807738439** (workflow_dispatch, ubuntu-latest; median of per-run medians, 3 runs each, 120 s warm-up, 300 s idle). M3a baselines are from plan 0004's CI run 46147556661.

| Measurement | Value | Limit | M3a | Source |
|---|---|---|---|---|
| **S2 live watcher** | **55.1 MB** (runs 55.9, 54.8, 55.1; VmHWM 58.2; idle CPU 0.00 %) | planning ≤ 58, tripwire 80, ceiling 200 | 54.0 (+1.1) | run 46807738439, job 143212988681 |
| **S4, full run** | **46.7 MB** (46.71; runs 48.1, 46.7, 45.8; VmHWM 49.7; idle CPU 0.01 %) | planning 46.7 (judged by the median plus a cause), tripwire 50, ceiling 100 | 46.5 (+0.2) | same run, job 143212988721 |
| S1 / S3 (report only) | 51.0 / 43.1 MB | none | n/a | jobs 143212988805 / 143212988788 |
| Binary, CI build with the SPA | 55.8 MB raw, **20.29 MB gzip -9** | 40 MB (plan ≈ 20.3) | 20.0 | job 143212988681 |
| `bench-gate` | success | | | job 143222908558 |

S4 is 0.01 MB above the planning number, which is inside the spread of its own three runs (45.8 to 48.1); the plan judges it by the median plus a cause: the cause is the file-backed pages of the added `dockerapi` and `deploy` code (RssFile 37 MB, as in M3a), and the tripwire (50) holds with 3.3 MB to spare. **The arm64 bench jobs fail at startup in all four scenarios** ("service never became ready" or "control socket never became ready", 30 s into the first run), exactly as in the nightly run 46803415030 on `main` before this work; they are `continue-on-error` and report-only, and nobody has looked at the cause. `screens-capture` also failed in the run (warning week, `continue-on-error`); not looked at.

**Local and informational** (this host, not a 1 GB VPS; **never to be compared with the CI numbers**). Four vCPUs, cgroup v1, shared Docker 29.9.3, go1.27.0. The server ran in a `--memory 1g --cpus 1` container on host networking with the local `registry:2`, from a binary built here without the `spa` tag (55.2 MB raw, 19.96 MB gzip), **2 runs instead of 3 and a 60 s warm-up and 120 s idle window** (the bench script's own limits otherwise). The bench's `measure.sh` reads cgroup v2, so a throwaway copy without the cgroup columns was used: **idle CPU was not measured locally**. Because no earlier local number is comparable, the M3a binary at `5eded76` was built and run the same way, **in the same hours** (A/B). The scratch scripts and the extra `configure` and `deployimage` commands of the S7, S10 and S11 runs are **not committed** (the bench has no script for them; plan 0005 did not name any).

| Scenario | M3b | M3a (same host) | Limit | Reading |
|---|---|---|---|---|
| S9, zero services (baseline) | 58.6 MB (59.1, 58.2) | 57.7 (57.1, 58.4) | none | +0.9 |
| **S5**, one exposed service | 60.4 MB (60.3, 60.6) | 59.3 (59.4, 59.2) | tripwire 80 | +1.1; S5 minus S9: 1.8 (M3a 1.6) |
| **S6**, ten exposed services | 62.6 MB (62.2, 63.0); S6 minus S9: +4.0 | not run | none | |
| **S7**, one redeploy of two services | baseline 61.1, peak 61.6, +60 s 61.6 | 60.0, 60.6, 59.3 | per-deploy peak ≤ 5 MB | peak +0.6 (M3a +0.5) |
| **S7 configured** (a plain and a secret variable, 256 MB, 0.5 CPU, no-new-privileges, a read-only volume; both services) | baseline 61.9, peak 62.3, +60 s 61.3 | n/a | ≤ 5 MB | peak +0.4; back to baseline in both runs |
| **S10, 36 layers, about 105 MB of random data** | idle 54.0, +60 s **55.3 (+1.3)**, peak (VmHWM, reset before the deploy) 55.3 | n/a | +2 MB | RSS met. **Goroutines 40 before, 37 after: "goroutines equal" is not met as worded** (a decrease, harmless: the baseline was taken 60 s after a first deploy and still held idle connections of the driver). **HeapInuse 6.68 to 9.09 MB (+2.4): not met against the 1 MB limit.** *Unverified hypothesis:* a point sample taken at another GC phase (`NumGC` 7 to 9; HeapIdle minus HeapReleased went 2.7 to 1.2); not tested. The limit should be restated as HeapInuse after a forced GC, or HeapAlloc, so it does not depend on the GC phase. |
| **S10, one 100 MB layer** | idle 54.1, +60 s **54.8 (+0.8)**, peak 54.8 | n/a | +2 MB | RSS met. Goroutines 40 to 37 (the same decrease: "equal" not met as worded). HeapInuse 6.84 to 7.41 (+0.6, met, with the same GC-phase caveat) |
| **S11, 200 redeploys of the configured service** (every 20: RSS, `/debug/mem`; 4,411 s) | RSS 56.2 at the warm baseline, 59.0 after 200 (**+2.7, above the +2 MB limit**), checkpoints 56.2, 57.3, 57.1, 58.3, 56.8, 59.5, 59.1, 59.3, 59.6, 60.4, 59.0; VmHWM 70.6; **HeapInuse 9.7 to 8.0** (range 7.6 to 10.1; met); goroutines 40 at the baseline, **37 from the first checkpoint to the end** (**"empty goroutine-dump diff" is not met as worded**: the diff is two fewer idle connections, none added); `NumGC` 10 to 343 | n/a | +2 MB, goroutine dump diff, HeapInuse 1 MB | **The RSS criterion is not met** as stated (+2.7 at the end, +4.1 at checkpoint 180) while the Go heap is flat and no goroutine grows: RssAnon 16.0 to 18.0 MB and RssFile 43.0 to 43.8 MB. The series rises about 3 MB over the first 100 deploys and then moves within 59 to 60 MB; 200 deploys cannot tell a slow leak from the runtime keeping freed pages, and no pprof was taken. **Likely cause, a hypothesis not yet tested (`systems`):** the SQLite page cache. There are 3 connections at the default `cache_size` of -2000 (about 2 MiB each), allocated outside the Go heap as the database is used, which matches a flat HeapInuse and an RssAnon rise of +2.0 MB. **The cheap check:** rerun with `cache_size(-200)` in the DSN, or diff the anonymous mappings in `/proc/<pid>/smaps` at deploy 20 and 200. **Proposal:** restate S11 as "RSS levels off within X MB after N deploys" (for example, no rise of more than 1 MB between deploy 100 and 200). **The VmHWM of 70.6 MB is unexplained** (the first sign-in's argon2 work is the usual source of such a peak, and the S9 runs of the same binary show about 74 MB, but it was not checked for this series). **For `footprint` to judge**; `last_oom_at` and the coalescing map were not exercised (no OOM happened). |
| **`deploys.log` read peak** (`TestDeployLogReadPeak`, 1 MiB log, 100 secrets of 40 bytes; live heap sampled every 100 microseconds, collector on; four runs) | **+5.1 MiB** ordinary text, **+4.2 to +5.4 MiB** PEM-heavy, **+11.3 MiB** lone invalid bytes (allocation of one read 5.1, 6.4, 12.4 MiB) | n/a | report | Revision 7 measured +5.2, +6.5 and +9.1: ordinary and PEM-heavy are the same or lower; **the invalid-bytes case is 2.2 MiB higher and was the same in all four runs** (the "before the change" figure of Revision 7 was +11.3 as well). With the two-read cap: about 10, 11 and **23 MiB**, transient, and only a log made of lone invalid bytes reaches the last. Not investigated further. |

The **manual 1 GB VPS check** (test plan, informational) was **not run**: no 1 GB host is available here.

### Tests
- **Links resolve:** a link checker (files and `#anchor`s, GitHub's slug rules; a scratch script, not committed) over `docs/security.md`, `docs/architecture.md`, this plan, `CHANGELOG.md`, `docs/roadmap.md` and plan 0002: **0 problems** (it reports the missing file and the missing anchor of a planted bad link).
- **Sentinel suite green** (`-race`, no failure): `go test -race -count=1 -tags testhooks ./internal/deploy -run 'Sentinel|NeverLeak|NeverReach|SecretNever|AuditRowsHoldNoEnv|Redact|SecretsFor|DeployLogReadIsAudited|KeptLogOfAnOrphan'` (19 tests, among them `TestSecretsNeverReachTheDatabaseThroughARealFailingRun`, `TestAppSecretsNeverLeakThroughDeployReads`, `TestEnvSecretsNeverReachTheDatabaseBytesAuditRowsLogsOrReads`, `TestServicesCreateAuditRowsHoldNoEnvValues`, `TestKeptLogOfAnOrphanIsRedacted`); `go test -race -count=1 ./cmd/serverdock -run 'Sentinel|SecretsNeverLeak|RedactsAndChecksRegistries'` (`TestSecretsNeverLeak`, `TestSentinelScannerHasTeeth`, `TestServerRedactsAndChecksRegistriesInARealDeploy`); `./internal/actions ./internal/audit ./internal/redact -run 'Sentinel|Redact|Secret'`. **37 top-level tests passed, 0 failed.**
- **Full S4 green:** from CI (above), `Gates: PASS`, job 143212988721; `bench-gate` success.
- **CI green:** the run is the orchestrator's to confirm after the push (below).

### The RC result
`integration-rc` installs the newest Engine of Docker's `test` channel in place of the runner's stable 29.4.2. **Four runs so far, all on Docker 29.10.1:**
- run 46796473234 (at `b2d375d`), run 46800494069 (at `695fdc8`) and **run 46815866109 (at `d3f4ed7`, job 143237298974)**: **passed** all three suites (the integration packages, the kill -9 suite, the daemon restart test);
- **run 46807738439 (`workflow_dispatch` at `257865e`, job 143209970631): FAILED one M3a test, `TestIntegrationTwentyReloadsUnderLoadCauseNoNon2xx`:** new connections, 694 requests, 18 dropped (no response, retried by the client) and **1 failed even after one retry (EOF)**; the keep-alive case had 0 dropped and 0 failed. The required `integration` job (the runner's stable engine) passed in all four runs.
- **Not yet known whether the failure is the engine or a load flake** of the shared runner: it is a timing test of the proxy's reload under load, in M3a code that this plan did not change. One failure in four RC runs.
- **Follow-up (`systems`), with a deadline:** settle it **before Docker 29.10 reaches stable or before the M3b release tag, whichever comes first.** Owner: the maintainer, or the next milestone's orchestrator. How: run `-run TestIntegrationTwentyReloadsUnderLoadCauseNoNon2xx -count=20` on both the RC and the stable engine, and log which hop failed (the dropped request's stage). **`integration-rc` is `continue-on-error`, so a red nightly run notifies nobody: someone has to look.** Per plan 0002's amended exit evidence the RC leg is green or carries a written Docker-bug note, read by the maintainer in the release PR. `docs/architecture.md` says the same.

### Deviations
1. **S7 configured, S10 and S11 have no bench script** (the plan defines their methods, not scripts), so they were run with throwaway scripts here; they are local and informational, and **four of the plan's S10 and S11 criteria are not met as worded**, reported above and not softened: **S10 HeapInuse** (+2.4 MB against 1 MB, multi-layer image; an unverified GC-phase hypothesis), **S11 RSS** (+2.7 MB against +2 MB; hypothesis: the SQLite page cache), **S10 "goroutines equal"** (40 to 37, a decrease) and **S11 "empty goroutine-dump diff"** (two fewer idle connections, none added). The two goroutine misses are decreases and harmless.
2. **The local bench is not the CI bench:** cgroup v1 (no idle CPU), no `spa` tag, 2 runs, shorter windows, the host shared with other work. The S10 baseline is after a first deploy of a small image of the same repository (a baseline before any service exists differs by about 5 MB and 5 goroutines).
3. **The local bench's install-id learning is fragile on a shared Docker** (it needs exactly one new app network in 30 s); two runs were lost to it and to a leftover container, one run failed with "the project's network can't be used: the network exists with another subnet" (an environment collision on the shared host, seen once, not investigated), and a driver was changed to find its network by the subnet in the server's log. None of this touches the product.
4. **Nothing was added to `docs/security.md`'s unattended list** (already complete); **`CHANGELOG.md` was not changed** (the note existed).
5. The plan 0012 hand-off is written from this plan's own "Notes this plan hands to later plans": there is no plan 0012 file in `docs/plans/`.
6. **The roadmap boxes are not ticked** (merge pending), and the Draft 5 of `docs/security.md` is AI-written (`security` reviewed it and asked for the fix round recorded here; the maintainer's confirmation is open).

### Follow-ups and open questions
- **Open items from `footprint` (not built here):**
  - (a) a **pprof-backed S11**: heap and allocs diffs at deploy 20 and deploy 200, with `GODEBUG=madvdontneed=1` as a comparison, plus the `cache_size(-200)` check above;
  - (b) **commit the S7-configured, S10 and S11 scripts to `bench/`** as report-only scenarios (the scratch scripts and the extra `configure` and `deployimage` driver commands exist but are not committed);
  - (c) a **nightly soak** (optional);
  - restate S10's HeapInuse limit as HeapInuse after a forced GC, or HeapAlloc, and S11 as "levels off";
  - **the arm64 bench startup failure** (all scenarios; it predates this branch and is on the `main` nightly too) must be investigated **before any Phase 2 arm64 footprint claim**; the `screens-capture` failure (warning week) is the same kind of item.
- **`deploys.log` peak:** the invalid-bytes case (+11.3 MiB, about 23 MiB with two reads) is up from +9.1 in Revision 7 and was not investigated.
- **RC:** the `TwentyReloads` follow-up and its deadline above.
- **`security` follow-ups not built:** the Registries screen hint should say "use a pull-only, least-privilege token, not an account password" (the copy is a simple string, but a change under `web/src/` makes the committed screenshots stale and needs a CI refresh, so it is left to plan 0009's install docs or the next UI change); `bindRootWarnings` could also scan `/etc/passwd` for users whose primary gid is ServerDock's group (it needs the passwd reader plumbed through `cmd/serverdock/deploywiring.go` and a test, so it was not done here; NSS sources such as LDAP stay invisible).
- **Rollback after 20 env changes:** the server refuses with a 409; the UI does not disable those history entries (checked in `lib/rollback.ts`; nothing built).
- Backend follow-ups of Revision 10 (departures 2 to 5) stay open.

### Reviews required for step 15
`reviewer`; `security` (required: Draft 5 of `docs/security.md`, the accepted-risk wording and the plan 0012 hand-off); `systems` (the architecture text, the RC failure); `footprint` (the measurements and the missed criteria); `accessibility` (steps 13 and 14, not this step's docs). **Done:** all four reviewed and asked for the fix round recorded above (`systems` approved with text fixes); the fix round is for them to confirm.

### Squash-merge commit message for PR #15
```
M3b: service configuration (plan 0005)

Adds, for image-based services:
- environment variables and secrets: versions sealed under the master key,
  audited reveal with fresh 2FA, rollback restores the env version, deploy
  context variables, a redactor over every reason, job error and deploy log
  (fail closed), and a sentinel suite;
- private registry credentials, with rule-10 address checks at every pull;
- named volumes (a writable one makes a deploy stop-first) and bind mounts
  behind --bind-root with real-path, overlap and denied-path rules, and fresh
  2FA for image changes of a service with a bind;
- one internal Docker network per project with service-name DNS, an orphan
  rule in the reconciler, and the Docker gateway-mode and option checks;
- memory and CPU limits, no-new-privileges and out-of-memory reports;
- the Docker engine version check with the pre-28 warning and an
  acknowledgement, and a non-blocking Docker RC job in CI;
- the screens: Environment, Resources, Storage, Registries, the Server card
  and the delete dialog;
- the Docker client bounds idle connections per host instead of globally,
  because the global limit failed a concurrent container start (374e4d4).

No new background work or dependency. Measured on CI at 2d9ea43 (the final
code): S2 55.0 MB (M3a 54.0), S4 48.1 MB (M3a 46.5; 46.7 at 257865e, inside the
run-to-run spread), binary 20.3 MB gzip, all gates pass. Local S10 HeapInuse
and S11 RSS criteria missed (plus two harmless goroutine decreases), and one
of four RC runs failed an M3a test; see Revision 11 in docs/plans/0005 and
docs/security.md (Draft 5).

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
Claude-Session: https://claude.ai/code/session_0166T69mEirJYooPfftGrgGd
```

CI (filled in by the orchestrator, 2026-12-02):

- **Pull-request CI on the final head `f369736`** (after merging `main`, which had moved: site redesign #36 and the `ws` 8.23.1 pin #37; this branch's 8.23.0 override was superseded by main's pin): run 46843146445 (`ci`) and 46843146891 (`site`). Every check passed (`lint-test`, `integration`, `integration-rc`, `e2e-ui` 1 to 3, `e2e-docker`, `e2e` shards, `web`, `build` amd64 and arm64, `screens`, `screens-hash`, `site`) except `bench-gate`, which fails on a draft PR by design. PR #15 had a merge conflict with `main` from `6e211d7` on, so no pull-request run started between `6e211d7` and `f369736`; the conflict is resolved in `f369736`.
- **Then `226ae03`** (a test-only fix: `TestAResyncRequestMadeWhileTheStreamIsDownIsKept` waits for the request, because `onDone` can land just after `wait` returns; it failed 1 in 300 under `-race`, and 400 of 400 pass after the fix; it showed up in the M4a branch's `integration` job): run 46851592293 (`ci`) and 46851592292 (`site`), every check green except `bench-gate` (draft).
- **Full bench on the final code, `workflow_dispatch` at `2d9ea43`: run 46836498744, conclusion success, `bench-gate` passed.** No product code changed after `2d9ea43` (the later commits are docs, a code comment in `dockerapi.go`, the site and the merge of `main`'s site changes). Median of per-run medians, 3 runs each:

  | Scenario | `2d9ea43` | runs | `257865e` (run 46807738439) | Limit |
  |---|---|---|---|---|
  | S2 live watcher | **55.0 MB**, idle CPU 0.00 %, VmHWM max 58.4 | 55.0, 55.0, 56.0 | 55.1 MB | planning 58, tripwire 80 |
  | Full S4 | **48.1 MB**, idle CPU 0.00 %, VmHWM max 50.0 | 47.2, 48.1, 48.2 | 46.7 MB (48.1, 46.7, 45.8) | planning 46.7, tripwire 50 |
  | S1 / S3 (report only) | 51.7 / 43.3 MB | | 51.0 / 43.1 MB | none |
  | Binary gzip -9 | 20.30 MB | | 20.29 MB | 40 MB |
  | arm64 (report only) | all four jobs passed (they failed at start-up before) | | | |

  **S4 is 1.4 MB over its planning number (48.1 against 46.7).** The judgement, as ADR 0011 asks (median plus cause; planning numbers are not gates): the two runs' per-run values overlap (45.8 to 48.1 against 47.2 to 48.2), RssFile (file-backed pages) is the same in both (about 37.5 MB), RssAnon overlaps (8.6 to 10.7 against 9.1 to 10.8), the binary is the same size, and nothing between the two commits adds work to the agent (the review fixes are UI, docs and the Docker client's idle limit, which keeps one idle connection). So this reads as run-to-run spread on the CI runner, not a regression; the tripwire (50 MB) holds, and VmHWM reached it (50.0), which is a watch figure, not a gate. The planning number is not raised.



## Entry gate

1. **M3a is merged** (PR #6) with its CI bench numbers recorded.
2. **Plan 0002 Revision 1 is approved by `reviewer`.** That reorder PR also applies its own S4 re-base, so M3b S4 becomes 46.7 MB.
3. **This plan is approved by `reviewer`**, with sign-off from `security` (required) and `systems` (including B1).
4. **The maintainer has answered [QM3b-1 to QM3b-11](#questions-for-the-maintainer).**

## Goal

1. **Environment variables and secrets per service.**
   - Values are encrypted at rest, AAD-bound.
   - Secret values are write-only.
   - `services.env_reveal` is **`Sensitive`**: fresh 2FA, tokens denied, and **the intent row is written first, so nothing is revealed if that write fails**.
   - Each change is an immutable **env version**, and **a deploy snapshot references its env version**.
2. **Known app secrets never leak.** They never appear in:
   - `deploys.log`, or `deploys.get` reasons and stage details;
   - audit rows;
   - server or Caddy logs;
   - job payloads or job errors;
   - the database bytes.

   A sentinel test proves this. Transformed values and secrets the app generates itself can still reach a deploy log; this is stated honestly.
3. **Private registry credentials.**
   - Stored encrypted.
   - Sent only with the pull that needs them, in the `X-Registry-Auth` header of one `image_pull` op.
   - Never stored on the Docker host.
   - Registry hosts get rule-10 address checks, as far as a fetch made by the Docker daemon allows.
4. **Persistent volumes.**
   - Named volumes.
   - **Bind mounts are admin-only.** They are off until the operator names host directories at the console, and their path validation is fuzzed.
   - **A writable volume makes the deploy stop-first.**
5. **A per-project network with service DNS.**
   - Services in one project reach each other by service name (`http://api:8080`), **including a new version during its health check**.
   - With Docker's firewall rules on, services in different projects cannot reach each other directly.
   - During a blue-green deploy the name resolves to both versions, from the new version's start until the old one stops.
   - A removed candidate never stays resolvable.
6. **CPU and memory limits per service. OOM kills are reported.**
7. **Context variables** `SD_FQDN`, `SD_COMMIT`, `SD_ENV` and `SD_DEPLOY_ID`.
8. **Docker engine awareness.**
   - The version is kept in `meta`.
   - A version change shows "Needs attention" until someone acknowledges it.
   - **An engine before 28.0.0 shows a standing warning.**
   - **A `nat-unprotected` network is refused**, with recovery steps.
9. **Integration suite in CI on Docker stable and the latest RC.**
10. **The M3a hand-offs measured:** the cold-pull peak and a many-redeploy leak loop.
11. **Footprint.**
    - S2 ≤ 58 MB.
    - S4 at 46.7 MB, within the run spread.
    - **No new timers or idle goroutines.**
    - No new dependency.

## Out of scope

- **Domains, app HTTPS and IPv6** (M4a). `SD_FQDN` is empty until then.
- **Git builds** (M5). `SD_COMMIT` is empty for image deploys.
- **Environments** (Phase 2). `SD_ENV` is always `production`.
- **Shared env groups, project variables, `${REF}` references, `.env` import, and build-time variables.**
- **Volume backups.** M6 adds database backups; volume backups are Phase 2. Early use stays limited to apps with disposable or externally backed-up data until M6, and the Storage screen says so.
- **A volume browser, resizing, non-`local` drivers, and driver options.**
- **A cleanup UI for unattached volumes and images** (M8).
- **Per-container disk quotas** (QM3b-2). The 1 GiB free-space check before a pull stays; disk alerts are M8.
- **Firewalling containers.** B10 stays as it is.
- **Credential tests, credential helpers, and per-service credentials.**
- **Changing a project's subnet once it is allocated.**
- **Remote-agent deploys.** Every new op is `LocalOnly`.

## Design

### Overview: what changes on the deploy path

```
enqueue (deploy | redeploy | rollback) ─▶ snapshot v2, frozen:
    { image, env_version_id, health, effective strategy, timings, mounts, memory, cpus, nnp }
    effective strategy = stop_first if any recorded mount is writable; timeout_s derived from it
jobs.run_deploy (builds ONLY from the snapshot):
  pull   : registry address check (rule 10) ─▶ image_pull { ref, stall_s, auth? }
  check  : CheckImage; app address; volume_ensure per recorded named volume;
           project subnet (first use) + project_network_ensure;
           env decrypted (WHERE id = ? AND service_id = ?) ─▶ Env = user vars + SD_* vars;
           bind sources resolved; BuildCreate ─▶ CheckCreateControlPlane (exact)
  start  : container_create with TWO endpoints: app network {IPv4Address}, project network {Aliases:[service]}
           (the agent inspects the project network first, as ourNetwork does for the app network, and requires our instance label, serverdock.project = N and Internal: true)
           (agent re-resolves bind sources, CheckCreateAgent on the exact bytes) ─▶ start ─▶ inspect
  health : unchanged; the candidate already resolves peers by name
  switch, commit, drain, stop_old : unchanged
Every reason, stage detail and kept log passes the deploy's secret redactor first (fail closed).
```

Unchanged:
- the commit order and the stages (no stage is added);
- the route lock;
- the reconciler's container rules;
- the op protocol.

### Concepts and names

- **Env version.** An immutable, encrypted set of variables for one service.
  - The service row points at its current version.
  - A change applies at the next deploy ("Saved. Deploy to apply.").
- **What a deploy records.** Snapshot v2 is frozen at enqueue for every kind of deploy. The runner reads nothing else.

  | Field | `services.deploy` | `services.redeploy` | `services.rollback {to}` |
  |---|---|---|---|
  | Image | desired `image_ref` | live deploy's pinned image | target's pinned image (M3a) |
  | Container port, health, strategy setting, drain, stop grace | service now | live deploy's (M3a) | target's (M3a) |
  | **Env version** | **service's current** | **service's current** (how a variable change is applied) | **target's** (QM3b-7) |
  | **Mounts, memory, CPU, no-new-privileges** | service now | service now | service now |
  | **Effective strategy** | from the recorded mounts and strategy setting | same | same |
  | Public port, registry credential, project network | read at run time (service settings, not in the snapshot) | same | same |

  - A rollback never detaches data and never undoes a limit that was raised to fix an OOM.
  - `set_volumes` or `set_resources` after enqueue does not change the queued deploy.
  - `pending_changes` compares the service's env version, mounts, limits and no-new-privileges with the **active snapshot**.
- **Effective strategy.** A writable recorded mount forces stop-first.
  - The snapshot records the effective `strategy` and `strategy_forced: true`.
  - `jobs.timeout_s` follows the effective strategy.
  - Jobs queued under M3a keep their `timeout_s`.
  - The UI says "Stop-first (required while this service has a writable volume)".
- **Registry entry.** One row per host. It holds an optional username, an encrypted secret, and `allow_private`, which is rule 10's per-target allowlist.
- **Project network.**
  - One internal bridge per project, `serverdock-<install id[:8]>-p<project id>`.
  - Labels: `managed`, `instance`, `project`.
  - Subnet: the project's own /25.
  - Containers join at create time with one alias, the service name.
  - Containers stay on the M3a app network too.

### Data model: migration `0005_service_config.sql`

Once step 1 merges, 0005 is never edited. `foreign_keys(1)` holds.

```sql
CREATE TABLE service_env_versions (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  service_id  INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
  version     INTEGER NOT NULL CHECK (version >= 1),
  ciphertext  BLOB NOT NULL,                    -- secretbox, AAD "service_env_versions/<service_id>/v<version>"
  names_json  TEXT NOT NULL,                    -- names and flags for display only; never authoritative
  actor_kind  TEXT NOT NULL, actor_id TEXT NOT NULL,
  created_at  TEXT NOT NULL,
  UNIQUE(service_id, version)
) STRICT;
CREATE TRIGGER service_env_versions_immutable BEFORE UPDATE ON service_env_versions
  BEGIN SELECT RAISE(ABORT, 'env versions are immutable'); END;

CREATE TABLE service_volumes (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  service_id  INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
  kind        TEXT NOT NULL CHECK (kind IN ('volume', 'bind')),
  name        TEXT,                             -- volume: short name ("data")
  host_path   TEXT,                             -- bind: validated absolute host path as entered
  target      TEXT NOT NULL,
  read_only   INTEGER NOT NULL DEFAULT 0 CHECK (read_only IN (0, 1)),
  detached_at TEXT,                             -- removed from the list; the Docker volume is kept
  created_at  TEXT NOT NULL,
  CHECK ((kind = 'volume' AND name IS NOT NULL AND host_path IS NULL)
      OR (kind = 'bind' AND name IS NULL AND host_path IS NOT NULL))
) STRICT;
CREATE UNIQUE INDEX service_volumes_target ON service_volumes(service_id, target) WHERE detached_at IS NULL;
CREATE UNIQUE INDEX service_volumes_name ON service_volumes(service_id, name) WHERE name IS NOT NULL;

CREATE TABLE registries (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  host          TEXT NOT NULL UNIQUE,           -- normalised; never edited (a new host is a new row)
  username      TEXT,
  secret        BLOB,                           -- secretbox, AAD "registries/<host>/secret"
  allow_private INTEGER NOT NULL DEFAULT 0 CHECK (allow_private IN (0, 1)),
  created_at    TEXT NOT NULL, updated_at TEXT NOT NULL,
  CHECK ((username IS NULL) = (secret IS NULL))
) STRICT;

ALTER TABLE services ADD COLUMN env_version_id INTEGER REFERENCES service_env_versions(id) ON DELETE RESTRICT;
ALTER TABLE services ADD COLUMN memory_mb INTEGER CHECK (memory_mb IS NULL OR memory_mb >= 32);
ALTER TABLE services ADD COLUMN cpus_milli INTEGER CHECK (cpus_milli IS NULL OR (cpus_milli >= 50 AND cpus_milli % 50 = 0));
ALTER TABLE services ADD COLUMN no_new_privileges INTEGER NOT NULL DEFAULT 0 CHECK (no_new_privileges IN (0, 1));
ALTER TABLE services ADD COLUMN last_oom_at TEXT;
ALTER TABLE services ADD COLUMN env_lost INTEGER NOT NULL DEFAULT 0 CHECK (env_lost IN (0, 1));  -- own column: needs_attention holds safety flags and a hint every enqueue clears
-- plus two triggers (BEFORE INSERT, BEFORE UPDATE OF env_version_id) that refuse an env_version_id
-- that is not a version of the same service
ALTER TABLE projects ADD COLUMN subnet TEXT;
CREATE UNIQUE INDEX projects_subnet ON projects(subnet) WHERE subnet IS NOT NULL;
```

- **AAD without row ids.**
  - `(service_id, version)` is known before the insert, so a version is sealed and inserted in one step, and the table is fully immutable.
  - Registries are keyed by `host`, which is never edited.
  - A ciphertext copied to another service, version or host does not open.
- **Ciphertext.**
  - One JSON document per version: `{"v":1,"vars":[{"name","value","secret"}]}`. **Plain values are encrypted too.**
  - The `secret` flag in the document is authoritative. `names_json` is for display only.
- **Snapshot v2.** The v1 fields, plus:
  - `env_version` and `env_version_id`;
  - effective `strategy` and `strategy_forced`;
  - `mounts`, as `[{kind, source, target, read_only}]`;
  - `memory_mb`, `cpus_milli` and `no_new_privileges`.

  `ParseSnapshot` reads v1 (as v2 with nothing set) and v2. It writes only v2.
- **Retention.**
  - Kept per service: the last 20 env versions, plus the current one and every version that a queued, running or active deploy references.
  - Pruning runs lazily on write.
  - `RESTRICT` protects the current version.
  - A rollback to a pruned version is refused with 409.
  - Worst case: 21 × 24 KiB × 100 services ≈ 50 MB.
- **`secretbox.Columns()`** gains both new ciphertext columns.
- **Lost or wrong master key.**
  - App ciphertexts exist and the key file is **missing or does not match the recorded id**: the start and `admin reset` refuse, unless `admin reset --forget-app-secrets` is used.
  - That flag first lists what is lost: each service's env versions, plain values included, and each registry credential. Then, in one transaction, it:
    - sets `services.env_version_id` to NULL and `services.env_lost = 1` (a column of its own; `needs_attention` is never touched, because it holds safety flags such as `versions_kept` and `previous_version_down` and a hint that every enqueue clears);
    - deletes the env versions and the registries' `username` and `secret`;
    - lets `admin reset` continue.
  - `env_lost` refuses deploy, redeploy and rollback with: "Its environment variables were lost with the master key; save them again before deploying". A new env version clears the column. Step 7 reads `services.env_lost` and re-checks it at run time, so a queued deploy whose snapshot's env version was deleted fails closed; it also checks that a snapshot's `env_version_id` belongs to the deploy's service. The live container keeps running.
  - With the right key present, app secrets are never touched.
  - `LoadOrCreate` messages are reworded: "restore the key from a backup; `serverdock admin reset` clears the admin sign-in data, and with `--forget-app-secrets` also deletes app environment variables and registry credentials the lost key protected".
- **Fixture:** `internal/store/testdata/v5.db`, with an upgrade test from `v4.db`.

### Docker client and agent ops (ADR 0012 addendum A)

General rules:
- All new ops are `LocalOnly` and v1, decoded strictly, with capped results.
- Neither the hub nor the agent logs op arguments.
- The `auth` field and `Env` values never appear in any agent error, log line or result. Create errors name only keys and positions. *(Revision 3: the client scrubs Env values of 4 bytes or more, in every encoded form, before cleaning and truncation; secrets are at least 8 bytes by input rule, so a non-secret value under 4 bytes may still appear.)*

| Op | Args | Result | Rules |
|---|---|---|---|
| `image_pull` (changed) | optional `auth` (≤ 4 KiB, base64url `X-Registry-Auth`) | unchanged | sets the header on this request only; never echoed; redacted by value from agent errors |
| `container_create` (changed) | spec may carry `Env`, `Mounts`, limits, `SecurityOpt` and a second endpoint | unchanged | re-resolves each bind source (`EvalSymlinks`) right before create, re-checks it, and puts the resolved path in the body; then `CheckCreateAgent` |
| `volume_ensure` | `name`, `service` (a positive integer id) | `{name, created}` | `local` driver, no options, our labels (`managed`, `instance`, `service`); idempotent; refuses a volume with another driver, any option, or not our instance and this service id |
| `volume_remove` | `name`, `service` | `{}` | only with our instance label **and `serverdock.service` equal to `service`**; `force=false`; "in use" comes back as `conflict` |
| `project_network_ensure` | `name`, `subnet` (a canonical /25), `project` (a positive integer id) | `{id}` | internal bridge, explicit subnet, our labels; idempotent; a 409 on create leads to inspect and compare; refuses foreign labels, another subnet, not internal, or a gateway mode other than absent/`nat` |
| `network_remove` | `name` | `{}` | only our labelled project networks; never forced; one inspect feeds the label check and the delete by id; **kept (`conflict`) while any container labelled with the project exists, in any state** *(Revision 4)* |

**`dockerapi` gains:**
- `VolumeCreate`, `VolumeInspect`, `VolumeRemove`;
- `NetworkRemove`;
- network labels in the network list (`NetworkSubnets` returns only id, name and subnets today; `reconciler.remove_network` needs the instance and `serverdock.project` labels);
- a project-network create;
- the auth header on `ImagePull`;
- host facts: `MemTotal`, `NCPU`, `DockerRootDir` and the version string. *(Revision 3: step 2 added `Facts(ctx)` next to the unchanged `Info`; step 7 switches to `Facts` and makes `Info` and `DataRoot` thin wrappers over it or removes them. `HostFacts.DaemonAPIVersion` is the daemon's maximum API, not the negotiated one.)*

**`CreateSpec` gains** typed `Env`, `Mounts`, `Memory`, `MemorySwap`, `NanoCpus`, `SecurityOpt` and a second `EndpointsConfig` entry with `Aliases`. API 1.44 and later accept several endpoints at create.

**`NetworkEnsure` refuses a gateway mode other than `nat`.**
- A network with `…gateway_mode_ipv4` or `…_ipv6` set to anything else gets `ErrNetworkSettings`.
- **Recovery** for an M3a install whose app network was changed. New deploys refuse; running apps keep serving. The docs give the steps:
  1. stop ServerDock;
  2. `docker rm -f $(docker ps -aq --filter label=serverdock.instance=<id>)`;
  3. `docker network rm serverdock-<id8>`;
  4. start ServerDock, which recreates the network with the recorded subnet;
  5. redeploy each service.

  This means app downtime, and the docs say so.

**ADR 0012 addendum A (step 2):**
- Decision 3 gains "plus one internal network per project for service DNS, joined at create time".
- New ops for volumes and project networks, with volumes bound to their service id.
- Registry credentials travel in one op argument and are never stored on the host.

### Policy (`internal/policy`): what `CheckCreate` allows now

Default-deny to the leaves, in both processes. The control plane checks exact values; the agent checks shape.

| Path | Control plane expects | Agent checks |
|---|---|---|
| `NetworkingConfig.EndpointsConfig` | exactly two keys: the app network `{IPAMConfig: {IPv4Address}}` (M3a), and the project network `{Aliases: ["<service name>"]}` | the app entry as in M3a; at most one more key, named `serverdock-<install id[:8]>-p<N>` with **N equal to the container's `serverdock.project` label**, holding only `Aliases` with one element that passes `ValidateName` |
| `Env` | exactly the built list, in order | strings `NAME=value`; valid names; no duplicates; no NUL; the four `SD_` names exactly once; **encoded size within the env cap** |
| `HostConfig.Mounts` | exactly the built list | ≤ 10 entries `{Type, Source, Target, ReadOnly}`; binds may add `BindOptions: {Propagation: "rprivate"}`. `volume`: Source `sd-<install id[:8]>-s<N>-<name>` with **N equal to the `serverdock.service` label**. `bind`: Source passes the bind rules. No `VolumeOptions`, `TmpfsOptions`, `Consistency` or `CreateMountpoint`. Target passes the target rule |
| `Memory`, `MemorySwap` | both `memory_mb × 1 MiB`, or both absent | equal and ≥ 32 MiB, or both absent |
| `NanoCpus` | `cpus_milli × 10⁶`, or absent | ≥ 5 × 10⁷, or absent |
| `SecurityOpt` | `["no-new-privileges:true"]` when recorded, else absent | that value only, or absent |

Still refused: `Binds`, `VolumesFrom`, `Tmpfs`, `OomKillDisable`, `OomScoreAdj`, `CpuShares`, `CpusetCpus`, `MemoryReservation`, `KernelMemory`, `StorageOpt`, `Devices`, `Links`, and the rest of the M3a list.

**Env rules (fuzzed).**
- **Names:** `^[A-Za-z_][A-Za-z0-9_]{0,127}$`. `SD_` is reserved in any case.
- **Values:** UTF-8; no NUL; C0 controls only `\t`, `\n`, `\r`.
- **Count:** ≤ 100 variables.
- **Secret values** are at least 8 bytes.
- **Env cap.** The cap is **the byte length of the `Env` array exactly as `json.Marshal` encodes it in the `container_create` request line**.
  - That is the hub's request encoder. HTML escaping is on, so `<` costs 6 bytes.
  - The length includes the context variables.
  - **Cap: 24 KiB.**
  - `env_set` and `services.create` measure it with the same function, assuming the context variables at their maximum length. The agent measures the received array the same way.
  - The whole request line, with 10 mounts, labels, limits and both endpoints, stays ≤ `agent.MaxRequestLine` (64 KiB). Raising that limit would be a protocol change and is not done here.
  - **Worst-case test (step 4):** 100 variables whose values repeat `<"\n\t` up to the cap, the longest names, 10 mounts at the longest paths, every limit, and no-new-privileges. The encoded line must be ≤ `agent.MaxRequestLine`.
  - **Memory per deploy:** a few copies of ≤ 24 KiB of plaintext, under 200 KiB per job, so under 400 KiB with 2 workers.

**Mount targets:** absolute, `path.Clean`-canonical, ≤ 255 bytes, printable ASCII with no spaces or `:`. Not `/`, and not under `/proc`, `/sys` or `/dev`.

**Volume names:** `^[a-z][a-z0-9-]{0,29}$`. The Docker name is `sd-<install id[:8]>-s<service id>-<name>`.

**Bind mounts.**
- **Denied set.** These are real paths, resolved with `EvalSymlinks` at start:
  - `/` itself, as a root or a source;
  - `DATA`;
  - the Docker socket's parent directory;
  - Docker's `DockerRootDir` from `Info` (if `Info` has not been read yet, bind mounts are refused at save and at the check stage rather than checked against a partial set);
  - `/var/lib/containerd`, `/run`, `/var/run`;
  - `/proc`, `/sys`, `/dev`, `/boot`, `/etc`, `/usr`, `/bin`, `/sbin`, `/lib`, `/lib32`, `/lib64`, `/libx32`, `/root`;
  - the ServerDock binary's directory.
- **Bind roots.** Set with `--bind-root DIR`, which can be repeated. There is none by default, so bind mounts are off. The server refuses to start when a root:
  - is not an existing directory after `EvalSymlinks`;
  - **is equal to, an ancestor of, or under any denied path**;
  - **has any "other" permission bit set**, and so does **every ancestor directory from `/` down to the root** (a writable ancestor lets its owner swap the root itself); the same holds for each bind **source**, checked at save and at the check stage;
  - **is owned by anyone other than root or ServerDock's user**, as is every ancestor;
  - **has the group-write bit set, on the root and on every ancestor, unless the directory's group is root's or ServerDock's own** (step 4 must refuse it; for example `root:staff 0775` lets any `staff` member swap the directory); the same holds for each bind source;
  - **is given while ServerDock runs in a container** (`/.dockerenv` or `/run/.containerenv` exists).
- **A bind source:**
  - is absolute and canonical, ≤ 255 bytes, **printable characters only**, with no `..`;
  - **after `EvalSymlinks`, must be an existing directory under a root, and neither equal to, an ancestor of, nor under any denied path.** This is checked at save, at the check stage, and again in the agent right before create.
  - **Docker receives the resolved path.**
- **No overlapping sources, in any service, including the same service.** No two bind sources may be equal to, an ancestor of, or under one another, using freshly resolved paths. Checked at save and again at the check stage, against the current lists of every service plus the mounts recorded by queued and running deploys (security round 2).
- **Options:**
  - `rprivate` propagation, and no mountpoint creation.
  - Docker applies `nosuid` only if the root's filesystem is mounted that way, so the docs advise `nosuid,nodev` for bind roots.
  - On kernels before 5.12, `read_only` is not recursive. The docs say so.
- **Accepted, in plain words:** Docker mounts a bind source **by path at every start of the container**, so a directory swapped for a symlink after the agent's re-resolve is followed at any later start. The window therefore runs from the re-resolve to the last start of the container (restarts included), not only to the first mount. The actor who could do that is **a container with a writable bind covering that path** (removed by the overlap rule, across services and within one service), or a host user who can write inside the bind root. Both are covered in the new A5 row.

**Limits.**
- `memory_mb`: 32 up to the host's `MemTotal`.
- `cpus_milli`: 50 up to `NCPU × 1000`, in steps of 50.
- Host facts come from the control plane's in-memory `Info`, checked at save and at the check stage.

**Registry addresses.** `CheckRegistryAddrs(host, addrs, allowPrivate)` **refuses if any resolved address is blocked.**
- **Always refused:**
  - link-local and metadata addresses;
  - `0.0.0.0/8`, `240.0.0.0/4`, `255.255.255.255`;
  - multicast;
  - M3a's translation forms.
- **Loopback** needs `--allow-loopback-registry` only; `allow_private` does not cover it.
- **Refused unless the host's entry has `allow_private`:**
  - RFC 1918;
  - CGNAT;
  - ULA;
  - `198.18.0.0/15`;
  - **every address on the host's own interfaces**, including `docker0`, `br-*` and ServerDock's gateways.
- `docker.io` is resolved as `registry-1.docker.io`.
- The `DialContext` check stays in M5.

### Environment variables and secrets

- **`services.env_set {service, base_version, vars: [{name, value?, secret, keep?}]}`**
  - Every `value` is tagged `sd:"secret"`. That is harmless for plain values: they are only kept out of audit rows.
  - **`keep: true` requires `secret: true`** and an existing secret of that name in the current version.
  - **`base_version`** must equal the current version number. Otherwise 409: "the variables were changed since you opened them; reload".
  - **Pointer rules, after `keep` is resolved:**
    1. The set equals the current version: nothing is written.
    2. Otherwise, if it equals the live deploy's version: the service points back at that version id.
    3. Otherwise: a new version is sealed and inserted, the service points at it, and old versions are pruned.
  - Returns `{version, applied, notice}`. `applied` means the current version is the live one.
  - Clears `env_lost`.
- **`services.env_get`** returns:
  - the current and live version numbers;
  - each variable's name and authoritative flag;
  - **values of non-secret variables only**.
- **`services.env_reveal {service, name}`** returns one secret of the current version.
  - It is `Sensitive`: fresh 2FA, tokens and MCP denied, intent row first.
  - The response is `no-store`.
  - The UI shows the value until Hide or until the user leaves the page.
- **Decryption** happens only in `env_get`, `env_reveal`, `env_set` (to compare and to resolve `keep`), the check stage and `secretsFor`. Nothing is cached.
- **Context variables** are appended after the user's:
  - `SD_DEPLOY_ID=<deploy id>`;
  - `SD_ENV=production`;
  - `SD_FQDN=` (empty until M4a);
  - `SD_COMMIT=` (empty until M5).
- **Docker holds env in clear.** This is accepted. ServerDock's ops never return `Env`.

### The secret redactor

- **Built on `redact.New`.** `redact.ForSecrets(values...)` expands each value into these forms, then calls `New`:
  - the value itself;
  - for multi-line values, each `\n` or `\r` piece of 8 bytes or more;
  - `agent.CleanLogText(value)`;
  - the JSON-escaped form;
  - the `%q`-escaped form.

  The 8-byte floor is enforced at input (`env_set`, `services.create`, `registries.set`), not in `New`.
- **Streaming:** `(*Redactor).Writer(w)` holds back (longest form − 1) bytes across chunks and flushes on `Close`.
- **Order:** reasons and details are redacted **before** they are truncated to 512 or 256 bytes.
- **Scope:** **`deploy.secretsFor(deployID)`** gives the secrets of the deploy's env version and of the service's current version, plus the registry password for the image host. It is used by:
  - the runner (reasons, details, job errors);
  - the deploy-log keep, on the runner and reconciler paths;
  - `deploys.log` reads;
  - the `error` column of `jobs.run_*`.
- **Fail closed.** If `secretsFor` fails:
  - the log is not kept ("log not kept: secrets unavailable");
  - `deploys.log` answers 503 "the log cannot be shown safely right now";
  - reasons and details fall back to a fixed text that names the stage.
- **What it cannot catch:**
  - other transformations of a secret (base64, URL encoding, short substrings);
  - secrets the app generates itself.

  The accepted risk on deploy logs is narrowed accordingly.
- **`deploys.log` reads are audited (QM3b-5).**
  - The new flag **`AuditRead`** writes an intent row before the read and an outcome row after. There is no 2FA prompt.
  - **If the intent write fails, no log is returned** ("audit unavailable; log not shown"). This includes a full disk.
  - `deploys.log` keeps `write` scope. It is not `Sensitive`.

### Registry credentials

- **`registries.list`** (read, `write`): host, username, `allow_private`, whether a secret is set, and `updated_at`.
- **`registries.set {host, username?, secret?, keep_secret?, allow_private}`** (mutate, `admin`): validates the host, resolves it, checks the addresses, and seals `secret` (tagged `sd:"secret"`).
- **`registries.delete {host}`** (mutate, `admin`).
- **Per pull:**
  1. normalise the host;
  2. resolve it and re-check its addresses (5 s bound; a failed lookup is transient);
  3. open the secret;
  4. build `X-Registry-Auth` from `{"username","password","serveraddress"}`;
  5. pass it in that one `image_pull`.

  Digest pulls do the same. There is no `docker login`. Step 2 records the `serveraddress` that Docker Hub accepts.
- **Accepted leftovers:**
  - the token `realm`;
  - DNS rebinding;
  - a daemon-side `HTTPS_PROXY` or `registry-mirrors` setting, with which the daemon connects somewhere the address check never saw;
  - blob redirects.

### Volumes

- **`services.set_volumes`** (mutate, `admin`, **`Sensitive`**).
  - A `bind` entry needs a bind root and must pass the bind rules.
  - A removed entry keeps its row with `detached_at` set, and the Docker volume stays.
  - Re-adding the same name reattaches it.
  - The change applies at the next deploy.
- **Check stage:** `volume_ensure` for each named volume in the snapshot, and `Mounts` built from the snapshot.
- **`services.delete` gains `delete_volumes`** (default false).
  - It travels in the job payload (`EnqueueDelete`, `RunDeleteIn`).
  - "Delete again" asks the question again.
  - Order: route away → containers → **volumes**, including detached rows → `deleteRows`.
  - **The result lives on the job** (`jobs.result`, nullable text, at most 4 KiB, volume names and outcome words only): one sentence per volume ("removed", "kept: in use ...", "kept: not ServerDock's ...", "kept: delete_volumes off", "unknown: Docker did not confirm it"), written when the delete ends, also when it fails. The read is `services.delete_result {job}` (read, admin), by the job number `services.delete` answered with.
  - A volume in use does not fail the delete. The output and the audit outcome say "volume sd-…-data kept: in use by another container".
  - Bind host directories are never deleted.
  - With `delete_volumes` false, the output lists the volumes that were kept.
- **Stop-first is forced by a writable recorded mount.** The M3a guarantees hold. An interrupted stop-first candidate still has at most 10 s of stop grace, and the Storage screen says so.

### Per-project network and service DNS

- **Decision (B1, needs `systems` sign-off): the candidate joins the project network at create time, with its service alias.**
  - **Joining after the health gate** (the round-1 design) means a candidate cannot reach `db` while it is being checked, so apps that connect at start fail every deploy.
  - **Joining without an alias and adding the name later** does not work cleanly. Docker cannot add an alias to an existing endpoint, so it would take a disconnect and reconnect. That **cuts the candidate's connections to its peers** right before it goes live: apps that exit on a lost database connection would then fail after the switch. It also adds a Docker call, with its own failure path, between the health gate and the switch.
  - **The cost of joining with the alias.** During a blue-green deploy, a peer looking up `api` can get the new version's address from its start, before its health gate passes.
    - Stop-first services never overlap. That includes every service with a writable volume, so every database.
    - An unhealthy candidate is removed within `health_timeout_s`, and its name goes with it.
    - Docker's DNS returns both addresses in varying order, so a client may reach either version until the candidate's gate fails or the switch happens.
    - A second network (no alias at create, aliases on a network joined after the gate) does not help: the candidate can resolve `db` during its gate only if db's alias is on a network it already joined, which is the same "answers the name early" cost, plus a second /25 per project, the attach stage again and one more resource to clean up.
    - Goal 5, the Network section of the UI and architecture.md all say this.
  - **The gain:** no new stage, no new failure path, no connection cut, and no change to the commit order or the boot pass.
- **Create body:** two endpoints. Docker also registers the container name (`sd-<project>-<service>-d<id>-a<n>`) on the project network. It reveals nothing beyond the service name.
- **Failures are create failures.**
  - If create reports the project network missing, the runner runs `project_network_ensure` once and retries the create once.
  - Any other failure is `start_failed`:
    - **blue-green:** the candidate is removed and the old version is kept (`app_safe` yes);
    - **stop-first:** `restoreOld`, ending `app_safe` yes or `previous_version_down`. The restarted old container keeps its project endpoint, because stopped containers keep their endpoints (tested).
  - No new stage, so `interrupted.go` gets no new rule. kill -9 at `start` with two networks is added to the suite.
- **Subnet allocation.** In one `WriteTx`:
  1. read every `projects.subnet`;
  2. take Docker's networks (`NetworkSubnets`, read just before), the host's interfaces and routes, and `meta.app_subnet`;
  3. pick the **first /25 of `10.250.0.0/16`** that overlaps none of them. `--project-pool CIDR` is an escape hatch that replaces the range for new allocations only;
  4. `UPDATE projects SET subnet = ? WHERE id = ? AND subnet IS NULL`. The partial unique index catches a race; the allocation retries once.
  - A later overlap refuses deploys **for that project only**. Running apps are unaffected.
  - **Nothing free:** that project's deploys fail with "no free address range for project shop's network in 10.250.0.0/16; free one, or start ServerDock with --project-pool". Other projects are unaffected.
- **Isolation, with Docker's firewall rules on.**
  - Within a project: services reach each other by name, on any port.
  - Across projects: no shared network that allows container-to-container traffic. The app network keeps `enable_icc=false`.
  - The host and public ports stay reachable (B10).
  - The project network is `Internal`, so it adds no egress, no NAT and no outside route.
  - Step 2 records whether an internal network's gateway reaches the host.
- **Removal.**
  - `deleteRows` reports, from inside its own transaction, whether it deleted the project row. The network is removed only then, after the commit.
  - A new service in the same project keeps the row, so the network stays.
  - A network with foreign endpoints is left in place and logged.
  - **Resync rule**, part of the full resync on each events (re)connect: a network with our instance label and a `serverdock.project` that has no row is removed without force, through **`reconciler.remove_network`**. Only when the name is exactly `serverdock-<id8>-p<N>`, it carries the `managed` and instance labels, and `serverdock.project` is a canonical decimal equal to N. The networks are listed *before* the project rows are read, so a project created during the resync is never an orphan; if the project query fails, the rule is skipped. It is listed under "Unattended destructive actions" in step 9.
  - **Accepted:** someone can `docker network rm` the network of a project whose containers are all stopped (Docker refuses only while endpoints are active). *(Revision 3, step 2 record: the stopped containers then cannot start, even after the network is recreated under the same name: "network <old id> not found".)* A stop-first `restoreOld` then ends `previous_version_down`, and only a redeploy fixes it. This is documented. ServerDock itself never removes a project network while any container labelled `serverdock.project=N` exists, in any state (steps 3 and 9).
- **Upgrade from M3a:** a service gets its project endpoint at its next deploy. The release notes say so.

### Resource limits and OOM reporting

- **`services.set_resources {service, memory_mb?, cpus_milli?, no_new_privileges}`** (mutate, `admin`). Applies at the next deploy through the snapshot.
- **Defaults:** no limits (QM3b-3). The form shows the host's totals and a warning about the kernel killing ServerDock.
- **no-new-privileges** is off by default.
- **OOM, reported in three places, with no timer:**
  1. A candidate killed during its health gate fails `oom`, and the reason names the limit. *(Revision 3: with `unless-stopped`, Docker restarts an OOM-killed candidate within about 100 ms and clears `OOMKilled`, so inspect alone cannot see it. Step 10 records `RestartCount` when the gate starts and fails the gate when it grows; the reason is `oom` only if the events goroutine saw an `oom` event for that container id during the gate, otherwise "exited / keeps crashing". The inspect checks stay as a backstop.)*
  2. An `oom` event writes **`services.last_oom_at`**.
     - At most one write per service per minute, decided by an in-memory timestamp.
     - The write runs in the existing events goroutine (no new goroutine); the timestamp map entry is pruned when the service is deleted (unit test `TestOOMCoalesceMapPrunedOnServiceDelete`).
     - The event is already in the watcher's filter; `TestEventsFilterUnchanged` keeps it there.
     - Docker clears `OOMKilled` on restart (step 2 confirms), so inspect is not used to recover a missed OOM.
     - **An OOM during an events gap can be missed.**
  3. Overview "Needs attention": "A process in shop/api ran out of memory at 14:02 UTC (memory limit 256 MB)". It makes no claim that the container restarted. It shows until the next successful deploy, or for 24 h, decided when it is read.

### Docker engine version and host facts

- **One source:** the control plane's direct `dockerapi.Client.Facts` call (Revision 3; it reads `/info` and `/version`), read on every successful events (re)connect. Not `Info` plus `Facts`: both read `/version`.
  - Facts kept **in memory**: engine and API version, `MemTotal`, `NCPU`, `DockerRootDir`.
  - A failed `Info` is logged and never fails the resync.
- **Lenient parse:** major and minor are read from the start of the string. An unknown format makes no pre-28 claim ("Docker version not recognised").
- **Stored:** `meta.docker_engine_version` is the last acknowledged version, recorded silently on the first run.
  - A change shows "Needs attention", with **Acknowledge** (`system.docker_ack`: mutate, `admin`, audited).
- **Before 28.0.0:** a standing warning on the Overview Server card and once in the startup log, using research 06's wording. Such engines are still accepted (QM3b-9).
- **`system.docker` (changed)** adds the acknowledged version, `pre_28`, `changed`, `mem_total_mb` and `ncpu`. The OpenAPI and web types are regenerated.

### Docker RC CI entry

- **What it does:** a second `integration` entry, `docker: rc`.
  - Removes the runner's preinstalled `moby-*` and `containerd` packages.
  - Installs the newest Engine from Docker's `test` apt channel, with the key pinned by fingerprint.
  - Records `docker version` in the summary.
  - Runs the same test command.
- **When it runs:**
  - nightly (a CI schedule, not a product timer);
  - on release branches;
  - on PRs that touch `internal/agent/dockerapi`, `internal/agentops` or the Docker workflow.
- **Only the stable entry is a required check.** At each release the RC must be green or have a written Docker-bug note; **the maintainer checks it** in the release PR. This amends plan 0002's exit item "RC matrix green" (QM3b-6).
- Rule 11 and CODEOWNERS apply.

### Actions added or changed in the registry

The env and registry actions are built in steps 5 and 6 but **registered on the server only in step 7**, once deploys use them.

| Action | Risk | Scope | Flags | Notes |
|---|---|---|---|---|
| `services.env_get` | read | **write** | — | flags from the decrypted document |
| `services.env_set` | mutate | **admin** (QM3b-1) | — | `base_version`; `sd:"secret"` values; `keep` only for secrets |
| `services.env_reveal` | read | admin | **Sensitive** | |
| `services.create` (changed) | mutate | admin | — | optional `env` (`sd:"secret"` values); service and env version 1 in one transaction, then enqueue if `deploy:true` |
| `registries.list` | read | write | — | |
| `registries.set` | mutate | admin | — | |
| `registries.delete` | mutate | admin | — | |
| `services.set_volumes` | mutate | admin | **Sensitive** | detached rows kept |
| `services.set_resources` | mutate | admin | — | |
| `services.delete` (changed) | destructive | admin | — | `delete_volumes` in the payload |
| `services.delete_result` | read | admin | — | the per-volume result of a finished delete, by job number (`jobs.result`) |
| `services.rollback` (changed) | mutate | write | — | a `write` token only to the **current** env version; otherwise `admin`, checked in the enqueue transaction |
| `services.get`, `services.list` (changed) | read | read | — | `pending_changes`, `effective_strategy`, `dns_name`, `last_oom_at`, limits, `env_lost` (from `services.env_lost`, not from `needs_attention`) |
| `deploys.get` (changed) | read | read | — | env version, mounts, limits |
| `deploys.log` (changed) | read | write | **AuditRead** | redacted; fails closed |
| `system.docker` (changed) | read | read | — | new fields |
| `system.docker_ack` | mutate | admin | — | |
| `reconciler.remove_network` | destructive | admin | ConsoleOnly, `System` = "crash reconciliation: remove a project network labelled with this install whose project no longer exists (never forced)" | listed in `docs/security.md` |

- `AuditRead` requires `Risk = Read`, otherwise `Register` panics.
- MCP never gets `env_get`, `env_reveal` or `deploys.log`.
- OpenAPI and the web types are regenerated, and the route matrix is extended.

### UI (SPA)

1. **Service › Environment** (new). The sub-navigation becomes Deploys · Environment · Settings.
   - **Rows:** Name; Value, or "Hidden" with **Reveal**; a Secret checkbox; Remove. A table at ≥ 768 px, stacked cards below.
   - **Save** sends `base_version`. A 409 shows "Changed elsewhere; reload" and keeps the typed input.
   - After saving: "Saved as version 7. Deploy to apply." with **Deploy now**, which calls `services.redeploy` when something is live and `services.deploy` otherwise.
   - A "Not deployed yet" line.
   - An `env_lost` banner.
   - Read-only context variables ("Set by ServerDock").
   - **Reveal** goes through the step-up dialog, then shows a read-only field with Hide and Copy, and announces "Value shown" once.
   - **Empty state:** a hint and a docs link.
2. **New service:** an optional **Environment variables** disclosure, sent in `services.create`.
3. **Service › Settings:**
   - **Resources:** memory in MB with the host total, CPU in steps of 0.05 with the host's CPUs, and the no-new-privileges switch with its explanation.
   - **Storage:**
     - the list of mounts;
     - Add volume, and Add bind mount (shown only when a bind root exists; otherwise "Bind mounts are off on this server" with a docs link);
     - saving needs fresh 2FA;
     - notices: the M6 backup notice, the 10 s stop-first note, and the kernel note on recursive read-only.
   - **Network** (read-only): "Other services in project shop reach this service at `api`. During a blue-green deploy, the name also answers from the new version until the old one stops."
   - **Strategy:** shows the forced stop-first with its reason, `aria-disabled`.
4. **Delete service dialog:**
   - the volume list, detached ones included;
   - "Also delete these volumes and their data", unchecked by default;
   - the result shows "kept: in use", read from `services.delete_result` by the job number (the service's own rows are gone by then).
5. **Rollback dialog:**
   - names the env version it will run;
   - **warns** when that version differs from the current one ("This brings back the variables of version 4, including secrets you replaced since");
   - **warns** when the target ran with no variables (a pre-M3b deploy);
   - for a `write` token, shows the refusal with its reason.
6. **Other screens:**
   - **Settings › Registries:** list, Add/Edit (password, with "keep the saved one"), the allow-private warning, Delete with a confirmation, and an empty state.
   - **Overview:** the Server card (versions and the pre-28 warning), plus "Needs attention" entries for a version change (with Acknowledge) and for an OOM.
   - **Deploy detail:** env version, limits, mounts, and the OOM reason.
   - **Services list:** a memory column and the state word.

**Accessibility (plan 0002 rule 6; M2 and M3a rules carry over):**
- Every row control's name includes the variable name ("Reveal DATABASE_URL").
- Errors appear in the error summary, linked to their row.
- Reveal never moves focus; Hide returns focus to Reveal.
- Disabled or forced controls give their reason in text.
- States are shown as a word plus a symbol.
- 44 px targets, reflow at 320 px, both themes, forced colours, reduced motion.
- No polling is added.

### Planner defaults (the maintainer may change any)

- Env: 100 variables, 128-character names, a 24 KiB cap, secrets of at least 8 bytes, 20 versions kept.
- 10 mounts.
- Limits: memory at least 32 MB; CPU at least 0.05, in steps of 0.05; no default limits; no-new-privileges off.
- A /25 per project from `10.250.0.0/16`.
- Bind mounts off.
- OOM entries shown for 24 h.
- The RC entry is not a required check.

## Footprint rules for new Go code (S4)

- **No package-level work** (`sync.OnceValue`; the `nopkginit` test).
- **Agent mode runs none of it.**
  - The remote op table stays `{hello, logs}`.
  - The remote Caddy config is byte-identical (golden test).
- **No new dependency.**
- **No new timers, tickers or idle goroutines.** The new work runs only inside requests, jobs or the existing (re)connect:
  - decryption and the redactor;
  - registry lookups;
  - the `Info` read;
  - volume and network ensures;
  - the engine comparison;
  - the OOM write (on the event, coalesced);
  - env pruning (on write);
  - the network orphan rule (in the full resync).

  The events filter is unchanged (`TestEventsFilterUnchanged`).

## Footprint budget

**Allocation:**
- S2 ≤ 58 MB.
- **S4 46.7 MB, settled by plan 0002's re-base rule:** 47.8 − (47.6 − 46.5). The plan 0002 table is edited in the reorder PR.
- Ceilings 200 / 100 MB; tripwires 80 / 50 MB.

**Baseline:** PR #6 CI.

| | M3a CI | M3b estimate | Planning number | Cost |
|---|---|---|---|---|
| **S2 live watcher** | 54.0 MB | **≈ 54.5–55.5 MB** | ≤ 58 (tripwire 80) | code pages (≈ 0.3–0.6 MB), tables; facts from `Info` (bytes) |
| **S4** | 46.5 MB | **≈ 46.5–46.8 MB** | 46.7 (tripwire 50), judged by full-run median plus cause | file-backed pages of new `dockerapi` code |
| Idle CPU | 0.00 % | 0.00 % | < 1 % / < 0.5 % | none |
| Peak per deploy job (cached image) | +0.3 MB (S7) | + ≤ 2 MB per job, **≤ 4 MB with 2 workers** | ≤ 5 MB | env (≤ 200 KiB per job), redactor hold-back (< 4 KiB per stream), `Info` |
| **`deploys.log` read**, 1 MiB log, 100 secrets × 5 forms | ≈ 3.1 × log | measured in step 7 (Revision 7): **≈ 5 / 6.5 / 9 MiB per read** (ordinary text / PEM-heavy / invalid bytes), **≈ 10 / 13 / 18 MiB with the 2-read cap**, transient; no streaming redaction (`reviewer`, `systems` and `security` accept it). The slot is taken before any secret is gathered (the existing M3a limiter `MaxLogReads` in `internal/deploy/deploylog.go`, a 2-slot channel with no goroutine; step 7 keeps it in front of the redaction pass and tests that a third concurrent read waits or is refused) | report | one extra pass |
| **S10 cold pull** | — | step 15 | at 60 s: RSS within **+2 MB** of idle; goroutines equal; `HeapInuse` within 1 MB; peak and VmHWM reported | pull parsing |
| **S11 leak loop** | — | step 15 | after 200 redeploys: RSS within **+2 MB** of the warm baseline; empty goroutine-dump diff; `HeapInuse` within 1 MB | — |
| Binary (gzip) | 20.0 MB | ≈ 20.3 MB | ≤ 40 MB | code |
| SPA JS | 41.5 / 115.0 KB | ≈ 43 / 140 KB; per-route chunks reported in steps 13–14 | ≤ 250 KB first load | three screens |
| Disk | — | env versions ≤ 21 × 24 KiB per service | — | volumes are user data |

**S10 method** (local bench):
- Two images in the local `registry:2`: about 100 MB with **30+ layers**, and one with **a single 100 MB layer**.
- The server runs with `--allow-loopback-registry`.
- Before each run: remove the image, and reset VmHWM (`echo 5 > /proc/<pid>/clear_refs`).
- Sample RSS every 100 ms through the deploy and for 60 s after.
- Goroutines and `HeapInuse` come from `bench/idle-memory.sh`.

**S11 method** (manual or nightly, about 40 minutes):
- One service with env, a **read-only** volume (so it stays blue-green and fast) and limits.
- A warm baseline after the first redeploy.
- A checkpoint every 20 deploys: RSS, goroutines, and `HeapInuse` after a `FreeOSMemory` checkpoint through the debug socket.
- A goroutine dump before and after, diffed.
- Check that `last_oom_at` and the coalescing map stay bounded.
- Record the runtime.

**Raises idle RAM?** Only code and schema (≈ 0.5–1 MB on S2). No new background work.

**When things are measured:**
- CI bench on every Go PR.
- QUICK S4 at steps 2 and 3.
- **Step 4: QUICK S4, an idle `/debug/goroutines` diff, then a mandatory full S4 run.**
- S2 idle goroutines and RSS at steps 10 and 11.
- At step 15: full S4, S2, S5, S6, S7 with a configured service, S10, S11 and the `deploys.log` peak.

**Dependencies:** none at runtime. Test-only:
- test-app flags `-print-env`, `-alloc-mb`, `-write-file`/`-check-file`, `-resolve NAME`;
- `registry:2` with a generated `htpasswd`;
- the S10 images.

## Security notes

- **Secrets:** env values and registry passwords live in secretbox, AAD-bound. A lost or wrong key goes through `--forget-app-secrets` and `env_lost`.
- **Inputs (fuzzed):**
  - env names and values, `keep`, `base_version`;
  - registry hosts and usernames;
  - bind paths and roots, mount targets, volume names;
  - limits;
  - the new op arguments;
  - the wider create body.
- **Permissions:**
  - plain env: `write`;
  - env changes, registries, volumes, resources: `admin`;
  - reveal and storage: `Sensitive`;
  - `write` tokens can roll back only to the current env version.
- **Bind mounts:** see Policy › Bind mounts. **New A5 row (step 8):** "a local user swaps a directory inside a bind root for a symlink". Mitigated by the owner and "other"-bit rules on the root and on every ancestor from `/` down to the source, and by the agent's re-resolve at create. The remaining window (from the re-resolve to any later start of the container) is accepted.
- **Named volumes:** `local` driver only, no options; bound to their service id at create and at removal.
- **Registry credentials:** in-process only, sent as one header on one pull. The M3a registry-host deferral is closed, with the leftovers stated.
- **Redaction:**
  - covers exact values in several forms, streams, and fails closed;
  - scoped to one deploy;
  - `deploys.log` reads are audited.
- **New accepted risk: any admin-scope credential (an admin API token, or a session without fresh 2FA) can read every secret without using reveal.** `services.set_source` can swap in an image that prints its environment, and redaction is exact-match only.
  - Reveal's 2FA and audit therefore protect against stolen `write` tokens and casual viewing, not against an admin.
  - QM3b-11 (accepted): `set_source`, image changes through `update`, and rollback to another repository need fresh 2FA and deny tokens for services with a bind mount.
- **Docker shows env in clear:** accepted.
- **Project networks:**
  - reach is within the project, with Docker's firewall rules on;
  - a candidate answers the name early (B1);
  - `reconciler.remove_network` is listed.
- **Docker engine:** the pre-28 warning; the `nat-unprotected` refusal and its recovery steps.
- **Remote agents:** every new op is `LocalOnly`.

## Steps (each one PR-sized, in order)

1. **Schema, snapshot v2, secretbox columns, key rules.**
   - Do:
     - `0005` and `v5.db`;
     - snapshot v2;
     - `Columns()`;
     - the missing-or-wrong-key refusal, `--forget-app-secrets`, `env_lost`;
     - the `LoadOrCreate` messages.
   - Tests:
     - migrations fresh and from `v4.db`; `v5.db` opens; `TestProjectsSubnetUniqueOnlyWhenSet`;
     - `TestEnvVersionsAreImmutable`; `TestEnvCiphertextOpensOnlyForItsServiceAndVersion`; `TestRegistrySecretOpensOnlyForItsHost`;
     - `TestServiceVolumesChecksTieKindToNameOrPath`; `TestLimitsChecks`;
     - `TestSnapshotV1ReadsAsV2`; `TestSnapshotV2Validate`;
     - `TestMissingKeyWithAppSecretsRefusesStart`; `TestAdminResetRefusesWithAppSecretsAndNoKey`; **`TestAdminResetRefusesWithAppSecretsAndAWrongKey`**; `TestAdminResetForgetAppSecretsListsThenDropsAndFlagsEnvLost`; `TestAdminResetWithTheKeyNeverTouchesAppSecrets`;
     - `TestDeletingAServiceWithEnvVersionsSucceeds`; `TestCurrentEnvVersionCannotBeDeleted`.
   - Footprint: QUICK S4.
   - Reviewers: `reviewer`, `security` (required), `systems` (required), `footprint`.

2. **Docker client; ADR 0012 addendum A.**
   - Do:
     - the `dockerapi` additions, including two endpoints at create;
     - the `nat-unprotected` refusal and its recovery text;
     - the addendum.
   - Tests:
     - fake-daemon tests for each method; `TestPullSendsRegistryAuthOnlyOnThatRequest`; `TestPullErrorNeverEchoesTheAuthHeader`; `TestNetworkEnsureRefusesNatUnprotected`; `TestInfoParsesVersionsLeniently`;
     - **integration on stable and the RC:**
       - volumes, including one in use;
       - an internal network, and a two-network create resolving a peer's alias;
       - an authenticated `registry:2` pull (record the Docker Hub `serveraddress`);
       - **record:** whether Docker clears `OOMKilled` on restart; whether an internal gateway reaches the host; whether a stopped container keeps its endpoints.
   - Footprint: QUICK S4, binary delta.
   - Reviewers: `reviewer`, `security` (required), `systems`, `footprint`.

3. **Agent ops.**
   - Do:
     - `volume_ensure`, `volume_remove` (with the service id), `project_network_ensure` (a 409 means inspect), `network_remove`;
     - the `auth` argument on pulls;
     - the bind re-resolve at create;
     - keep Env values out of errors.
   - Tests:
     - every op; `TestVolumeEnsureRefusesForeignDriverOrOptions`; `TestVolumeRemoveChecksTheServiceID`; `TestProjectNetworkEnsure409InspectsAndCompares`; `TestNetworkRemoveNeverForces`;
     - `TestPullAuthNeverInAgentLogsOrErrors`; `TestCreateErrorsNeverEchoEnvValues`; `TestAgentSendsTheReResolvedBindPath`;
     - `TestRemoteAgentServesNoNewOp`; goleak.
   - Footprint: QUICK S4.
   - Reviewers: `reviewer`, `security` (required), `systems`, `footprint`.

4. **Policy.**
   - Do:
     - the `CheckCreate` additions;
     - the env cap;
     - the bind rules, with the owner and "other"-bit rules on every ancestor from the root (or source) up to `/`;
     - `CheckRegistryAddrs`;
     - `BuildCreate`;
     - **from step 3 (review round 1):** `BindOptions.Propagation` may only be `rprivate` or unset; a `volume` mount must name a volume `sd-<id8>-s<N>-<name>` whose `N` is the container's service label (the helpers are in `policy`: `CheckVolumeDockerName`); **`container_create` in the agent inspects each `volume` mount and runs the ownership check (local driver, no options, our labels) before it calls Docker**, because Docker otherwise auto-creates an unlabelled volume for a missing name; and the agent wiring in `cmd/serverdock` plugs `Deps.CheckBindSource`.
   - Tests:
     - fixtures for each new refusal, including a project endpoint whose number differs from the label, two aliases, and a volume `s<N>` that differs from the service label;
     - **`TestWorstCaseCreateRequestFitsTheRequestLine`**;
     - **`TestBindRootRefusesAncestorsOfDeniedPaths`**; **`TestBindSourceUnderRootStillRefusesDataAndDockerRoot`**; **`TestOverlappingBindSourcesRefused`** (across services, within one service, and at the check stage); `TestBindRootRefusedInAContainer`; `TestBindRootOwnerAndModeRules`; `TestBindPathRules`;
     - `TestEnvRules`; `TestRegistryAddrRefusedIfAnyAddressIsBlocked`; `TestLoopbackRegistryNeedsTheFlagNotAllowPrivate`;
     - fuzzers: `FuzzCheckCreate`, `FuzzBindPath`, `FuzzMountTarget`, `FuzzEnvName`, `FuzzEnvValue`.
   - Footprint: **QUICK S4, an idle goroutine diff, then a mandatory full S4 run.**
   - Reviewers: `reviewer`, `security` (required), `footprint`.

5. **Env and secrets (built, not registered).**
   - Do:
     - the env store;
     - `env_get`, `env_set`, `env_reveal`;
     - `redact.ForSecrets` and its writer;
     - `secretsFor`;
     - `AuditRead`.
   - Tests:
     - `TestEnvSetEqualToCurrentWritesNothing`; `TestEnvSetEqualToLivePointsBack`; `TestEnvSetBaseVersionMismatchIs409`; **`TestEnvSetKeepRefusedUnlessTheNewEntryIsSecret`**; `TestSecretFlagComesFromTheDecryptedDocument`; `TestEnvGetNeverReturnsSecretValuesOrLengths`;
     - **`TestRevealWritesTheIntentFirstAndRevealsNothingWhenThatFails`**; `TestRevealNeedsFreshTwoFactorAndDeniesTokensAndMCP`;
     - **`TestRedactorCatchesASecretAcrossAChunkBoundary`**; `TestRedactorHidesLinePiecesOfMultiLineSecrets`; `TestRedactorHidesCleanedJSONAndQuotedForms`; `TestReasonsRedactedBeforeTruncation`; `TestSecretsForFailureKeepsNoLogAndRefusesTheRead`;
     - `TestRegisterRefusesAuditReadOnANonRead`; `TestAuditReadIntentFailureReturnsNoLog`.
   - Reviewers: `reviewer`, `security` (required).

6. **Registry credentials (built, not registered).**
   - Do:
     - the store and actions;
     - the resolver and the address checks;
     - **from step 4 (review round 1):** the resolver passes `policy.HostInterfaceAddrs()` to `CheckRegistryAddrs` for each pull, and `CheckRegistryAddrs` is hardened first: it does not yet judge 6to4 (`2002::/16`) or Teredo (`2001::/32`) forms that carry a loopback or private IPv4, nor the deprecated site-local `fec0::/10`; add them with fixtures;
     - the per-pull header;
     - **from step 5 (review round 1):** the registry secret plaintext is the **bare password**, sealed with AAD `registries/<host>/secret`. The `host` column holds exactly the canonical form `policy.ParseRef` produces (lowercase, with the port, for example `reg:5000`); Docker Hub is stored under one of `docker.io`, `index.docker.io` or `registry-1.docker.io` (`Secrets.For` reads those three). `registries.set` enforces the 8-byte minimum on the password, because a 1-byte password would blank every occurrence of that byte and bloat the logs.
   - Tests:
     - `TestRegistrySecretNeverReturnedOrLogged`; `TestPrivateAddressNeedsAllowPrivate`; `TestPullRechecksTheAddressAtEachPull`; `TestPullSendsCredentialsOnlyForTheMatchingHost`; `TestRollbackByDigestUsesTheCurrentCredential`;
     - integration: `TestPrivateRegistryDeployWithAuth`.
   - Reviewers: `reviewer`, `security` (required), `systems`.

7. **Runner; register the env and registry actions.**
   - Do:
     - the frozen snapshot v2; effective strategy and `timeout_s` from the recorded mounts; the runner builds only from the snapshot;
     - rollback refusals: pruned env, `env_lost`, a `write` token to another env version;
     - `services.create` with `env`;
     - redaction everywhere; `deploys.log` with `AuditRead`;
     - **from step 5 (review round 1):**
       - the remaining raw `opText` sites (`delete.go` 249-267, `reconcileactions.go` 122-205, `restart.go` 145-183), `jobs.error`, and the reconciler's keep path use the same order as `run.opText` (clean with a wide cap, redact, then cut);
       - `deploys.log` uses `AuditRead` and `DeployLogs.ReadRedacted` (503 "the log cannot be shown safely right now" on `ErrSecretsUnavailable`);
       - set `DeployLogs.Secrets` and `RunnerConfig.Secrets` from `Secrets.For`;
       - **after that, unexport or restrict the raw `DeployLogs.Read`**, so no caller can skip redaction;
       - **the agent cuts `OpError.Msg` to 512 bytes with `CleanText` (`internal/agent/session.go`) before the server redacts it.** A secret split by that cut leaves its start in the text. Decide here: either apply clean, redact, cut in the agent too (it has no secret list, so it cannot) or accept it. Recorded as an accepted limit unless step 7's review says otherwise: the agent's own scrub of env values (steps 2 and 3) covers `container_create`; pull and registry errors are covered by the auth scrub;
       - the sentinel suite drives reasons through real failing runs (`recordFinal`, `recordRetry`, `jobs.error`), as `TestSecretsNeverReachTheDatabaseThroughARealFailingRun` does for the first two;
     - `pending_changes`;
     - registration, OpenAPI and types, route matrix.
   - Tests:
     - `TestRedeployTakesTheCurrentEnvVersion`; `TestRollbackTakesTheTargetsEnvVersion`; **`TestRollbackToBlueGreenIsStopFirstWhenTheServiceHasAWritableVolume`**; **`TestSetVolumesAfterEnqueueDoesNotChangeTheQueuedDeploy`**; `TestTimeoutDerivedFromTheEffectiveStrategy`; `TestQueuedM3aJobKeepsItsTimeout`;
     - **`TestWriteTokenRollbackToAnotherEnvVersionNeedsAdmin`**; `TestEnvLostRefusesDeployRedeployRollback`;
     - `TestPendingChangesComparesWithTheActiveSnapshot`; `TestContextVariablesAreSetAndCannotBeOverridden`; `TestCreateWithEnvIsOneTransaction`;
     - **`TestAppSecretsNeverLeakThroughDeployReads`**; `TestServicesCreateAuditRowsHoldNoEnvValues`; `TestDeployLogReadIsAudited`; `TestKeptLogOfAnOrphanIsRedacted`;
     - measure the `deploys.log` peak (reported); **from step 5 (round 2):** include a PEM-heavy case (many secrets sharing a long prefix make `scan` cost about forms x prefix x bytes).
   - Reviewers: `reviewer`, `security` (required), `systems` (required), `footprint`.

8. **Volumes.**
   - Do:
     - `set_volumes` with detached rows;
     - bind roots in the config and the startup log;
     - `volume_ensure` and mounts from the snapshot;
     - delete with `delete_volumes` (order, payload, "kept: in use");
     - the A5 row;
     - **from step 4 (review round 1):**
       - **`existing` for `policy.CheckBindOverlap`**, at save and at the check stage, is every bind source recorded by: every other service's current list; the same service's running deploy (blue-green old against new); containers kept for rollback (stopped ones too); and the queued deploys of every service. A rollback re-runs the check stage. The overlap rule is the only defence against a container-created swap, so none of these may be left out;
       - read `/proc/self/mountinfo` at start and warn (or refuse) when a root's filesystem is not `nosuid,nodev`: a container with a writable bind can `mknod` a device node or leave a setuid file, and `CAP_MKNOD` is a default capability;
       - read Docker's `DockerRootDir` **once per create** in `resolveBinds` and pass it to the bind check, instead of one `/info` call per bind mount (up to 10 per create);
       - **docs** (the bind-root section): bind roots should be on a `nosuid,nodev` mount; a root and every source must be `o-rwx` (`chmod o-rwx`) and may not be a bind root itself; ServerDock's group must be private to it (any member of it can write where the rules accept ServerDock's group); no POSIX ACLs on a root, a source or their ancestors;
     - **from the step 4 reviews (`security` and `reviewer`, later notes):**
       - **refuse nested bind roots at start** (for example `/srv/a` and `/srv/a/b`): a root inside another root makes the owner and "other"-bit checks and the overlap rule ambiguous, so `--bind-root` refuses the pair and names both;
       - optionally **warn at start when ServerDock's group has other members** in `/etc/group` (the private-group requirement below is otherwise only documented);
       - **when `--bind-root` lands, add a test that the real configuration passes both the control socket and the debug socket paths into `BindConfig`** (`ControlSocket` and `DebugSocket`), so the socket-directory refusal of step 4 cannot be dropped by a wiring change;
       - the docs say **bind mounts are for Linux hosts**: the POSIX ACL check reads `system.posix_acl_access` on Linux only, so off Linux the check is not made (the `!unix` stub refuses every bind; other unix systems are untested);
     - **from step 3 (review round 1):** every volume operation (`volume_ensure`, `volume_remove`, the delete flow) runs under the service lock (this also serialises the accepted inspect-then-delete-by-name window); recovery text for an unlabelled volume of the right name (`volume_ensure` refuses it: the operator removes it by hand or renames it); and the `volume_remove` **timeout** rule below.
   - Tests:
     - `TestWritableVolumeForcesStopFirst`; `TestReadOnlyVolumeAllowsBlueGreen`; `TestBindRefusedWithoutABindRoot`; `TestSetVolumesNeedsFreshTwoFactorAndDeniesTokens`;
     - `TestRemovingAVolumeEntryKeepsTheDataAndTheRow`; `TestReaddingTheNameReattaches`;
     - **from step 4:** **`TestOverlapSeesQueuedAndRunningDeploysAndKeptContainers`** (a queued deploy of another service, the same service's running deploy during blue-green, a container kept for rollback, and a rollback's check stage each make an overlapping source refused); `TestBindRootMustBeNosuidNodevOrWarns`;
     - `TestDeleteKeepsVolumesByDefault`; `TestDeleteVolumesIncludesDetachedOnes`; `TestDeleteAgainAsksForDeleteVolumesAgain`; `TestVolumeInUseIsReportedKeptAndTheDeleteFinishes`;
     - integration: `TestDataSurvivesARedeploy`; `TestVolumeTriggersStopFirstUnderLoad` (maintenance 503 only, zero Caddy loads); a bind mount under a temp root; kill -9 in a stop-first gap with a volume.
   - Reviewers: `reviewer`, `security` (required), `systems` (required).

9. **Project networks and service DNS.**
   - Do:
     - subnet allocation;
     - ensure at the check stage; two endpoints at create, with one ensure-and-retry;
     - removal after the row is deleted;
     - **a per-project RW lock (review round 1, `systems`; amended in Revision 8, review fixes):** a deploy takes it **shared** from the start of its job (before its service lock, to keep the order) until its container exists. A service delete holds **no project lock while it works**; at its end, after its rows are gone and its service lock is let go, it takes the lock **exclusively** to remove the network. `reconciler.remove_network` takes no lock itself: only the resync calls it, with `TryLock` on the project (a busy project is skipped), and the action re-checks that the row is absent (ids are never reused). Lock order is project, then service, then allocator, then route, written in `locks.go`. A `not_found` from `network_remove` counts as done only while the exclusive lock is held (the delete's end) or the caller holds it (the resync). This keeps a create from landing between `network_remove`'s container check and its delete;
     - `reconciler.remove_network` and its security.md entry;
     - the blue-green DNS note in architecture.md.
   - Tests:
     - **`TestCandidateReachesPeersByNameDuringItsHealthGate`** (integration; the test app's `-resolve db` must succeed before it reports healthy);
     - `TestProjectSubnetAllocationIsAtomic`; `TestNoFreeSubnetRefusesOnlyThatProject`; `TestOverlapRefusesOnlyTheAffectedProject`; `TestMissingProjectNetworkIsEnsuredOnceAtCreate`;
     - **`TestStartFailureFromTheProjectNetworkKeepsTheOldServingBlueGreen`**; **`TestStartFailureFromTheProjectNetworkRestoresTheOldStopFirst`**; `TestRestoredOldContainerKeepsItsProjectEndpoint`;
     - **kill -9 at `start` with two networks** (blue-green and stop-first);
     - **`TestDeleteOfLastServiceRacesANewServiceDeploy`**; `TestResyncRemovesAnOrphanProjectNetworkWithoutForce`; `TestRemoveNetworkIsSystemOnlyAndListed`;
     - integration: `TestServicesResolveEachOtherByName`; **`TestOtherProjectsCannotResolveOrReach`** (both addresses, also on the RC); `TestUnhealthyCandidateLeavesTheNameWhenRemoved`; blue-green under load with zero non-2xx and zero Caddy loads.
   - Reviewers: `reviewer`, `systems` (required), `security`.

10. **Limits and OOM.**
    - Do:
      - `set_resources`;
      - limits from the snapshot;
      - `last_oom_at` from events, coalesced;
      - the Overview entry.
    - Tests:
      - **from step 4:** `policy.ValidateMemoryAgainstHost` and `ValidateCPUsAgainstHost` are called here, at `set_resources` and at the check stage, with `Facts`;
      - `TestLimitsRefusedAboveTheHost`; `TestLimitsFrozenAtEnqueue`; `TestNoNewPrivilegesSwitch`;
      - `TestOOMDuringTheHealthGateNamesTheLimit`; `TestOOMEventWritesAtMostOncePerServicePerMinute`; `TestOOMEntryHiddenAfterADeployOr24h`; **`TestEventsFilterUnchanged`**;
      - integration: `TestOOMIsReported`; the CPU limit shows in the cgroup;
      - **S2 idle goroutines and RSS unchanged** (reported).
    - Reviewers: `reviewer`, `systems`, `security`, `footprint`.

11. **Docker engine version.**
    - Do:
      - the `meta` key;
      - facts read on reconnect;
      - `system.docker` (changed) and `system.docker_ack`;
      - the pre-28 warning;
      - log lines.
    - Tests:
      - `TestFirstRunRecordsTheEngineSilently`; `TestEngineChangeRaisesNeedsAttentionUntilAcknowledged`; `TestEngineChangeSeenAfterADaemonRestart`;
      - `TestPre28WarningOnlyBelow28AndNeverOnAnUnknownFormat`; `TestFailedInfoNeverFailsTheResync`; `TestAckIsAdminAndAudited`;
      - **S2 idle goroutines and RSS unchanged** (reported).
    - Reviewers: `reviewer`, `security`, `systems`, `footprint`.

12. **CI: Docker RC entry.**
    - Do:
      - the job and its triggers;
      - preinstalled packages removed;
      - the key pinned;
      - stable is the only required check;
      - plan 0002's exit wording amended;
      - a release-checklist line (the maintainer checks it).
    - Tests: runs on a Docker-path PR and is not required; the summary names the RC version.
    - Reviewers: `reviewer`, `security`, `footprint`.

13. **UI: Environment, New service variables, reveal.**
    - Do:
      - UI items 1–2;
      - Playwright fixtures;
      - report the chunk size of each route.
    - Screen states:
      - empty;
      - plain and secret variables;
      - not deployed yet;
      - field errors with the summary (bad name, reserved `SD_`, short secret, too large);
      - changed elsewhere (409);
      - `env_lost`;
      - the reveal step-up;
      - value shown;
      - save failed with the typed input kept.
    - Tests (all 8 projects):
      - zero axe violations;
      - set, save and deploy, then see a plain variable in the app (the test app echoes `/env/<name>`);
      - Reveal needs step-up; Hide returns focus to Reveal;
      - a DOM scan finds no secret value before Reveal;
      - no requests while idle;
      - keyboard-only;
      - 44 px targets;
      - no CSP violations.
    - Reviewers: `reviewer`, `accessibility` (required), `security` (required).

14. **UI: Settings, Registries, Overview, delete with volumes, rollback warnings, OOM.**
    - Do: UI items 3–6; report the chunk size of each route.
    - Screen states:
      - each section empty and filled;
      - bind mounts off;
      - storage saved but not yet deployed;
      - strategy forced;
      - Registries: empty, filled, errors, the private-address warning;
      - delete with and without volumes, and "kept: in use";
      - rollback warnings: env differs, no variables;
      - Overview: pre-28, version change, OOM;
      - Deploy detail failed with `oom`.
    - Tests (all 8 projects):
      - zero axe violations;
      - set a memory limit and redeploy;
      - add a volume and see the forced stop-first;
      - add and delete a registry;
      - Acknowledge clears the version-change entry;
      - delete keeps volumes when unchecked;
      - dialogs name the target and the consequence, default focus is on Cancel, Escape closes them;
      - no requests while idle.
    - Reviewers: `reviewer`, `accessibility` (required), `security`.

15. **Record and close.**
    - Do:
      - **`docs/security.md`:**
        - close row 154, with the leftovers;
        - rows 128 and 177;
        - asset 11;
        - the A5 bind row;
        - the accepted risks: limits off by default and no disk quota; narrowed deploy logs; Docker env in clear; the bind swap window and its actor; registry leftovers; project-network reach; B1's early resolution; admin reads every secret;
        - N13, now with its warning;
        - **from Revision 7 review:** read-time redaction does not cover env versions that were pruned (kept logs rely on the write-time exact-match redaction); and the agent's 512-byte cut of `OpError.Msg` is an accepted limit;
        - **from step 5 (round 2):** the accepted risk that kept deploy-log files (mode 0600) are sensitive in backups, and that a control-character copy of a secret stays on disk (a prefix can show on read when it straddles the cap);
        - the unattended list, adding `reconciler.remove_network`;
        - the plan 0012 hand-off for MCP;
        - the close-out.
      - **from step 4:** the `docs/security.md` A5 bind row names the container-created swap (a root container can `chmod` its mount root, leave a setuid file or `mknod`), the overlap rule as the defence, the `nosuid,nodev` advice and the private-group requirement;
      - **`docs/architecture.md`:** project networks and the blue-green DNS behaviour, volumes, env versions, the redactor, engine checks; Background work unchanged.
      - The roadmap; plan 0002's M3b status.
      - The measurements: S2, full S4, S5, S6, S7 configured, S10, S11, the `deploys.log` peak.
      - The RC result.
      - The release note on service DNS after the next deploy.
    - Tests:
      - links resolve;
      - CI green;
      - full S4 green;
      - sentinel suite green.
    - Reviewers: `reviewer`, `security` (required), `systems`, `footprint`, `accessibility`.

## Test plan

- **Unit:** every test named in the steps.
- **Integration (stable; the RC where its job runs):**
  - volumes and stop-first;
  - bind mounts;
  - authenticated registry;
  - the candidate resolving peers during its health gate;
  - resolution within a project, and no reach across projects (both addresses);
  - OOM and cgroup limits;
  - `nat-unprotected`;
  - the M3a suite, including kill -9 at `start` with two networks;
  - goleak.
- **Sentinel suite (rule 7; plan 0004 hand-off).** The planted values are a plain env value, a secret env value and a registry password.
  - **The secret env value and the registry password are never in:**
    - the database bytes;
    - `deploys.log`, `deploys.get` or `deploys.list` responses;
    - deploy-log files on disk;
    - `jobs.payload_json` or `jobs.error`;
    - audit rows from `services.create`, `env_set` and the jobs;
    - server, Caddy or agent logs;
    - OpenAPI examples.
  - **The plain env value** is never in the database bytes or the audit rows. It may appear in `env_get` responses, in the container, and **in deploy logs**: it is not a secret, so it is not redacted.
- **Route matrix:**
  - every new or changed action;
  - `Sensitive` actions deny tokens and MCP;
  - admin actions deny `read` and `write` tokens;
  - the rollback env rule;
  - `AuditRead` rows;
  - `reconciler.remove_network` is 404 for every credential.
- **Fuzz:** the five fuzzers plus the decoders for the new ops. Seeds run in CI; each gets a 5-minute local run.
- **Playwright + axe** in all 8 projects. **A manual screen-reader pass for steps 13–14**, by the maintainer.
- **Bench:** see the footprint section.
- **Manual 1 GB VPS check (informational).** If a 1 GB host is available:
  - deploy a two-service project: an app that connects to `redis:6379` at start, and Redis;
  - check that the app passes its health gate on the first deploy;
  - give the app a secret, a named volume and a 256 MB limit;
  - redeploy under a `curl` loop: only maintenance 503s during the gap;
  - trigger an OOM;
  - pull a private image;
  - check the Docker card;
  - record idle VmRSS in research 05.

## Reviews required

- **`reviewer`:** the plan and every step.
- **`security`** (required): the plan; steps 1–15.
- **`systems`:**
  - the plan, including the B1 sign-off;
  - steps 1, 2, 3, 6, 7, 8, 9 (required), 10, 11 and 15.
- **`footprint`:**
  - steps 1, 2 and 3;
  - step 4 (full S4);
  - step 7 (the `deploys.log` peak);
  - steps 10 and 11 (S2 checks);
  - steps 12 and 15.
- **`accessibility`** (required on UI steps): steps 13, 14 and 15.

## Risks

| # | Risk | Likelihood | Mitigation |
|---|---|---|---|
| R1 | A secret reaches a log through a path or form the redactor does not see | medium | forms, streaming, fail closed, sentinel; accepted for transformed or generated values |
| R2 | Bind mounts give host access to a mistaken or stolen admin session | medium | off by default, `Sensitive`, real denied paths with ancestors, overlap refusal, re-resolve, owner and mode rules |
| R3 | A blue-green candidate gets peer traffic before its gate passes (B1) | medium for internal APIs | stated; stop-first never overlaps; the candidate is removed within `health_timeout_s` |
| R4 | The request line limits large environments | medium | a 24 KiB cap, measured exactly and tested at the worst case |
| R5 | A rollback restores an env that points at a retired database | medium | dialog warnings; the `write`-token rule |
| R6 | Forced stop-first adds an outage | certain, by design | maintenance page; read-only volumes keep blue-green |
| R7 | `10.250.0.0/16` collides with a VPN or LAN | low | per-project refusal; `--project-pool` |
| R8 | The RC fails because of a Docker bug | medium | not required; note at release |
| R9 | An OOM during an events gap is missed | low | stated |
| R10 | S4 creeps | low | QUICK S4, full S4 after step 4 and at step 15 |
| R11 | A registry lookup is slow or fails | low | 5 s bound; transient retry |
| R12 | An admin reads secrets by swapping the image | certain for a hostile admin | accepted; QM3b-11 |

## Traceability

### Roadmap items → steps

| Item | M3b part | Steps |
|---|---|---|
| 8 Env vars & secrets | versions, reveal, redaction, sentinel | 1, 5, 7, 13 |
| 12 Registries; volumes; project network with DNS | all | 2, 3, 4, 6, 8, 9, 14 |
| 14 CPU/RAM limits | limits, OOM | 4, 10, 14 |
| 15 Context variables | four `SD_` vars | 4, 7 |
| 17 RC in CI; version warning | RC, change, pre-28, `nat-unprotected` | 2, 11, 12, 14 |
| 23 Accessible UI | new screens | 13, 14 |

### Plan 0002 M3b section → where

| Requirement | Where |
|---|---|
| Snapshot references the env version | snapshot v2 `env_version_id`, frozen at enqueue; steps 1, 7 |
| Reveal `Sensitive`, intent first, nothing revealed on failure | `env_reveal`; step 5 |
| Credentials only per pull | Registry credentials; steps 2, 3, 6 |
| Alias = service name | Per-project network (at create, B1); step 9 |
| Bind mounts admin-only | Bind mounts; steps 4, 8 |
| Context variables | steps 4, 7 |
| Engine version in `meta`; change → needs attention | step 11 |
| Footprint, no new timers | Footprint budget |
| AAD; sentinel; fuzzed paths | Data model; Test plan; step 4 |
| Tests: `registry:2` auth; DNS; stop-first by volume; OOM; RC; Playwright | steps 6, 9, 8, 10, 12, 13–14 |
| Exit: RC matrix green (**amended by QM3b-6**); sentinel; bench | steps 12, 15 |
| "M3b adds known secret-store values" | the redactor (per deploy, on `redact.New`) |
| Rule 10 for registry hosts | `CheckRegistryAddrs`; dial part in M5 |

### Plan 0004 hand-offs → where

| Hand-off | Where |
|---|---|
| `deploys.log` redactor and sentinel | the redactor; step 7 |
| Audit or sensitive `deploys.log` | `AuditRead`; QM3b-5 |
| Registry rule-10 checks | step 6 |
| `no-new-privileges` per service | step 10 |
| Automatic stop-first for writable volumes | steps 7, 8 |
| CPU, memory and disk limits | step 10; QM3b-2 |
| Engine warning; `nat-unprotected` | steps 2, 11 |
| Cold pull and leak loop | S10, S11; step 15 |
| Stateful candidate's 10 s grace | the Storage screen |

### Notes this plan hands to later plans

- **0006 (M4a):** set `SD_FQDN`. Domains are service settings, read at run time.
- **0007 (M5):** set `SD_COMMIT`. `netpolicy` may reuse the address classes.
- **0008 (M6):** Compose maps onto env versions, `service_volumes` (the bind rules apply) and project networks. Volumes are not backed up.
- **0009 (M7a):**
  - `doctor --bundle` excludes `deploy-logs/` and never holds decrypted env;
  - `doctor` checks project subnets and the app network's gateway mode;
  - the install docs cover `--bind-root` (`nosuid,nodev`) and the pre-28 warning;
  - **systemd hardening must not sandbox ServerDock's view of the bind roots differently from dockerd's** (no `ProtectSystem`, `PrivateMounts`, `ReadOnlyPaths` or a mount namespace of its own that changes what a path means): the bind rules judge paths as ServerDock sees them and Docker mounts them as the daemon sees them. ServerDock reads `/proc/self/mountinfo` for the `nosuid,nodev` warning; under a mount namespace it should read the daemon's view, `/proc/1/mountinfo`.
- **0010 (M7b):** backups hold app-secret ciphertexts and the key; a restore with a wrong key goes through `--forget-app-secrets`.
- **0011 (M8):** cleanup lists detached and unattached volumes; OOM may feed notifications.
- **0012 (M9):** MCP never gets `env_get`, `env_reveal` or `deploys.log`.

## Questions for the maintainer

**Maintainer answers (2026-11-28):** the maintainer accepted every recommended answer (QM3b-1 to QM3b-9 and QM3b-11) and the R3 trade-off (a blue-green candidate may answer its service name before its health gate passes). QM3b-10 is a note.

Each question has a recommended answer, and the design assumes it.

1. **QM3b-1 — May `write` tokens change env?**
   **Recommended: no (`admin`).** Env decides where an app's secrets go.
2. **QM3b-2 — Per-container disk limits?**
   **Recommended: none in M3b**, stated honestly: Docker can't enforce them on overlay2 over ext4. M8 adds disk alerts.
3. **QM3b-3 — A default memory limit?**
   **Recommended: none.** Show a hint, and report OOMs.
4. **QM3b-4 — Bind mounts off by default, enabled with `--bind-root`, and fresh 2FA for storage changes?**
   **Recommended: yes.**
5. **QM3b-5 — Audit every `deploys.log` read (not `Sensitive`), with fail-closed redaction?**
   **Recommended: yes.**
6. **QM3b-6 — Make the RC CI entry not required?**
   At release it must be green, or carry a Docker-bug note that the maintainer checks. This amends plan 0002's "RC matrix green" exit item.
   **Recommended: yes.**
7. **QM3b-7 — Does a rollback restore the target deploy's env version?**
   It would come with dialog warnings, and a `write` token would need `admin` to change the env this way.
   **Recommended: yes.**
8. **QM3b-8 — Apply rule-10 address checks to every registry host?**
   LAN registries would then need "allow private address".
   **Recommended: yes.**
9. **QM3b-9 — Docker before 28: warn only?**
   **Recommended: yes.**
10. **QM3b-10 (note only):** the S4 planning number of 46.7 MB follows plan 0002's re-base rule. The plan 0002 table is updated in the reorder PR.
11. **QM3b-11 — Make `services.set_source`, and image changes through `services.update`, `Sensitive` for services that have a bind mount?**
    Such services reach host files, and swapping the image is the easiest way to read every secret.
    **Recommended: yes.** It costs one step-up for a rare action.
    Mechanism: `Sensitive` is a fixed per-action flag, so this is an inside-the-action check: for a service with a bind mount, `set_source`, an image change through `update`, **a `services.deploy` with an `image_ref` that differs from the current one (judged in the enqueue transaction)**, and `services.rollback` to a deploy from another repository require fresh 2FA and deny every token. The refusal is a `DeniedError` returned from inside the action (security approved it), so the audit trail is the intent row and an error outcome, not a `denied` row (reviewer and security round 2; Revision 8, review fixes).
