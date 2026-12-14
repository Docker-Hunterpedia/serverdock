# Plan 0028 — M10a: server enrollment and per-agent mTLS identity (Phase 2 start)

**Status:** revision 1, review round 1 resolved (reviewer and security, 2026-12-13: changes required, all taken; see the table at the end). Built in the same PR; the diff gets the final reviewer and security pass.

**Author:** planner (AI) · **Date:** 2026-12-13

**Roadmap:** Phase 2, first line: "Remote agent (outbound, enrollment token, mTLS), SSH-assisted one-time install". This plan builds the **enrollment token and the mTLS identity**. It closes security open item #3 ([security-risks.md](../security-risks.md), "the shared token gives no per-agent identity"). The SSH-assisted install, remote write ops, the Servers page and certificate renewal are later milestones (see "Phase 2 milestone map" below).

**Binding inputs:** `CLAUDE.md`; [ADR 0003](../decisions/0003-outbound-agent.md) (outbound agent, single-use enrollment token, then an mTLS identity); [ADR 0009](../decisions/0009-agent-channel-tls.md) (hub CA, decision 3: the CA signs agent client certificates with the `clientAuth` EKU only); [ADR 0008](../decisions/0008-footprint-gates.md) and [ADR 0011](../decisions/0011-footprint-ceiling.md) (footprint); `docs/security.md` rule 3 ("Agents have no listening ports … Phase 2: a single-use enrollment token, then a per-agent mTLS identity"). Code at `main` (`20dd06d`): `internal/pki` (`Manager`, `ClientTLSConfig`), `internal/hub` (`ServeHTTP`, `attach`, `openStream`), `internal/agent/client.go`, `cmd/serverdock/agent.go`, `cmd/serverdock/server.go` (the agent listener).

## Phase 2 milestone map

Phase 2 is large; each milestone gets its own plan and PR. The order puts the multi-server foundation first, because most later items (builder servers, move/copy between servers, the 3-server exit) need it.

| Milestone | Scope | Plan |
|---|---|---|
| **M10a** | Server enrollment: single-use token, per-agent client certificate, revocation; console commands and read/revoke actions | this plan |
| M10b | Remote ops: the op table widened for enrolled agents only (deploy, proxy apply; remote inventory deferred), server selection in deploys, the Servers page, the shared token retired | [plan 0031](0031-m10b-remote-operations.md), [ADR 0030](../decisions/0030-remote-servers-run-their-own-apps.md) |
| M10c | Slim worker agent (no Caddy, SQLite, SPA or control plane; scenario 3 gate ≤ 20 MB, ADR 0008); SSH-assisted one-time install; agent upgrades | [plan 0032](0032-m10c-slim-agent-and-ssh-install.md), [ADR 0031](../decisions/0031-agent-distribution-ssh-install-and-upgrades.md) |
| M10d | Agent certificate renewal; master key re-key; internal CA for private names deferred | [plan 0033](0033-m10d-certificate-renewal.md), [ADRs 0032](../decisions/0032-agent-certificate-renewal.md) and [0033](../decisions/0033-master-key-ring-and-rekey.md) |
| M11+ | Builds (builder servers, CI mode, Railpack), git providers and previews, environments, the rest of the roadmap list | |

## What this milestone delivers

1. An admin creates a **server** with a one-time **enrollment token** from **Settings › Servers** in the panel (the `servers.add` action: a signed-in session with fresh 2FA), or with `serverdock servers add NAME` on the console while ServerDock is stopped (the running server holds the database lock). The command to run on the new server is shown with it; it reads the token from a 0600 file, never from the command line.
2. On the new server, `serverdock agent enroll` makes a **P-256 key locally** (it never leaves the server), sends a certificate request with the token, and stores the certificate the hub signs. The token works once, for one name, for at most 24 hours (1 hour by default).
3. `serverdock agent` then connects with that certificate (**mTLS**): no shared token, and the server's name comes from the certificate, never from the request.
4. **Revocation** (`serverdock servers revoke NAME`, or `servers.revoke`) refuses the certificate from then on: at the next connection, and at the next operation on a live session, which is then closed.
5. The shared agent token (Phase 1) keeps working for **un-enrolled** names only, so an existing Phase 1 bench or test setup still runs. A token holder can no longer take an enrolled server's name.

