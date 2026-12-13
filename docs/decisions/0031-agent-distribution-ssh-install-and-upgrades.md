# 0031 — Agent distribution: a slim worker binary, SSH install with the admin's own OpenSSH, upgrades by version from signed releases

**Status:** proposed with plan 0032 (M10c), **Revision 2** (review rounds 1 and 2) · **Date:** 2026-12-13 · **Builds on:** [ADR 0008](0008-footprint-gates.md) (decision 3: the slim agent), [ADR 0016](0016-install-shape.md) (install shape), [ADR 0017](0017-release-signing.md) (signed manifest), [ADR 0018](0018-self-update-handover.md) (self-update with a trial), [ADR 0030](0030-remote-servers-run-their-own-apps.md) (enrolled ops, capabilities, the per-server gate)

**Context.** ADR 0003 allows SSH "only for an optional one-time install". The tools ServerDock replaces store SSH keys and run shell commands over SSH as root, and that is where most of their CVEs come from.

A remote server must run a binary small enough for the 20 MB scenario 3 gate (ADR 0008). Remote agents must also be upgradable without giving the hub a way to push code.

The existing release manifest's parser refuses unknown file names, so new artifacts cannot be added to it without breaking older hubs.

**Decision.**

1. **Two agent shapes, one new artifact.**
   - **Workers** (no domains) run `cmd/serverdock-agent`, a separate `main` with **no Caddy**, shipped as its own signed artifact.
   - **Edge servers** (serving domains) run the existing full `serverdock` binary as `serverdock agent --proxy`.
   - The agent packages reach the proxy only through an interface (`agentops.ProxyApplier`) and the Caddy-free `internal/proxyspec`. The Caddy-backed implementation registers only in the full binary.
   - A dependency test forbids Caddy, certmagic, SQLite, the SPA, the store, the deploy engine, the action registry and the HTTP API in the slim build.
   - **The S3 gate is measured before anything depends on it.** The metric is VmRSS. It becomes RssAnon plus a binary-size gate only with a written reason. A gate that cannot pass is re-based with a written reason, never shipped failing.
   - Rejected:
     - build tags inside `cmd/serverdock` (one `main` with two meanings);
     - a slim binary that embeds Caddy (it cannot meet the gate's intent);
     - a third, slim edge artifact (more release surface for little gain).
2. **SSH install runs with the admin's own OpenSSH client, on a Linux machine that has the `serverdock` binary** (normally the hub host). **The hub process never opens SSH.**
   - `serverdock servers install` runs the system `ssh` with an argument list.
   - Keys, agents and passwords stay inside OpenSSH. ServerDock never reads, receives, stores or logs an SSH credential.
   - During the `sudo` step the terminal is connected straight to `ssh`.
   - Reasons: credentials in a network-facing service are the attack class to avoid; the hub unit's `NoExecPaths=/` forbids it; and an SSH library would cost most of the remaining binary headroom.
3. **Host keys are verified, never accepted blindly.**
   - `StrictHostKeyChecking=yes` always, against the admin's `known_hosts` or `--host-key SHA256:…`.
   - With `--host-key`, `ssh-keyscan` fetches the keys and OpenSSH's own `ssh-keygen -lf -` prints their fingerprints. Only the matching key goes into a temporary 0600 file.
   - **`--host-key` is refused when `ssh -G` shows a ProxyJump or ProxyCommand**, because `ssh-keyscan` would not follow it.
   - Forwarding, local commands and connection sharing are switched off on the command line.
4. **Root runs only a hash-checked copy of the signed installer, from a root-owned directory.**
   - Both remote commands are fixed `sh -c '<CONST>'` strings, so any login shell works.
   - One SSH connection streams the token line and the embedded installer over standard input into a 0700 directory with a fixed `mktemp` template. Its path must match an exact pattern.
   - A second connection runs a fixed `sudo sh -c` script, one `&&` chain, that:
     - checks the directory is real (not a symlink), owned by the SSH user, mode 0700, and that both files are regular files;
     - copies them by content into a root-owned 0700 directory;
     - removes only those two files and the directory (never `rm -rf`);
     - checks the installer's SHA-256 (built into the binary) before running it.
   - The embedded installer is the release's stamped `install.sh`. An unstamped development build refuses.
   - `install.sh --agent` only downloads and verifies the agent's signed release with `openssl`, then execs the verified binary's Go installer. That installer creates the user, the directories and the hardened unit (`RestrictAddressFamilies` including `AF_NETLINK`), writes `agent.env` with the **release base URL, recorded at install, root-owned, never set by the hub**, enrolls, deletes the token, starts the unit and waits for the agent's "connected to hub" log line.
5. **A separate signed agent manifest.**
   - `serverdock-agent-release.txt` and `.sig`, same keys, same ceremony, its own header and allowed names.
   - The main manifest's format stays byte-for-byte compatible with the previous release's parser, and a test checks that.
6. **Agents upgrade themselves to a version number, never to bytes from the hub.**
   - The enrolled op `agent_upgrade {version}` (capability `upgrade/1`) makes the agent fetch and verify the release from its recorded base URL with its embedded keys and floor. No downgrades.
   - On the hub it is `servers.upgrade_agent`: admin, **session-only** (the upgrade drops the session, and on an edge server its sites, for seconds).
     - It is refused with 409 while the per-server ops gate is busy.
     - Afterwards the server reads as busy ("upgrading") until a new session has synced or 6 minutes pass.
   - **ADR 0018's order:**
     1. write `upgrade.json` before anything is swapped;
     2. create `.prev` with `link()` (never a rename of the running binary);
     3. snapshot `proxy-state.json`;
     4. rename and fsync the directory;
     5. wait for in-flight handlers, then exit.
   - **Rollback runs from outside the new binary:**
     - `ExecStartPre=-<binary>.prev upgrade-guard` runs the old binary before each start. It acts only on a file whose `from` is its own version, and rolls back after three failed starts.
       - `Type=notify` and `TimeoutStartSec` turn a hang before ready into a failed start.
       - `RestartSec=2` with `StartLimitIntervalSec=60`/`StartLimitBurst=6` makes the rollback start happen before systemd's start limit stops the unit.
     - The new binary acts only on a file whose `to` is its own version. It marks the trial done once `hello` succeeds on an enrolled session. With no session in 5 minutes it hands the decision to the guard.
     - **When the verified floor is above the `.prev` version, a hub timeout does not roll back**; a crash still does.
     - Every rollback and every kept-despite-timeout is recorded and shown.

**Consequences.**
- A remote host runs nothing that ServerDock did not sign. The machine that runs the install needs Linux, the `serverdock` binary and OpenSSH. The SSH user must be root or able to use `sudo`.
- No SSH credential, host key list or install session is stored by the hub. Re-running is the repair path; it keeps the identity, the instance id and the base URL.
- Releases gain two binaries and one more signed manifest. The release check installs a worker and an edge agent on amd64 and arm64.
- Upgrades need the release URL (or a mirror recorded at install). An air-gapped server is upgraded with `upgrade --from DIR`.
- A hang after start-up is not rolled back automatically. A watchdog would be idle work. The page shows "not back after 5 minutes" and the guide gives the manual rollback.
- Hub first, then agents. Older agents keep working for the capabilities they list.
