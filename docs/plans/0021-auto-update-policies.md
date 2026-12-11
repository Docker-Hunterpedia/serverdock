# Plan 0021 — Auto-update policies for registry-image services

**Status:** APPROVED (reviewer, 2026-12-11), revision 1 with review round 1 resolved (see the table at the end).

**Author:** planner (AI) · **Date:** 2026-12-11

**Roadmap:** Phase 1, before the first release (v0.1.0), pulled forward by the maintainer on 2026-12-11. It serves `docs/roadmap.md` "App/template auto-update policies (through health gate + rollback, backup first)" and the `docs/features.md` §13 row "**Auto-update policies for apps/templates** (patch/minor, time window) through the health gate + rollback, backup first", which moves from P2 to P1 (step 7). Sources for the need: `docs/research/04-final-gap-check.md` (Portainer #3434, Komodo #314, #952, #979; Cloudron).

**The maintainer goes with the recommended defaults** (coordinator, review round 1). This revision therefore makes decisions instead of leaving them open. That includes deferring floating tags (the `follow` level) and the post-switch watch out of v0.1.0.

**Binding inputs:**
- `CLAUDE.md`; `docs/architecture.md` (Footprint budget, Background work, the lazy list, Deploy flow for image sources, Self-update); `docs/security.md` (A4, A10, Rules, "Unattended destructive actions"); ADR 0012 (op protocol), ADR 0015 (backups), ADR 0019 and ADR 0022 (ShieldDock classification, alert urgency).
- Code at `main` (`9819485`):
  - `internal/deploy/housekeeping.go`:
    - `UpdatesTask`;
    - `updates.check` / `checkOne`, which makes one `/distribution` digest request per deployed service and writes the `image_updates` table;
    - `UpdateCheckReason` (line 55);
    - the `update_available` notice.
  - `internal/deploy/deployactions.go`:
    - `queueDeploy`, where the new tag becomes `services.image_ref` **at enqueue**;
    - `bindGate` (QM3b-11);
    - `hasGit`.
  - `internal/deploy/runner.go`:
    - `RunnerConfig.OnFinished` (line 121);
    - `Runner.Run`, which rebuilds the actor at line 283;
    - `jobs.run_deploy` (`JobOnly`, runs as the queuing actor).
  - `internal/deploy/rundeploy.go`: the `OnFinished` call (line 266) and `run.load`. Also `switch.go` and `stopfirst.go`: the health gate, blue-green, stop-first and `app_safe`.
  - `internal/jobs`:
    - `EnqueueDeploy`, whose kind switch is at `store.go:246`;
    - `supersede` (`store.go:420`);
    - `Actor.validate`, which refuses the system actor (`jobs.go:138-141`);
    - `LongKinds`;
    - `EnqueueSystem` (at most one queued row per system kind; the earliest time wins);
    - `EnqueueScheduledBackup` (the per-service system job pattern);
    - `BackupJobTimeoutS`.
  - `internal/backup/backup.go`:
    - `BackupOut.Kind` (line 219);
    - `Runner.backup` and `runBackup`, which calls `prune`;
    - `prune` (lines 915-925);
    - `backups.run_scheduled` (System reason);
    - the `backups.kind` CHECK (`scheduled`, `manual`, `pre_restore`).
  - `internal/alerts/alerts.go` (`Alert.Quiet`, `Alert.Handled`, `LoudReserve`) and `internal/notify`.
  - `internal/actions/actions.go` (`Sensitive`, `System`, `ConsoleOnly`, `JobOnly`) and `jobactor.go` (`ErrSystemJobActor`).
  - `internal/deploy/registries.go`: `RegistryResolver.ForPull`, `allow_private`, `--allow-loopback-registry`, and the address check with `HostAddrs` at line 231. Also `internal/policy/registryaddr.go` (`CheckRegistryAddrs`, `HostInterfaceAddrs`).
  - `cmd/serverdock/statuscmd.go` (`statusDatabase`, read-only).
  - Migrations: the newest on `main` is `0013_alert_urgency.sql`.
- Plans in the same worktree, **not edited here**:
  - **Plan 0019** (versions kept and disk use):
    - takes migration **`0014_keep_versions.sql`**;
    - adds the "Versions kept for rollback" field to the Service › Settings "Service settings" form;
    - adds a `versionsAndDisk` JS track.
  - **Plan 0020** (UX polish before release) is in progress. Its mockups (`docs/design/ux-polish/`) include a theme switch and the service detail header. This plan does not touch either one.
- ADR numbering is fixed by the coordinator: plan 0020 → ADR 0023, **plan 0021 → ADR 0024**, plan 0022 → ADR 0025.
- Memory rules:
  - UI work starts from a mockup and ends with a visual review with screenshots;
  - the lighter review process (batched steps, one combined review per batch);
  - one combined PR for parallel branches;
  - every PR updates the website data and screenshots.

## Goal

An admin can opt a registry-image service that runs a **version tag** into **unattended patch or minor updates within the same major version**, safely:

1. A newer image is found by the daily housekeeping run.
2. A fresh, verified backup is taken first where one is possible.
3. The image is pulled **by digest** and deployed through the normal health gate and the blue-green or stop-first strategy.
4. A failure before the switch rolls back automatically, **pauses the policy** until a human resumes it, and is announced loudly.
5. Every step is audited, and the state is shown honestly in the panel, on the Housekeeping page and in `serverdock status`.

Off by default. No new background loop.

## Out of scope

- **Git-built services.** Their source is a repository; a push or Build now makes a new image.
- **Floating tags** (`latest`, `stable`, `main`): the `follow` level is **deferred to a later plan**. These services show "Auto-update needs a version tag such as 1.2.3."
- **A post-switch watch** (rolling back automatically when a new version crashes soon after the switch): **deferred to a later plan**. In v0.1.0 a version that passes its health check stays live until a human acts (Security notes).
- **Major version updates**, ever, automatically.
- **ServerDock itself.** It is updated only by the signed self-update (ADR 0017, ADR 0018). A policy on ServerDock's own published repository is refused (D2).
- **Services with a bind mount** (D2). An unattended image swap is what QM3b-11 forbids without a fresh human confirmation.
- **Automatic restore of a database backup.** A rollback restores the previous image, never data.
- **A global default policy** in Settings. Policies are per service only.
- **Release notes, changelogs or vulnerability data** about the new image.
- **Signature verification of app images** (cosign, Notary). This is a later item under Gaps.
- **Remote agents** (Phase 2).
- **Any new goroutine, ticker or always-armed timer** (D7).

## Design

### D1. Terms

- **Version tag:** a tag of the form `[v]N[.N[.N]][-suffix]`:
  - 1 to 3 numeric parts, each without a leading zero (except `0`);
  - an optional suffix that starts with `-` (`17`, `17.2`, `1.27.3`, `v2.4.1`, `17.2-alpine`, `1.27.3-bookworm`).

  The prefix (`v` or none), the **number of parts** and the **suffix** together are the tag's **shape**. A suffix is matched as an exact string, never parsed as a SemVer pre-release. Four or more parts, or anything else, is not a version tag.
- **Floating tag:** any other tag. Not eligible in v0.1.0.
- **Same-tag rebuild:** the tag the service runs now points at a new digest. Official images rebuild exact tags for base-image fixes.
- **Candidate:** the one image an auto-update would deploy next: a tag and a digest, found against a **base**, which is the live deploy and its digest at the time of the check.

### D2. Who can have a policy

A service can have an auto-update policy only when **all** of these hold. Each one is checked when the policy is set, again in the transaction that queues the update (D9), and again when the deploy runs (D10). The refusal text is in brackets.

- **Registry image, not git** ("Auto-update is for registry images. A git service updates when you push or press Build now.").
- **A version tag** ("Auto-update needs a version tag such as 1.2.3."). This rule also refuses a digest-pinned reference.
- **No bind mount** ("Auto-update is not available for a service with a bind mount: an image change there needs your fresh confirmation each time.").
- **Not ServerDock's own published repository.** That repository is a constant next to the release key set in `internal/release` ("ServerDock updates itself through Settings › Backups and updates, never through auto-update.").
- **The level fits the tag** (D3).
- **A ServerDock database service needs a backup target** (D6) ("Set up a backup target in Settings › Backups first: a database is backed up before every automatic update.").

**The policy is bound to the approved repository.**
- When the policy is set, its `approved_repo` column stores the normalised registry host and path, the same normalisation `policy.SameRepository` uses (`docker.io/library/nginx`, `ghcr.io/acme/api`).
- At enqueue and at run time, the service's current image repository must equal `approved_repo`.
- On a mismatch, the policy is **turned off** (`enabled = 0`). The reason is "the image repository changed from ghcr.io/acme/api to … since auto-update was turned on; turn it on again to approve the new repository". A loud alert goes out.
- This covers a write token running `services.set_source` and a Compose re-apply that names another repository. Turning the policy on again needs step-up, which approves the new repository.

Services created from a Compose stack are ordinary services (ADR 0014, decision 4) and may have a policy. A re-apply that names an older tag of the same repository is a human deploy and wins. The hint says "If this service comes from a Compose file, update the tag in the file too."

### D3. Policy levels

`level` is one of two values. The UI offers only the levels that fit the current tag.

| Level | UI words | Allowed for | What it deploys |
|---|---|---|---|
| `patch` **(default)** | "Patch updates (1.2.3 → 1.2.4)" | 3-part and 2-part version tags | Same-tag rebuilds. For a 3-part tag, also the highest newer tag of the same shape with the same major and minor. A 2-part tag (`17.2`, `1.27`) gets same-tag rebuilds only. |
| `minor` | "Minor and patch updates (1.2.3 → 1.3.0)" | version tags of any part count | `patch`, plus the highest newer tag of the same shape with the **same major**. A 1-part tag (`17`, `17-alpine`) is followed by digest, because the publisher moves it through minor versions. **For major `0`**, `minor` acts as `patch`, and the UI says so. |

Validation:
- `patch` on a 1-part tag is refused: "The tag 17 moves to new minor versions by itself. Choose Minor and patch, or deploy a full version such as 17.2."

**Major-version guard** (1-part tags and every same-tag rebuild):
- After the pull (D10), the new image's `org.opencontainers.image.version` label is compared with the live image's.
- When both parse as versions and the majors differ, the update is **held** (D11).
- The label is untrusted and is used only to refuse.

### D4. Finding a candidate (inside the existing daily check)

`updates.check` stays the one place that asks registries. The daily housekeeping job stays the only trigger.

1. **Same-tag rebuild:** unchanged (one `/distribution` request per deployed service). A rebuild is a candidate at every level.
2. **Newer version tags**, only for services whose policy is **on** (paused included, so the panel can show what is waiting) and whose level can use them:
   - List the tags with the registry client (D5).
   - Keep the same shape, a greater numeric tuple, and the level's bound (same major and minor for `patch`; same major for `minor`; the same minor for major `0`).
   - Pick the highest, and ask its digest with `ImageDistribution`.
3. **A newer version tag wins** over a same-tag rebuild.
4. **Skip list:** a digest equal to the policy's `skip_digest` (D11) is ignored.
5. **Record** in the policy row:
   - `candidate_ref` and `candidate_digest`;
   - `candidate_base_deploy_id` and `candidate_base_digest`: the live deploy and its repo digest at the time of the check;
   - `candidate_seen_at`, which is **kept** when the same tag, digest and base are found again, and **reset** when any of them changes;
   - `candidate_checked_at`: the time of this check.

**When a candidate is due.**
- Due = **max(`candidate_seen_at` + 24 h, the next window opening)**. Without a window, the second term is now.
- No second daily sighting is needed. The re-resolve at D9 step 5 proves the digest is still the same when the update starts.
- The 24 hours is a constant (`AutoUpdateSettle`), not a setting. A compromised tag that upstream fixes within a day is never deployed, and a tag that is moved again resets the clock.

**After a skip or a hold**, the service is **not considered again until the next daily check**:
- it is eligible only while `candidate_checked_at > last_at`;
- with a window, it also waits for the next window opening after now (D9).

**The update check switch.** Auto-update needs the daily update check (`housekeeping.set`, `update_check`). With the check off, policies stay on and find nothing. Their status says "Waiting: the daily update check is off (Settings › Housekeeping)."

**Wording changes.**
- `UpdateCheckReason` becomes "daily housekeeping: ask registries whether a service's image tag points at a newer image, and list the tags of services with an auto-update policy (nothing is pulled or deployed)".
- `updates.check`'s `Summary` and the `update_available` notice stop saying "ServerDock never updates an app by itself".
- The notice lists only services **without** an active policy. Services with one are summed up: "3 will update automatically in their windows".

### D5. Registry tag listing (`internal/registry`, new, control plane)

Docker's Engine API cannot list tags, so the control plane asks the registry directly (Distribution API `GET /v2/<name>/tags/list`). This uses the standard library only and runs only inside `updates.check`.

**Dialling.** Every connection dials through a `net.Dialer` whose `Control` calls `policy.CheckRegistryAddrs` on the address actually being dialled, with these options:
- `HostAddrs: policy.HostInterfaceAddrs()`, as at `internal/deploy/registries.go:231`;
- `AllowLoopback` from `--allow-loopback-registry`;
- `AllowPrivate` **from the registries row of the host being dialled**:
  - the image registry uses its own row;
  - **the token realm's host uses its own row too, and defaults to false when it has none**, never the image registry's flag.

Docker Hub's names map to `registry-1.docker.io` as Docker does.

**TLS.** HTTPS with verification. Plain HTTP is allowed only for a loopback registry under `--allow-loopback-registry`. No environment proxy is used.

**Auth.**
- The first request is anonymous.
- On `401` with `WWW-Authenticate: Bearer realm=…,service=…,scope=…`, a token is fetched from the realm (HTTPS only, the dial rule above, a response of at most 64 KiB).
- **The stored credential goes to the realm only when the realm's host is the registry's host, or for the fixed pair `docker.io` → `auth.docker.io`.** Otherwise the token request is anonymous.
- A `Basic` challenge gets the credential only on the registry's own host.

**Redirects:** none are followed.

**Paging.**
- Requests use `n=1000` and follow `Link: <…>; rel="next"` only on the same host and path.
- The first request starts at `last=<major prefix>`, for example `last=1.`, and the listing stops once tags pass that prefix.

**Caps.**
- Each body is at most 1 MiB and is stream-decoded, keeping only tags of the candidate's shape.
- At most 20 pages, 20,000 tags, 30 s per request and 2 minutes per service.
- **At most 10 minutes of tag listing in total per daily run.** The services left over are recorded with "Not checked this time (the daily tag-listing time ran out)" and are checked first the next day.
- A cap that is hit records the candidate as unknown, with the reason.

**Input.**
- Tags must match the policy's image-tag grammar; a tag that does not is dropped.
- A malformed body fails the whole listing.
- Errors are cleaned and capped (`agent.CleanText(…, 160)`).

### D6. Backup first

Before an update is queued (D9):

- **If the service is a ServerDock database**, a fresh backup is taken **and verified**. It uses the new `Runner.PreUpdate` method: the existing `Runner.backup` with kind `pre_update`, under the service's in-memory lock, **without the `prune` call that `runBackup` makes**. A database policy needs a backup target (D2). If the target is gone later, the update is skipped with a loud alert.
- **If the service is an app**, every ServerDock database in its project is backed up when a target exists, one after another, at most 5, ordered by name. The result line names any that were left out. With no target the update goes on, and the result says "no backup was taken (no backup target)".
- **Any backup failure skips the update** (outcome `skipped`, loud alert; the policy is not paused). The backup runner's own `backup_failed` alert is not also sent for that run.

**Where the Go code learns `pre_update`:**
- `BackupOut.Kind`'s doc (`backup.go:219`) and the OpenAPI enum;
- the retention in `prune` (`backup.go:922-925`): `pre_update` backups older than 7 days are deleted like `pre_restore`, **except the newest `pre_update` of each database**, which stays;
- the Backups list label "Before auto-update" (web `lib/` backup words);
- the restore path: a `pre_update` backup is restorable like any verified backup, and restoring it takes the usual `pre_restore` backup first. A test pins this.

### D7. When updates run (no new background loop)

- **Discovery** happens in the daily housekeeping job (D4).
- **Application** is one new **system job kind `autoupdate`**, run as the system:
  - lock key `install:autoupdate`;
  - a **long kind** (added to `LongKinds` and `longKindsSQL`);
  - **at most one queued row** (`EnqueueSystem`, where the earliest time wins).
- **Timeout:** `systemTimeout(KindAutoUpdate) = 5 × BackupJobTimeoutS + 3600` (237,600 s). That covers up to five backups, each bounded by its own op limit. This is a bound, not an expectation: a normal run takes minutes.
- **`AutoUpdateTask`** is a new housekeeping task that runs right after `UpdatesTask`. It computes the earliest due time over eligible services (D4) and queues the row only when that time is in the future or now.
- **Idle cost:** the queued row waits on the scheduler's existing next-due timer. That one `time.Timer` is armed only while an update is due (up to about 24 h away). It has no goroutine and no wake-up before it fires, so idle CPU and RSS do not change.

### D8. The time window

- **Fields:**
  - `window_start` and `window_end`, in minutes after midnight (0–1439, not equal);
  - `window_tz`, an IANA name validated with `time.LoadLocation`.

  No window means any time.
- **Crossing midnight** (22:00–02:00) is allowed. The window is **when an update may start**.
- **DST:**
  - the window is computed on each day's local wall clock with `time.Date`;
  - on a spring-forward day, a start inside the skipped hour moves to the first valid minute after it;
  - on a fall-back day, the first occurrence counts.

  Both cases are pinned by tests.
- **UI default when turning on:** 03:00–05:00 in the browser's time zone, pre-filled. It can be cleared.

### D9. `autoupdate.run`: one service at a time

The `autoupdate` job invokes **`autoupdate.run`**, a system action:
- `ConsoleOnly`;
- `System` reason "auto-update: back up and queue the update a human-approved policy allows for one service (never a major version)";
- risk: mutate.

**It handles one service per job run.**

1. **The in-flight rule.** If a policy has `last_outcome = 'running'`:
   - if its deploy is already final, settle it first (D11);
   - if it is still in flight, **end without re-queueing**. The outcome recorder re-queues when that deploy ends.

   This rule is how two auto-updates never run at once on a server.
2. **Pick** the first service whose:
   - policy is on and not paused;
   - candidate is eligible (`candidate_checked_at > last_at`, no `skip_digest` match);
   - candidate is **due** (D4);
   - window is open now.

   The order is window opening, then service id. If there is none, go to step 9.
3. **Approver and repository.**
   - The approver (`set_by_kind = 'user'`, `set_by_id`) must still exist and still be an admin. If not, **pause** with the reason "the admin who turned on auto-update can no longer approve it; turn it on again".
   - The repository must equal `approved_repo`. If not, **turn the policy off** (D2).

   Both send a loud alert.
4. **Respect manual work.** If any job of the service is queued or running, the outcome is `skipped`: "a deploy or other job of this service was queued or running". No alert, no pause.
5. **The base must be unchanged.** `services.active_deploy_id` must equal `candidate_base_deploy_id`, and its digest must equal `candidate_base_digest`. Otherwise `skipped`: "the service was deployed since the check".
6. **Re-resolve.** Make one `/distribution` request for the candidate tag. A different digest → `held`: "the tag … now points at another image than when it was found; ServerDock waits for it to settle". The candidate is reset, and a quiet alert goes out.
7. **Backups** (D6). A failure → `skipped`, with a loud alert.
8. **Queue the deploy** in one write transaction, using **`jobs.EnqueueAutoUpdateDeployTx`** (D10). The transaction:
   - re-checks D2, steps 1, 3, 4 and 5, and the policy state;
   - inserts the deploy and its job;
   - sets the policy's `last_outcome = 'running'`, `last_deploy_id`, `last_from`, `last_to` and `last_at`.
9. **Re-queue and end.** The next `autoupdate` row is queued at the earliest due time of the services still eligible, but **only when that time is strictly after now**. Otherwise nothing is queued.
   - Every service this run skipped or held now has `last_at ≥ candidate_checked_at`, so it is not eligible until the next daily check (D4).
   - **`autoupdate.run` never queues at or before now.** A run therefore cannot loop.

The job holds no worker while the deploy runs. A manual deploy queued after the auto-update deploy supersedes it, so the human wins (D11).

### D10. The deploy itself

**The jobs layer: one new enqueue path.**
- `EnqueueDeploy` refuses unknown kinds (`store.go:246`), and `Actor.validate` refuses the system actor (`jobs.go:138-141`). **Both stay as they are.**
- New function: **`jobs.EnqueueAutoUpdateDeployTx(ctx, tx, NewAutoUpdateDeploy{ServiceID, Snapshot, Settings})`**. It runs inside the caller's write transaction. It is **the only enqueue path that accepts the system actor** and it:
  - accepts only `deploys.kind = 'auto_update'`, `actor_kind = 'system'`, `actor_id = 'system'`;
  - writes the job with `actor_kind = 'system'`, `actor_id = 'system'`, `actor_blob = 'system'` (the system-job form, as `enqueueSystemTx` writes it);
  - **refuses with `ErrServiceBusy` when any job of the lock key is queued or running**, and never supersedes;
  - honours `deletePending`;
  - sets `deploys.job_id`, like `EnqueueDeploy`.
- `EnqueueDeploy`, `EnqueueDelete` and `Enqueue` still refuse the system actor. `TestOrdinaryEnqueueRefusesTheSystemActor` pins all three.

**Deploy row and snapshot.**
- `kind = 'auto_update'`, `actor_kind = 'system'`.
- The snapshot is the service's current settings with `image_ref = <candidate tag>` and a new field **`pin_digest`**.

**Pull stage.**
- When `pin_digest` is set, the agent pulls `<repository>@<pin_digest>`, using the existing pull-by-recorded-digest path.
- `image_inspect` must list that digest in `RepoDigests`; if it does not, the deploy fails with `image_mismatch`.

**Major guard** (D3).
- It runs after the inspect, before `check`.
- A refusal ends the deploy `failed` with reason `major_version` and `app_safe = yes`. The outcome is `held`.

**Everything else is the existing pipeline:**
- `check`, `start`, `health`;
- then `switch`, `commit`, `drain` and `stop_old` for blue-green, or the stop-first path.

A failed health gate keeps or restores the old version. That is the automatic rollback.

**`services.image_ref` changes at commit**, not at enqueue:
- In the commit transaction, with a compare-and-swap on the old value, it becomes the candidate tag (never the digest).
- A failed auto-update therefore leaves the desired image as it was.

**How the system runs it (ADR 0024).** `Runner.Run` gets a new branch that runs **before `j.RebuildActor`** (`runner.go:283`): when `j.Kind == deploy` and `j.Actor.Kind == "system"`:
1. It reads the deploy with **`deploys.job_id = j.ID`**, never from the payload.
2. It requires `deploys.kind = 'auto_update'`, `deploys.actor_kind = 'system'` and the job's `actor_blob = 'system'`. Anything else is a denial: audited with an empty actor, logged, and the job fails `denied`.
3. It invokes **`jobs.run_auto_update`** (`ConsoleOnly`, `System` reason "run a deploy that an auto-update policy queued", mutate) through `SystemInvoker.Invoke`.

**The run-time guards of `jobs.run_auto_update`.** All are read in one read transaction, just before `r.exec`:
- the job's `actor_kind = 'system'` and the deploy's `actor_kind = 'system'`, kind `auto_update`;
- the policy is `enabled = 1` and not paused;
- `last_deploy_id = this deploy` and `last_outcome = 'running'`;
- the approver (`set_by_kind = 'user'`) still exists and is still an admin;
- the service's current repository and the snapshot's repository both equal `approved_repo`;
- D2 still holds (no bind mount added, still a version tag, not git).

**When a guard fails**, nothing is touched:
- The deploy ends `failed` with reason `policy_changed` and `app_safe = yes`, before the pull.
- The policy is **paused** with a fixed reason: "the policy changed before the update ran", "the admin who turned it on can no longer approve it", or "the service changed: …".
- If the repository changed, the policy is **turned off** instead (D2).
- If the policy was turned off, the deploy is `cancelled` and the outcome is `cancelled`.

**Unchanged paths.** `jobs.run_deploy` and every user path are unchanged. `ActorFromJob` still refuses the system kind. `interrupted.go`'s audit lookup adds `jobs.run_auto_update`.

**ADR 0024 records these guards, and `TestOnlyAutoUpdateDeploysRunAsSystem` checks each one.**

### D11. Outcomes, pause and acknowledgement

**`OnFinished` is extended** (`runner.go:121`, called at `rundeploy.go:266`) with the deploy id and the deploy kind:

`OnFinished(service, deployID int64, number int, kind, status, stage, code string, appSafe string, final bool)`

The existing alert hook adapts. The **outcome recorder** `autoupdate.Record(deployID)` runs **only when `final` is true** and the kind is `auto_update`. It is idempotent: a compare-and-swap on `last_outcome = 'running' AND last_deploy_id = ?`.

**`last_outcome` can never stay `'running'`.** Deploys that end without the runner are settled too:
- **Superseded queued deploys** (`supersede`, `store.go:420`), **cancelled queued deploys** (`deploys.cancel`, `services.auto_update_off`) and **deletes** (`EnqueueDelete`): `Enqueued` and `Deleted` gain the ended deploy ids. After the commit, the caller passes them to `autoupdate.SettleEnded(ctx, deployIDs)`, which records `superseded` or `cancelled` with the same compare-and-swap. A deleted service drops its policy row by cascade anyway.
- A superseded or cancelled **running** deploy ends through the runner and reaches `Record` as final.
- **Safety nets:** D9 step 1 settles a `running` marker whose deploy is final, and a boot pass after `ResolveInterrupted` settles every marker left `running`.
- After recording, the recorder re-queues the `autoupdate` job when another service is due (strictly after now, or now when a service is due and its window is open).

| Outcome | When | Policy | Notification (`auto_update` alert kind) |
|---|---|---|---|
| `succeeded` | committed | `skip_digest` cleared | **quiet** by default; **loud** if the policy says `loud` |
| `rolled_back` | failed with `app_safe = yes` | **paused** | **loud**: "… failed and was rolled back. 1.2.3 is still serving. Auto-update is paused until you resume it." |
| `failed` | failed with `app_safe = no` | **paused** | **loud**: "… failed and 1.2.3 did not come back. The service needs attention." The existing Needs attention entry applies. |
| `failed` | failed with **`app_safe` unknown** | **paused** | **loud**: "… failed; it is **unknown whether 1.2.3 is serving**. Check the service." |
| `held` | the tag moved (D9 step 5), or the major guard refused | not paused; the major-guard digest goes to `skip_digest` | quiet |
| `skipped` | backup failed (loud); manual work, a changed base, or a registry error (no alert) | not paused | loud for `backup_failed` only |
| `superseded` / `cancelled` | a human's deploy replaced it, or the policy was turned off | not paused | none |
| (paused) | an approver or run-time guard failed (D9 step 3, D10) | **paused**, or off for a repository change | loud |

**Pause.** `paused_at` and `paused_reason` hold fixed text naming the version and the reason code. A paused policy keeps discovering candidates but never applies them.

**Resume.** `services.auto_update_resume` records the failed digest in `skip_digest` by default ("Don't try 1.2.4 again; only newer versions").

**Other rules.**
- The alert engine maps a finished `auto_update` deploy to the `auto_update` alert, not to `deploy_failed`.
- Alert keys are `auto_update:<service>:<deploy>`.
- Texts are fixed words plus validated tags and short digests.

### D12. API

| Action | What | Risk / scope / step-up |
|---|---|---|
| `services.get`, `services.list` | + an `auto_update` object: `enabled`, `level`, `window {start, end, tz}?`, `notify`, `approved_repo`, `paused`, `paused_reason?`, `candidate {ref, digest, seen_at, due_at?}?`, `last {at, from, to, outcome, detail?, deploy?}?`, `available bool`, `why_not?` (D2) | read / read (MCP can read it) |
| `services.auto_update_set` | Turn on or change the policy: `{service, level, window?, notify}`. Stores `approved_repo` and the approver. | **mutate / admin / `Sensitive`**: fresh two-factor; every API token, MCP client and webhook is denied |
| `services.auto_update_off` | Turn it off: `{service}`. Cancels a queued auto-update deploy (settled per D11); a running one finishes, then records. | **mutate / write**; tokens allowed; no step-up |
| `services.auto_update_resume` | Acknowledge a pause: `{service, skip_failed: bool (default true)}` | **mutate / admin / `Sensitive`** |
| `updates.check`, `updates.list` | + per row: `policy?` and `candidate?` (ref, due_at, or a waiting reason). Policy services are listed even when up to date. | unchanged |
| `housekeeping.status` | + `auto_update {policies, due, next_run_at?}` | unchanged |
| `autoupdate.run` | system only (D9) | mutate, `ConsoleOnly`, `System` |
| `jobs.run_auto_update` | system only (D10) | mutate, `ConsoleOnly`, `System` |

**Why the on switch is guarded and the off switch is not.** Turning it on lets code nobody reviewed run unattended, so a human accepts it knowingly, with a fresh code. Turning it off only removes unattended change, so it must be easy, also from a script.

**ShieldDock classification (risk class).** Auto-update is not a protection setting, so it is **not** added to `shield.Settings`. It follows ADR 0022's principle in its own pure function, `autoupdate.Classify(stored, proposed) Verdict{Widens, Narrows, Reasons}`:
- It is computed inside the write's transaction. Unknown counts as widening.
- **Widening:** off → on, `patch` → `minor`, a window removed or made longer, resume, a new `approved_repo`.
- **Narrowing:** on → off, `minor` → `patch`, a window added or made shorter, `quiet` → `loud`.
- The verdict goes into the audit row.
- **Every policy change sends one quiet `auto_update_policy` alert** naming the actor.
- All three actions are **mutate**. Step-up is static per action.

Regenerate the OpenAPI golden and `api-types.ts`.

### D13. Audit

Everything is in the hash-chained audit log:
- the three policy actions, with the verdict and reasons;
- each `autoupdate.run`: service, from, to, digest, base, and the backups taken;
- each `jobs.run_auto_update`, with `executor = system` plus `policy_set_by` and `policy_set_at`;
- denials of system-actor deploys that fail the D10 checks;
- the backups;
- each outcome, pause and turn-off by the system, as one system audit row `autoupdate.outcome`.

`docs/security.md` changes:
- "Unattended destructive actions" adds `autoupdate.run` and `jobs.run_auto_update` to the unattended mutates;
- it amends the sentence about `jobs.run_deploy` never running as `system`, adding the one exception and its guards.

Neither action is destructive.

### D14. Data model

Migration **`0015_auto_update.sql`**:
- Plan 0019 takes 0014.
- If plan 0020 also adds a migration, the second one merged takes the next free number when the branches are merged into the one combined PR.

```sql
CREATE TABLE auto_update_policies (
  service_id               INTEGER PRIMARY KEY REFERENCES services(id) ON DELETE CASCADE,
  enabled                  INTEGER NOT NULL CHECK (enabled IN (0, 1)),
  level                    TEXT    NOT NULL CHECK (level IN ('patch', 'minor')),
  window_start             INTEGER CHECK (window_start BETWEEN 0 AND 1439),
  window_end               INTEGER CHECK (window_end BETWEEN 0 AND 1439),
  window_tz                TEXT    NOT NULL DEFAULT 'UTC' CHECK (length(window_tz) BETWEEN 1 AND 64),
  notify                   TEXT    NOT NULL DEFAULT 'quiet' CHECK (notify IN ('quiet', 'loud')),
  approved_repo            TEXT    NOT NULL CHECK (length(approved_repo) BETWEEN 1 AND 512),
  set_by_kind              TEXT    NOT NULL,
  set_by_id                TEXT    NOT NULL,
  set_at                   TEXT    NOT NULL,
  paused_at                TEXT,
  paused_reason            TEXT    CHECK (paused_reason IS NULL OR length(paused_reason) <= 512),
  skip_digest              TEXT,
  candidate_ref            TEXT,
  candidate_digest         TEXT,
  candidate_base_deploy_id INTEGER REFERENCES deploys(id) ON DELETE SET NULL,
  candidate_base_digest    TEXT,
  candidate_seen_at        TEXT,
  candidate_checked_at     TEXT,
  candidate_detail         TEXT    CHECK (candidate_detail IS NULL OR length(candidate_detail) <= 256),
  last_at                  TEXT,
  last_from                TEXT,
  last_to                  TEXT,
  last_outcome             TEXT    CHECK (last_outcome IS NULL OR last_outcome IN
                             ('running', 'succeeded', 'rolled_back', 'failed', 'held', 'skipped', 'superseded', 'cancelled')),
  last_detail              TEXT    CHECK (last_detail IS NULL OR length(last_detail) <= 512),
  last_deploy_id           INTEGER REFERENCES deploys(id) ON DELETE SET NULL,
  CHECK ((window_start IS NULL) = (window_end IS NULL)),
  CHECK (window_start IS NULL OR window_start <> window_end),
  CHECK ((candidate_ref IS NULL) = (candidate_digest IS NULL))
) STRICT;
CREATE INDEX auto_update_running ON auto_update_policies(last_outcome) WHERE last_outcome = 'running';
```

- **Off by default:** no row means off. Turning it off keeps the row (`enabled = 0`).
- **The `backups` rebuild** for `'pre_update'` follows the `0007` pattern. The runner applies it with foreign keys off and runs `foreign_key_check` before the commit. The migration:
  - creates `backups_new` with the new CHECK;
  - copies **every column with its `id`**;
  - **carries `sqlite_sequence` over** (`UPDATE sqlite_sequence SET seq = (SELECT seq FROM sqlite_sequence WHERE name = 'backups') WHERE name = 'backups_new'`, done before the drop, or an explicit re-insert after the rename), so new ids never reuse old ones;
  - drops the old table and renames;
  - recreates `backups_service`.

  `restores.backup_id` and `restores.pre_backup_id` refer to `backups` by name and keep pointing at the same ids.
- **Schema and code:**
  - `deploys.kind`, `deploys.actor_kind` and `jobs.kind` are free text in the schema, so they need no migration;
  - **the code paths that check them do change**: `jobs.EnqueueAutoUpdateDeployTx` is the only path that writes `kind = 'auto_update'` with the system actor (D10); `Runner.Run` gets its system branch; `IsSystemKind` and `systemLockKey` learn `autoupdate`;
  - the snapshot's `pin_digest` lives in `snapshot_json`, and `Snapshot.Validate` learns it (a digest of the snapshot's repository).