Remote agents stay **read-only** (`hello` and `logs`) in this milestone. M10b widens the op table for enrolled sessions only, after its own security review.

## Decisions

**D1. A server is a row.** Migration `0018_servers.sql` adds `servers(name, state, enroll_hash, enroll_expires_at, cert_serial, cert_sha256, cert_not_after, enrolled_at, enrolled_from, created_at, updated_at)`. `name` follows the agent id rule (1–64 characters, `[A-Za-z0-9][A-Za-z0-9_.-]*`), is unique without case, and may not be `local` in any case. `state` is `pending`, `enrolled` or `revoked`. Partial unique indexes on `enroll_hash` and `cert_serial` (when not NULL).

**D2. The enrollment token.** `sde_` + 32 random bytes as base64url (47 characters). Only its SHA-256 is stored. It is shown once (console output or the `servers.add` answer) and never logged, audited or returned again. Expiry: 1 hour by default, 5 minutes to 24 hours. Issuing a token for an `enrolled` server needs `reenroll` (`--reenroll` on the console): **whoever uses that token takes the name over**, which is the point (the agent lost its key, or the machine was replaced), and the old certificate keeps working until the new enrollment completes. Issuing one for a `revoked` server sets it back to `pending`.

**D3. Consuming the token** (`POST /agent/enroll` on the agent listener). The checks run in this order, each refusing before the next:
1. the per-IP auth-failure limiter shared with `/agent/connect` (429), before the body is read;
2. no client certificate on the connection (400: enrollment is token-only, no mixed authentication);
3. a body of at most 8 KiB read within 5 s (the listener has no read timeout), exactly one JSON object `{"token": "...", "csr": "<PEM>"}` with no unknown fields (400);
4. the token's shape, `sde_` + 43 base64url characters (401, counted); the CSR: exactly one `CERTIFICATE REQUEST` PEM block with nothing after it, an ECDSA **P-256** key, a valid self-signature (400, counted; a bad CSR never spends the token);
5. in one write transaction: find the row by the token's hash with `enroll_expires_at > now`, sign the certificate, then `UPDATE … WHERE name = ? AND enroll_hash = ?` (exactly one row: compare-and-update), which clears `enroll_hash` and stores the serial, fingerprint, expiry, time and client IP. No row → 401, counted as a failure. Two concurrent requests with one token: one wins.

The answer is `{"name", "certificate" (PEM leaf), "ca" (PEM CA)}` with `Cache-Control: no-store`. The audit log gets an intent and an outcome row (`servers.enroll`, actor `agent`/name, target name, args `{from, serial, sha256}`), written after the commit with a context the client cannot cancel (an error is logged), never the token or the CSR.

**D4. The certificate.** Signed by the hub CA (ADR 0009). Subject CN = name; URI SANs `urn:serverdock:role:agent` and `urn:serverdock:agent:<name>`; **EKU `clientAuth` only**; KeyUsage DigitalSignature; not a CA; random 128-bit serial; NotBefore now − 5 min; **lifetime 1 year** (renewal is M10d; until then an expiring certificate is shown by `servers list` and `servers.list`, and re-enrolling replaces it). The CSR's subject and extensions are ignored: the hub decides every field.

**D5. Connecting with the certificate.** The agent listener asks for a client certificate (`tls.RequestClientCert`) but does not verify it in the handshake, so a bad one reaches the handler and gets an honest 401 counted on the limiter (an expired certificate would otherwise be an opaque TLS alert). `pki.VerifyAgent` verifies the leaf against the hub CA only, for `clientAuth`, at the hub's clock; the hub's own leaf (`serverAuth` only) can never pass, and an agent certificate is never accepted as the hub (it lacks `serverAuth` and the hub role URI agents require). This path runs before, and does not depend on, the shared token. In `ServeHTTP`, when a client certificate is present:
- the leaf must carry the agent role URI and exactly one `urn:serverdock:agent:<name>` URI;
- the registry must show that name `enrolled` with that serial (`Authenticate`, one indexed read);
- otherwise 401, counted on the failure limiter. The `?id=` parameter is ignored for a certificate session (the certificate names it).

Without a certificate, the Phase 1 shared-token path runs unchanged, plus one rule: **a name that has a `servers` row in any state, compared without case, or that a certificate session holds, is refused (403)**, so a token holder cannot replace or impersonate a registered server. Sessions and slots are keyed by the lower-cased name. With no shared token configured the token path answers 401 and certificates still work.

