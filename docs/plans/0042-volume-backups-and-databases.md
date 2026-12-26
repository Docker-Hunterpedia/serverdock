# Plan 0042 — Volume backups, backup targets on local disk and SFTP, MongoDB and ClickHouse, major-version upgrades, PgBouncer

**Status:** APPROVED after two review rounds (reviewer, security, systems; footprint in the first). The reviews of each diff are still to come, and B7 has a security review of its own. **Author:** AI (planner) · **Date:** 2026-12-23

**Builds on:** [plan 0008](0008-m6-compose-databases-backups.md), [plan 0038](0038-operator-tools.md) (restore tests, config files), [ADR 0015](../decisions/0015-backups.md), [ADR 0023](../decisions/0023-state-archives-off-site.md), [ADR 0030](../decisions/0030-remote-servers-run-their-own-apps.md). **Migration:** `0026_volumes_and_targets.sql`, one file for all tracks. 0023 to 0025 belong to plans 0039 to 0041. The files land in number order, 0026 in step 0a after the other three: a gap in the numbers panics at start (`store/migrate.go`).

## Goal

Three open Phase 2 lines of [`roadmap.md`](../roadmap.md).

| Track | Roadmap line |
|---|---|
| A | "backups to local disk / SFTP" |
| B | "Volume backups", on the panel's server and, with step B7, on enrolled servers |
| C | "MongoDB and ClickHouse" |
| D | "DB major-version upgrade", for Postgres, MySQL and Redis |
| E | "optional PgBouncer" |

The rule for all of them: **live data is never overwritten to find out whether a copy is good.** A copy goes into a new volume, is checked there, and only then takes the place of the old one, which is kept.

## Out of scope