- Compatibility fixtures: from 0013 and from 0014 (plan 0019's).

### D15. UI

**Mockup:** `docs/design/auto-update/service-settings.html`, light and dark side by side, self-contained, no scripts. It shows four states: off, on, paused with Resume, and the Housekeeping list. **The maintainer signs it off before step 6.**

**Service › Settings, the "Auto-update" card** (its own component, `AutoUpdateSection.svelte`, below the form plan 0019 extends):

- **Status line**, with a glyph and a word:
  - "Auto-update: off"
  - "● Auto-update: patch, 03:00–05:00 UTC · last: 1.2.3 → 1.2.4 succeeded (Dec 10)"
  - "… Auto-update: 1.2.5 found, due Dec 12 03:00 UTC (settling)"
  - "▲ Auto-update paused: 1.2.4 did not pass its health check and was rolled back (Dec 11 03:04). 1.2.3 is serving." with **Resume…**
  - "▲ Auto-update paused: unknown whether 1.2.3 is serving (Dec 11 03:04). Check the service." with **Resume…**
  - "◌ Waiting: the daily update check is off (Settings › Housekeeping)"
- **Not available:** the D2 reason as text, with no form. That includes "Auto-update needs a version tag such as 1.2.3." for floating tags, and the database-without-target reason with a link to Settings › Backups.
- **Form.** When off, a **Turn on auto-update…** button reveals it. When on, it is filled in.
  - **"What to update":** a `fieldset` radio group with only the levels that fit the tag (D3). For major 0: "For 0.x versions, ServerDock applies patch updates only."
  - **"When":** "Any time" or "Only between", with `input type="time"` "From" and "To", and a "Time zone" `select` filled from `Intl.supportedValuesOf('timeZone')`. Hint: "Updates start inside this window. A database is backed up first, which can take a few minutes."
  - **"Tell me when an update succeeds":** a checkbox, off by default ("Failures and rollbacks are always sent as loud alerts.").
  - **"Before each update":** a read-only line about the backups.
  - **Save** goes through step-up. A token refusal shows the server's message.
  - **Turn off** has no step-up. Result: "Auto-update is off. An update already running finishes."
- **Resume dialog:** names the failure, with the checkbox "Don't try 1.2.4 again; only newer versions" (on). Cancel has default focus. Then the step-up.
- **Results** go to the page's one `role="status"`. A network error says "may or may not have been saved: reload to check."

**Service › Overview `UpdateCard`:** the status line in one row, with a link "Auto-update settings".

**Settings › Housekeeping, an "Automatic updates" table** (`ResponsiveTable`): every service with a policy or a pending update.
- Columns:
  - Service;
  - Policy;
  - Pending: "1.2.4, due Dec 12 03:00 UTC", "17.3, settling until …", "—";
  - Last result;
  - State: "● On", "▲ Paused", "◌ Waiting: update check off", "○ Off", "○ Needs a version tag".
- It loads with the page's existing requests. No new polling.
- The sentence "ServerDock never updates an app by itself" becomes "ServerDock updates an app by itself only when you turn on auto-update for it."

**Deploys table and Deploy page:** an `auto_update` deploy's actor reads "Auto-update".

### D16. CLI: `serverdock status`

`statusDatabase` (read-only) reads `auto_update_policies` when the schema has it:

```
Auto-update:     2 services on, 1 paused
  shop/api       patch, 03:00-05:00 UTC   last 1.2.3 -> 1.2.4 succeeded 2026-12-10
  shop/db        PAUSED: 17.3 did not pass its health check (rolled back) - resume in the panel
  Next run:      2026-12-12 03:00 UTC (1 update due)
```

- `--json` adds `auto_update {on, paused, services[…], next_run_at?}`.
- An older schema prints nothing for it.
- The list is capped at 20 services.
- Nothing is written.

## Footprint budget

| Item | Expected | Gate |
|---|---|---|
| Idle RAM (S2, S4) | **No change.** No goroutine, ticker or cache is added. The scheduler's existing `time.Timer` is armed only while an update is due (D7). | ADR 0008 bench, batch 2 (median of 3 against `main`) |
| Idle CPU | **No change.** | bench |
| Daily run | Per policy service: 1–20 tag-list pages (typically 1–2 with `last=`), each ≤ 1 MiB stream-decoded (transient ≤ about 2 MiB), plus one `/distribution` request. **At most 10 minutes of tag listing per run in total.** Services without a policy: unchanged. | Unit tests pin the caps; the PR states a measured run with 10 policies against Docker Hub |
| Per update | One re-resolve, the backups, one pull by digest, one deploy. One at a time per server. | — |
| Go binary | About +60 KB gzip, no new module. | The PR states the delta |
| SPA JS | **Measured, with its own track.** Expected about +1.6 KB gzip (the Auto-update card about 1.0 KB, the Housekeeping table about 0.4 KB, the UpdateCard line and the actor word about 0.2 KB). | `size-check.mjs` |
| SPA CSS | About +0.2 KB, inside the 8 KB CSS allowance. | `size-check.mjs` |
| Disk | One policy row per opted-in service. `pre_update` backups go to the S3 target. | — |

**JS budget.** Plan 0019 raises `BUDGET` by at most 3,000 B, and plan 0020 may change it too. This plan adds **`JS_TRACKS.autoUpdate`** with the **measured** delta, rounded up to the next 100 B. Step 7:
1. measures the total gzip JS before and after the batch 3 UI, on top of what 0019 and 0020 have merged;
2. adds the track, with a comment naming this plan;
3. **proposes** a `BUDGET` raise of the measured delta plus at most 300 B, **capped at +2,500 B**. The raise is recorded in `size-limits.mjs` and in the `docs/architecture.md` "SPA first load" row only **after the maintainer approves the measured number**;
4. if the delta is over 2,500 B, cuts code first, in this order:
   1. drop the `UpdateCard` line (keep the link);
   2. merge the Housekeeping "State" column into "Last result";
   3. render the window as one text line with a "Change" step.

## Security notes

**ADR 0024 (new, step 1): "Unattended app updates run as the system, only under a human-approved policy."** It records the one exception to "a job never runs as the system actor":
- **The enqueue:** `jobs.EnqueueAutoUpdateDeployTx` is the only path that accepts the system actor. It accepts only kind `auto_update`, refuses rather than supersedes, and is called only by `autoupdate.run`.
- **The run:** the `Runner.Run` branch runs before `RebuildActor`. It takes the deploy from `deploys.job_id` and requires kind and actor `system` on both the job and the deploy.
- **The run-time guards of `jobs.run_auto_update`** (D10): policy on and not paused, the marker pointing at this deploy, the approver still an admin, the repository still the approved one, D2 still true.
- **The audit trail** names the approver.

The rejected alternative is running as the approving user: the stored session expires, credentials change, and a fresh-code rule cannot be met at 03:00.

**New outbound surface: the registry client (D5).**
- Rule-10 address checks at dial time, including the host's own addresses (`HostInterfaceAddrs`).
- Each host, including the token realm, is judged by **its own** `allow_private` (default false).
- HTTPS with verification; no redirects; no environment proxy.
- Credentials go only to the registry host or the fixed Docker Hub realm.
- Per-request, per-service and per-run caps.
- Tags are validated.
- Fuzzing: `FuzzTagList` and `FuzzVersionTag`.

**Supply chain** (a new `docs/security.md` entry under A10, and a line in A4): **a compromised upstream tag.** Mitigations:
- off by default, per service, with step-up to turn on;
- **patch only by default**, never a major version, version tags only;
- the 24-hour settle period and the re-resolve hold;
- **pull by digest**;
- the health gate with blue-green and automatic rollback before the switch;
- a pause after any failure;
- a pre-update backup;
- **a visible audit trail** with digests and the approver;
- the policy bound to the approved repository;
- **never ServerDock itself**;
- never a bind-mount service.

**What it does not stop:** a malicious or broken image that passes its health check **stays live until a human acts**. ServerDock has no post-switch watch in v0.1.0 (deferred). App image signatures (cosign) are a later item under Gaps.

**Policy, tokens and MCP.**
- Turning on, changing and resuming are `Sensitive`.
- Turning off takes write scope.
- MCP is read-only.
- Every change sends a quiet alert naming the actor.
- A repository change (for example a write token running `set_source`) turns the policy off with a loud alert.

**Inputs.**
- level: an enum;
- window minutes: CHECK 0–1439;
- time zone: `time.LoadLocation`, ≤ 64 bytes;
- notify: an enum;
- `skip_failed`: a bool.

Registry-derived strings are validated before they are stored or shown.

**Labels.** `org.opencontainers.image.version` is untrusted and is used only to refuse.

**Secrets.** No new secret. The registry password is read for the client's request only, never logged or stored elsewhere, and covered by the redactor. Nothing goes to an AI provider.

**Honesty.**
- The status says "updated" only after the commit.
- When `app_safe` is unknown, it says so.
- Holds and skips say why.

**`security` review is required** for batches 1 and 2.

## Accessibility notes

- "What to update" and "When" are `fieldset`/`legend` radio groups. Levels that do not fit the tag are left out, and the hint explains why.
- The time inputs have the visible labels "From" and "To", and the zone `select` has its own label. The window hint is each input's description. An invalid window goes to the error summary with `aria-invalid`.
- Status lines and table states pair a word with the glyph. The glyph is `aria-hidden`, so "Paused" is never shown by colour alone.
- The step-up dialog names the action. The Resume dialog has Cancel as default focus and a 44 px checkbox label.
- Results go to one `role="status"`; failures go to one `role="alert"`.
- The not-available reason is plain text with a link, not a disabled form.
- The Housekeeping table follows the `ResponsiveTable` pattern.
- Forced colours: badges keep their borders.
- **`accessibility` review is required** for batch 3.

## Steps

There are three batches. Each is one PR with one combined review. Each step fits one implementer session.

### Batch 1 — the policy and finding candidates (Go, nothing is deployed)

**Step 1. ADR, migration, policy actions.**
- Write `docs/decisions/0024-unattended-app-updates.md`, with the guards of D10 and Security notes.
- Migration `0015_auto_update.sql` (D14), including the `backups` rebuild with ids and `sqlite_sequence`.
- The Go places that learn `pre_update` (D6).
- `internal/autoupdate`: the model, validation (D2, D3, D8), `approved_repo` normalisation, `Classify`.
- The three `services.auto_update_*` actions, the `auto_update` object, and the quiet policy alert.
- The `docs/security.md` action lines, the OpenAPI golden and `api-types.ts`.
- Test: Go items 1–7.

**Step 2. Version tags, the registry client, candidates.**
- The version-tag parser and the candidate selection (D1, D3, D4).
- `internal/registry` (D5), with per-host `allow_private`, `HostAddrs` and the caps, including the 10-minute run limit.
- `updates.check`:
  - newer tags;
  - the base (`candidate_base_deploy_id`, `candidate_base_digest`);
  - `candidate_seen_at` and `candidate_checked_at`;
  - the skip list;
  - the waiting state when the update check is off.
- The new `UpdateCheckReason`, the `updates.list` and `housekeeping.status` fields, and the reworded notice.
- Test: Go items 8–13.

### Batch 2 — the unattended path (Go)

**Step 3. The `autoupdate` job and `autoupdate.run` up to the backup.**
- The system kind `autoupdate` (lock key, `LongKinds`, timeout `5 × BackupJobTimeoutS + 3600`).
- `AutoUpdateTask`, the due time and the window maths (D4, D8).
- `autoupdate.run` steps 1–7 and 9 (D9), including eligibility and the never-at-or-before-now re-queue.
- `Runner.PreUpdate` without prune (D6).
- Test: Go items 14–20.

**Step 4. The system deploy, outcomes, pause.**
- `jobs.EnqueueAutoUpdateDeployTx` and D9 step 8.
- `pin_digest`, `image_mismatch`, the major guard, `image_ref` at commit.
- The `Runner.Run` system branch before `RebuildActor`, `jobs.run_auto_update` with its run-time guards, and `interrupted.go`.
- `OnFinished` with the deploy id and kind; `Record` (final only); `SettleEnded` from supersede, cancel and delete; the boot pass.
- Pause and resume with `skip_digest`, the alert mapping including `app_safe` unknown, and the audit rows.
- Test: Go items 21–30; integration items 1–7.

**Step 5. CLI and measurements.**
- `serverdock status` (D16).
- The `docs/architecture.md` Background work row for the `autoupdate` job and the daily-housekeeping row text.
- Bench S2 and S4 against `main` (median of 3), and the binary delta.
- Test: Go item 31; integration items 8–9.

### Batch 3 — screens, budget, docs (web)

**Step 0. Mockup** (done in review round 1; the maintainer reviews it with the other mockups).
- `docs/design/auto-update/service-settings.html`.
- Add a `docs/design/README.md` entry with this batch.
- **The maintainer signs it off before step 6.**

**Step 6. Service screens.**
- `AutoUpdateSection.svelte` (D15): states, form, step-up, turn off, Resume.
- The `UpdateCard` line and the deploy actor word.
- Test: e2e items 1–7.

**Step 7. Housekeeping, budget, docs, screenshots.**
- The Housekeeping table and the reworded sentence.
- Measure, add `JS_TRACKS.autoUpdate`, and propose the `BUDGET` raise.
- **`docs/features.md`:**
  - the §13 row moves to **P1** with the text "**Auto-update policies** for registry-image services on version tags: patch (default) or minor, never major; optional time window; backup first; pull by digest; health gate, rollback and pause on failure";
  - the "Update available" row gets "and optional auto-update";
  - add a P2 row "Auto-update for floating tags (`latest`) and a post-switch watch with automatic rollback".
- **`docs/roadmap.md`:** tick the item with a link to this plan, and add the deferred items to Phase 2.
- **`docs/security.md`:** the supply-chain entry with the honest limit, the registry client, the amended unattended-actions sentence and the two entries, and cosign under Gaps.
- **`docs/architecture.md`:** an "Auto-update (plan 0021)" paragraph, the Background work row and the lazy-list line.
- **CHANGELOG `## Unreleased`:** "Auto-update policies (plan 0021, ADR 0024)", with upgrade notes: the notice wording, `backups.kind` `pre_update`, the new actions and scopes.
- **Website Features** (`site/src/pages/features/index.astro`): the M8 card adds "and opt-in auto-update for app images on version tags (patch by default, backup first, rollback and pause on failure)".
- **Screenshots:** the new actions mocked in `screens.capture.ts`; Service › Settings with auto-update on and the Housekeeping table added to the capture list.
- Test: e2e items 8–11, and the capture.

## Test plan

### Go unit

Run with `go test ./...`, `make lint` and the OpenAPI golden, plus `-race` where noted.

1. **Migration.**
   - A fresh database and the compatibility fixtures from 0013 and 0014 migrate.
   - Every CHECK refuses its bad values.
   - **The `backups` rebuild** (`TestBackupsRebuildKeepsIdsAndRestores`):
     - set up rows in every state (`running`, `verified`, `failed`, `deleted`) and every old kind;
     - add `restores` rows pointing at them through `backup_id` and `pre_backup_id`;
     - check that ids are unchanged and `sqlite_sequence` is carried over (the next insert gets an id above the old maximum);
     - check that `backups_service` exists and `foreign_key_check` is clean;
     - check that `pre_update` is accepted.
2. **Validation (D2, D3):** each refusal text (git, floating tag, digest pin, bind mount, ServerDock's repository, a database without a target, `patch` on a 1-part tag); 0.x; valid combinations.
3. **Scopes:**
   - `auto_update_set` and `auto_update_resume`: a session without fresh 2FA gets `mfa_required`; every token, MCP and webhook is denied;
   - `auto_update_off`: a write token is allowed; MCP and a read token are denied;
   - `services.get` with a read token and with MCP shows the object.
4. **`Classify`:** every field in both directions. Unknown widens. The verdict is read in the write transaction.
5. **Change alerts:** each action sends exactly one quiet `auto_update_policy` alert naming the actor; the audit rows carry the verdict.
6. **`approved_repo`:** normalisation (`nginx` → `docker.io/library/nginx`, host case, the port kept).
7. **Off:** a queued auto-update deploy is cancelled and settled as `cancelled` (`last_outcome` is not `running` afterwards); a running one finishes and records.
8. **Version tags:** `FuzzVersionTag` and a table: prefix, 1–3 parts, suffixes, leading zeros, four parts, floating tags.
9. **Candidate selection.**
   - `patch` on `1.2.3-alpine` → `1.2.10-alpine`; `minor` → `1.3.0-alpine`; `2.0.0-alpine` is never picked.
   - Major 0: `minor` gives patch only.
   - `17.2` with `minor` → `17.3`; with `patch` → rebuild only.
   - A newer tag beats a rebuild.
   - `skip_digest` is ignored.
10. **Registry client (httptest).**
    - Anonymous, then Bearer.
    - The credential goes to a same-host realm and to `auth.docker.io` for `docker.io`, never to another realm.
    - Basic only on the registry host.
    - **The realm's address is judged by its own row's `allow_private`:** a private realm address is refused when only the image registry allows private; it is allowed only when the realm host's own row does.
    - **`HostAddrs`:** an address of this host is refused.
    - `3xx` refused; a cross-host `Link` refused; `last=` stops past the prefix.
    - The caps: 1 MiB, 20 pages, 20,000 tags, 30 s, 2 min, **and the 10-minute per-run limit** (the leftover services are recorded "not checked this time" and checked first next run).
    - Malformed JSON fails the listing; an invalid tag is dropped.
    - Loopback without the flag refused; HTTP refused except on loopback with the flag.
    - `FuzzTagList`.
11. **Base and seen times:** `updates.check` sets `candidate_base_deploy_id`, `candidate_base_digest` and `candidate_checked_at`. `candidate_seen_at` is kept when tag, digest and base are unchanged, and reset on any change.
12. **Update check off:** the waiting reason, and zero registry requests.
13. **Wording:** the new `UpdateCheckReason` text (pinned); the notice leaves policy services out and sums them up.
14. **System job:**
    - `autoupdate` is a system kind and a long kind, with at most one queued row;
    - it never runs beside a backup or the housekeeping job;
    - `systemTimeout` is `5 × BackupJobTimeoutS + 3600`.
15. **Due time:** max(`candidate_seen_at` + 24 h, the next window opening). No second sighting is needed. `AutoUpdateTask` queues at that time and queues nothing when nothing is eligible.
16. **Window maths:** inside and outside, crossing midnight, the next opening after now, and DST in `Europe/Berlin` and `America/New_York`.
17. **Guards (D9):** each of steps 1–6 gives its outcome and text:
    - in-flight elsewhere: ends, no re-queue;
    - paused; not due; window closed;
    - approver deleted or no longer admin: paused, loud;
    - repository changed: turned off, loud;
    - a queued manual deploy; a running restart;
    - a changed base;
    - a moved tag: held, reset, quiet.
18. **Re-queue loop** (`TestAutoUpdateNeverRequeuesAtOrBeforeNow`):
    - a skipped or held service is not eligible again until a newer `candidate_checked_at`;
    - with a window, the next row is at the next opening after now;
    - **the queued `run_after` is always strictly after now**;
    - a run where every eligible service was skipped queues nothing until the next daily check;
    - with a fake clock and 100 runs, there is no tight loop.
19. **Backups:**
    - a database backs up and verifies before the deploy;
    - an app backs up its project's databases (cap 5, the result names the rest);
    - no target: the app goes on with the "no backup" line, the database is skipped with a loud alert;
    - a failure skips with one loud alert (no second `backup_failed`), and no pause;
    - `PreUpdate` makes **no** `prune` call.
20. **`pre_update` in Go:** the prune keeps the newest `pre_update` per database and deletes older ones after 7 days; the OpenAPI enum; a `pre_update` backup restores, taking a `pre_restore` backup first.
21. **The jobs layer** (`TestOrdinaryEnqueueRefusesTheSystemActor`):
    - `EnqueueDeploy`, `EnqueueDelete` and `Enqueue` refuse the system actor;
    - `EnqueueDeploy` refuses kind `auto_update`;
    - `EnqueueAutoUpdateDeployTx` accepts only kind `auto_update` with the system actor, writes `actor_blob = 'system'`, refuses with `ErrServiceBusy` when any job of the lock key is queued or running (a race test with a manual deploy queued between the guard and the enqueue), and never supersedes;
    - two due services are never in flight together (`-race`).
22. **Pull by digest:** the agent is asked for `repo@digest`; a missing digest gives `image_mismatch`.
23. **Major guard:** labels `2.0.0` against `1.9.4` hold the update and set `skip_digest`; a missing or unparsable label lets it through.
24. **`image_ref` at commit:** set on success, left as it was on failure, and the compare-and-swap leaves it when an admin changed the source in between.
25. **System branch and run-time guards** (`TestOnlyAutoUpdateDeploysRunAsSystem`). Each of these is a denial or a pause, and none reaches `r.exec`:
    - the branch runs before `RebuildActor`;
    - the deploy is read by `deploys.job_id`, so a forged payload naming another deploy is ignored;
    - a system-actor job whose deploy is not `auto_update`, or whose deploy actor is not `system`: denied and audited;
    - policy off: `cancelled`;
    - paused: paused stays, `policy_changed`;
    - `last_deploy_id` pointing elsewhere, or `last_outcome` not `running`: `policy_changed`;
    - the approver deleted, or no longer admin: paused with its reason;
    - the repository changed: turned off;
    - a bind mount added: paused;
    - `jobs.run_deploy` still refuses the system actor;
    - REST answers 404 for both system actions.
26. **`OnFinished`:** the new signature carries the deploy id and kind. `Record` runs only when `final` is true: a retryable pull failure on attempt 1 records nothing, and the final attempt records.
27. **Outcomes (the D11 table):** every row, including **`app_safe` unknown → paused, loud, "unknown whether 1.2.3 is serving"**, alert urgency, one alert per deploy, keys per deploy, and idempotence.
28. **Never stuck in `running`** (`TestAutoUpdateMarkerNeverStaysRunning`). After each of these, `last_outcome` is not `running`:
    - a queued auto-update deploy superseded by a manual deploy: `superseded`;
    - cancelled through `deploys.cancel` or `auto_update_off`: `cancelled`;
    - the service deleted: the row is gone;
    - a running deploy superseded: recorded through `Record`.
29. **Boot pass:** a marker left `running` after `ResolveInterrupted` is settled (failed, paused), and the next due service is re-queued strictly after now (or now if due and inside its window).
30. **Resume:** `skip_failed` true records the digest; false retries it; resume needs step-up.
31. **CLI status:** text and JSON; an old schema; the cap at 20; read-only.

### Integration

These use a real Docker daemon and a local `registry:2` on loopback with `--allow-loopback-registry`, as in `TestPrivateRegistryDeployWithAuth`. The test images are built from `internal/agent/dockerapi/testdata/app`, tagged `1.2.3`, `1.2.4`, `1.3.0`, `2.0.0`, plus an unhealthy `1.2.5`. The settle constant is overridden in tests.

1. **`patch`:** `1.2.3` → `1.2.4` by digest, blue-green with zero non-2xx, `image_ref` becomes `1.2.4`, `succeeded`, a quiet alert, and audit rows naming the approver.
2. **Unhealthy `1.2.5`:** rolled back, paused, a loud alert; the next run does nothing; resume with skip, and `1.2.5` is never tried again.
3. **Level bounds:** `minor` picks `1.3.0`; `2.0.0` is never picked.
4. **Same-tag rebuild** is applied.
5. **A tag re-pointed** between the check and the run: held, reset.
6. **Manual work:** a manual deploy queued first → skipped; a manual deploy queued after the auto-update deploy supersedes it → `superseded`, and the marker is cleared.
7. **Two services due:** the second waits until the first deploy is final.
8. **`kill -9`** during the auto-update deploy: after restart the deploy is settled, the policy recorded, and the next service re-queued.
9. **A database service** (stop-first) with the M6 backup harness's S3 stand-in: the backup is verified before the old container stops; a broken target skips with a loud alert.

### Playwright

Mocked actions, all eight projects, zero axe and zero CSP violations, light and dark.

1. **Off and not available:** the off state; each not-available reason, including "Auto-update needs a version tag such as 1.2.3.", with no form.
2. **Levels:** the radios offered per tag shape (3-part, 2-part, 1-part, 0.x) with their hints.
3. **Window:** the labelled inputs and the zone pre-filled; the equal-times error in the summary, with `aria-invalid`.
4. **Save:** step-up; a token refusal shows the server's message; the result is announced.
5. **Turn off** without step-up, with the honest text.
6. **Status lines:** on, settling, paused (rolled back), paused (unknown whether serving), waiting; the Resume dialog with default focus and `skip_failed`.
7. **`UpdateCard` and actor:** the `UpdateCard` line and link; the "Auto-update" actor in the Deploys table.
8. **Housekeeping table:** columns, states with word and glyph, the "Needs a version tag" row, 390 and 320 px cards, the reworded sentence.
9. **Layout:** no sideways scroll at 320 px; 44 px targets.
10. **Idle:** zero requests over 30 s on both pages.
11. **Size:** `size-check` passes with `autoUpdate` and the approved `BUDGET`.

### Visual

Desktop 1440 and 1280, phone 390 and 320, in light, dark and forced colours, beside the mockup.

### Manual check on a 1 GB VPS

On the maintainer's test host, after batch 3:
- **A real public image on a version tag**, with patch, a window soon after, and the settle period covered by waiting a day or by a test build: the update applies in the window; `docker ps`, the panel and `serverdock status` agree; the alert arrives quietly.
- **An image that fails its health check:** rollback, pause, a loud alert, Resume.
- **A Postgres database with the S3 target:** a `pre_update` backup appears before the stop-first update.
- **Bench:** S2 idle RSS and CPU unchanged within noise, with three policies on and one update due.
- **Logs:** a day of `journalctl -u serverdock` shows no new periodic log lines.

## Decisions (the recommended defaults the maintainer accepted)

| # | Question | Decision |
|---|---|---|
| Q1 | Who may change the policy? | On, change and resume: a signed-in admin with fresh two-factor; tokens, MCP and webhooks denied. Off: write scope. MCP reads only. Every change sends a quiet alert. |
| Q2 | Settle period? | A fixed 24 hours from the first sighting, proved by the re-resolve at start (D4). |
| Q3 | Floating tags? | **Deferred out of v0.1.0.** Such services show "Auto-update needs a version tag such as 1.2.3." |
| Q4 | Which databases to back up? | The service itself if it is a database (a target is required); for an app, the project's databases (at most 5) when a target exists. |
| Q5 | Default window? | Pre-filled 03:00–05:00 in the browser's time zone. |
| Q6 | Post-switch watch? | **Cut from v0.1.0; a later item.** |
| Q7 | Notify on success? | Quiet by default, loud by checkbox. Failures, rollbacks and backup skips are always loud. |
| Q8 | Compose services? | Allowed. A re-apply that names an older tag wins; another repository turns the policy off (D2). |
| Q9 | Paused policies on the Overview? | Not in v0.1.0. |
| Q10 | Does turning off the update check stop auto-update? | Yes, honestly, with a waiting status. |
| Q11 | Run as the approving user instead? | No. A narrow system path (ADR 0024). |

## Reviews

| Batch | Steps | Required reviews |
|---|---|---|
| 1 | 1, 2 | `reviewer`; **`security`** (ADR 0024 draft, the step-up split, `Classify`, `approved_repo`, the registry client: per-host `allow_private` including the realm, `HostAddrs`, the realm credential rule, redirects, caps, fuzzing); **`systems`** (the `backups` rebuild with ids and `sqlite_sequence`, the candidate model with its base, the settle rule) |
| 2 | 3, 4, 5 | `reviewer`; **`security`** (`EnqueueAutoUpdateDeployTx` as the only system-actor enqueue, the `Runner.Run` branch before `RebuildActor`, the run-time guards, refuse-not-supersede, pull by digest, audit completeness, the threat-model entries with the honest limit); **`systems`** (one at a time, the re-queue rule, `Record` and `SettleEnded` so the marker never stays `running`, the boot pass, `image_ref` at commit, the job timeout, the self-update quiesce); **`footprint`** (no new timer, the daily-run cost and the 10-minute limit, the bench, the binary delta) |
| 3 | 0, 6, 7 | `reviewer`; **`accessibility`**; **`footprint`** (the measured `autoUpdate` track and the proposed raise); a **visual design review with screenshots** against the mockup, signed off by the maintainer |

## Review round 1

| # | Finding | Change in this revision |
|---|---|---|
| 1 | The system-actor exception reaches the jobs layer | D10: `jobs.EnqueueAutoUpdateDeployTx` is the only path that accepts the system actor (`actor_blob = 'system'`), only for kind `auto_update`, and it refuses rather than supersedes. `EnqueueDeploy`, `EnqueueDelete` and `Enqueue` still refuse the system actor (Go test 21). The `Runner.Run` branch runs before `RebuildActor` and reads the deploy by `deploys.job_id`. D14's "no other table changes" wording now says the schema needs nothing but the code paths change. |
| 2 | Run-time checks in `jobs.run_auto_update` | D10 lists them: the marker points at this deploy and is `running`; job and deploy actor are `system`; the approver exists, is a user and is an admin, else a pause with a fixed reason. They are in ADR 0024 (Security notes) and in `TestOnlyAutoUpdateDeploysRunAsSystem` (Go test 25). |
| 3 | Bind the policy to the approved repository | D2: `approved_repo` is stored at set time and re-checked at enqueue and run time; a mismatch turns the policy off with a loud alert. The D14 column; Go tests 6, 17 and 25. |
| 4 | The re-queue loop | D4 and D9: a skipped or held service is eligible again only after the next daily check (`candidate_checked_at > last_at`), and with a window only from the next opening after now. `autoupdate.run` never queues at or before now (Go test 18). |
| 5 | Candidate base | `candidate_base_deploy_id` and `candidate_base_digest` in D14, set in `updates.check` (D4), checked at D9 step 5 (Go test 11). |
| 6 | The outcome recorder | D11: `OnFinished` gains the deploy id and kind, and `Record` runs only when `final` is true. Supersede, cancel and delete settle through `SettleEnded` after commit, so the marker never stays `running` (Go tests 26 and 28). `app_safe` unknown means a pause, a loud alert and "unknown whether 1.2.3 is serving". |
| 7 | Cut the post-switch watch | Removed everywhere, including `auto_rollback`, the old Go test 26 and the old integration test 9. Listed under Out of scope and as a later item (features P2 row, roadmap). The security note says honestly that a malicious or broken image that passes its health check stays live until a human acts. |
| 8 | Registry client | D5: the token realm's host uses its own registries row's `allow_private` (default false); the dial `Control` passes `HostAddrs: policy.HostInterfaceAddrs()`; at most 10 minutes of tag listing in total per daily run (Go test 10). |
| 9 | The `backups` rebuild | D14: ids kept, `sqlite_sequence` carried over, `backups_service` recreated; a test with rows in every state and `restores` pointing at them, and `foreign_key_check` clean (Go test 1). D6 lists the Go places: `backup.go:219` with the OpenAPI enum, the prune at `backup.go:922-925` (keep the newest `pre_update`), the list label and the restore path (Go test 20). |
| 10 | The `autoupdate` job timeout | D7: `5 × BackupJobTimeoutS + 3600` (237,600 s) (Go test 14). |
| 11 | ADR 0024 | Done earlier. Step 1 no longer says "next free number". |
| 12 | Settle timing | D4: due = max(`candidate_seen_at` + 24 h, the next window opening); the D9 re-resolve proves the digest unchanged, so no second daily sighting is needed. `UpdateCheckReason` now says it also lists tags (Go tests 13 and 15). |
| — | Defer `follow` (floating tags) | The level, its UI states, its tests and its mockup row are removed. v0.1.0 ships `patch` and `minor` on version tags only; floating-tag services show "Auto-update needs a version tag such as 1.2.3." The mockup's Housekeeping table has a "needs a version tag" row instead of "follows `latest`". |