**D6. Revocation.** `servers.revoke` (and the console) sets `state = revoked` and clears `enroll_hash` and `cert_serial` in one statement. The server action also closes the live session at once (`Hub.Disconnect`, any case); so do `servers.add` (a shared-token session under that name) and a completed enrollment (the old certificate of a re-enrolled server). The hub re-checks the registry **right after a session is attached** (closing the gap between the connect check and a concurrent revoke) and **before every operation** on every remote session (`openStream`): a certificate session needs name + serial + fingerprint still enrolled; a shared-token session needs its name still unregistered. A failed check closes the session and returns `ErrRevoked`. An already open log stream keeps flowing until it ends; `servers.list` shows a server as connected only when the session's serial is the registry's. This is one indexed read per operator-started operation, not a timer. The certificate itself stays valid until it expires; the registry is the source of truth (no CRL, no OCSP: the hub is the only relying party).

**D7. Actions.**

| Action | Risk | Scope | Flags | Notes |
|---|---|---|---|---|
| `servers.list` | read | read | | name, state, enrolled at/from, certificate expiry, token expiry, connected, agent version |
| `servers.add` | mutate | admin | Sensitive, SessionOnly | `{name, expires_minutes, reenroll}` → `{name, token, expires_at, ca_fingerprint, command, reenroll}`; the token is shown once (like `tokens.create`); refused while the agent listener is off; an enrolled name needs `reenroll` |
| `servers.revoke` | mutate | admin | SessionOnly, RemovesAccess | `{name}`; always runs (access removal) |

No token, MCP or webhook actor can create an enrollment token. A small Settings › Servers page calls them (list, add with the command to copy, revoke), because the console cannot write while the server runs; the full Servers page with per-server views is M10b.

**D8. Console.** `serverdock servers list` reads the database read-only (it works beside a running server). `servers add NAME [--expires 1h] [--reenroll] [--server URL]` and `servers revoke NAME` open the store as the DATA owner (`refuseRootOnForeignData`, like `admin reset`), so they need the server stopped and say so otherwise (pointing to Settings › Servers). They append intent and outcome audit rows (actor `system`/`console`) and print the token once with the command; the CA fingerprint is read from `DATA/pki/ca.fingerprint` (refused with a clear message when there is no CA yet); without `--server` the command shows a placeholder and says so.