| Left out | Reason |
|---|---|
| Incremental, deduplicated backups | They need a chunk index, a repository format, locks and a prune that reads the index: memory on a 1 GB server and a second format to keep safe. Every backup here is a full copy |
| Backups of directories (bind mounts) | The directory is the host's, and a restore could not go into a new volume first. The page lists them as "Not backed up" |
| KeyDB, Dragonfly, libSQL | Named in `features.md` line 160 beside MongoDB and ClickHouse. They stay open, as do the two rows above (line 72) |
| Pausing an app for a copy | Nearly the downtime of Stop with a weaker copy, and a paused container is the one state the boot resync cannot heal |
| One button for all volumes of a project | A loop with a warning; the copies would not be from one moment |
| One backup written to two targets | It doubles the transfer and gives one backup two states |
| Databases, upgrades and poolers on enrolled servers | See [Enrolled servers](#enrolled-servers) |
| Upgrading MongoDB or ClickHouse to another major version | MongoDB documents dump and restore only between the same major versions [24], so 7.0 → 8.0 that way would rest on our tests alone. For ClickHouse nothing newer is offered. The page says "ServerDock cannot upgrade this one yet" and links to the maker's own steps; `features.md` keeps this open |
| MongoDB replica sets and sharding, ClickHouse clusters | One server; a replica on the same disk protects nothing |
| `pg_upgrade` and other in-place upgrades | They change the old files or need both versions' programs in one image |
| Restoring into another service; point-in-time recovery | Not in these lines |

## Where each must-fix finding went

R = reviewer, S = security, Y = systems, F = footprint. Optional findings are named in their sections. The second round has its own table below.

| Finding | Section |
|---|---|
| R1, Y1 two servers on one volume | D, "Two servers never share a volume" |
| R2, Y2 queued deploys | B, "A queued deploy cannot undo a switch" |
| R3, Y3 Compose, schedules and the volume's name | B, "A volume's identity" |
| R4, Y14 comparison and losses | D, "What is compared", "Before the upgrade" |
| R5 enrolled servers | Enrolled servers; B7 |
| R6 readiness | C, "Readiness" |
| R7, S1, Y4 dumps and volume copies in one table | B, "Schedules and retention"; Data model |
| R8, Y15 backups around an upgrade | C, "Versions of a backup"; D, "The way back" |
| R9, Y8 what "verified" means | B, "What verified means" |
| R10, Y12 an outage every night and no backup | B, "Limits" |
| R11, Y10 migration | Data model; Step 0 |
| R12 tracks and files | "Files each track owns" |
| R13 tests | Tests |
| S2, Y9 editing a target, missing disk | A, "Several targets", "Local disk" |
| S3 old passwords | D, "Passwords in an old volume"; E |
| S4, S5, Y5 new volumes: recorded, new, never made by accident | B, "A volume's identity" |
| S6 port scanner | A, "SFTP"; Actions |
| S7 sparse files, full disk | B, "Limits" |
| S8 hostile SFTP server | A, "What a hostile SFTP server can do" |
| S9 a database without a password | C, "How they run" |
| S10 check for convert helpers | D, "The helpers" |
| S11 archive endpoint | B, "Rules for Docker's archive endpoint" |
| S12 two non-negotiable rules | Security notes |
| Y6 cron jobs and one-off commands | B, "Stop or keep running" |
| Y7 pause | Out of scope |
| Y11 time limit, new job kind | D, "What the deploy does"; Step 0 |
| Y13 undo when the new version is broken | D, "The way back" |
| F7 slim agent | "What ships in the slim agent" |
| F10, F11 memory | C, "Memory" |

Second round:

| Edit | Section |
|---|---|
| Security 1 every entry of a password | D, "Passwords in an old volume" |
| Security 2 hostile frames and sparse entries | B, "Reading a volume"; Step 0a |
| Security 3 reads and AI clients | Actions |
| Security 4 the two rule amendments | Security notes; C, "Dump, restore, restore test" |
| Systems 1, reviewer 1 who else may start a container | D, "Two servers never share a volume" |
| Systems 2 rollback after an undo | D, "Versions" |
| Systems 3 a shrunken copy | B, "What verified means" |
| Systems 4 going back to an older ServerDock | "Upgrading and rolling back ServerDock" |
| Systems 5, reviewer 2 and 3 MongoDB | C, "MongoDB and the kernel"; Out of scope |
| Systems 6 a restore that was cut off | B, "A volume's identity" |
| Reviewer 4 ClickHouse on small servers | C, "Memory", "How they run" |
| Reviewer 5 backups of unknown version | C, "Versions of a backup" |
| Reviewer 6 any limit pauses the schedule | B, "Limits" |
| Reviewer 7 files and order | "Files each track owns"; Step B5 |

## What the code decides already

1. **A rollback does not go back to an old volume.** `services.rollback` takes the mounts as they are now. So an upgrade needs its own way back, and rollback must refuse to cross it.
2. **Mounts, image and command are frozen when a deploy is queued** (`snapfreeze.go`). So a deploy queued before a switch would bring the old volume back; see the two guards below.
3. **Docker holds a container's lock while an archive is read from it** [1][2]. Reading from the app's own container would block its health checks and its stop. So the copy reads through a helper container.
4. **The stop-first deploy already has the way back** (`stopfirst.go`). An upgrade is therefore a deploy with one more stage, not a new state machine.
5. **Every op has its own yamux stream**, and `logs` already sends raw bytes over one (`hub/hub.go:637-679`). The 64 KiB and 4 MiB limits are for request and result lines only.
6. **`databases.create` works on an enrolled project today**, although its backups cannot work: `prepare` looks only at the local agent (`backup.go:815-832`). It is refused from now on.

## A. One target interface: S3, local disk, SFTP

### Interface

`internal/backup/stream` gets `Target`. The direct `stream.NewS3` clients (five in `backup.go`, one each in `target.go`, `offsite.go` and `agentops/backupops.go`) move behind it:

- `NewUpload(ctx, key)` → a writer with `Close` (the object exists only after it) and `Abort`
- `GetObject`, `DeleteObject`, `HeadObject` (exists, missing and "could not tell" stay three answers), `AbortIncomplete(key)`, `Close`

The SDBK format, encryption, read-back and retention sit above it and do not change. Every engine and every volume can use every target.

| | S3 | Local disk | SFTP |
|---|---|---|---|
| Encrypted and read back; retention; "gone" check; restore tests | yes | yes | yes |
| State archives | yes | **no**: they are on this disk already | yes |
| Unfinished upload | multipart, aborted | `.partial`, fsync, rename | `.partial`, fsync, rename |
| Size limit | 80 GB; above a 70 GB estimate 16 MiB parts, so 160 GB | free space | free space |

As built (track A): the form says "up to 160 GB per copy". The estimate of a database is its newest verified copy, and without one its raw size, asked for with one query at the start of the backup (PostgreSQL `pg_database_size`, MySQL `information_schema`, Redis `used_memory`); if that fails the size is unknown, which is logged, and the parts stay 8 MiB (80 GB). The part size is chosen before the upload, because some services need equal parts. A volume op passes its raw size to `stream.Expect` and shows `stream.SizeWarning` before the start. S3 is tested against the in-process fake only: no MinIO image could be fetched here.

### Several targets

- Up to 8 named targets; one is the default. Each database and volume schedule names one or follows the default. **State archives have their own choice**, so making a local target the default does not silently stop them.
- Each copy records its target. Restore, delete and the "gone" check use that one.
- **Once a copy refers to a target, its place cannot be edited**: kind, host, port, endpoint, bucket, folder, user name on SFTP. Only credentials can. A new place is a new target. Two targets with the same or nested places are refused.
- **`keep_secret` works only when kind, host, port, user and host key are unchanged.** Today every other field may change with it (`target.go:175-182`), which would send a stored password to a new host. The sealed secret also contains its kind, which is checked on opening.
- **`backups.target_remove`** is refused while something uses the target, and says how many copies become unreachable. The row stays as "removed" without its secret, so old copies still say where they are. No copy is deleted.
- **The existing S3 target becomes target 1.** Its secret has to be sealed again, which SQL cannot do. The first start does it in Go, in one transaction: make target 1, fill `target_id` of the existing copies, delete the old row. The old table stays empty and a later migration drops it.
  - Without the master key ServerDock still starts. The step is tried again at the next start, and the panel says "Backups wait for the master key".
  - The old `updated_at` is carried over as `place_since`. For copies older than that, "not found" means "could not tell", because the old settings could be changed in place.
- All readers of the old table move: `backup.go`, `target.go`, `auth/adminreset.go:122,324`, `deploy/autoupdate.go:63`, `cmd/serverdock/offsite.go:571`, `secretbox/registry.go:105`.

### Local disk

- **Default folder:** `DATA/backups/local`, 0700, files 0600. It works without any setup.
- **Another disk:** only below a directory given on the server with `--backup-root <dir>` (repeatable). The panel cannot name a free path. The bind-root rules judge it at start and before each use. **As built:** a root that fails them at start is left out until the next start, with a line in Needs attention, and ServerDock starts: a disk that is missing at boot must not take every site offline. Roots that contradict each other still refuse the start. A bind root and a backup root may not contain each other.
- The systemd unit has `ProtectSystem=strict`, so the directory also needs `ReadWritePaths=`. The guide gives the drop-in, and a failed test write says so.
- **Every file is opened through `os.Root`**, so no key and no symlink leaves the folder.
- **A disk that is not mounted:** the folder holds a marker with the target's random id. Without it **every** operation answers "could not tell": nothing is written, no copy is marked gone, nothing is pruned. "The folder is there but the marker is not. Is the disk mounted?"
- **Free space** is checked before the start (estimate plus `MinFreeBytes`) and every 64 MiB. The form says: "Needs room for one more copy than you keep", because an old copy goes only after the new one is verified.
- **The warning cannot be dismissed**: "This copy is on this server. If the server or its disk is lost, the copy is lost too." On another file system: "On another disk of this server. It survives a failed system disk, not a lost server."

### SFTP

- **Library:** `github.com/pkg/sftp` **v1.13.13 or later** on `golang.org/x/crypto/ssh`, in `internal/backup/targets`. It replaces the plan's own client.
- **Signing in:** ServerDock makes an ed25519 key, seals it, and shows the public half as `restrict,command="internal-sftp" ssh-ed25519 …`, so a stolen key gives no shell. Or a password, sealed, with at most one hidden keyboard-interactive prompt answered. Importing a private key is not offered.
- **The host key is pinned.** `backups.target_probe_host` reads the key and hangs up before any sign-in. It returns the key's type and SHA-256 fingerprint, or one fixed error; never a banner or the reason a port did not answer. The panel says to compare it with the one the provider publishes. A different key later stops everything: "The server's key changed. Nothing was sent."
- **Because it can reach any address the dialer allows, the probe has the rule of `target_set`**: fresh code, tokens denied. Host, port and `allow_private` go to the audit log, and it is rate-limited like `domains.check`.
- **Address rule:** the S3 dialer's. An address of this server itself (its own IPs, a Docker bridge) gets the local-copy warning and does not count as off-site.
- Without the `fsync` and `posix-rename` extensions it still works; the read-back is what makes a copy verified. There is no resume.
- **As built, after the track A reviews:** an SFTP folder gets the same marker as a local one, written at the target's first test or backup and required from then on. Saving the upload (fsync, rename) may take 15 minutes. Only modern SSH methods are offered. A transfer that moves less than 64 KB/s over 10 minutes of waiting for the target is ended. The database's lock is held until the upload and the read-back end, so a deploy, restore, restore test or the next backup of that database waits that long. The upload and the read-back are two ops with 6 hours each, so at most 12 hours: one limit for both would ask a user with 160 GB for 15 MB/s held in both directions, where two ask 7.5 MB/s, and only that database waits.
- **Retention counts per target:** `keep` applies to the copies at each target that is not removed; copies at a removed target count for nothing. A database moved to another target keeps up to `keep` copies at the old one.

### What a hostile SFTP server can do

The client runs in the process that also serves every app's traffic. The limits were checked in the source of pkg/sftp v1.13.13 and `x/crypto/ssh` [3][4]:

| Limit | How it is met |
|---|---|
| Packet at most 256 KiB, checked before memory is taken | in the library (`recvPacket`) |
| Never more data than asked for | in the library (bounds check, then `copy`) |
| Unknown request id ends the session | in the library |
| Channels and requests opened by the server are refused | `x/crypto/ssh`, no handler registered |
| Deadlines on dial, handshake and every request | **ours.** The library takes no context, and `ssh.ClientConfig.Timeout` covers only the TCP connect. A connection wrapper sets a deadline before every read and write (60 s without progress), and ending the job closes the connection |
| Only modern host keys | **ours.** `HostKeyAlgorithms` is set to the pinned key's type; for RSA only `rsa-sha2-256/512`. The library's default still has SHA-1; DSA is not supported |
| 16 requests of 32 KiB in flight | **ours.** The library's default is 64 |
| No crash on malformed answers | v1.13.10 could panic on a short packet. `go.mod` pins v1.13.13; our fuzz target drives the client with random server answers, and those short packets are in its seeds |

A4 repeats this check against the built code. If one limit does not hold, the step stops and the plan comes back.

## B. Volume backups

### A volume's identity

The user's name of a volume (`data`) never changes. **What changes at a switch is a second, hidden part.**

- `service_volumes.part` is empty for today's volumes, whose Docker name ends in `-data`. After a restore or upgrade it is eight random hex digits, and the Docker name ends in `-data.3f9a1c2e`. The dot is refused in every user and Compose name (`policy/mounts.go:21-33`), so nobody can choose such a name. The part replaces the old one and never stacks up.
- Schedules, Compose files, mounts and pages use `data`. They follow a switch by themselves. Applying the same Compose file after a restore changes nothing.
- **`spare_volumes`** lists every Docker volume of a service that is not mounted now: `filling`, `ready`, `kept`, `failed`, or `found` (see "Upgrading and rolling back ServerDock").
- The switch deploy's own frozen mounts carry the new part, so cron jobs, which read the live version's mounts, follow too.
- **A new volume** (restore, convert) is recorded as `filling` before Docker creates it. Docker must answer that the name did not exist, that it was created now, and that it is empty. A failed job removes only the volume it made. A `filling` row without a running job is cleaned up the same way: after a start, at the next sync of that server, and before each restore. So a lost connection does not block the next restore.
- **Everything else requires the volume to exist** with exactly our labels, and never creates it: switch, undo, convert's source, backup, and any ordinary deploy with a hidden part. `volume_ensure` gets `must_exist` for this. Today a missing volume is made again, empty, and the app starts on it.
- `volumes.switch` accepts only a spare volume recorded for the same service and volume, in state `ready`, `kept` or `found`.
- Deleting a service with its volumes lists and removes the spare ones too, by name.

### A queued deploy cannot undo a switch

1. **When queuing:** a deploy, redeploy, rollback, restart, build or automatic update is refused while a `data_deploy` of that service is queued or running, and the reverse. `dataDeployPending` sits beside `deletePending` in all five places (`internal/jobs/autoupdate.go:56`, `build.go:109`, `store.go:200,275,367`). At `store.go:200`, which every other job passes, it applies to restarts and restores only: a backup may wait for the lock, since it reads the live state when it runs. A push or an automatic update refused this way must stay visible: the service page says "A push at 14:02 was not deployed because the service's data was being switched" with a Deploy button. Step 0b checks what `webhooks.go` does with such an error today.
2. **When running,** under the service's lock: a snapshot whose volume parts differ from `service_volumes` is refused. "This deploy was made before the data was switched. Deploy again."

`services.set_volumes` is refused too while a `data_deploy` is pending. `part` joins the settings an approval is bound to (`changes/plan.go:41`), so a change request that was approved before a switch does not run after it.

### Reading a volume

- **A helper container that is never started**, with the volume at `/sd-volume-<random>`, read-only, `NoCopy`. Network none, restart no, its own check in `internal/policy`, as strict as `CheckRestoreTest`. No program runs in it.
- **Its image is an empty one that ServerDock imports locally**, so no foreign file system is involved. If step B1 shows that this does not work on the oldest Docker, the app's live image is used, and the helper is removed with its anonymous volumes.
- **One path for every server.** The agent reads the tar from Docker, checks and rewrites it, and sends it raw over the op's own stream in frames with a length; a zero frame and the normal result line end it. The control plane compresses, encrypts, uploads and reads back. **No target credential and no data key is ever in a volume op.** Nothing is written to the server's disk unless the target is there.
- **Limits on the stream, fixed in step 0:** a frame is at most 64 KiB, checked before memory is taken, on both sides. The panel refuses sparse entries. Limits count logical bytes as well as bytes received. The frame reader and the tar reader have fuzz targets. Otherwise a hostile server could claim a 4 GiB frame or an entry of exabytes and take the panel down.
- **Kept:** contents, owners by number, modes, times, symlinks, hard links. **Skipped and counted:** devices and sockets. **Not kept, said in the guide:** ACLs, most extended attributes; sparse files are written out in full.

**B1 result** (Docker 25.0.5 and 29.10.1): the empty image and the never-started helper work; the app's inspect, exec, stop and start are not delayed, but an inspect of the helper waits until its archive is read, so nothing inspects it meanwhile. A file that shrinks, or cannot be opened, while it is read cuts the archive off before its end mark; one that only grows is simply cut at its old size. With Stop a cut fails the copy. With Keep running the agent pads the file (or leaves it out when nothing of it came), reads the archive again and skips up to that name (Docker walks each directory in byte order), at most 20 readings and 5 in a row that get no further; the copy counts and names these files. A directory that cannot be read is left out without any sign (the size comparison below is what catches it). The root directory's owner and mode, setuid bits and links that point above the volume survive only when the archive is put at `/` with the names under `sd-volume-<random>/`: a put at the mount path loses the first two and refuses such a link (B4 uses the former). Sockets are not in Docker's archive. A sender that cannot complete the data writes the frame length `0xfffffffe` and then its result line.

### Rules for Docker's archive endpoint

ServerDock accepts Docker 25 and later, where three known flaws exist. Each rule closes one [5][6][7]:

- The agent sends **plain tar only**. A compressed archive can make Docker run a program from the image as root on the host (CVE-2026-41567, fixed in 29.5.1).
- It **never sends an archive to a running container** (CVE-2026-42306, fixed in 29.5.1; CVE-2026-135124, fixed in 29.10.1). ClickHouse's file goes in through the stdin of an exec.
- On restore the agent reads the tar and writes it again. It refuses absolute names, `..`, names and hard-link targets outside the root, and devices. Symlinks stay as they are.
- A code comment and a test pin these, so that nobody later "sends the gzip directly".

### Stop or keep running

The form preselects nothing:

| Choice | What it says |
|---|---|
| **Stop the app** | "The only choice that is always consistent. The app is down until the copy has been uploaded. Last time: 4 minutes." |
| **Keep it running** | "No downtime. Files that change during the copy may be missing or damaged in it. Fine for uploads and pictures, not for a database." |

- "Last time" comes from the last copy; before the first one it says that the time is not known.
- **Order for Stop:** open the upload, `Cron.Hold`, maintenance page, stop, copy, start, health check, page down. The read-back runs after the app is back.
- **Cron jobs and one-off commands** have their own containers on the same volume. A backup with Stop, a switch and a convert hold them. If one is running, the action is refused and names it; a scheduled backup waits up to 10 minutes, then fails with the name.
- **The agent stops and starts the app inside the op**, so the app also comes back when the control plane is gone:
  - The end of the stream, an error or a lost connection starts the app.
  - The helper's label names the container that is held. An agent that restarts finds it, starts the app and removes the helper. **It does not start the app while another running container mounts the volume or a convert helper of the service exists**; then the resync settles it. Otherwise a leftover helper could start the old container beside a newer one.
  - The resync covers this too: it starts a stopped live container.
- "Keep it running" is refused for the data volume of a database. A database gets the hint that its dump is usually the better backup.

### Limits

| | Stop | Keep running |
|---|---|---|
| Longest time | 30 min (1 to 360) | 6 h |
| Without progress | 60 s | 60 s |
| Raw size | 100 GB per volume, a constant | the same |
| Entries | 5 million | the same |

- **Progress is bytes accepted by the target's connection**, not finished parts: one 8 MiB part takes over a minute on a 1 Mbit/s line. The agent's own write limit is 6 minutes, above one part's limit (5 minutes), instead of the protocol's 10 s.
- The raw limit also stops an app that makes a huge sparse file to block everybody's backups.
- **Before a Stop:** if the last size and speed say that the copy cannot fit, it is refused before the app is touched.
- **After one failure by any limit in the table above the schedule pauses itself** and raises an alert that names the limit: "Paused: the last copy did not finish within 30 minutes. Choose a longer time, another target or Keep it running." So a volume that is too big, or an upload that stalls, costs one outage, not one every night.
- The free-space watch of the restore tests runs while a volume is filled.

### What verified means

The read-back decrypts the whole copy and reads the tar to its end mark (checked by us: Go's reader also accepts a stream without it). Size, SHA-256, entries and bytes must agree.

**That proves that the copy is stored as it was read, not that every file was read**: Docker logs a file it cannot read and goes on. So:

- The copy is compared with the **newest copy without a warning** of that volume. If entries or bytes fell by more than half, it gets a warning and an alert. **From then on no old copy is deleted until a person accepts the new size** (`volumes.accept_copy`) or a later copy is back at the old size. Compared with only the last copy, the second night would look normal and clean-up would remove the last full copy.
- A Stop copy says "Verified". A Keep-running copy never says that alone: "Stored correctly. Files that changed during the copy may be missing."
- Step B1 includes a directory that cannot be read.

### Schedules and retention

- `volumes.schedule_set` per volume: cron, time zone, copies to keep, mode, target, limits. It uses the one scheduler and its one timer. "One queued backup per service" becomes one per service and volume.
- **Volume copies have their own table**, `volume_backups`. Today's queries on `backups` filter by service only, so a shared table would let volume copies push out dumps and feed a tar to `pg_restore`.
- **Retention counts per service and volume**, across switches. The newest Stop copy is always kept, beside `keep`.
- A schedule whose volume is no longer attached fails and says so.
- One long job runs at a time on the installation (`LongKinds`), under the service's lock until the read-back is done, as for database backups today. Letting the lock go after the copy would need a second kind of lock key: `Store.Pick` holds back every job with the `lock_key` of a running one until that job ends. So it stays as it is; the queue shows what a job waits for, and a backup can be cancelled.

### Restore: new volume, check, then switch

1. **`volumes.restore`** `{service, backup}`. Checks that the copy belongs to this service and volume (in the action and again in the job), and free space. Fills a new volume, reads it back, and compares entries, bytes and a checksum over names, owners, modes and contents. The app keeps running on its own volume. **At most one restored, not yet switched volume per volume.**
2. **`volumes.switch`** `{service, volume, to}`, destructive. A stop-first deploy of the live image with the new part. `service_volumes` and `spare_volumes` change in the deploy's commit transaction, so a failed health check leaves everything as it was. For a database, a copy of another major version is refused (a `found` volume is the one exception), and passwords are handled as in D.
3. **The old volume is kept.** The way back is the same action the other way round; it says that changes since the switch stay in the other volume.

ServerDock never deletes a kept volume by itself. The page shows its size and age, "not enough free space" names them, and `volumes.remove_kept` (typed name) removes one.

### As built, after the track B reviews

- **A stop is waited for** before the app is started again: a start sent while Docker is still stopping answers "already running".
- **No progress (60 s)** counts what is read as well as what the target takes. A live copy that goes back over what it sent says so in the stream; the agent bounds its own read-back of a restored volume.
- **The disk** is checked by bytes plus one 4 KiB block per entry, and free inodes, before a restore and every 2 s while it fills (1 GiB and 100,000 inodes stay free).
- **Every switch** needs a volume that exists. `remove_kept` marks its row in the transaction that looks for a queued switch.
- **File names** of a volume go only to a signed-in administrator (`changed_files`, `changed_names`); the agent's errors hold none. `app_down` is a field of its own.
- **API tokens:** backups and volume copies that a token asked for have `kind` `token` and are kept and deleted only among themselves, so they never push out scheduled or manual ones. Without Stop, a token is refused while a copy of that volume is waiting or running (a database: while a token backup is), and for 10 minutes after it last asked, a failed one counted, so a CI job may back up before a deploy. A copy with Stop is one attempt per volume in 6 hours, a failed one included, because each stops the app. The look and the queuing are one step (a mutex), so calls sent at once queue one. A person is refused while a copy of the volume runs or a person's copy waits, never for a token's waiting one. A token's copy that hits a limit does not pause the schedule. The size warning compares with, and is read from, copies that no token asked for; while one is open only surplus token copies are deleted. Docker's own words during a volume copy or restore stay in the log. Database backups have neither a size warning nor a paused schedule. No migration: `backups.kind` is plain text since 0026.
- **`volumes.list` says what a screen cannot ask otherwise:** `volumes[].app_down` (from the newest copy that still carries it, cleared like the one on the copies) and `volumes[].last_restore` (`state` waiting, running, done or failed; `backup`, `queued_at`, `started_at`, `finished_at`, `reason`, `spare`), read from the restore's job row. A reason holds no name of a file: what Docker says during a restore stays in the log.
- **No resync hook for volume copies.** The main reason: `OnDone` resyncs the service after every job (`cmd/serverdock/server.go`), so an app that a failed or cut-off job left is settled when the job ends. Besides that, the agent deals with the helpers of cut-off copies itself (and tries a helper it could not remove again at the next container list), schedules are queued at start, `filling` rows are settled by the boot pass and the next restore, and a missed `Committed` is called again.
- **`remove_kept` never waits:** it is refused while a copy, restore or deploy of the app holds its lock.
- **A Stop copy that fell due while ServerDock was off** waits for its next time; a live one runs at start.
- **The size of a kept volume** is that of the newest copy read from it (`size_bytes`, `size_at`), absent when none was.

Measured on 4 cores (loaded), real Docker 29.10, the whole ServerDock process (the helper container is never started, so it uses nothing):

| Volume | | Time | ServerDock RSS, idle to peak | ServerDock CPU | dockerd CPU | App down |
|---|---|---|---|---|---|---|
| 2 GiB, 8 random files | copy | 39 s | 63 to 95 MB | 18 s | 4 s | 20 s |
| | restore | 21 s | 63 to 89 MB | 13 s | 8 s | none |
| 200,000 files of 2 bytes | copy | 46 s | 62 to 102 MB | 10 s | 23 s | 32 s |
| | restore | 52 s | 62 to 85 MB | 17 s | 38 s | none |

### As built, B7 (enrolled servers)

- The ops are `EnrolledOK`; `hub.go` and `session.go` needed no change.
- A container's mounted volumes are said by an enrolled agent only when the request asks (`InspectArgs.Volumes`), which the hub does only for an agent with `volume_stream/1`.
- The attach sync is the only full look at an enrolled server, so found volumes are recorded and failed restores are cleaned up there, with at most 32 found rows per service. A found volume's engine version is not read.
- A stop copy of an app of several containers also needs `instances/1`; every agent with `volume_stream/1` has it.
- From the systems review: a volume job on an enrolled server ends with a resync of its service (`OnDone`); a release of the app gives up at once when the server's session ends; the agent looks for a cut-off copy once at its start, before it dials; an agent's sign of life counts as 10 s at the floor's rate.
- The second look after a cut-off stop copy follows any stop copy of that server that failed in the last 10 minutes, whatever the reason.
- The slow-transfer limit counts from the first byte of the stream, over windows of 10 minutes.
- A link slower than one part per minute, above the floor, is covered only by a unit test with small numbers (`TestSlowServerAboveTheFloorFinishes`: windows of 200 ms and a floor of 4 KiB/s), not by a test on a real slow link.
- From the security review: at most 1 MiB after a copy's archive; an enrolled server has the stop grace plus 10 minutes to send the first byte of a copy, 10 minutes to take a restore's data, and 30 minutes plus the time at 1 MiB/s and 500 entries a second to say what it restored; its sync cleans only its own services' volumes.

## C. MongoDB and ClickHouse

### Images, licences, needs

| | MongoDB | ClickHouse |
|---|---|---|
| Image | `mongo:8.0.40` (about 321 MB to download on amd64) [8]; on some kernels `mongo:7.0`, see below | `clickhouse/clickhouse-server:26.8.73-alpine` (about 251 MB) [9] |
| Supported until | 8.0: 31 October 2029. 7.0: 31 August 2027 [10] | about August 2027, a long-term version [11][12] |
| Licence | SSPL v1, not approved as open source by the OSI. The form says: "Free for your own apps. Conditions apply only if you offer MongoDB itself to others as a service", with a link [25] | Apache-2.0 |
| CPU, amd64 | AVX [13] | x86-64-v3, so AVX2 [14]. A build for older CPUs exists, but **no image of it is published** [9] |
| CPU, arm64 | ARMv8.2-A or later; no Raspberry Pi 4 [13] | ARMv8.2-A with RCpc; no Raspberry Pi 4 [14] |
| Memory limit set | 768 MB, WiredTiger cache 256 MB (measured, step C1) | 1,024 MB, mark cache 256 MB (measured, step C1) |

- **The CPU is checked before anything is pulled**, from `/proc/cpuinfo`, on demand: `avx` for MongoDB; `avx2 bmi1 bmi2 f16c fma abm movbe` for ClickHouse; `atomics dcpop` (and `lrcpc`) on arm64.

### MongoDB and the kernel

MongoDB 8 does not run on Linux 6.19 to 7.0.13 [13]. Releases 8.0.0 to 8.0.20 crash about 60 seconds after the start there and can damage data, **after a health gate has passed**. From 8.0.21 on MongoDB exits at start instead. MongoDB 7.0 is not affected.

- **A managed MongoDB 8 must be 8.0.37 or later**, on every kernel. An older image is refused.
- **On 6.19 to 7.0.13, creating and restore-testing MongoDB 8 is refused** with the reason. The form offers **MongoDB 7.0** there and says: "Supported until 31 August 2027. ServerDock cannot upgrade it to 8 yet." C1 pins its exact tag.
- **Exception:** a release such as Ubuntu's `7.0.0-28-generic` (exactly 7.0.0 with a distribution suffix) does not show whether the fix is in. There the form warns, and MongoDB decides by itself: it exits at start and damages nothing.
- **An existing MongoDB 8 after a kernel update:** ServerDock does not block the start, MongoDB does. Needs attention then names the cause: "MongoDB 8 does not start on Linux 7.0.5. Install 7.0.14 or later, or start the previous kernel." While a MongoDB 8 exists, the Updates page warns before a server update or restart.
- The kernel is read from `/proc/sys/kernel/osrelease`, as `checks/host.go` does. `checks.ParseKernel` gives only two numbers today; it gets the third.

### Memory

A "2 GB" server reports about 1.9 GiB, so the thresholds are in MiB of `MemTotal`:

| | MongoDB | ClickHouse |
|---|---|---|
| Refused below | 1,400 MiB | 1,800 MiB |
| Warned below | 1,800 MiB | 3,600 MiB |

- **The sum counts too.** Creating one of the two is refused when the memory limits of all databases and poolers together would pass `MemTotal` minus 400 MiB. For the other engines it is a warning. A database without a limit is named, not guessed.
- **ClickHouse is offered from 2 GB, far below its maker's advice.** The page recommends 32 GB and calls "as low as 2 GB" possible with tuning and slow inserts [26]. The form says so: "ClickHouse recommends 32 GB. On this server it works for small data, and slowly."
- **1,024 MB as ClickHouse's limit** was proven by step C1 (see "Measured").
- On a 2 GB server the form also says: "Restore tests will probably not run here." A test needs the container's limit plus 512 MB free.
- **Database containers have no swap** (`spec.go:171`), and dump and restore tools run inside the same limit. So a backup could get its own database killed. Step C1 measures `memory.peak` during readiness, dump and restore, with more data than the cache holds, and idle CPU. Its figures replace the ones above **before** the form is built.

### Measured (step C1, 2026-12-24)

Real images on amd64, kernel 6.18, cgroup v1, no swap, the machine shared and at load 20 to 38: **memory is read from the container's cgroup, and no timing below means anything.** "Anonymous" is what the programs hold (`total_rss`); the cgroup's own peak always reaches the limit, because it counts the page cache. Data: 600,000 documents (600 MB) for MongoDB, loaded from a second container; 5 million rows (480 MB of text) and, at 512 MB, 10 million (950 MB) for ClickHouse.

| | MongoDB 8.0.40 | MongoDB 7.0.50 | ClickHouse 26.8.73 |
|---|---|---|---|
| Limit that passed insert, query, dump, restore | 768 MB | 768 MB | 1,024, 768 and 512 MB |
| Limit that failed | 512 MB: killed (out of memory) with mongosh beside the server | not tried | none |
| Anonymous after the first start | 87 MB (peak 267) | 69 MB (peak 236) | 85 MB |
| Anonymous, highest seen | 595 MB (restore) | 542 MB (restore) | 144 MB (sampled after each step) |
| Idle CPU | 0.5 % of one core | 0.3 % | 2.2 to 2.4 % of one core |

- **MongoDB gets 768 MB, not 512:** the dump and restore tools run inside the limit.
- **ClickHouse keeps 1,024 MB.** With the settings below it passed at 512 too, so 1,024 has room. A mark cache of 256 MB works.
- **The `app` user may run `BACKUP` and `RESTORE`.** A wrong password is refused over the native protocol and over HTTP, and the user `default` does not exist.
- **The MongoDB tools' password by `--config` from a process substitution works** and is not in any command line; a wrong one fails.
- **MongoDB 7.0 is pinned as `mongo:7.0.50`.**
- The extra disk of a ClickHouse backup is about the backup's own size: 540 MB for a store of 830 MB.
- The thresholds below stand: each new limit plus 400 MiB is under the "refused" figure.

### How they run

- **MongoDB:** `mongod --auth --wiredTigerCacheSizeGB 0.25`, user `app` from the image's variables, volume at `/data/db`. `--auth` is in our command because the image adds it only when both variables are set [16].
- **ClickHouse:** user and password from the image's variables, volume at `/var/lib/clickhouse`, HTTP 8123 and native 9000. Two config files (plan 0038 E) remove ports 9004, 9005 and 9009 and, for limits under 16 GB, set what the maker's page advises [26]: a smaller mark cache (the page names 500 MB as the low end, which is half of a 1,024 MB limit, so C1 measures it), `max_threads` 1, `max_block_size` 8192, `max_download_threads` 1, no parallel parsing or formatting, and `asynchronous_metric_log`, `metric_log`, `text_log` and `trace_log` off. `CLICKHOUSE_DB` is not set: with it the image starts a temporary server and puts the password on a command line [17]. The database is created by a statement after the server is ready.
- **All five engines: a deploy whose password variable is missing or empty is refused.** Today an admin token could clear it and the next deploy would serve the database openly. For ClickHouse the variable `CLICKHOUSE_SKIP_USER_SETUP` is refused too: with it the image opens the user `default` without a password.
- Both: pinned version, generated password, stop-first, no public port, no-new-privileges, as the other three.

### Readiness

Today a database passes its health gate when its container runs. From now on it must also answer, **only during a deploy, never at idle**, on the container's own network address: during a first start the images run a temporary server that answers only locally.

| Engine | Asks |
|---|---|
| Postgres | `pg_isready -h <address>` |
| MySQL | `mysqladmin ping -h <address>` |
| Redis | `redis-cli ping`; "needs a password" counts as an answer |
| MongoDB | a TCP connection from the agent until it is accepted, then **one** `mongosh` ping, because `mongosh` is a heavy process |
| ClickHouse | `/ping` over HTTP |

None needs a password. **The limit for databases is 10 minutes, also for existing ones** (the largest value a service can have). With today's 60 s a slow first MySQL start would be removed in the middle, and the next one would find a half-made directory.

### Dump, restore, restore test

| | MongoDB | ClickHouse |
|---|---|---|
| Dump | `mongodump --archive --db app` to stdout; indexes, options and views are in it [18] | `BACKUP DATABASE app TO File(…tar)` in its own `backups` folder, streamed out with `cat`, then deleted. Leftovers of a crashed run are deleted first |
| Restore | drop the database, `mongorestore --archive` from stdin | file in through the stdin of `dd of=<fixed path>` (an argument list, no shell), `DROP DATABASE app SYNC`, `RESTORE DATABASE app` |
| Extra disk | none | **about the size of the data**, checked before the start |
| One moment in time | **No.** The page says so and names a volume backup with Stop | per table |
| Restore test limit | 768 MB | the container's limit plus 256 MB (1,280 MB) |
| Not in it | other databases, users and roles | other databases, users, grants |

- **MySQL dumps get `--events`** (`backup.go:863`); without it scheduled events vanish on a restore.
- **Postgres: test, try and convert use one command**, the test's, with `--no-privileges` (`restoretest.go:353`). The target is an empty server without the extra roles, so a `GRANT` to one of them would fail a load that is whole. Grants are on the list of what does not come along. A live restore keeps today's command: there the roles exist and their grants are restored.
- **Passwords of the new engines are not in an argument list.** `clickhouse-client` reads its environment. The MongoDB tools read `--config`: a constant `bash` script writes it with the `printf` builtin into a process substitution, with the password quoted as JSON. `mongosh` reads `process.env`. (Redis already runs with `--requirepass`; this plan does not change it.)
- Both join retention, the backup before a restore, `pre_update`, `projects.clone` and the redaction list. A test fails when an engine is missing from any of these switches.

### Versions of a backup

- `databases.engine_version` (for example `17`) comes from the live deploy's image tag at the first start after 0026, and later only from the commit of a create, upgrade or undo. Each backup copies it. A custom image or a digest gives "unknown".
- **A restore from a newer major version is refused**, in the action and in the job. For Redis this prevents an outage: 7.4 cannot read a file of 8.8 (format 12 against 14) [19], and the restore replaces the file before the start.
- **Unknown versions.** Every backup from before 0026 has none.
  - If the database has a recorded upgrade and the backup is older than the first one, its version is known after all: it is that upgrade's `from_version`. The normal rule applies.
  - If no upgrade is recorded, the restore is allowed with a note: "The version of this backup is not known."
  - A backup of unknown version made **after** a recorded upgrade is refused. It should not exist, because an upgrade leaves a known version.

## D. Major-version upgrades

### Versions

| Engine | Offered | Note |
|---|---|---|
| Postgres | 17 → 18 (`18.7-alpine`) | From 18 the volume is mounted at `/var/lib/postgresql` [20]; the switch changes the mount path too |
| MySQL | 8.4 → 9.7 | One LTS to the next; dump and load is a listed way [27]. `mysql_native_password` is gone in 9 [21] |
| Redis | 7.4 → 8.8 (`8.8.6-alpine`) | Same user and folder. Redis 8 adds the AGPLv3 as a choice of licence |
| MongoDB, ClickHouse | nothing | Not part of `convert`, see Out of scope |

**A managed database never starts with an image of another major version on its present volume.** The check is made when a deploy is queued (`services.deploy`, automatic updates, `services.rollback`) and **again when it runs, under the service's lock**, beside the volume check in B. It compares the image with `databases.engine_version`. Only a deploy with `Snapshot.Switch` may differ. The second check catches a rollback after an undo: 9.7 was live once, but today's volume is 8.4's, and MySQL would convert it for good. The tag only refuses early. After the pull and before the running version stops, the version is read from the image's own configuration (`PG_MAJOR`, `MYSQL_VERSION`, `REDIS_VERSION`, `MONGO_VERSION`, and for ClickHouse the label `com.clickhouse.build.version`), so a floating tag or a digest cannot disguise it. Where the data's version is known and the image does not say its own, the deploy is refused, unless the image is the very one that runs now. Where the data's version is unknown (the database was already on a custom image), the deploy is allowed.

### Before the upgrade

1. **Check** (`databases.upgrade_check`, admin scope). Target answers; disk, memory and CPU suffice; the image is the template's own; **the stored password works**. It lists what **would not come along**, and each line must be acknowledged:
   - other databases, extra users and roles, grants
   - Postgres: `ALTER SYSTEM`, `ALTER DATABASE/ROLE … SET`; MySQL: `SET PERSIST`
   - views, routines and events whose definer is another user
2. **Try it** (`databases.upgrade_try`). A restore test of the newest backup with the new version's image. No downtime. The upgrade needs a passed try of that version within 7 days, or `skip_try`.
3. **Upgrade** (`databases.upgrade`), destructive: typed name, fresh code. "The database is down from the start to the end. The try took 6 minutes; the upgrade makes a new backup as well, so expect more."

### What the deploy does

`pull` → `check` → `maintenance` → `stop_old_first` → **`convert`** → `start` → `health` → `switch` → `commit` → `stop_old`

`convert`, with the live container stopped and its cron jobs held:

1. Start the **old** image on the **old** volume in a helper without network. Read the comparison values.
2. Dump it as a `pre_upgrade` backup, upload it, verify it. Stop the helper cleanly.
3. Start the **new** image on a **new, empty** volume, without network, **with the template's variables only** (user, password, database name; another one, such as `POSTGRES_HOST_AUTH_METHOD=trust`, would stay in the new volume). Load **from the verified copy**, with the command the try used.
4. Compare. Any difference fails the deploy. Stop the helper cleanly.

- Only one database runs at a time. No dump lies on this server's disk, unless the target is there. The free-space watch runs during the load.
- **`convert` runs outside the 10-minute limit** that `goLive` sets for everything before the switch (`rundeploy.go:480-508`), as the before-deploy command does. Its own limit is that of the job, 13 hours, like a restore's.
- **Commit** changes image, command, mount path, `engine_version` and the volume rows in one transaction, and queues a state backup, so that a restored ServerDock knows the new volume.
- The job kind is `data_deploy`, in `LongKinds`. These places name `deploy` today and learn it in step 0: `interrupted.go:79,187,213`, `runner.go:380,431`, `buildrun.go:440`, `autoupdate_record.go:32`. The supersede rule (`jobs/store.go:429`) stays as it is: a `data_deploy` neither replaces a waiting deploy nor is replaced by one, since each refuses the other.

### The helpers

- `policy.CheckConvert`, as strict as `CheckRestoreTest`: exact image id, command, environment and labels; network none, restart no, no-new-privileges, **log driver none** (a database log can quote rows), the database's own memory limit; exactly one mount, by exact name, whose labels the agent checked.
- Labels `serverdock.convert=<deploy>` and `serverdock.convert_service=<service>`. Neither is a service label, so nothing takes a helper for the live database.
- **The password helper** (see below) is one of them: it passes `CheckConvert` and carries both labels, also when `volumes.switch` or an undo uses it. MongoDB has only this one; it listens on 27018, because the image's temporary server uses 27017 on the same address [16].

### Two servers never share a volume

A database that is started on files another server has open can destroy them, and the kept volume is the only good copy.

Three guards, because containers are started from several places:

1. **The control plane.** In `startOld` and in `startStopped` (the boot resync), nothing starts until every convert helper of that service is confirmed gone. If Docker cannot confirm it, the service is not started and gets "Needs attention: could not stop the upgrade's helper". It is tried again at each resync. The same function runs before each convert step and before the new container starts.
2. **The flag `versions_kept`.** An interrupted `convert`, or a helper that is not confirmed gone, sets it. Restart and stop-first deploys refuse on it already. Today the boot pass sets it only when stage `start` had begun (`interrupted.go:96-102`); it learns `convert`. The resync clears it only after the helpers are confirmed gone. This closes the time between the opening of the job gate and the end of the resync.
3. **The agent.** `container_start`, `container_restart` (`agentops/handlers.go`) and the start of a held app refuse while a container with `serverdock.convert_service` of the same service exists.

So any failure, a cancel or a restart of ServerDock ends with the old container on its untouched volume. Tests kill ServerDock in each of the four steps, with a restart and a deploy waiting in the queue.

### What is compared

Things that change by themselves must not fail a healthy upgrade. MySQL's events are switched off in both helpers.

| Engine | Must be equal | Setting in the helpers |
|---|---|---|
| Postgres | table names, rows per table, the load without an error | none |
| MySQL | table names, rows per table, number of routines, triggers and events | `--event-scheduler=OFF` |
| Redis | the file's checksum; it loads. Key counts are only shown, since keys expire | none |

### Passwords in an old volume

Postgres, MySQL and MongoDB read their password variables only when the folder is empty. A kept or restored volume therefore brings its old password back, perhaps one that was changed because it leaked.

**Before such a volume goes on the network, the helper sets the password of `app` (and MySQL's root) to today's variable**: over the local socket (Postgres), with an init file (MySQL), or without `--auth` (MongoDB). Redis and ClickHouse take the variable at every start.

- **Every host entry of `app` and `root` is reset.** The MySQL image creates `root@localhost` and `root@'%'`; resetting only the first would leave the old password valid on the project network.
- Values travel in the exec environment or on stdin and are quoted as SQL literals. MySQL's init file never lies in the volume.
- **The new password is tried over TCP before the switch**, inside the helper. If anything fails, the switch stops and says which password is valid.
- **Where a password is really checked** (tried with postgres 17.6-alpine, mysql 8.4.6, mongo 8.0.40 and redis 7.4.5-alpine). The postgres image trusts its socket and loopback, so any password passes there. `db_check` signs in to the container's own address on its network, never to the socket or loopback. The password helper has no network: its Postgres starts with a `hba_file` of its own (`local all all trust`, `host all all all scram-sha-256`), written in the container and never in the volume. MySQL checks on 127.0.0.1, MongoDB refuses a wrong password even without `--auth`, and `redis-cli` exits 0 when it is refused, so only `PONG` counts. MariaDB is not an engine of ServerDock. Conditions of tracks B, D and E: each op has a test against the real image that a wrong password fails, and a track that adds an engine (ClickHouse, B) proves the same for it.
- **Other users in the old volume keep their old passwords.** Undo and switch say so before they start.

The variables page says for those three: "Changing this does not change the password inside the database."

### The way back

- **The old volume is kept** until a person removes it. Its image is kept too (`keepset.go`).
- **`databases.upgrade_undo`** (destructive) deploys the old image on the old volume. It makes **no** backup first: that would need the new version to run, which may be the reason for the undo. The new volume is kept and holds everything: "Everything written since the upgrade on 3 January is in the kept volume of version 18, not in this one." The same action goes forward again.
- **`pre_upgrade` backups** do not count in `keep`. The newest one of each database stays until its kept old volume is removed; then ordinary clean-up takes it.
- `services.rollback` refuses every deploy whose major version is not that of the present volume, and points to Upgrade or Undo.

## E. PgBouncer

- **`databases.pooler_set`** `{service, mode, max_clients, pool_size}` (Postgres only) makes a service `<db>-pool` in the same project. **`databases.pooler_remove`** deletes it. Off until asked for.
- **Image:** `edoburu/pgbouncer:v1.26.2-p0`, about 10 MB, amd64 and arm64 [22], pinned by the digest of its index: `sha256:001ba8507c02529935f25116d7ca678b95a1112c7b1d8b682f6d986b8c76f28c`. It is a community image; **its fixes reach users with a ServerDock release**, and the page offers "Update pooler" then. Image, command and files change only through `pooler_set`.
- **Configuration** is two config files, `pgbouncer.ini` and the secret `userlist.txt`. The latter holds the SCRAM secret copied from Postgres, not the password; PgBouncer accepts that when both sides use the same secret and the entry names no user [23]. The op `db_scram_secret` reads it, and `%v` hides its result. Exactly one database is listed, never `*`. No console users.
- **Defaults and caps:** mode `transaction`, 200 clients (10 to 2,000), 10 connections to Postgres (1 to 50, at most a third of its `max_connections`), memory limit 64 MB.
- **What the form says about `transaction`:** `LISTEN`, session `SET`, session advisory locks and temporary tables do not work through it; prepared statements do [23]. Use `session` or the direct address for them, and the direct address for migrations.
- **How apps get it:** the page shows both strings, "Direct" and "Pooled"; only the host differs. ServerDock never rewrites an app's variables. It lists the services that hold the direct address.
- **A new password:** the page says "The pooler still has the old password". **Update pooler first signs in to Postgres with the new password.** If that fails: "The database does not accept this password yet. Changing the variable does not change it inside the database."
- After an upgrade or a switch the pooler is updated in the same way, because the SCRAM secret is new. Clones copy it with the new password. Deleting the database lists the pooler and deletes it first.
- **Measured (E1, PgBouncer 1.26.2, cgroup v1, one busy development machine).** Limit 64 MB. Idle after a load: 10 to 13 MB charged to the cgroup, of it 7.9 MB resident; under 0.1% of one core (43 to 53 ms of CPU in 60 s). Peak with 40 pgbench clients on 3 connections: 12 to 15 MB. At the caps (1,980 clients, 50 connections): 19 MB, peak 20 MB, no failed transaction, never near the limit.
- **As built.** `databases.pooler_get` (admin scope, read) is what the card reads. An upgrade or a switch does not update the pooler by itself: the card then says the pooler has the old password, and "Update pooler" fixes it. The generic service actions are not refused on a pooler service; `pooler_get` reports files or an image that differ, and "Update pooler" writes them again. A clone's pooler has no secret until its database is deployed and "Update pooler" is pressed.

- After review of E.
  - A pool takes at most a third of `max_connections` (not half). The pooler deploys `blue_green`, so during an update two of them run for a moment; with a third each, the database still has a third for direct users. `stop_first` was not chosen: it would cut the applications off at every update.
  - The database's delete removes its pooler inside the same job. A job never waits for another job while it holds a worker. It takes the pooler's lock while it holds the database's: the only allowed pair of service locks, in that order (`ServiceLocks.LockAfter`). Running work of the pooler is cancelled through the scheduler.
  - Only the Connection pooler card changes what a pooler runs. One guard (`internal/databases/pooler_guard.go`) lists what a pooler accepts: deploy without an image, redeploy, rollback, restart, delete, resources, version clean-up, turning automatic updates off, commands, and a promote of exactly the pinned image. Every other service action is refused, a new one too until somebody decides. Public ports are refused: the port is the HTTP proxy's, with no TLS or address protection for Postgres. "Update pooler" turns `no-new-privileges` on again.
  - `password_state` is read from the files of the live deploy. After a password change inside the database, the old password still signs in through the pooler until "Update pooler" has replaced it: the card must say so.
  - `pooled_holders` (in `pooler_get` and `pooler_remove`) names the services whose variables hold the pooled address. Each `pooler_get` asks the database: the screen does not poll it.
  - A database named `pgbouncer` gets no pooler (PgBouncer reserves the name).
  - No read-only root: ServerDock copies the config files into the container, which Docker refuses on a read-only root, and the image's start script writes there. No `CapDrop: ALL`: the image runs as uid 70 and the pooler has `no-new-privileges`, so its process has no effective capability and can gain none (checked on a real container); dropping the bounding set too would need a new field in the agent's create policy for no gain.

## Enrolled servers

| | Panel's server | Enrolled server |
|---|---|---|
| Volume backups, restores and switches | B1 to B6 | **B7, the last step** |
| Databases, upgrades, pooler | yes | refused with the reason; `databases.create` too |
| Local and SFTP targets | yes | the panel's server sends; the enrolled server never learns the target |

**Why this is possible:** target credentials would open every backup in the target, so they never go to an enrolled server, which ADR 0030 treats as possibly hostile. The data key is new for each backup and stays in the panel too. The agent sends the raw tar of one volume over its own connection, and gets only that service's data back.

**B7 adds:**

- The capability `volume_stream/1`; the two ops become allowed for enrolled servers and the pinned allowlist test changes with a reason. An old agent gets "Update the agent first".
- A lost connection fails the backup; the agent starts the app by itself. The backup never says more than what was read back from the target.
- An amendment of ADR 0030, decision 3, and a security review of its own. A hostile server can send a wrong copy of its own volume; it is stored as such, parsed only to count, and can never reach another server's data.
- **A lowest average speed:** 64 KiB/s over 10 minutes. A server that only trickles would otherwise hold the one long slot for 6 hours.
- **Cost, said on the page:** the data passes through the panel's server once in, once out and once back for the check. One stream has 256 KiB on the way at most, so a server 100 ms away reaches about 20 Mbit/s. The Stop choice says so for such servers.

Until B7 is merged, the pages and Needs attention say **"Not backed up"** for volumes there. Later, moving an app between servers can reuse the stream.

## What ships in the slim agent

- **Only `agentops/volumecopy.go`**, which B7 needs, and the few lines of the agent's guard in `handlers.go`.
- `internal/localops` (`db_ready`, `db_set_password`, `db_scram_secret`, `convert_start`, `convert_dump`, `convert_load`, `convert_end`, `db_check`) and `internal/backup/targets` (local, SFTP) are registered by the server alone through `agent.Config.Ops`. The database backup ops open their target through an injected function that the slim agent does not have.
- `TestSlimAgentDeps` refuses `internal/localops`, `internal/backup/targets`, `github.com/pkg/sftp` and `golang.org/x/crypto/ssh`.

## Data model

The whole file. The engine, kind and mode lists are checked in Go from now on, because this is the third rebuild that only makes a list longer. States stay checked in SQL: the boot rules depend on them. The version before the last edits ran cleanly after 0001 to 0025, on an empty and on a filled database: rows and ids were unchanged. Since then `max_raw_gb` left `volume_schedules` and the state `found` joined `spare_volumes`; step 0a runs this form again.

```sql
-- 0026: backup targets, volume backups, versions of databases and poolers
-- (docs/plans/0042). Never edited once merged: later changes get the next number.
--
-- Engine, kind and mode lists are checked in Go from here on.
-- Filled in Go at the first start, not here:
--   * backup_targets row 1 from backup_target, and target_id of existing backups
--     (the secret has to be sealed again, which needs the master key);
--   * databases.engine_version from the live deploy's image tag.

-- Where copies go. A removed target keeps its row without the secret, so target_id
-- never points at nothing.
CREATE TABLE backup_targets (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	name           TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 64),
	kind           TEXT NOT NULL,                  -- s3 | local | sftp
	is_default     INTEGER NOT NULL DEFAULT 0 CHECK (is_default IN (0, 1)),
	state_archives INTEGER NOT NULL DEFAULT 0 CHECK (state_archives IN (0, 1)),
	settings_json  TEXT NOT NULL CHECK (json_valid(settings_json)),  -- the place and the user, never a secret
	secret         BLOB,                           -- secretbox, AAD "backup_targets/<id>/secret"; the kind is inside
	host_key       TEXT,                           -- sftp: the pinned key, "<type> <base64>"
	marker         TEXT NOT NULL,                  -- local: the random id in the folder
	place_since    TEXT NOT NULL,                  -- older copies may be at another place: "missing" then means "could not tell"
	removed_at     TEXT,
	created_at     TEXT NOT NULL,
	updated_at     TEXT NOT NULL,
	CHECK (removed_at IS NULL OR (secret IS NULL AND is_default = 0 AND state_archives = 0))
) STRICT;
CREATE UNIQUE INDEX backup_targets_default ON backup_targets(is_default) WHERE is_default = 1;
CREATE UNIQUE INDEX backup_targets_state ON backup_targets(state_archives) WHERE state_archives = 1;
CREATE UNIQUE INDEX backup_targets_name ON backup_targets(name) WHERE removed_at IS NULL;

-- The hidden part of a volume's Docker name: '' = "...-<name>", else "...-<name>.<part>".
ALTER TABLE service_volumes ADD COLUMN part TEXT NOT NULL DEFAULT ''
	CHECK (part = '' OR (kind = 'volume' AND length(part) = 8));

-- The backups rebuild: every column with its id; no engine or kind list; two new columns.
CREATE TABLE backups_new (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id     INTEGER REFERENCES services(id) ON DELETE SET NULL,  -- kept as history when the database is deleted
	service_ref    TEXT NOT NULL,
	engine         TEXT NOT NULL,
	kind           TEXT NOT NULL,                  -- scheduled | manual | pre_restore | pre_update | pre_upgrade
	state          TEXT NOT NULL CHECK (state IN ('running', 'verified', 'failed', 'deleted')),
	object_key     TEXT NOT NULL UNIQUE,
	dump_bytes     INTEGER,
	dump_sha256    TEXT,
	raw_bytes      INTEGER,
	stored_bytes   INTEGER,
	error          TEXT,
	job_id         INTEGER REFERENCES jobs(id) ON DELETE SET NULL,
	started_at     TEXT NOT NULL,
	finished_at    TEXT,
	missing_at     TEXT,
	target_id      INTEGER REFERENCES backup_targets(id),
	engine_version TEXT                            -- "17", "8.4"; NULL = unknown
) STRICT;
INSERT INTO backups_new (id, service_id, service_ref, engine, kind, state, object_key, dump_bytes, dump_sha256, raw_bytes, stored_bytes, error, job_id, started_at, finished_at, missing_at)
SELECT id, service_id, service_ref, engine, kind, state, object_key, dump_bytes, dump_sha256, raw_bytes, stored_bytes, error, job_id, started_at, finished_at, missing_at FROM backups;
-- The counter comes along, so that a new backup never gets an old one's id (as in 0015).
DELETE FROM sqlite_sequence WHERE name = 'backups_new';
INSERT INTO sqlite_sequence (name, seq) SELECT 'backups_new', seq FROM sqlite_sequence WHERE name = 'backups';
DROP TABLE backups;
ALTER TABLE backups_new RENAME TO backups;
CREATE INDEX backups_service ON backups(service_id, id);

-- The databases rebuild: every column; no engine list; two new columns.
CREATE TABLE databases_new (
	service_id        INTEGER PRIMARY KEY REFERENCES services(id) ON DELETE CASCADE,
	engine            TEXT NOT NULL,
	db_name           TEXT NOT NULL,               -- empty for redis
	db_user           TEXT NOT NULL,               -- empty for redis
	schedule_cron     TEXT,
	schedule_tz       TEXT NOT NULL DEFAULT 'UTC',
	keep              INTEGER NOT NULL DEFAULT 7 CHECK (keep BETWEEN 1 AND 90),
	created_at        TEXT NOT NULL,
	restore_test_days INTEGER NOT NULL DEFAULT 0 CHECK (restore_test_days BETWEEN 0 AND 90),
	engine_version    TEXT,                        -- of the live deploy; NULL = unknown
	target_id         INTEGER REFERENCES backup_targets(id)  -- NULL = the default target
) STRICT;
INSERT INTO databases_new (service_id, engine, db_name, db_user, schedule_cron, schedule_tz, keep, created_at, restore_test_days)
SELECT service_id, engine, db_name, db_user, schedule_cron, schedule_tz, keep, created_at, restore_test_days FROM databases;
DROP TABLE databases;
ALTER TABLE databases_new RENAME TO databases;

-- A try of an upgrade is a restore test with another version. NULL = the live version.
ALTER TABLE restore_tests ADD COLUMN engine_version TEXT;

CREATE TABLE volume_schedules (
	service_id    INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	volume        TEXT NOT NULL,                   -- the user's name; follows a switch by itself
	schedule_cron TEXT,                            -- NULL = by hand only
	schedule_tz   TEXT NOT NULL DEFAULT 'UTC',
	keep          INTEGER NOT NULL DEFAULT 7 CHECK (keep BETWEEN 1 AND 90),
	mode          TEXT NOT NULL,                   -- stop | live
	max_hold_min  INTEGER NOT NULL DEFAULT 30 CHECK (max_hold_min BETWEEN 1 AND 360),
	target_id     INTEGER REFERENCES backup_targets(id),  -- NULL = the default target
	paused_reason TEXT,                            -- set after a failure by any limit; saving clears it
	created_at    TEXT NOT NULL,
	PRIMARY KEY (service_id, volume)
) STRICT;

-- Copies of volumes. Not in backups: every query there means database dumps.
CREATE TABLE volume_backups (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id     INTEGER REFERENCES services(id) ON DELETE SET NULL,
	service_ref    TEXT NOT NULL,
	volume         TEXT NOT NULL,
	part           TEXT NOT NULL DEFAULT '',       -- which Docker volume was read
	engine         TEXT,                           -- the data volume of a database, else NULL
	engine_version TEXT,
	kind           TEXT NOT NULL,                  -- scheduled | manual
	mode           TEXT NOT NULL,                  -- stop | live
	state          TEXT NOT NULL CHECK (state IN ('running', 'verified', 'failed', 'deleted')),
	warning        TEXT,                           -- much smaller than the newest copy without one; no clean-up until a person accepts it (then NULL)
	target_id      INTEGER REFERENCES backup_targets(id),
	object_key     TEXT NOT NULL UNIQUE,
	dump_bytes     INTEGER,
	dump_sha256    TEXT,
	raw_bytes      INTEGER,
	stored_bytes   INTEGER,
	entries        INTEGER,
	skipped        INTEGER,                        -- devices and sockets left out
	tree_sha256    TEXT,                           -- names, owners, modes, times, links and contents, in any order
	hold_ms        INTEGER,                        -- how long the app was down
	copy_ms        INTEGER,
	error          TEXT,
	job_id         INTEGER REFERENCES jobs(id) ON DELETE SET NULL,
	started_at     TEXT NOT NULL,
	finished_at    TEXT,
	missing_at     TEXT
) STRICT;
CREATE INDEX volume_backups_series ON volume_backups(service_id, volume, id);

-- Every Docker volume of a service that is not mounted now. The row is written before
-- Docker creates the volume, so that nothing is ever left without a record.
CREATE TABLE spare_volumes (
	id               INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id       INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	volume           TEXT NOT NULL,
	part             TEXT NOT NULL,                -- '' = the first volume of that name
	state            TEXT NOT NULL CHECK (state IN ('filling', 'ready', 'kept', 'failed', 'found')),  -- found: Docker had it, no row did
	reason           TEXT NOT NULL,                -- restore | upgrade | undo | found
	target           TEXT NOT NULL,                -- its mount path in the container
	volume_backup_id INTEGER REFERENCES volume_backups(id) ON DELETE SET NULL,
	engine_version   TEXT,
	raw_bytes        INTEGER,
	error            TEXT,
	job_id           INTEGER REFERENCES jobs(id) ON DELETE SET NULL,
	created_at       TEXT NOT NULL,
	since            TEXT NOT NULL,                -- of the present state
	UNIQUE (service_id, volume, part)
) STRICT;
CREATE UNIQUE INDEX spare_volumes_one_restore ON spare_volumes(service_id, volume)
	WHERE state IN ('filling', 'ready') AND reason = 'restore';

-- What each switch, upgrade and undo changed; an undo reads its way back here.
CREATE TABLE volume_switches (
	id                INTEGER PRIMARY KEY AUTOINCREMENT,
	service_id        INTEGER NOT NULL REFERENCES services(id) ON DELETE CASCADE,
	volume            TEXT NOT NULL,
	reason            TEXT NOT NULL,               -- restore | upgrade | undo
	from_part         TEXT NOT NULL,
	to_part           TEXT NOT NULL,
	from_target       TEXT NOT NULL,
	to_target         TEXT NOT NULL,
	from_image        TEXT NOT NULL,
	to_image          TEXT NOT NULL,
	from_command_json TEXT CHECK (from_command_json IS NULL OR json_valid(from_command_json)),
	to_command_json   TEXT CHECK (to_command_json IS NULL OR json_valid(to_command_json)),
	from_version      TEXT,
	to_version        TEXT,
	deploy_id         INTEGER REFERENCES deploys(id) ON DELETE SET NULL,
	backup_id         INTEGER REFERENCES backups(id) ON DELETE SET NULL,  -- the pre_upgrade dump
	created_at        TEXT NOT NULL
) STRICT;
CREATE INDEX volume_switches_service ON volume_switches(service_id, id);

CREATE TABLE db_poolers (
	service_id  INTEGER PRIMARY KEY REFERENCES services(id) ON DELETE CASCADE,       -- the pooler
	database_id INTEGER NOT NULL UNIQUE REFERENCES databases(service_id) ON DELETE CASCADE,
	mode        TEXT NOT NULL,                     -- transaction | session
	max_clients INTEGER NOT NULL CHECK (max_clients BETWEEN 10 AND 2000),
	pool_size   INTEGER NOT NULL CHECK (pool_size BETWEEN 1 AND 50),
	created_at  TEXT NOT NULL
) STRICT;
```

- **Plan 0039's copy test** must learn the new columns and tables: `service_volumes.part` is reset, `databases.engine_version` copied, `databases.target_id` reset, `volume_schedules` noted ("backups are off in a copy"), `db_poolers` copied by track E, the other three belong to the original's data.
- `backup_targets.secret` is added to `secretbox.AppColumns()`. `admin reset --forget-app-secrets` sets it to NULL; the target then says "Enter the credentials again".

## Actions

**Reads.** Every read action with read scope becomes a tool for AI clients by itself (`mcp.go:114-116`), so the scope is a decision, and the policy test pins it:

- `backups.targets` and `databases.upgrade_check`: **admin scope**. The first shows addresses; the second signs in to the live database and lists its users.
- `volumes.list` and `volumes.backups`: **read scope**, without addresses and without raw error text.

| Action | Rule |
|---|---|
| `backups.target_set`, `target_default`, `target_probe_host` | admin, fresh code, no tokens |
| `backups.target_test` | admin; only a saved target |
| `volumes.schedule_set` | admin, fresh code: it can take an app down |
| `volumes.backup` | admin; a token only if the volume has a schedule, only in its mode; with Stop one attempt per volume in 6 hours, without it one at a time and 10 minutes apart |
| `volumes.restore`, `databases.upgrade_try` | admin |
| `volumes.accept_copy`, `volumes.keep_current` | admin, session only: the first lets clean-up delete older copies again, the second decides which data an app uses |
| `volumes.switch`, `volumes.remove_kept`, `backups.target_remove`, `databases.upgrade`, `databases.upgrade_undo`, `databases.pooler_remove` | destructive: typed name, fresh code, never a token |
| `databases.pooler_set` | admin, fresh code |

None of these is offered to members (`member.go`), to an MCP client or as a change request. The scheduled backup with Stop, its clean-up, and an agent starting a held app are added to "Unattended destructive actions" in `security.md`.

**New ops:** `volume_out` and `volume_in` (streams; from B7 also for enrolled servers), and the eight of `internal/localops`, which are local only; one of them, `db_check`, signs in to the live database for the upgrade check and "Update pooler". Each accepts only containers with its own label or of the named service. `volume_ensure` gets `must_exist` and `must_be_new`, sent only when true, so an older agent is asked nothing it does not know.

## Screens

- **Settings › Backups › Storage:** the targets, a form per kind, the fingerprint step, the warnings, which one takes the state archives. After a database is moved to another target, the page shows what `backups.target_use` answers in `left`: how many copies stay, and where. They can be restored; nothing removes them by itself, and there is no delete action for them yet.
- **Service › Settings › Storage:** per volume its size (asked on demand), schedule, copies, restore, switch and kept volumes. Bind mounts, and volumes on enrolled servers before B7, say "Not backed up".
- **New database:** the two engines with licence, memory and CPU lines. An engine that cannot run here is shown with the reason, not hidden.
- **Database page:** an Upgrade card (check, try, upgrade, undo) and a Connection pooler card.
- **Deploy page:** the `convert` stage with its four steps. **Delete dialog:** names the kept volumes and the pooler.

## Footprint budget

- **Idle RAM and CPU of ServerDock: no change.** No timer, poller, idle goroutine or cache. An SFTP connection lives as long as its job.
- **While a backup runs (est.):** about 10 MiB as today, for SFTP and the local target about the same; with 16 MiB parts about 8 to 16 MiB more, only above 70 GB. Measured in step 6, together with gzip's CPU on one core, since that sets the outage of a Stop.
- **Containers** exist only when a person creates a database or a pooler. Helpers live as long as their job.

| | Base, measured | This plan, estimate | Ceiling proposed by the footprint review |
|---|---|---|---|
| Release binary, gzip | 21,719,178 B | +305 KB | 24.0 MB |
| Slim agent, gzip | 4,008,947 B | +25 KB | 4.25 MB |
| Panel JS, gzip | 367.4 KB | +17 KB, all in lazy route chunks | 500 KB (unchanged) |
| First load | 43.7 KB | 0 | 50 KB |

- **Why the binary grows:** `pkg/sftp` and the SSH client 150 KB, volume copies and switches 60, upgrade 35, two engines 35, targets and pooler 25.
- **JS:** volumes 5.5 KB, targets 5, upgrade 3.5, pooler 2, engines 1.
- The maintainer approved raising the size ceilings for Phase 2 (relayed by the coordinator). The idle budgets are unchanged. Measured figures replace the estimates in step 6.

## Security notes

- **Two non-negotiable rules of `security.md` get one exception each.** The new ADR carries these conditions word for word:
  - Rule 4, "No stored SSH keys":
    - The key is made by ServerDock, one per target, and never imported, shown or reused.
    - A stored SFTP password is covered by the same exception.
    - Both are sealed, and deleted when the target is removed.
    - Only `internal/backup/targets` may use them, only for the `sftp` subsystem, only to a pinned host key.
    - An import test enforces this, and ADR 0003 is amended too.
    - (Our note: "never shown" is about the private key. The public half is shown, so that a person can paste it at the storage.)
  - Rule 1, "No shell strings", for the script of the MongoDB tools:
    - It is one Go constant with nothing inserted. The database name goes in as a positional argument, and Go quotes the password as JSON in the environment.
    - A test pins the exact text and that nothing else runs a shell.
- **New secrets at rest:** SFTP keys and passwords in `backup_targets.secret`; the pooler's SCRAM secret in `service_file_versions`. All are in `AppColumns()`. The pooler's secret is also on the redaction list.
- **New outbound protocol:** SSH, under the S3 address rule, to a pinned key. Text from the server is cleaned and cut before it is shown.
- **New host paths:** only `--backup-root`, set on the server. A local copy is encrypted, but its key is on the same server: it protects against a copied file, not against root.
- **Data from a target is not trusted until it is authenticated.** Every chunk is AES-GCM, and a failed restore only ever touched a new volume. A restored volume can hold setuid files and foreign owners, as the original did; the guide says so.
- **Data from an enrolled server** (B7) is parsed by the control plane only as tar, with caps on names, entries and bytes.
- **A person with the panel can read a volume by restoring it.** They could already read it through the app; the audit log records each restore.
- Engine output and errors can quote rows. They are thrown away; counts and ServerDock's own words are kept.

## Upgrading and rolling back ServerDock

- `0026` runs at the first start, after the usual backup. Schedules and the S3 target keep working without a visit to the panel. Existing databases keep their image; their next deploy gets the readiness check.
- An older binary refuses the newer schema. Going back means putting the pre-migration backup back, and then the records name the old volumes. **The release notes say: going back below this version after a volume switch or a database upgrade is not supported.** An undo before it is no way out either: it leaves everything written since the switch in the kept volume.
- **After a restore of ServerDock's state from an older archive,** the live data can be in a volume the records do not know. The resync looks for volumes with our labels but without a row, **before** it removes any container, and records them as `found`, with the mount path and image version of the container that used them.
  - **What the records say is not trusted then.** A volume mounted by a container of a deploy the records do not know becomes `found` whatever row it had; `serverdock state restore` turns every `filling`, `ready` and `failed` row into `found`; and after it ServerDock removes no spare volume by itself.
  - **While a `found` volume exists for a name, ordinary deploys of that service are refused**: "ServerDock found newer data of this app that its records do not know. Choose which to use." Otherwise the next deploy would silently start on the old data.
  - The person chooses `volumes.switch` to it, or `volumes.keep_current`, which makes it an ordinary kept volume. For a database whose found volume is of another offered version, the switch also takes that version's image, as an undo does.
  - Nothing found is ever deleted by itself. For enrolled servers this comes with B7.

## Risks

| Risk | What the plan does |
|---|---|
| Reading through a never-started helper fails on some Docker version | Step B1 proves it on Docker 25 before anything else in B |
| A slow link means a long outage | The time is shown and limited; a local target is the fast choice; the schedule pauses itself |
| A dump needs more memory than its container has | C1 measures it before the form exists; limits are raised or the engine is refused |
| MongoDB 8 on Linux 6.19 to 7.0.13 | 8.0.37 or later only; refused there, 7.0 offered; the cause is named after a kernel update |
| ClickHouse on 2 GB is far below its maker's advice | Said on the form; C1 finds the smallest limit that passes |
| Hooks in files that three other plans change | Step 0b lands after them; the hooks are one line each |

## Tests

**Unit:** every refusal named above, the policy rows of `rest_test.go`, and:

- A: one suite for all three targets (missing against error, abort, leftovers, wrong host key, a symlink, a missing marker for read, check and prune, a full disk); `keep_secret` with each field changed; the hostile SFTP server and the fuzz target; the first start without the master key.
- 0: the frame and tar readers' fuzz targets, a 4 GiB frame, a sparse entry; the agent refuses start and restart while a helper exists; the scopes of the four reads.
- B: retention with a dump schedule and two volume schedules on one service; a copy that shrank, **three nights in a row**, then accepted; each limit pauses the schedule; a `found` volume blocks a deploy until a choice; the agent starts the app after success, failure, cancel, timeout and a lost connection.
- C: refusals from recorded `/proc` files; kernels 6.18, 6.19.0, 7.0.5, 7.0.13, 7.0.14 and `7.0.0-28-generic`; every switch over the engines is complete.
- D: every stage failing in turn ends with the old container running; nothing starts while a helper's end is not confirmed; a rollback to the newer version after an undo is refused; a restore from each case of unknown version.

**Real Docker:**

- **Migration** on a filled 0025 database, with a deleted highest backup id.
- **A:** OpenSSH in a container (key, password, changed host key, a cut connection, a full disk), MinIO, a local folder on a second file system, mounted and not.
- **B:** a volume with odd owners, links, long names and an empty directory comes back identical, per mode and target; a directory that cannot be read; files that grow, shrink and vanish; a 5 GB volume with memory measured; **the same Compose file after a restore**; a deploy queued before and during a switch; a cron job running at the start; the volume removed by hand before a switch; ServerDock killed while the app is stopped.
- **B7:** the hub disconnects during a copy and during a restore, **and the next restore works without a restart of ServerDock**; the agent is killed; a leftover copy helper and an agent restart in the middle of a later deploy; a link slower than one part per minute; a trickling server.
- **C:** create, dump, damage, restore and test for both, on amd64 and arm64; **a slow first start**; `memory.peak` recorded.
- **D:** Postgres 17 → 18 **with an extra role**, MySQL 8.4 → 9.7 **with an event**, Redis 7.4 → 8.8 **with keys that expire**. Each with an app that writes until the stop, a deploy queued meanwhile, an undo, an undo after a password change with **the old password tried as every user from another container**, and a kill in each convert step and just after the commit, with a restart and a deploy in the queue. A state archive from before the upgrade is restored afterwards. **A backup of the newer version into the older one is refused.**
- **E:** an app through the pooler, more clients than connections, a prepared statement, a changed password.

**Playwright with axe**, all layouts: targets, volumes, the database form with a refused engine, an upgrade with a failed try, pooler, the delete dialog.

**By hand on a 1 GB VPS:** a Postgres upgrade; a volume backup to SFTP with the server's memory watched; both refusals of track C; a MySQL upgrade with `skip_try`. On a 2 GB VPS: ClickHouse with a backup.

## Files each track owns

| Track | Files |
|---|---|
| 0 | `0026_*.sql` and store tests; additions to `secretbox/registry.go`, `internal/jobs`, `agent/{protocol,serverinfo}.go`, `agentops/{types,client,handlers,volnet,serverinfo}.go`, `agentcmd/agentcmd.go`; `internal/actions` and `changes/plan.go` (one line each); the split of `backup/backup.go` into `targetuse.go`, `schedule.go`, `retention.go`, `dump.go`, `restore.go`; the hooks below; `deploy/datahooks.go`; `policy/{objnames,create_m3b}.go`; **all of this plan's lines in `deploy/clone.go`** (the new engines' passwords, a hook for the pooler) and in `cmd/serverdock/{server,deploywiring}.go` |
| A | `internal/backup/targets/`, `backup/{target,targetuse,offsite}.go`, `backup/stream/`, `cmd/serverdock/{offsite,backupwiring}.go`, `auth/adminreset.go`, `deploy/autoupdate.go` (one line each); the Storage settings page |
| B | `internal/volumes/`, `backup/{schedule,retention}.go`, `agentops/volumecopy.go`, `dockerapi/archive.go`, `policy/volumecopy.go`, `deploy/{volumeswitch,hold}.go`; the volumes card. B2: streaming in `hub/hub.go`, `agent/session.go`, `agentops/{client,handlers}.go`. B7: the enrolled side in `hub/hub.go` and `agent/session.go`, and its lines in `agent/serverinfo.go`, `agentops/serverinfo.go` and `agentcmd/agentcmd.go`, which announce `volume_stream/1` |
| C | `internal/databases/{databases,versions}.go`, `backup/{dump,restore,restoretest}.go`, `agentops/{backupops,restoretest}.go`, `internal/localops/ready.go`, `checks/{cpu,parse}.go`, one line each in `hostupdate/actions.go` and `internal/alerts` (the MongoDB kernel texts); the new database page |
| D | `deploy/convert.go`, `internal/localops/{convert,password}.go`, `policy/convert.go`, `backup/upgrade.go`, `databases/upgrade.go`; the Upgrade card, the deploy page's stage |
| E | `databases/pooler.go`, `internal/localops/{scram,check}.go` (`db_scram_secret` and `db_check`; E runs before D, which only calls it); the Pooler card |

- **Hooks:** step 0b adds one-line calls in `deploy/{stages,restart,webhooks,builds,rundeploy,stopfirst,resync,runner,interrupted,switch,snapshot,snapfreeze,mounts,cron,delete,deployactions,buildrun,autoupdate_record,keepset,volumes,clone}.go`. They call functions of one struct, `deploy.DataHooks` in `datahooks.go`. A missing function does nothing, except that a data deploy is refused without `CommitSwitch`, and an upgrade without `Convert`, `CommitUpgrade` and `HelpersGone`. A data deploy holds the service's scheduled jobs and ends its commands itself, from before the old version stops; a backup with Stop holds them in its own job. `volumes.switch` and the upgrade action still refuse while one is running, naming it. `Committed` is called again by every resync until it returns nil. That is the full resync: at a start of ServerDock and when Docker's event stream reconnects. So after a kill it runs at once, but a `Committed` that only returned an error can wait days or weeks. For the state backup this is acceptable: the daily state archive records the new volume within a day, and a restore of an older archive finds it and lets a person decide, so no data is at risk. A hook that does more than queue that backup needs its own retry. Each track sets its functions from its own file in `cmd/serverdock`, so no track touches these files, `datahooks.go` or `server.go` again: B `wire_volumes.go` (`CommitSwitch`, `Committed`, `Resynced`, `tracks.VolumeJobs`), D `wire_upgrade.go` (`CheckQueue`, `CheckRun`, `Convert`, `CommitUpgrade`, `HelpersGone`), E `wire_pooler.go` (`BeforeDelete`, `Cloned`). `EngineVersion` is set already.
- **Fixed in step 0, changed by nobody alone:** `stream.Target`; `agentops.TargetArgs` (a tagged union whose secrets `%v` and `json.Marshal` hide), `agentops.Hidden` and `agentops.TargetSecret` (what `backup_targets.secret` holds); the frames of `volume_out` and `volume_in`; `databases.EngineVersion` and `databases.Versions(engine)`; `deploy.DataHooks`; `Snapshot.Switch`, absent in every ordinary deploy.
- **Order with the other plans:** step 0a lands after 40-S, because both edit `agent/protocol.go`, `secretbox/registry.go` and `internal/jobs`. **Steps 0b and 0c wait for 0039's tracks B and C, and for 41-A and 41-B** (`delete.go`, `deployactions.go`, `adminreset.go`, `server.go`, `internal/alerts`). All tracks of this plan follow them.
- **A, B, C and E run side by side after step 0** and share no file. D starts after B5 and C4. B7 is last.
- Generated files (`openapi.json`, `api-types.ts`, `size-limits.mjs`) are made again at the merge, never resolved by hand.

## Later tracks must hold to

Conditions from the security and systems reviews of step 0a.

| Track | Condition |
|---|---|
| 0b, B5, D3 | Redeploy, rollback and automatic updates clear `Snapshot.Switch` when they copy a snapshot |
| 0b, D3 | `data_deploy` is queued and repeated by its own job action, not `jobs.run_deploy`: a member may **not** repeat or cancel a switch |
| 0b, D2 | The boot pass settles both tables (`volume_backups`, `spare_volumes`); step 0a does it by `job_id`, and whatever a track adds that stays `running` or `filling` joins it |
| A | Seals `agentops.TargetSecret`; unwraps `Hidden` values only where they are used |
| B | `volume_in` proves the volume is empty: `must_be_new` can lose a create race |
| B | Bound the time and the bytes read after the tar's end mark; drain the remaining frames |
| B | Buffer the tar writer: `FrameWriter` sends one frame per write |
| C, D, E | Passwords reach a container by exec environment or stdin, never argv |
| C, D, E | A handler answers `db_scram_secret` with `SCRAMSecret.Reply()` |
| A | A sealed target secret is written with `TargetSecret.Plaintext()`; `json.Marshal` writes no value |
| B, D, E | A wrong password fails against the real image for every op that checks one (see "Where a password is really checked"); `db_check` uses the container's own address |
| D, E | The helper's Postgres starts with its own `hba_file` |
| B, D, E | Args carry the engine version, never a mount path (`agentops.DataDir`) |
| B, D | A `spare_volumes` row turned `failed` is removed with its Docker volume by `deploy.CleanSpares` (at every resync of the panel's server; B also calls it before a restore). It never removes a volume a container of the pass mounts, never on an enrolled server before B7, and never a row from before the last `serverdock state restore` (`meta.volumes_restored_at`, written into the extracted copy before it goes into service, and kept for good), which turns `filling`, `ready` and `failed` rows into `found`. So when Docker answers that a new volume's name already existed, the job deletes its row instead of failing it: a `failed` row always means a volume the job made |

## Steps

Each is one session and ends with its tests green.

0. **Shared.** **0a** migration 0026 and its test (0023 to 0025 are in by then), registries, job kinds with boot rules, op types, frames with their limits and fuzz targets, the scopes of the reads. **0b** the split of `backup.go` with no change in behaviour, the hooks, the volume part, both deploy guards, the three guards against two servers, `found` volumes, the new kind in all places named in D, with a test that kills ServerDock just after a commit. **0c** S3 behind the interface, in both packages, with no change in behaviour.
1. **A1** the shared test suite for targets, state archives through the interface. **A2** several targets, the first-start step. **A3** local disk. **A4** SFTP. **A5** screens.
2. **B1** the proof on Docker 25: empty image, root directory's owner and mode, the app's inspect not delayed, unreadable directory, changing files. If it fails the plan comes back. **B2** `volume_out`, Stop, limits. **B3** schedules and retention, the `pre_upgrade` rule included. **B4** `volume_in`, restore, checksum. **B5** the switch; **data volumes of databases are refused until D3**, because the password helper comes with it. **B6** screens.
3. **C1** measure both engines, find ClickHouse's limit with an insert, a query and a backup; settle the open facts below. **C2** readiness, `--events`, one restore command, the password rule. **C3** MongoDB. **C4** ClickHouse. **C5** form, sums, clone.
4. **E1** the service and its files. **E2** card, clone, delete, password change.
5. **D1** check and try. **D2** `convert` with its guard and check. **D3** commit, undo, passwords (then `volumes.switch` accepts databases), refusals. **D4** screens.
6. Merge; measure size, idle, the 5 GB run and the memory table; write the figures here.
7. **B7** enrolled servers, with its ADR amendment and its own security review.
8. Reviews and fixes.
9. Guides (backups, volumes, SFTP, another disk, upgrades), `security.md`, `architecture.md` (volumes, enrolled servers), `features.md` (lines 70, 72, 160, 221, with the parts that stay open), `roadmap.md`, changelog, one ADR (next free number): targets, the helper, the hidden volume part, upgrade as a deploy, the two rule amendments with the conditions above, and the amendment of ADR 0003.

## Reviews required

| Review | What |
|---|---|
| `reviewer` | Every diff |
| `security` | All tracks: SFTP, local paths, helpers, archive rules, passwords, the actions table. B7 on its own |
| `systems` | Step 0, the guard on helpers, the switch in the commit, `convert`, the migration, B7 |
| `accessibility` | Every screen |
| `footprint` | C1's figures, step 6, the slim agent |

## Open questions for the maintainer

| # | Question | Default |
|---|---|---|
| 1 | ClickHouse 26.8 needs AVX2, which some cheap servers hide. Offer something for them? | No. 26.3 ends in spring 2027, and no image of the build for older CPUs is published |
| 2 | Offer MongoDB although its licence is not open source? | Yes, with the licence line on the form |
| 3 | Delete kept volumes automatically after some time? | No; show size and age, and name them when space is short |
| 4 | Are full copies enough for "Volume backups", with incremental copies and directories left open? | Yes; say so in `features.md` |
| 5 | Must an upgrade be tried first? | Yes, with a tick to skip it for small servers |
| 6 | Use the community PgBouncer image? | Yes, pinned by digest; its fixes come with a ServerDock release |
| 7 | Longest outage for a backup? | 30 minutes, adjustable; one failure pauses the schedule |

## Facts still open

The makers' pages have settled the rest [10][13][23] to [27]. These need real containers:

- **MySQL (D1):** options and reserved words that changed between 8.4 and 9.7. The page for 9.7 lists nothing removed in 9.7 itself [28]; the versions between were not checked.
- **ClickHouse and MongoDB:** settled by step C1, see "Measured". Not measured: arm64.
- **Docker 25 (B1):** importing an empty image, and the rest of B1.

## Sources

Read on 2026-12-23. **Search** means: only a search result that quotes the page was seen, not the page.

1. Docker 25, archive: <https://raw.githubusercontent.com/moby/moby/v25.0.0/daemon/archive_unix.go>
2. Docker 25, volumes in the archive view: <https://raw.githubusercontent.com/moby/moby/v25.0.0/daemon/containerfs_linux.go>
3. pkg/sftp v1.13.13: <https://github.com/pkg/sftp/tree/v1.13.13>
4. x/crypto/ssh: <https://raw.githubusercontent.com/golang/crypto/master/ssh/client.go>, <https://raw.githubusercontent.com/golang/crypto/master/ssh/common.go>
5. CVE-2026-41567: <https://github.com/moby/moby/security/advisories/GHSA-x86f-5xw2-fm2r>
6. CVE-2026-135124: <https://github.com/moby/moby/security/advisories/GHSA-vfmq-r373-x89f>
7. CVE-2026-42306 (from the security review, not opened here): <https://github.com/moby/moby/security/advisories/GHSA-rg2x-37c3-w2rh>
8. MongoDB tags: <https://hub.docker.com/v2/repositories/library/mongo/tags?page_size=60&name=8.>
9. ClickHouse tags: <https://hub.docker.com/v2/repositories/clickhouse/clickhouse-server/tags?page_size=100&name=26.>
10. MongoDB lifecycle: <https://www.mongodb.com/legal/support-policy/lifecycles>
11. ClickHouse supported versions: <https://raw.githubusercontent.com/ClickHouse/ClickHouse/master/SECURITY.md>
12. ClickHouse end dates: <https://endoflife.date/clickhouse>
13. MongoDB, CPUs and kernels: <https://www.mongodb.com/docs/manual/administration/production-notes/>
14. ClickHouse image and CPU: <https://raw.githubusercontent.com/ClickHouse/ClickHouse/master/docker/server/README.md>
15. The same in MongoDB's tracker (**search**): <https://jira.mongodb.org/browse/SERVER-121912>, <https://jira.mongodb.org/browse/SERVER-125742>
16. MongoDB entrypoint: <https://raw.githubusercontent.com/docker-library/mongo/master/8.0/docker-entrypoint.sh>
17. ClickHouse entrypoint: <https://raw.githubusercontent.com/ClickHouse/ClickHouse/master/docker/server/entrypoint.sh>
18. mongodump: <https://github.com/mongodb/mongo-tools/tree/master/mongodump>
19. Redis file format, 7.4 and 8.8: <https://raw.githubusercontent.com/redis/redis/7.4/src/rdb.h>, <https://raw.githubusercontent.com/redis/redis/8.8/src/rdb.h>
20. Postgres 18 image: <https://raw.githubusercontent.com/docker-library/docs/master/postgres/README.md>
21. MySQL 9 (**search**): <https://docs.percona.com/percona-server/9.7/whats-new-mysql-9.html>
22. PgBouncer image: <https://hub.docker.com/v2/repositories/edoburu/pgbouncer/tags?page_size=30>
23. PgBouncer settings: <https://raw.githubusercontent.com/pgbouncer/pgbouncer/master/doc/config.md>
24. mongorestore, same major version only: <https://www.mongodb.com/docs/database-tools/mongorestore/>
25. SSPL, the maker's answers: <https://www.mongodb.com/legal/licensing/server-side-public-license/faq>
26. ClickHouse with less than 16 GB: <https://clickhouse.com/docs/guides/oss/best-practices/tips>
27. MySQL upgrade paths: <https://dev.mysql.com/doc/refman/9.7/en/upgrade-paths.html>
28. MySQL options removed in 9.7: "Server and Status Variables and Options Added, Deprecated, or Removed in MySQL 9.7", section 1.5 of the 9.7 manual

For 10, 13 and 24 to 28 the coordinator saved the makers' pages, and the plan was checked against those copies or the coordinator's notes on them.