**D9. The agent.**
- `serverdock agent enroll --server wss://HOST:PORT/agent/connect --ca-fingerprint sha256:… [--data DIR]`, the token from `--enroll-token-file FILE` (the same file rules as `--agent-token-file`: regular, not a symlink, owned by the agent's user, mode 0600) or `SD_ENROLL_TOKEN`, never an argument. It refuses to overwrite an existing identity without `--force`. The directory `DIR/identity` is created 0700 and must not be a symlink or another user's. The key and certificate are written as `agent.key.new` / `agent.crt.new` (`O_EXCL|O_NOFOLLOW`) and renamed only after the hub answered and the certificate checks out (pinned CA, `clientAuth`, our key), so a failed `--force` keeps the working identity. If the hub's answer is lost after it committed, the error says the token is probably used up and a new one is needed. The enroll URL is the server URL with scheme `https` (`http` only for a `ws://` loopback) and path `/agent/enroll`, over the same pinned-CA TLS config (system roots never used; redirects refused); every error has the token redacted.
- `serverdock agent --server … --ca-fingerprint … [--data DIR]`: when `DIR/identity/agent.crt` exists, it connects with the certificate and sends no token; `--id` is optional and, when given, must match the certificate's name. A key that does not match the certificate, a certificate past its expiry, or a group- or world-readable key is a start-up error with the fix in it.

**D10. Footprint.** No new goroutine, timer, dependency or listener. Per connect: one indexed SELECT. Per remote op: one indexed SELECT. Enrollment: one ECDSA signature. The agent binary gains only `crypto/x509` CSR code already linked in. The bench numbers are not expected to move.

## Steps

1. `internal/pki`: `SignAgent(csrDER []byte, name string) (certDER []byte, err error)`, `AgentName(*x509.Certificate) (string, bool)`, `RoleAgent`, `ClientCAPool()`; the listener config gets `ClientAuth`/`ClientCAs`. Tests: the EKU and URI set, a non-P-256 or badly signed CSR refused, the hub leaf refused as a client certificate, an agent certificate refused as the hub.
2. `internal/store/migrations/0018_servers.sql` and a migration test (`TestMigration0018ServersChecks`).
3. `internal/servers`: the registry (`Add`, `Enroll`, `Authenticate`, `Revoke`, `List`, `Known`, `CountEnrolled`), token format, audit rows. Tests: single use, expiry, one winner under concurrency, re-enroll replaces the serial, revoke, reserved and bad names, the token never in a row, a log line or an audit row.
4. `internal/hub`: `WithRegistry`, the certificate path in `ServeHTTP`, the shared-token name rule, the per-op re-check, `Disconnect`, `EnrollHandler`. Tests over a real TLS listener.
5. `internal/agent`: client certificate in the dial config; `Enroll` (CSR, POST, pinned TLS).
6. `cmd/serverdock`: `agent enroll`, identity loading in `agent`, `servers` console commands, wiring in `server.go` (`POST /agent/enroll` on the agent listener), the three actions; regenerate `docs/api/openapi.json` and the web types.
7. Docs: ADR 0027, security.md rule 3 and the open item #3 row, security-evidence, a guide (`docs/guides/add-a-server.md`), the roadmap line (partly done), the changelog.

## Tests that must exist

Built (names as in the code): `internal/pki`: `TestAgentCertIsClientAuthOnly`, `TestSignAgentIgnoresCSRSubjectAndRefusesBadNames`, `TestSignAgentRefusesNonP256AndBadSignature`, `TestAgentNameRefusesOtherCertificates`, `TestAgentNameRejectsMalformedURISets`, `TestServerTLSConfigPassesTheChainToTheHandler`, `TestPanelAndPlainTLSConfigDoNotRequestClientCerts`, `TestHubLeafRefusedAsClientCert`, `TestForeignCAClientCertRefused`, `TestExpiredAgentCertSaysSo`, `TestAgentCertRefusedAsHub`. `internal/servers`: `TestEnrollTokenSingleUse`, `TestEnrollTokenExpires`, `TestBadCSRDoesNotSpendTheToken`, `TestEnrollConcurrentOneWinner`, `TestReenrollNeedsTheFlagAndReplacesSerial`, `TestRevoke`, `TestBadAndReservedNames`, `TestEnrollTokenNeverStoredOrAudited`, `TestServersAddIsSensitiveSessionOnly`, `TestServersAddRefusedWithoutCA`, `TestServersAddOnEnrolledNeedsReenroll`, `TestServersListConnectedOnlyWithCurrentCert`, `TestServersRevokeRemovesAccess`. `internal/hub` (a real TLS listener, the real registry and agent code): `TestAgentEnrollEndToEnd`, `TestCertPathWorksWithSharedTokenDisabled`, `TestRevokeRefusesNextOpAndNextConnect`, `TestSharedTokenCannotClaimEnrolledName` (case variants, revoked names), `TestAddClosesAnExistingTokenSession`, `TestReenrollClosesOldCertSessionAndForceKeepsIdentityOnFailure`, `TestEnrollRefusesBadRequests`, `TestEnrollFailuresHitTheLimiter`, `TestEnrollWithClientCertRefused`, `TestEnrollSlowBodyTimesOut`, `TestEnrollErrorRedactsToken`, `TestExpiredOrForeignCertGets401`. `internal/agent`: `TestAgentRefusesSymlinkedIdentityDirAndLooseKeyMode`, `TestWriteExclRefusesExistingAndSymlink`, `TestEnrollURL`, `TestExplainDialErrorForACertificate`. `cmd/serverdock`: `TestServersConsoleCommands`.

## Out of scope

Remote write ops and the Servers page (M10b); the slim agent and SSH install (M10c); certificate renewal (M10d); removing the shared token (it is deprecated in the docs and removed once M10b ships).

## Review round 1 (2026-12-13)

| # | From | Finding | Resolution |
|---|---|---|---|
| 1 | security, reviewer | Names are one server in any case, but the hub keyed sessions by the exact string | Sessions and slots keyed by the lower-cased name; the shared-token check ignores case (D5) |
| 2 | security, reviewer | A shared-token session for a name that later gets a row kept running | `servers.add` disconnects it; the per-op re-check covers token sessions (D6) |
| 3 | security, reviewer | `!hasToken` answered 503 before any certificate check | The certificate path runs first and never depends on the shared token (D5) |
| 4 | security | Revoke racing a connect left a live session | Re-check right after attach; the per-op check compares serial and fingerprint (D6) |
| 5 | security, reviewer | Bad certificates failed the TLS handshake: no limiter, opaque error | `RequestClientCert` + `pki.VerifyAgent` in the handler: 401 with a reason, counted; the agent explains it (D5) |
| 6 | security, reviewer | Enroll body: no read deadline, lax parsing, mixed authentication | 5 s read deadline, 8 KiB, one JSON object, no unknown fields, one PEM block, no client certificate (D3) |
| 7 | security | Token in argv of the printed command | A here-document into a 0600 file, `--enroll-token-file` with the agent-token file rules; errors redacted (D8, D9) |
| 8 | security, reviewer | Agent files: symlinks, `--force` destroying a working identity | 0700 directory checked with `Lstat`, `O_EXCL|O_NOFOLLOW`, `.new` files renamed after success (D9) |
| 9 | security, reviewer | Re-enroll is a takeover; a typo could issue one silently | `reenroll` / `--reenroll` required; ADR 0027 says so (D2) |
| 10 | reviewer | A revoked name could be claimed with the shared token | Refused for any registered name (D5) |
| 11 | reviewer | Console cannot know the CA or the URL | Refused without a CA; `--server` or a stated placeholder; `servers.add` refused while the listener is off (D7, D8) |
| 12 | reviewer | `sd:"secret"` is for inputs | The output follows `tokens.create` (shown once) (D7) |
| 13 | reviewer | ADR 0003 said Ed25519 | ADR 0027 amends it; ADR 0003 points to it |
| 14 | coordinator | The running server holds the database lock, so the console cannot add or revoke beside it | A small Settings › Servers page is the main path; the console works with the server stopped (D7, D8) |

## Review round 2 (2026-12-13, on the code)

| # | From | Finding | Resolution |
|---|---|---|---|
| 1 | systems, reviewer | A registry read error was reported as a revocation: healthy sessions closed, agents told to re-enroll, the address counted on the limiter | `ErrRegistryUnavailable`: an op fails and the session stays; a connection gets 503 with `Retry-After`, not counted; the attach re-check has the same 2 s timeout and logs which it was (`TestRegistryErrorIsNotARevocation`) |
| 2 | systems | A refused certificate retried every few seconds forever and filled the per-IP limiter; `enroll --force` needed a restart | The agent re-reads its identity before each dial (an expired one exits 78); after a certificate 401/403 it waits 10 minutes. The hub does not count a certificate its CA signed that the registry no longer holds (`TestStaleCertificateIsNotCountedOnTheLimiter`, `TestExplainDialErrorForACertificate`) |
| 3 | systems, reviewer | A crash or failure between the two renames lost the only copy of the certificate | `agent.crt.new` is kept once the key is in place and rolled forward on the next start (`TestHalfFinishedEnrollmentRollsForward`); the errors say the token is used up |
| 4 | systems | A clock behind the hub's threw away an issued certificate | The agent checks the chain at the certificate's start time when its clock is behind, and warns (`TestCheckIssuedToleratesASlowClock`) |
| 5 | systems | A lost `DATA/pki` silently made a new CA and orphaned every enrolled server | The server refuses to start (exit 78) when there is no CA but enrolled servers, and says what to restore or revoke |
| 6 | systems, reviewer | The enrollment audit rows used the request context and dropped errors | `context.WithoutCancel`, and an error-level log line |
| 7 | reviewer | The printed command wrote the token to a fixed `/tmp` path another user could create first | `T=$(mktemp)`; the guide matches |
| 8 | reviewer | The revoke dialog said it needs a recent sign-in; `servers.revoke` is not Sensitive | The line is removed |
| 9 | reviewer | No migration test | `TestMigration0018ServersChecks` |
| 10 | systems | A self-update rollback restores the database, so a revoke made during the trial is undone | Documented in ADR 0027 (as every write in a discarded trial, ADR 0018): redo a revoke made during a rolled-back update |
