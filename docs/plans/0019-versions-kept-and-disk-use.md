# Plan 0019 — Versions kept for rollback, and what uses the disk

**Status:** APPROVED (reviewer, 2026-12-11), Revision 1 with review rounds 1 and 2 resolved (see "Review round 1" and "Review round 2" at the end). The maintainer accepted D3a.

**Author:** planner (AI) · **Date:** 2026-12-11

**Roadmap:** Phase 1, before the first release (v0.1.0). It serves plan 0002 Part C (M8 housekeeping: "Automatic disk cleanup ... with retention and disk alerts", `docs/features.md` §7) and the "one-click rollback" row of `docs/features.md` §2. A real-host finding started it: on the test host Housekeeping said "Nothing to remove" while the disk was 88 % full. ServerDock's own data was 119 MB. The rest was Docker images used by databases, ServerDock's BuildKit cache volume, Docker's other build cache, unused volumes, system logs and other files.

**The maintainer accepted the recommended defaults (2026-12-11)**, so this plan makes decisions instead of leaving questions open. **On 2026-12-11 the maintainer also approved raising the JS budget for this plan** ("raise the limit"): the UI gets its own measured `JS_TRACKS` entry, and the hard `BUDGET` goes up by the measured amount plus a small margin, by at most about 3 KB (see Footprint).

**Binding inputs:**
- `CLAUDE.md`, `docs/architecture.md` (footprint budgets, Background work, the lazy list), `docs/ui.md`, `docs/security.md` ("Unattended destructive actions").
- Code at `main` (`9819485`):
  - `internal/deploy/housekeeping.go`: `KeepRollbacks = 10`, `plan`/`preview`/`run`, `CleanupTask`, and `BuildCache` (Docker's `/system/df?type=build-cache` and `/build/prune`);
  - `internal/deploy/deployactions.go`: `rollback`, `pinned`, `sourceByNumber`;
  - `internal/deploy/rundeploy.go`: the pull stage, lines 690–711, where a missing pinned image is pulled again by repo digest or fails with `image_gone`;
  - `internal/deploy/deployreads.go`: `DeployItem`;
  - `internal/build/builder.go`: the cache volume `serverdock-buildkit-cache-<id12>`, `retire`, the idle stop;
  - `internal/agent/dockerapi/housekeeping.go` and `internal/agentops/housekeeping.go`;
  - migration `0011_m8_alerts.sql`: `managed_images` and its trigger. The newest migration is `0013_alert_urgency.sql`.
- Web: `web/src/routes/(shell)/settings/housekeeping/+page.svelte`, the service pages under `services/[project]/[name]/(service)/` (the Overview tab `+page.svelte` with the Deploys table, `settings/+page.svelte`), `web/src/lib/rollback.ts`, `web/src/lib/services.ts` (`canRollBackTo`), `web/scripts/size-limits.mjs`.
- Memory rules: UI work starts from a mockup and ends with a visual review with screenshots. Use the lighter review process, with steps batched and one combined review per batch.

## Out of scope

- A global default for "versions kept" in Housekeeping (D2 explains why). It can be added later without a migration.
- A Compose key for the setting. Compose services are ordinary services, so each one is set on its service page (D7).
- Rebuilding a git-built version whose image was removed. Rollback to it is honestly "unavailable".
- Removing anything that is not ServerDock's: other Docker images, containers, volumes, Docker's own build cache, the system journal, other files. These are **shown with a hint only**.
- Stopped containers in cleanup. `docs/features.md` lists them, but ServerDock's reconciler already removes its own, and others are not ServerDock's.
- A disk-use history, chart or alert threshold change. The existing `disk_low` alert stays as it is.
- Any background work: no goroutine, ticker, timer or periodic Docker call (D11).
- Remote agents (Phase 2). The new op is `LocalOnly`.
- A Docker resources page with lists of foreign images, volumes and containers. **Plan 0022** (being written) adds it. It reuses this plan's `disk_usage` op and disk breakdown (D8a), and its explicit prune-with-preview is **the only path that may ever touch foreign resources**. This plan touches none.

## Design

### Part A — versions kept for rollback

#### D1. What a "version" is

A **version** of a service is **one image** (`deploys.image_id`) that at least one of the service's deploys ran while live (`committed_at` set). Several deploys can share one image, for example a redeploy, or a rollback to an earlier image. The version is named by its newest such deploy ("#12"), and its other deploy numbers are listed ("also #9, #7").

- **Live version:** the image of `services.active_deploy_id`.
- **In use:** the image of any deploy of any service that is `queued` or `running`. For a queued rollback or redeploy, `deploys.image_id` may still be NULL, so the check also reads the snapshot's `$.image_id`.
- **Kept versions:** the live version plus the newest **N** other versions, where N is the service's `keep_versions`. They are ranked by the newest committed deploy number of each image, and an image already marked removed (D4) is skipped. Today the rule counts deploys, so redeploys of one image use up slots. Counting images is what "versions" means in the UI, and at the default of 10 it keeps the same images or more, never fewer.

#### D2. The setting: `services.keep_versions`, 1 to 10, default 10

- Migration **`0014_keep_versions.sql`** (additive):
  - `ALTER TABLE services ADD COLUMN keep_versions INTEGER NOT NULL DEFAULT 10 CHECK (keep_versions BETWEEN 1 AND 10);`. Every existing service gets 10, which is today's behaviour.
  - `ALTER TABLE deploys ADD COLUMN image_removed_at INTEGER;`. This is set when ServerDock removed the image (D4).
  - `CREATE INDEX deploys_image ON deploys(image_id) WHERE image_id IS NOT NULL;`.
  - The trigger `deploys_image_back`: `AFTER UPDATE OF image_id ON deploys WHEN NEW.image_id IS NOT NULL`, which runs `UPDATE deploys SET image_removed_at = NULL WHERE image_id = NEW.image_id AND image_removed_at IS NOT NULL`. A later deploy that brings the same image back (for example a rollback that pulled it again by digest) makes the older rows honest again. Recursive triggers are off, and the trigger does not update `image_id`, so it cannot loop.
  - **Backfill** for images that cleanup already removed before this migration (their `managed_images` row is gone):
    ```sql
    UPDATE deploys SET image_removed_at = CAST(strftime('%s','now') AS INTEGER)
      WHERE image_id LIKE 'sha256:%' AND image_id NOT IN (SELECT image_id FROM managed_images);
    ```
    It runs after the column is added. On the first start, rollback states (D6) and the keep window (D3) are already honest for those images.
- **API:**
  - `services.create` and `services.update` accept optional `keep_versions` (1–10).
  - `services.get` and `services.list` items return it.
  - **A token may raise it, but lowering needs a signed-in admin session with fresh two-factor confirmation** (revised after the security review, round 3: no token may lower it, an admin token included; a session without fresh 2FA gets `mfa_required`). Lowering it makes the next cleanup remove rollback images, and for git-built versions that loss is final. The refusal text: "lowering versions kept removes rollback images at the next cleanup: it needs an admin token or a signed-in session".
- **When a change takes effect:** at the next cleanup, either the daily run or Clean up now. Changing the setting removes nothing by itself. The hint says so, and the Versions card marks the versions over the new limit "Removed at the next cleanup" (D5).
- **Why there is no global default in Housekeeping:** it would need an "inherit" state (NULL plus a meta key), a second place to explain, and a precedence rule. These are small servers with few services, so setting each service is enough. The Disk use card (Part B) shows the images ServerDock pulled, so a user can see where to lower it. **Recommendation: per service only.**

#### D3. Cleanup follows the setting

`Housekeeping.plan`'s keep query changes from `LIMIT KeepRollbacks` (deploys, the same for all services) to a per-service window over distinct images. It uses SQLite window functions, which modernc's SQLite supports:

```sql
WITH v AS (SELECT d.service_id, d.image_id, MAX(d.number) AS last FROM deploys d
           WHERE d.committed_at IS NOT NULL AND d.image_id IS NOT NULL AND d.image_removed_at IS NULL
           GROUP BY d.service_id, d.image_id),
r AS (SELECT v.*, ROW_NUMBER() OVER (PARTITION BY v.service_id ORDER BY v.last DESC) AS rn
      FROM v JOIN services s ON s.id = v.service_id
      WHERE v.image_id IS NOT (SELECT image_id FROM deploys WHERE id = s.active_deploy_id))
SELECT r.image_id FROM r JOIN services s ON s.id = r.service_id WHERE r.rn <= s.keep_versions
```

The query is unioned with the live images and the in-use images (D1). **An image kept by any service is kept** (the union), so a shared public image such as `nginx:1.27` that one service still keeps is never removed because of another service's setting.

**One keep-set function (R5).** `keepSet(ctx, q) (KeepSet, error)` in `internal/deploy/keepset.go` runs the queries above once and returns, for each kept image id, why it is kept and by which services: `live`, `in_use`, or `window` (in service S's newest N). **`cleanup.preview`/`cleanup.run` (`plan`), `services.versions` (D4) and the Part B split of "App images ServerDock pulled" into kept and not kept (D8) all call it.** Nothing else computes a keep rule. A test builds one fixture and checks that the three answers agree (Go item 3a).

**The removed mark is durable (R3).**
- The mark is written **per image, right after its own removal** succeeds (or answers `gone`). It is one write transaction that sets `deploys.image_removed_at` for every row with that image and deletes its `managed_images` row.
- It runs on `context.WithoutCancel(ctx)` with a **5 s** bound, so a request cancelled after Docker removed the image still records it.
- **A failed write is never ignored** (today `housekeeping.go:399` drops the error). The image's outcome becomes `removed_unrecorded`. The summary says "N removed, but not recorded: their rollback may show Ready until the next cleanup records them", and the action still returns its output (Docker's change happened). The daily run's summary carries the same words, and `ok` is false.
- **Repair (R3, revised in round 2):** every `managed_images` id that Docker no longer lists is marked removed the same way. It is then truly not on this server, whoever removed it. This also repairs an earlier `removed_unrecorded`. Its guards:
  - **It runs only in `cleanup.run`** (and in `services.remove_versions`), under the `removing` mutex and after the busy check passes. It is a separate step after `plan()`. **`plan()` stays read-only**, because `cleanup.preview` (a read action) shares it, and **the preview writes nothing**.
  - **Read order stays as today** (`housekeeping.go:297-310`): the `managed_images` rows are read **before** `ImageList`. An image recorded after the list was read is therefore never in the set being compared.
  - **No repair on a truncated list.** `ImageList` is capped at 2,000 entries in two places: `agentops.MaxImageList` (`agentops/housekeeping.go:18`, applied at `:80-83`) and `dockerapi.maxImages` (`dockerapi/housekeeping.go:26`, applied at `:46-48`). Today neither cap says it cut anything. `ImageListResult` gains **`truncated bool`**. `dockerapi.ImageList` returns its own flag, the agent handler sets `truncated` when either cap cut entries, and the client passes it through. **When `truncated` is true, the repair is skipped**, because an image missing from a cut list may still be on disk. Cleanup itself still works on the listed images, as today. `services.versions` adds a note when the list was truncated: "Docker has more than 2,000 images; sizes may be missing for some versions."
- This applies to `cleanup.run` and to `services.remove_versions` (D4), through one helper `markRemoved(ctx, imageID) error`.

- `KeepRollbacks` stays as the **default and maximum** (10), and its comment changes.
- The summaries, the `cleanup.preview` text and the confirm dialog text change from "the newest 10 versions" to "the versions each service keeps (its Versions kept setting)".
- **D3a. Cleanup stops pruning Docker's own build cache (accepted by the maintainer).** Today `cleanup.run` calls Docker's `/build/prune` for entries unused for a day. That is the Docker daemon's builder cache. ServerDock's git builds use their own BuildKit container and cache volume, and load images through `/images/load`, which leaves nothing in that cache. So the daemon cache belongs to the user's own `docker build` runs, not to ServerDock. That conflicts with the rule this plan adopts: anything not ServerDock's is shown only.
  - Remove the build-cache part of `cleanup.preview` and `cleanup.run`, including `CleanupOut.build_cache_bytes` and `build_cache_known`. The project is pre-release, so the API changes and the OpenAPI golden is regenerated.
  - **The dead prune code goes too (R6):**
    - `agent.OpBuildCache` and its op table entry (`internal/agent/protocol.go:55,124`);
    - the handler's registration (`internal/agentops/handlers.go:165`) and `handlers.buildCache` with `BuildCacheArgs`, `BuildCacheResult`, `MinBuildCacheUnusedH` and `MaxBuildCacheUnusedH` (`internal/agentops/housekeeping.go:105-127` and the types);
    - the client method `Client.BuildCache` (`internal/agentops/housekeeping.go:182`);
    - `dockerapi.Client.BuildCache`, `BuildCacheUsage` and `BuildCachePrune` (`internal/agent/dockerapi/housekeeping.go`), with their tests (`TestBuildCacheCountsOnlyUnusedEntriesAndPrunesWithUntil`), fakes and any integration test that used them;
    - `HousekeepingOps.BuildCache` and the constant `BuildCacheUnusedH` (`internal/deploy/housekeeping.go:37-38,60`), with the fake in `housekeeping_test.go`.
  - Docker's build cache is read again only through `/system/df` in the new `disk_usage` op (D8), and is never pruned.
  - **Reworded:**
    - the `HousekeepingOut.AutoCleanup` doc (`housekeeping.go:638`): "the daily run removes old images ServerDock pulled that no service keeps";
    - the `cleanup.preview` summary (`housekeeping.go:674`): "What disk cleanup would remove now: images only ServerDock pulled that no live, queued, running or kept rollback version (each service's Versions kept setting) uses. Changes nothing.";
    - the `cleanup.run` summary, `CleanupReason`, and the `cleanup.run` entry in `docs/security.md`.
  - Docker's build cache moves to the Disk use card, with a hint (D9). The CHANGELOG lists this under **Breaking changes**, because the daily run frees less on hosts where someone runs `docker build`.
  - **The minimal web change ships with it in step 1 (R1),** so batch 1 builds and its e2e passes:
    - `web/src/routes/(shell)/settings/housekeeping/+page.svelte` stops reading `build_cache_bytes` and `build_cache_known`. Line 88 checks only `preview.images.length === 0`, the line 96 dialog text drops the build-cache clause, and the line 201 `aria-disabled` test uses only the image count;
    - the `cleanup.preview` and `cleanup.run` mocks in `web/e2e/observe.spec.ts:124-125` drop the two fields;
    - the `Cleanup` type comes from the regenerated `api-types.ts` (and `web/src/lib/observe.ts` if it declares the fields).
    No new UI arrives in batch 1.

#### D4. Deleting versions: `services.versions` and `services.remove_versions`

**`services.versions`** is read risk, read scope, so tokens and MCP can use it. Input `{service}`. It makes one Docker call (`image_list`) plus indexed queries, and needs no cache.

Output:
- `keep_versions`, `live_image_id?`, `total_bytes` (an upper bound), `note` ("Sizes include layers shared with other images, so deleting frees at most this much.").
- `versions[]`, newest first, **only images present on disk** plus the live one. The fields:
  - `image_id`, `refs[]` (the tags, else the recorded reference);
  - `deploys[]` (numbers, newest first) and `last_live_at`;
  - `size?` (absent when Docker does not list the image, never 0);
  - `state`, from `keepSet` (R5), one of:
    - `live`;
    - `in_use`;
    - `kept` (in this service's window);
    - `kept_elsewhere` (outside this service's window, but another service keeps it, so the next cleanup does **not** remove it; `shared_with` names the services);
    - `over_limit` (**no** service keeps it: the next cleanup removes it);
    - `missing` (the live image is gone from disk);
  - `shared_with[]`: other services with a committed, not-removed deploy of this image;
  - `deletable bool` and `why_not?`;
  - `rollback`: `ready`, `pull_again` or `unavailable` (D6).
- Removed versions are **not** listed here. They show in the Deploys table (D6).

A version is **not deletable** when:
- it is `live` or `in_use` ("Live versions and versions a deploy is using are never deleted");
- `shared_with` is not empty ("Also used by shop/web: delete it there, or lower that service's setting"). This keeps the delete within one service, and its effect is easy to explain;
- **any** service job is queued or running: the same rule as `plan()` (`housekeeping.go:273-278`), `jobs` with `state IN ('queued','running') AND lock_key LIKE 'service:%'`. The why_not text is "A deploy, restart or delete is queued or running on this server: versions can be deleted when it ends". A per-service rule is not enough: another service's first deploy has `image_id` NULL until its pull ends, so it could be about to use this very image (R4).

**`services.remove_versions`** is **destructive risk, admin scope**. It follows `cleanup.run` and `services.delete`:
- a session needs a fresh two-factor code (step-up);
- every API token, MCP client and webhook is denied, as the policy does for all destructive actions;
- it has no `System` reason, so it is never unattended and the "Unattended destructive actions" list does not change;
- **Target** is the service reference, and `Confirm` must equal it;
- it is audited intent-first, then outcome, by the registry.

The input is `{service, image_ids?: [1..10 ids], all_but_live?: bool}`, with exactly one of the two set. `Validate` checks the id shape (`sha256:<64 hex>`), removes duplicates, and enforces the cap. `all_but_live` means every deletable version of the service at the moment it runs, including kept ones.

The **dry run** lists "remove image <short id> (#12, also #9; up to 312 MiB)" for each image, and "kept: <reason>" for each one it would refuse.

**How it runs**, synchronously in the request, like `cleanup.run`:
1. It takes `Housekeeping.removing` (a new `sync.Mutex`), which `cleanup.run` takes too, so the two never interleave.
2. It checks the busy rule (any `service:%` job queued or running gives 409 with the why_not text, R4). Then it reads the service's versions through `keepSet` (the D4 read) and decides the set again now. An id that is not one of the service's present versions is refused with 404, so this action can never remove another image.
3. For each image, `ImageRemove`, never forced. Right after each `removed` or `gone`, `markRemoved` runs (D3, R3: detached context, 5 s). The outcomes:
   - `removed`;
   - `gone` (already missing; it is marked removed);
   - `removed_unrecorded`: Docker removed it but the mark could not be written. The summary says so;
   - `refused`: Docker said conflict. The text is "Docker kept it: a container uses it, or it has more than one tag", and the version stays;
   - `failed`: any other error stops the loop with "N removed before it".
4. The disk-use cache is dropped (D8, R8).
5. The output gives the per-image outcomes, `freed_bytes` (an upper bound, the sum of the removed sizes), and a summary such as "2 versions removed (up to 640 MiB); 1 kept: Docker refused it."

**The race with a new rollback:** a rollback queued between the check and the removal pins an image that is about to go. Its pull stage already handles that honestly: it pulls again by digest, or fails `image_gone` while the live version keeps serving (`rundeploy.go:690–711`). No new lock is added. The window is a few milliseconds, and the failure is honest.

#### D5. Service screens

**Service › Settings, "Service settings" form:** a new numeric field.
- Label: "Versions kept for rollback". Hint: "1 to 10. The live version is always kept. Lowering this removes older images at the next cleanup; versions built from git cannot be pulled again."
- It is saved with the form (`services.update`).
- A write-token refusal shows the server's message.

**Service › Overview tab:** a new **"Kept versions"** card under Deploys. It is loaded on mount with one `services.versions` call. There is no polling, and the card has a Refresh button.
- **Header line:** "Keeps the live version and up to 10 others · 7 kept · up to 2.1 GiB". The note says sizes are an upper bound.
- **`ResponsiveTable`** (cards below 900 px). Columns:
  - Version: "#12", with "also #9" on a quiet second line;
  - Image: the reference, as `code`;
  - Size: "312 MiB", or "◌ Unknown";
  - State: a `Badge` with a word and a glyph:
    - "● Live";
    - "… In use";
    - "○ Kept";
    - "○ Kept by shop/web" (`kept_elsewhere`);
    - "▲ Removed at the next cleanup" (`over_limit`, shown only when no service keeps it);
    - "◌ Missing" (the live image is gone);
    - a quiet second line "Also used by shop/web" whenever `shared_with` is not empty;
  - Rollback: "Ready", "Pulls again from <registry host>", or "Not possible once deleted (built here)". The last one warns *before* the delete.
  - Actions: a **"Delete"** button whose hidden-text suffix is " version #12". When the version cannot be deleted, it gets `aria-disabled` and the reason as its description.
- **Footer:** "**Delete all but live** (up to 1.8 GiB)", described by "Keeps only the live version. You confirm with a fresh two-factor code."

**Confirmation:**
- **One version:** a `ConfirmDialog` with these lines:
  - "Delete version #12 of shop/api (image 3f2a…, up to 312 MiB)?";
  - the rollback consequence: "Rolling back to #12 will pull it again from ghcr.io by digest", or "**#12 was built here: it can no longer be rolled back to.**";
  - "Recorded in the audit log."

  The step-up then follows. The UI sends `confirm = <service ref>` after the dialog. One image is a bounded loss, and the server still demands fresh two-factor.
- **All but live:** a `FormDialog`. The user **types the service reference** (the `services.delete` pattern) and sees the list count, the total size, and how many versions become unrollbackable. The step-up then follows.
- **The result is honest:** the live region announces the server's summary, "Done: 2 versions removed (up to 640 MiB); 1 kept: Docker refused it." The card reloads. A `network` error says "may or may not have happened: use Refresh to check."

#### D6. What rollback shows for a deleted version

`DeployItem` (`deploys.list` and `deploys.get`) gains:
- `image_removed bool`: `image_removed_at` is set;
- `rollback?`: present only for a deploy that was live once and is not live now. Its value:
  - `ready`: the image was not removed by ServerDock;
  - `pull_again`: removed, and the deploy has a repo digest that passes `Snapshot.Validate` for its reference, whose host is not `build.ImageHost` (`serverdock.invalid`);
  - `unavailable`: removed, and there is no usable digest (git-built, loaded, or pulled before digests were recorded).

These are pure database reads. **An image removed outside ServerDock** (for example by `docker image prune -a`) is not known until a rollback tries it. The pull stage then pulls again or fails `image_gone`, as today. The field doc says so: "ready means ServerDock did not remove it; Docker may still have lost it."

In the Deploys table:
- `unavailable`: the **Roll back button is replaced** by the text "Image deleted: can't roll back". `canRollBackTo` becomes `was_live && !active && rollback !== 'unavailable'`.
- `pull_again`: the button stays, and `rollbackSpec` adds a dialog line: "Its image was deleted from this server. It will be pulled again from <host> by digest; this fails if the registry no longer has it."
- The Image cell gains a quiet "image deleted" second line.

**Server side**, in `services.rollback`: when the target's `image_removed_at` is set and it has no usable digest, it answers **409** before queueing: "the image of deploy #12 was deleted from this server and was built here (or has no digest), so it cannot be rolled back to; build or deploy again". This uses the same check as `pinned`.

#### D7. The compose and git cases

- **Compose:** each Compose service is a ServerDock service (ADR 0014, decision 4), so it has its own setting (default 10) and its own Kept versions card. The stack page does not change. Re-applying a stack does not touch `keep_versions`, because the reader never sets it.
- **Git-built:** images are tagged `serverdock.invalid/s<service>:b<build>`, are recorded in `managed_images` through the deploy trigger, and have no repo digest. Removing one makes its rollback `unavailable`. The Kept versions card says so **before** the delete ("Not possible once deleted (built here)"), and so do both dialogs. The Builds tab is unchanged, and Build now makes a new image.
- **Shared layers:** every size is Docker's `Size`, which counts layers shared with other images. The UI always says "up to", and the note explains why. Part B's figures use Docker's `/system/df` `LayersSize` for the real total.

### Part B — what uses the disk

#### D8. `housekeeping.disk` (new read action)

- **Read risk, write scope**, like `cleanup.preview`. Write scope rather than read, because a miss makes Docker walk every volume, which costs I/O, and read tokens should not be able to trigger it. MCP is not given it.
- No input. The answer is **kept 60 s**: the age is checked on read, never refreshed by a timer, the same lazy pattern as `system.exposure`.
- **Single-flight (R8):**
  - The computation runs on a **detached context** (`context.WithoutCancel` of the first caller's) with **its own 90 s deadline** (df 60 s, plus two walks of at most 10 s each, plus slack).
  - Every caller, the first included, waits on the shared result **bounded by its own request context**. A caller that leaves does not cancel the work for the others.
  - Only one computation runs at a time. The goroutine exists only while it runs, and it ends at its deadline at the latest (no idle goroutine).
  - **What is cached:** a result is cached only when it is **complete**, meaning every source ended in a definitive answer (a figure, or a definitive "not readable" such as `EACCES`). A result where any source hit its deadline, or the computation's context ended, is returned to the waiting callers as it is (unknown rows say "timed out") but **is not cached**, so the next request tries again.
  - **The cache is dropped** after `cleanup.run`, `services.remove_versions` and `builds.clear_cache` finish (whatever their outcome), so the next view shows the change.
- **Each source has its own deadline**, and each failure marks only its own rows **unknown, never 0**.

| Row (UI words) | Source | Can ServerDock free it? |
|---|---|---|
| **Disk holding ServerDock's data**: total, used, free, and "reserved for the system" | a statfs of `DATA`, computed with **`Frsize`**, the fragment size the block counts are in (R7d). Used is (Blocks − Bfree) × Frsize. Reserved is (Bfree − Bavail) × Frsize, often 5 % on ext4. If `system.host` computes with `Bsize`, it switches to `Frsize` in the same step, so the two pages agree | — |
| **ServerDock's data** (and "of which backups") | a walk of `DATA` summing **allocated blocks** (`st_blocks × 512`). It does not follow symlinks, **does not cross into another file system** (an entry whose `st_dev` differs from the root's is skipped and counted, R7a), and is capped at 200,000 entries and 10 s. Over a cap it reads "at least X" | no. The hint: "Backups: Settings › Backups keeps the newest N" |
| **ServerDock's build cache** | the volume `serverdock-buildkit-cache-<id12>` with ServerDock's builder label, from `/system/df` `Volumes[].UsageData.Size` | **yes: Empty build cache** (D10) |
| **App images ServerDock pulled** (and "kept for rollback" or "not kept") | `/system/df` images whose id is in `managed_images`, split by D3's keep set | **yes**, through Disk cleanup below or each service's Kept versions |
| **Other Docker images** (and "not used by any container") | the other images in `/system/df`. The unused amount is the sum of `Size − SharedSize` where `Containers == 0`, labelled "about" | no. The hint: `docker image ls` and `docker image prune -a` (check first; removes every unused image) |
| **Containers' own files** (and "stopped") | `/system/df` `Containers[].SizeRw` | no. The hint: `docker container prune` |
| **App volumes (ServerDock)** | volumes with this install's `serverdock.instance` label, apart from the build cache | no. The hint: "Your apps' data. Removed only when you delete a service and choose to." |
| **Other Docker volumes** (and "not used by a container") | the rest (`RefCount == 0` for unused). A size of −1 (not a local volume) reads **"◌ size not reported"** | no. The hint: `docker volume ls`, and "`docker volume prune` deletes data" |
| **Docker's build cache** (and "reclaimable") | `/system/df` `BuildCache` (not in use, not shared) | no. The hint: `docker builder prune` |
| **System journal** | a walk of `/var/log/journal` (allocated blocks, the same `st_dev` rule and caps). **Any `EACCES` or missing directory gives "◌ Not readable by ServerDock", never 0** | no. The hint: `journalctl --disk-usage`, `sudo journalctl --vacuum-size=200M` |
| **Other** (system files, logs, swap file, container logs, files ServerDock cannot see) | the remainder: used − (data + Docker total + journal) | no |

**How "Other" is worked out honestly:**
- **Docker's data on this disk?** A `statfs` of Docker's data root is compared with `DATA`'s by `Fsid`. statfs needs no read permission on the directory itself.
  - **The raw path is used (R7d).** The host facts keep only the `CleanText` version of `DockerRootDir`, which is for display and may differ from the real path. The facts gain an unexported raw copy (`dockerapi` already holds `rawRoot`), used only for this statfs and never shown or returned. It must be an absolute, clean path (`filepath.IsAbs` and equal to `filepath.Clean`); anything else counts as unknown.
  - On **another file system**, the Docker rows are shown under a sub-heading "On another disk (Docker's data root)" and are not subtracted.
  - **btrfs (R7c):** subvolumes of one btrfs file system report different `Fsid` values but share one pool. **A different `Fsid` whose `Blocks` and `Bfree` are both identical to `DATA`'s** cannot be told apart, so Other is "◌ Not worked out: Docker's data may share this disk (btrfs subvolumes)". The Docker rows are shown without a disk heading.
  - If the root is **unknown or unreadable**, Other is "◌ Not worked out: could not tell whether Docker's data is on this disk".
- **A capped walk (R7b):** if the `DATA` walk or the subtracted journal walk hit a cap, their figure is "at least X". Other then reads "**at most Y**", where Y = used − (the at-least figures + Docker), with the note "ServerDock's data was not fully counted". If that Y is below 0, Other is "◌ Not worked out".
- The journal is subtracted only when it is readable **and** on the same `Fsid`. Otherwise Other's note says "includes the system journal".
- The Docker total uses `LayersSize` for images, so shared layers are counted once, plus `SizeRw`, the volume sizes and the build cache.
- **If any summand on this disk is unknown**, Other is "◌ Not worked out (… unknown)".
- **If the remainder is negative** (Docker's figures are estimates): from −1 % of used up to 0 it shows 0. Below −1 % it reads "◌ Not worked out: Docker's figures do not add up on this host".
- Inside a container, the walks of `/var/log/journal` and the host `DATA` paths are what the container sees. `system.host` already leaves host-only fields out there. Here the journal row is "not readable" and the Fsid comparison is skipped (Other is not worked out). `docs/security.md` gets one line about this.

**Agent op `disk_usage`** (new, `LocalOnly`, op protocol v1; the remote allowlist is unchanged):
- **Its own op table entry (R10)** in `internal/agent/protocol.go`, next to `OpImageList`: `{Name: OpDiskUsage, MaxResult: 1 << 20, Timeout: diskUsageOpTimeout}`. `diskUsageOpTimeout` is a new **60 s** constant. 1 MiB fits the capped result: at most 2,000 images at about 200 bytes each, plus fixed aggregates. The client refuses a result with more than 2,000 images, like `image_list`.
- It calls `dockerapi.Client.DiskUsage`: one `GET /system/df` with its own **60 s** deadline. Volume sizes make this slow on large volumes.
- The body is **streamed** through `json.Decoder` into minimal structs and capped at 16 MiB. Only these are returned:
  - per image `{id, size, shared_size, containers}`, capped at 2,000 like `image_list`;
  - container aggregates (total, stopped), split by this install's instance label;
  - volume aggregates in three groups (the build cache volume by exact name **and** label; this install's other volumes; the rest), each with `size_known`;
  - build cache total and reclaimable.
- No name, label value or mountpoint of a foreign object leaves the agent.
- The control plane validates every number (≥ 0, or the "unknown" flag), as the removed `BuildCache` client did.

The walks and the statfs run in the control plane through small helpers (`walkBlocks(root, maxEntries, deadline) (bytes int64, capped bool, err error)`, which stays on the root's `st_dev`), with the `DATA` and journal paths fixed in code.

**Output shape:** `{sampled_at, complete bool, disk{total,used,free,reserved}?, rows[{key, bytes?, at_least?, reclaimable?, reclaimable_about?, unknown_reason?, on_other_disk?}], other{bytes?, at_most?, unknown_reason?}}`. Absent means unknown.

#### D8a. Reusable for plan 0022

Plan 0022 (the Docker resources page, being written) will reuse this work, so the pieces are separate:
- `dockerapi.Client.DiskUsage` and the `disk_usage` op return **facts only**, with no ServerDock policy in them. The grouping by this install's labels is a plain label match. A later plan may add an optional input field (for example `detail`) to the op for its own lists, without changing this plan's answer.
- The disk breakdown is a small type in its own file, `internal/deploy/diskuse.go`: `DiskUse{Read(ctx) (DiskUseOut, error); Invalidate()}`, holding the cache and the single-flight. `housekeeping.disk` is a thin action over it, and plan 0022 can call `Read` and `Invalidate` too.
- **Nothing in this plan removes a foreign resource.** Plan 0022's explicit prune-with-preview will be the only path that may.

#### D9. The Housekeeping page

A **"Disk use" card** goes first, above "Disk cleanup".
- It loads when the page opens (the page itself is the request), shows "Reading disk use… (this can take a few seconds)", and has a Refresh button. The 60 s cache keeps it cheap.
- **Top line:** "20.1 of 22.9 GiB used (88 %) · 2.8 GiB free · 1.1 GiB reserved for the system". It is plain text with a `<meter>` (CSP-safe, as `docs/ui.md` requires). From 90 % it shows "▲ High" as a word.
- **A `ResponsiveTable`** with columns What, Size, Can be freed, and How. The How cell is either a button (ServerDock's build cache) or a link (Disk cleanup below, or Settings › Backups), or a hint with the command in `<code>`, introduced by "**ServerDock never removes this.** To check it yourself:". Unknown sizes read "◌ Unknown" or "◌ Not readable by ServerDock", with the reason.
- **Disk cleanup card:**
  - When the preview has nothing to remove, the summary becomes "Nothing ServerDock can remove right now." When the disk is at 80 % or more, the card adds "The disk is 88 % full. **Disk use** above shows what fills it; most of it is not ServerDock's to remove." This links to `#disk-use`.
  - The build-cache sentence goes (D3a).
  - The confirm dialog's "newest 10 versions" text becomes "the versions each service keeps (its Versions kept setting)".

#### D10. "Empty build cache" (ServerDock's own BuildKit cache)

**`builds.clear_cache`** is **mutate risk, admin scope**:
- audited;
- no step-up: it removes a regenerable cache, not user data, and the next build is slower, nothing more;
- admin tokens are allowed;
- no `System` reason, so it is never unattended.

Implementation: `Builder.ClearCache(ctx)`, under `b.mu`:
1. If `active > 0`: 409 "a build is running; try again when it ends".
2. Stop the idle timer and reset **`b.id = ""`** (R9), so no later call reuses the id of a removed container. Then `retire` the BuildKit container if one exists.
   - **`retire` now returns an error (R9).** Today it only logs (`builder.go:143-155`). `stopIdle` and `Sweep` keep logging it as now. `ClearCache` returns it: "the BuildKit container could not be stopped or removed, so the cache was not touched: <cleaned reason>" (503). The volume is not removed in that case.
3. `VolumeRemove(volume)`, not forced, only after an inspect confirms ServerDock's builder label. The outcomes:
   - "not found" counts as done;
   - **a conflict (the volume is in use) is reported honestly** as 409: "Docker kept the build cache volume: a container still uses it. Nothing was removed." It is never reported as success;
   - any other error is 503, with the cleaned reason.
4. Output: `{removed bool, was_bytes?}`. `was_bytes` comes from the cached disk answer when there is one, so "about 1.4 GiB freed" is honest. The disk-use cache is dropped afterwards, whatever the outcome (R8).

A build queued afterwards takes `b.mu` after this call returns and creates the volume again (the existing path).

The UI shows a `ConfirmDialog`: "Empty ServerDock's build cache (about 1.4 GiB)? The next git build downloads and builds everything again, so it takes longer. Nothing else changes." After it, the card reloads (the cache entry is dropped first).

#### D11. No background work

- No timer or ticker is added, and nothing runs at idle.
- `housekeeping.disk` and `services.versions` run only because a request asked. The single-flight computation of `housekeeping.disk` runs in **one goroutine that exists only while a computation runs**, ending within its 90 s deadline (R8), so a request that leaves early does not cancel it for the others. The architecture lazy list records this.
- The daily cleanup's work changes only by D3: a different keep set, and no daemon build-cache prune.

### API and RPC summary

| Action | Change | Risk / scope |
|---|---|---|
| `services.create`, `services.update` | + `keep_versions` (1–10). Lowering it needs admin | mutate / write (a fresh admin session to lower) |
| `services.get`, `services.list` | + `keep_versions` | read |
| `services.versions` | new | read / read |
| `services.remove_versions` | new. Target is the service reference, and `Confirm` must equal it | **destructive / admin**: fresh 2FA, tokens and MCP denied |
| `deploys.list`, `deploys.get` | + `image_removed`, `rollback` | read |
| `services.rollback` | 409 up front for a removed image with no usable digest | unchanged |
| `cleanup.preview`, `cleanup.run` | the per-service keep window through `keepSet`. The daemon build-cache part and the `build_cache_*` fields are removed (D3a). The durable `image_removed_at` mark, with the `removed_unrecorded` outcome. Drops the disk-use cache | unchanged |
| `housekeeping.disk` | new, kept 60 s (complete results only), single-flight on a detached context | read / write |
| `builds.clear_cache` | new | mutate / admin |
| agent op `disk_usage` | new, `LocalOnly`, its own op table entry (`MaxResult` 1 MiB, 60 s) | — |
| agent op `build_cache` | **removed** with its handler, client and dockerapi calls (D3a, R6) | — |

Regenerate the OpenAPI golden and `api-types.ts` with `make openapi` and `make web-types`.

## Footprint budget

| Item | Expected | Gate |
|---|---|---|
| Idle RAM (S2, S4) | **No change.** No goroutine, timer or cache that lives at idle. The disk cache holds about 2 KB of aggregates for 60 s and is then garbage. | ADR 0008 bench, batch 2 |
| Idle CPU | **No change.** Nothing runs unless a page asks. | bench |
| Per request | `services.versions`: one `image_list` plus indexed queries (`deploys_image`, the window query over ≤ 200 deploy rows per service). `housekeeping.disk` miss: one `/system/df` (≤ 60 s, Docker's I/O, not ServerDock's RAM; streamed decode, transient ≤ about 4 MiB at 2,000 images), two bounded walks (≤ 200,000 entries, ≤ 10 s each), two statfs calls. At most one miss a minute. | Unit tests pin the caps and the TTL. `EXPLAIN QUERY PLAN` for the window and the `image_id` updates goes in the PR. |
| Daily run | Same or less work: the build-cache prune call is gone. The keep query is one window query. | — |
| Go binary | About +30 KB gzip, with no new module. The ceiling is 22 MB; 21.79 MB was measured. | The PR states the delta. |
| SPA JS | **Measured, with its own entry (maintainer-approved raise, 2026-12-11).** Expected about +2.5 KB gzip: the Kept versions card and its two dialogs (about 1.4 KB), the settings field and the rollback changes (about 0.3 KB), the Disk use card and Empty build cache (about 0.9 KB). It reuses `ResponsiveTable`, `Badge`, `ConfirmDialog`, `FormDialog`, `StepUpDialog`, `sizeText` and `withStepUp`, with no new component or library. | `size-check.mjs` |
| SPA CSS | About +0.3 KB, inside the existing 8 KB CSS allowance. | `size-check.mjs` |
| Disk | New database columns: 8 bytes per deploy row and 1 per service. | — |

**JS budget, how the UI fits.** The budget is full: 251,487 B used of `BUDGET` 251,500. On 2026-12-11 the maintainer approved raising it for this plan, so step 6:
1. **Measures** the total gzip JS before and after the batch 3 UI (`size-check.mjs`), on the same build.
2. Adds **`JS_TRACKS.versionsAndDisk` = E**, where E is the measured delta rounded **up** to the next 100 B. The comment names the plan, the screens and the measured figure, as the other entries do.
3. Sets **`BUDGET` = the smallest multiple of 500 B that is at least 251,500 + E** (R10). The margin (`BUDGET` − 251,500 − E) is therefore always under 500 B and never needs a separate cap. There is one hard rule: **`BUDGET` − 251,500 ≤ 3,000**, so `BUDGET` ≤ 254,500. Because `JS_BASELINE` + `JS_ALLOWANCE` equals 251,500 today, the per-track gate stays below the hard budget.

   Example: a measured delta of 2,437 B gives E = 2,500 and `BUDGET` = 254,000.

   The reason is recorded in the comment above `BUDGET` in `web/scripts/size-limits.mjs` and in the "SPA first load" row of `docs/architecture.md` (line 342, rewritten so it lists both raises: plan 0017 and 0018's 1.5 KB, then this one): "plan 0019: per-service Versions kept with delete, the Disk use breakdown and Empty build cache, needed before v0.1.0 so small servers can free disk honestly; maintainer approved 2026-12-11".

   **The `shieldPhase1` comment** (`size-limits.mjs:46-48`) says "the hard BUDGET (251,500) was raised for it and is not raised again". It is rewritten so it stays true: "the hard BUDGET was raised to 251,500 for it; plan 0019 raised it once more, separately approved by the maintainer (2026-12-11)". The comment above `BUDGET` (lines 6-10) is rewritten the same way.
4. If E would be **over 3,000 B**, the implementer cuts code until it fits, and does not raise further. Cut in this order:
   - merge the hint column into one shared note under the table;
   - drop the "also #n" line;
   - drop the separate dialog for a single version, so both paths use the typed-reference dialog.

**Docs.** In `docs/architecture.md`:
- the lazy list adds "`housekeeping.disk` (kept 60 s when complete, one `/system/df` and two bounded walks per miss; single-flight in one goroutine that exists only while a computation runs, at most 90 s; dropped after a cleanup, a version delete or Empty build cache)";
- the Daily housekeeping row's `cleanup.run` text drops "one build cache prune" and says "per-service versions kept (1–10)";
- the "SPA first load" row is rewritten as in step 3 of the JS budget above.

## Security notes

- **Docker socket calls (all `LocalOnly`):**
  - `disk_usage` is a read. It returns aggregates and image ids only, with no foreign names, labels or paths.
  - `ImageRemove` keeps its existing guards: an id that matches `sha256:<64 hex>`, **never forced** (Docker refuses an image any container uses, in any state), and only ids that the service's own present versions contain. Those are ids in `managed_images`, so ServerDock never removes an image it did not pull or build.
  - `VolumeRemove` for the build cache: the exact name **and** ServerDock's builder label are inspected first, never forced, and only while no build runs.
  - No new remote op. The remote allowlist and its test are unchanged. The `build_cache` op, which could prune Docker's own build cache, is **removed** (D3a), so the agent surface shrinks by one destructive op.
- **Destructive actions:**
  - `services.remove_versions` is destructive and admin-scoped: fresh two-factor, `Confirm` equal to the service reference, every token, MCP client and webhook denied, intent and outcome audit rows. It has no `System` reason, so the unattended list is unchanged.
  - `cleanup.run` stays the only unattended image removal. Its reason text and the `docs/security.md` entry change for D3 and D3a: per-service keep, and no daemon build cache. `TestEveryUnattendedDestructiveActionIsListedInTheThreatModel` still passes.
  - Lowering `keep_versions` with a write token is refused (D2).
  - `builds.clear_cache` is a mutate (a cache, not data). It is audited and admin-only.
- **Never deleting what is not ServerDock's** is the rule for Part B: the foreign rows have no action, only a hint with a command the user runs. The hints are fixed strings in the SPA, never built from host data.
- **New inputs:** image ids (shape-checked, capped at 10, and each must be one of the service's present versions) and `keep_versions` (1–10, a database CHECK). The filesystem walks use paths fixed in code, do not follow symlinks, stay on the root's file system (`st_dev`), and are bounded. The raw Docker root used for statfs comes from the Docker daemon. It must be an absolute, clean path, is never shown or returned, and is only passed to `statfs`. Errors never return paths (as in plan 0017). "Not readable" is the only thing said.
- **What tokens and MCP can newly read:** `services.versions` (image refs, ids and sizes, the same kind of data `deploys.list` already returns) and `keep_versions`. `housekeeping.disk` needs write scope and is not given to MCP. It reveals aggregate sizes, including the journal size. The `docs/security.md` action lines list them.
- **Honesty:** sizes are always "up to". "Not readable" or "unknown" is never 0. "Other" is never invented. The rollback state is honest about what ServerDock knows (D6).
- `security` review is **required** for batches 1 and 2: a new destructive action, Docker removals, a new agent op, a scope rule on a setting, and the threat-model text.

## Steps

There are three batches. Each is one PR with one combined review (the lighter review process). Each step fits one implementer session.

### Batch 1 — versions kept (Go)

**Step 1. Setting, cleanup window, honest rollback.**
- Migration `0014_keep_versions.sql` (D2), **with the backfill** (R2).
- `keep_versions` on create, update (the admin rule for lowering), get and list.
- `keepSet` (R5) and the D3 keep window in `plan`.
- `markRemoved` (R3): per image, on a detached 5 s context, with the `removed_unrecorded` outcome, and the repair pass in `cleanup.run` only (never in `plan()` or the preview), skipped when the image list is `truncated`.
- `ImageListResult.truncated`, set by both 2,000 caps (`dockerapi` and `agentops`).
- **D3a:**
  - remove the daemon build-cache part of cleanup, with the reworded `CleanupReason`, the `AutoCleanup` doc and the preview and run summaries;
  - **delete the dead code** (R6): `OpBuildCache` and its op table entry, the handler and its registration, the client, `dockerapi.BuildCache` and `BuildCachePrune`, `HousekeepingOps.BuildCache`, `BuildCacheUnusedH`, and their tests and fakes.
- **The minimal web change** (R1): the three spots on the Housekeeping page (lines 88, 96 and 201) and the `observe.spec.ts:124-125` mocks, so `make web` and the e2e suite pass at the end of batch 1.
- `DeployItem.image_removed` and `rollback`, and the `services.rollback` 409 (D6).
- `docs/security.md` `cleanup.run` entry; the OpenAPI golden and `api-types.ts`.
- Test: Go items 1–6 (with 3a), and the existing Housekeeping e2e tests (`observe.spec.ts`) pass.

**Step 2. `services.versions` and `services.remove_versions`.**
- D4 read and remove through `keepSet`, the global busy rule (R4), `markRemoved`, the `removing` mutex shared with `cleanup.run`, and the dry run.
- The `docs/security.md` action lines; the golden and types.
- Test: Go items 7–11.

### Batch 2 — disk use (Go)

**Step 3. `disk_usage` op, `housekeeping.disk`, `builds.clear_cache`.**
- `dockerapi.DiskUsage` (streamed, capped), the `disk_usage` op with its own op table entry (R10), and its client validation.
- The raw Docker root in the host facts (R7d).
- `diskuse.go` (`DiskUse`, D8a): the `st_dev`-bound walks, statfs with `Frsize` and the Fsid and btrfs rules, the capped-walk "at most" rule, the 60 s cache of complete results, the detached single-flight (R8), invalidation hooks in `cleanup.run` and `remove_versions`, and the Other rules.
- `retire` returning an error, `Builder.ClearCache` (with the `b.id` reset and the honest conflict, R9), and `builds.clear_cache`.
- The `docs/architecture.md` lazy-list and daily-row lines, the `docs/security.md` lines, the golden and types.
- Bench: S2 and S4 idle RSS and CPU against `main` (median of 3), and the binary delta.
- Test: Go items 12–17.

### Batch 3 — screens, budget, docs (web)

**Step 0 (before step 4; it may run during batches 1–2). Mockups.**
- An HTML mockup of:
  - the Kept versions card (desktop and 390 px), with all states and both dialogs;
  - the settings field;
  - the Deploys row with "Image deleted: can't roll back";
  - the Disk use card, with the 88 % case, "Not readable", "On another disk", "Not worked out" and Empty build cache.
- It is labelled as a preview and goes in `docs/design/versions-disk/`.
- **The maintainer signs it off visually before step 4 starts.**

**Step 4. Service screens.**
- D5 and D6 in the web:
  - the settings field;
  - the Kept versions card, with its delete flows (step-up, both dialogs, honest results);
  - the Deploys table's rollback states;
  - the `rollbackSpec` line;
  - `canRollBackTo`.
- Test: e2e items 1–6.

**Step 5. Housekeeping screens.**
- D9 and D10 in the web: the Disk use card, the Empty build cache flow, the cleanup summary and link, and the dialog text.
- Test: e2e items 7–10.

**Step 6. Budget, docs, screenshots.**
- Measure, then add `JS_TRACKS.versionsAndDisk` and set `BUDGET` by the rule above. Record the reason in the comment above `BUDGET`, **rewrite the `shieldPhase1` comment** (`size-limits.mjs:46-48`), and rewrite the "SPA first load" row at `docs/architecture.md:342`.
- **`docs/features.md`:**
  - §7, the disk cleanup row: "old images (per-service versions kept, 1–10), with a disk-use breakdown; never removes what ServerDock did not pull";
  - §2, the rollback row: add "a deleted version's image is pulled again by digest, or rollback says it is unavailable".
- **Website Features page** (`site/src/pages/features/index.astro`):
  - the `rollback` card text: "Each service keeps the images of its newest versions (1 to 10, your choice; 10 by default) and the last 10 deploy logs. See each kept version's size and delete old ones; a deleted version is pulled again by digest, or marked as not rollbackable when it was built on the server.";
  - the M8 text adds "a breakdown of what uses the disk".
- **CHANGELOG `## Unreleased`:** a "Versions kept and disk use (plan 0019)" section, with a **Breaking changes** line for D3a (the daily cleanup no longer prunes Docker's own build cache) and for the `CleanupOut` fields that were removed.
- **Screenshots:** mock the new actions in `screens.capture.ts`, and add a service view with the Kept versions card if the capture list has a service view. Put the batch screenshots in `docs/design/versions-disk/shots/`.
- Test: e2e item 11, and the capture.

## Test plan

**Go unit and integration** (`go test ./...`, `make lint`, the OpenAPI golden):

1. **Migration:** an existing service gets 10. A CHECK refuses 0 and 11. The `deploys_image_back` trigger clears `image_removed_at` on all rows of an image when a new deploy records it, and does not loop. A compat fixture from 0013 migrates. **Backfill (R2):** in a 0013 fixture, a deploy whose image has no `managed_images` row (cleanup removed it earlier) has `image_removed_at` set after the migration. One that still has a row, and one with a NULL or non-`sha256:` `image_id`, stay NULL. Its rollback state then reads `pull_again` or `unavailable`, not `ready`.
2. **Setting scope:** a write token raises 5 → 8; a write token and an admin token lowering 8 → 5 are denied with the text; a session without fresh 2FA is `mfa_required`; only a fresh admin session can lower; the value is validated 1–10.
3. **Keep window** (`TestCleanupKeepsPerServiceVersions`):
   - With keep 2 and six distinct images, cleanup keeps the live image plus the newest two others.
   - Redeploys of one image take one slot.
   - An image kept by service A but outside B's window is kept.
   - Queued and running images are kept, including a queued rollback whose `image_id` is NULL but whose snapshot names it.
   - Images already marked removed do not take a slot.
   - The existing `TestCleanupKeepsLiveRollbackAndForeignImages` and `TestCleanupLeavesImagesAloneDuringAJob` still pass.

   3a. **One keep set (R5), `TestKeepSetAgreesEverywhere`:** one fixture has three services, a shared image kept by A but outside B's window, an image no one keeps, and live and in-use images. Then all of these hold:
   - the ids `cleanup.preview` would remove are exactly the images `services.versions` marks `over_limit` (across all services), and exactly the Part B "not kept" split;
   - the shared image is `kept_elsewhere` on B, never `over_limit`, and not in the preview.
4. **D3a:**
   - the cleanup has no build-cache path left: `HousekeepingOps` has no `BuildCache`, and the summaries never mention build cache;
   - `agent.OpBuildCache` is gone from the op table, and an old client calling `build_cache` gets the unknown-op answer (the op table test);
   - `go vet` and `make lint` show no unused code.
5. **`image_removed_at` and its durability (R3):**
   - it is set for `removed` and `gone`, and left unset for `refused`;
   - each image's mark is written right after its own removal: the fake fails the third removal, and the first two are already marked;
   - a request context cancelled right after Docker removed an image still leaves it marked (the write uses `WithoutCancel`);
   - a failing mark write gives `removed_unrecorded`, and the summary says so (also the daily run's summary, with `ok` false). The error is never dropped;
   - in `cleanup.run`, the repair pass marks a `managed_images` id that Docker no longer lists, and makes no Docker call for it;
   - **`cleanup.preview` writes nothing** (round 2): with an id that Docker does not list, a preview leaves `deploys.image_removed_at` and `managed_images` unchanged (row counts and values compared before and after), and the same `cleanup.run` call then marks it;
   - **truncated list** (round 2): `dockerapi.ImageList` with more than 2,000 images returns `truncated` true; the agent handler's cap sets it too; the client passes it through. With `truncated` true, `cleanup.run` marks no missing id. With it false, the same fixture is marked;
   - the read order: `managed_images` is read before `ImageList`, so an image recorded between the two reads is not marked (the fake inserts a row during `ImageList`);
   - the repair runs only after the busy check passes, under `removing`;
   - all of this holds for `cleanup.run` and `remove_versions`.
6. **Rollback honesty:**
   - `rollback` is `ready`, `pull_again` (a registry image with a digest) or `unavailable` (git-built with `serverdock.invalid`, or no digest);
   - `services.rollback` to `unavailable` answers 409 before any job row;
   - `pull_again` queues, and the existing `TestRollbackWithTheLocalImageRemovedPullsByDigest` passes.
7. **`services.versions`:**
   - Only present images plus the live one are listed.
   - `size` is absent when Docker does not list the image.
   - The states `live`, `in_use`, `kept`, `kept_elsewhere` (a shared image kept by another service) and `over_limit` (after lowering, only when no service keeps the image).
   - `shared_with` names the other service.
   - `deletable` and `why_not` for each refusal.
   - A read token is allowed.
8. **`services.remove_versions` policy:**
   - every API token (admin included), MCP and webhook is denied;
   - a session without fresh 2FA gets `mfa_required`;
   - the wrong `Confirm` gets `confirm`;
   - audit has an intent and an outcome row;
   - the action is not in the unattended list.
9. **Remove rules:**
   - a live, in-use or shared image, or an id that is not one of the service's present versions, is refused (404 for a foreign id) and `ImageRemove` is never called for it;
   - `all_but_live` removes exactly the deletable set;
   - a Docker conflict gives `refused` and leaves the rows unmarked;
   - another error stops with "N removed before it";
   - `ImageRemove` is never called with force (the fake asserts it).
10. **Concurrency and the busy rule (R4):**
    - `remove_versions` and `cleanup.run` serialize on `removing` (`-race`);
    - a queued or running `service:%` job **of any service** refuses the remove with 409 and the why_not text "A deploy, restart or delete is queued or running on this server…", and `services.versions` marks every version not deletable with that reason;
    - the motivating case: **another service's first deploy, queued, with `image_id` still NULL**, refuses the remove, and `ImageRemove` is never called;
    - with no job, the remove runs.
11. **Validate:** a bad id shape, more than 10 ids, both or neither of `image_ids` and `all_but_live`.
12. **`DiskUsage` (dockerapi):**
    - a fixture `/system/df` decodes into aggregates;
    - a volume with `Size: -1` gives `size_known: false`;
    - the build cache volume is recognised only by name **and** label (a same-name volume without the label goes to "other");
    - a body over 16 MiB is refused;
    - the 60 s deadline;
    - no foreign name appears in the result.
13. **Op validation:** negative numbers, or more than 2,000 images, give `bad(...)`. The op is `LocalOnly` (the remote allowlist test). Its op table entry has `MaxResult` 1 MiB and the 60 s timeout (a table test pins both). A result over `MaxResult` is refused.
14. **Walks:**
    - `walkBlocks` sums `st_blocks`;
    - symlinks are not followed;
    - **an entry on another file system is skipped** (a fake `st_dev` through an injected `lstat`, since a real mount needs root), so a bind mount or tmpfs under the root never counts (R7a);
    - the entry and time caps give `capped` ("at least");
    - an `EACCES` root or subdirectory gives an error, so the row reads "not readable" and **never 0** (a temp directory with mode 000, skipped as root).
15. **Other:**
    - the same Fsid subtracts Docker;
    - a different Fsid moves the Docker rows under "on another disk";
    - an unknown Docker root, or an unknown summand, gives "not worked out";
    - a small negative remainder gives 0, and a large negative gives "not worked out";
    - an unreadable journal on the same disk gives the "includes the system journal" note;
    - **a capped `DATA` walk** gives Other "at most Y" with the note, or "not worked out" when Y < 0 (R7b);
    - **btrfs:** a different `Fsid` with identical `Blocks` and `Bfree` gives "not worked out", while a different `Fsid` with different counts gives "on another disk" (R7c);
    - **statfs gets the raw root:** a root whose display form differs from the raw form (control characters cleaned) is statfs'd by its raw path. A relative or unclean raw path counts as unknown. The figures use `Frsize`: a fake with `Bsize` ≠ `Frsize` gives the `Frsize` result, and `system.host` agrees (R7d).
16. **Cache and single-flight (R8):**
    - within 60 s no second df or walk (the fake counts calls);
    - after 60 s it reads again;
    - two concurrent callers produce one df;
    - **the first caller's context is cancelled mid-computation:** the second caller still gets the full result, and the computation was not cancelled;
    - **a result where df hit its deadline**, or one where the detached context ended, is returned but **not cached**: the next call reads again;
    - `cleanup.run`, `remove_versions` and `builds.clear_cache` each drop the cache, so the next call reads again;
    - the goroutine count returns to its baseline after each computation and is stable over 100 calls, with no goroutine left at idle;
    - a read token is denied and a write token is allowed.
17. **`builds.clear_cache` (R9):**
    - refused while a build is active;
    - otherwise it retires the container (if any) and removes the volume after the label check, never forced;
    - "not found" counts as done;
    - **`retire` fails** (the fake's stop or remove errors): the action answers 503 with the text, `VolumeRemove` is never called, and `stopIdle` and `Sweep` still only log;
    - **the volume is in use** (the fake's `VolumeRemove` answers conflict): 409 "Docker kept the build cache volume…", never success;
    - `b.id` is empty after the call (also after a failure past the retire step), and the next build inspects again and creates the container and the volume (the existing builder fake);
    - audited; a write token is denied.

**Playwright** (mocked actions, all eight projects, zero axe and zero CSP violations):

1. The settings field saves `keep_versions`. A server refusal (write token lowering) shows its message. The hint text is present.
2. Kept versions card:
   - columns, states and badges (word and glyph);
   - "◌ Unknown" for an absent size;
   - "up to" totals;
   - the 390 and 320 px card lists with `dt` labels;
   - no sideways scroll.
3. Delete one version:
   - the dialog names #, image and size;
   - a built-here version warns "can no longer be rolled back to";
   - step-up is asked;
   - the request sends `confirm` equal to the service reference;
   - the live region announces the server summary;
   - the card reloads;
   - a `network` error gives "may or may not have happened".
4. Delete all but live: typing anything other than the exact reference blocks it. The count, the size and the unrollbackable count show. The step-up and result flow is the same.
5. A non-deletable row: the Delete button is `aria-disabled` and described by the reason, and activating it sends no request.
6. Deploys table:
   - `unavailable` replaces Roll back with "Image deleted: can't roll back";
   - `pull_again` keeps the button, and the dialog shows the pull-again line;
   - the "image deleted" second line shows.
7. Disk use card:
   - the 88 % mock shows the top line, the `<meter>`, "▲ High" at 90 %, and every row;
   - "◌ Not readable by ServerDock" for the journal;
   - "On another disk";
   - "◌ Not worked out";
   - "at least" for a capped walk;
   - **no row ever shows "0 B" for an unknown value**.
8. The foreign rows have **no button**, only a hint with `<code>`. Only ServerDock's build cache has a button.
9. Empty build cache: the confirm dialog text; the 409 "a build is running" message; the success message; the card reloads.
10. The cleanup card: "Nothing ServerDock can remove right now", plus the 80 %+ pointer that links to `#disk-use` and moves focus there. No build-cache sentence remains.
11. **Size and idle:** `size-check` passes with `versionsAndDisk` and the raised `BUDGET`, which is a multiple of 500 and ≤ 254,500. A unit test in `web/scripts` checks that `JS_BASELINE + JS_ALLOWANCE ≤ BUDGET`. The idle request count stays at zero over 30 s on both pages.

**Visual:** desktop 1440 and 1280, phone 390 and 320, in light, dark and forced colours, beside the step 0 mockup. All go in the batch 3 PR.

**Manual check on a 1 GB VPS** (the maintainer's test host, after batch 3):
- Disk use against `df -h /var/lib/serverdock`, `sudo du -sh /var/lib/serverdock`, `docker system df -v`, `sudo journalctl --disk-usage` and `docker volume ls`. The rows should match within rounding, and "Other" should be plausible (or honestly "not worked out").
- The 88 % case: the page explains the disk use instead of only "Nothing to remove".
- Set a service to keep 2. Clean up now removes the older images (`docker image ls`). The Kept versions card and the Deploys table agree.
- Delete one registry version, then roll back to it: it pulls again by digest. Delete a git-built version: Roll back is replaced by the honest text, and the API answers 409.
- Empty build cache: `docker volume ls` no longer lists the cache volume. The next build recreates it.
- `serverdock bench`: S2 idle RSS and CPU unchanged within noise.

## Recommended defaults (accepted by the maintainer)

| Question | Recommendation |
|---|---|
| Range and default | **1–10 per service, default 10** (today's behaviour). The live version is always kept on top. |
| Global default in Housekeeping | **No.** Per service only (D2). |
| What a version is | One image, counted once however many deploys used it (D1). |
| When lowering takes effect | At the next cleanup, daily or Clean up now. Lowering needs admin; a write token may raise (D2). |
| Delete confirmation | Fresh two-factor always. One version: a confirm dialog. All but live: type the service reference. Tokens and MCP are always denied (D4, D5). |
| Rollback to a deleted version | Registry images are pulled again by digest. Git-built or no digest: "unavailable", warned before the delete, and refused with 409 (D6). |
| Shared images | Not deletable from one service while another service uses them. Sizes are "up to" (D4, D7). |
| Disk use loading | When Housekeeping opens and on Refresh. Kept 60 s, single-flight, no background work (D8, D11). |
| One-click actions | **Only ServerDock's own**: Empty build cache (D10) and the existing image cleanup. Everything else is shown with a hint and never removed. |
| Docker's own build cache in cleanup | **Stop pruning it** (D3a). It is not ServerDock's. Breaking, and noted in the CHANGELOG. |
| Unreadable figures | "◌ Not readable by ServerDock" or "◌ Not worked out", never 0 (D8). |
| JS budget | Its own measured `versionsAndDisk` entry (rounded up to 100 B). `BUDGET` becomes the next multiple of 500 B that holds it, at most +3,000 B in all (maintainer approved, 2026-12-11). |

## Reviews

| Batch | Steps | Required reviews |
|---|---|---|
| 1 | 1, 2 | `reviewer`; **`security`** (the destructive `services.remove_versions` and its policy, the `keep_versions` scope rule, `ImageRemove` guards, the reworded `cleanup.run` threat-model entry); **`systems`** (the per-service keep window and its union across services, the `image_removed_at` trigger, the race between a rollback and a removal, the shared mutex with the daily cleanup) |
| 2 | 3 | `reviewer`; **`security`** (the new `disk_usage` op is `LocalOnly`, foreign data stays in the agent, the walk paths and bounds, the build cache volume removal); **`footprint`** (the per-request cost, the 60 s cache, single-flight, the bench, the binary delta, the lazy-list and daily-row lines) |
| 3 | 0, 4, 5, 6 | `reviewer`; **`accessibility`** (the tables and card lists, disabled Delete buttons with reasons, both dialogs and the step-up, live-region results, the `<meter>` with a word at High, focus moving to `#disk-use`, 44 px targets); **`footprint`** (the measured `versionsAndDisk` entry, the `BUDGET` raise and its recorded reason, CSS); and a **visual design review with screenshots** against the step 0 mockup, signed off by the maintainer |

Batch 1's `systems` review also covers `keepSet`, the durable mark with its repair pass, and the global busy rule. Batch 2's `systems` angle (single-flight on a detached context, what is cached) is covered by `footprint` and `reviewer`. `reviewer` may bring in `systems`.

## Review round 1

The review came back CHANGES NEEDED with 10 items. The maintainer accepted D3a, which stays. Each item is resolved as follows.

| # | Item | Resolution | Where |
|---|---|---|---|
| 1 | Removing `build_cache_*` breaks the batch 1 web build | Step 1 carries the minimal web change: Housekeeping page lines 88, 96 and 201, and the `observe.spec.ts:124-125` mocks. Batch 1 builds, and its e2e passes | D3a, step 1 |
| 2 | Migration must backfill `image_removed_at` | The backfill `UPDATE` (images with no `managed_images` row) is in `0014`, and Go item 1 tests it | D2, Go 1 |
| 3 | The removed mark must be durable | `markRemoved` per image, right after each removal, on `context.WithoutCancel` with a 5 s bound. A failed write gives `removed_unrecorded` in the outcome and summary, never ignored. A repair pass marks ids that Docker no longer lists. Applies to `cleanup.run` and `remove_versions` | D3, D4, Go 5 |
| 4 | `remove_versions` needs cleanup's busy rule | Refused while any `service:%` job is queued or running (as `plan()`), with new why_not text. The NULL-`image_id` first deploy is tested | D4, Go 10 |
| 5 | `over_limit` is false for shared images | New `kept_elsewhere` state. `over_limit` appears only when no service keeps the image. One `keepSet` function feeds `cleanup.preview`, `services.versions` and the Part B split. `TestKeepSetAgreesEverywhere` checks they agree | D3, D4, D5, D8, Go 3a |
| 6 | D3a must remove the dead prune code | `OpBuildCache` and its op table entry, the handler and registration, the client, `dockerapi.BuildCache` and `BuildCachePrune`, `HousekeepingOps.BuildCache` and `BuildCacheUnusedH` are deleted with their tests. The `AutoCleanup` doc and the preview summary are reworded | D3a, step 1, Go 4 |
| 7 | "Other" can still be wrong | (a) walks stay on the root's `st_dev`; (b) a capped walk makes Other "at most Y", or "not worked out"; (c) a different Fsid with identical Blocks and Bfree gives "not worked out" (btrfs); (d) statfs uses the raw Docker root (validated, never shown) and `Frsize`, with `system.host` aligned | D8, Go 14, 15 |
| 8 | Single-flight | It runs on a detached context with its own 90 s deadline, and waiters are bounded by their own contexts. Only complete results are cached. The cache is dropped after `cleanup.run`, `remove_versions` and `builds.clear_cache` | D8, D11, Go 16 |
| 9 | ClearCache | `retire` returns an error (only `ClearCache` acts on it). A volume-in-use conflict is an honest 409. `b.id` is reset | D10, Go 17 |
| 10 | Budget and op details | `BUDGET` is the next multiple of 500 B at or above 251,500 + E (E is the measured delta rounded up to 100 B), at most 254,500, so there is no rounding contradiction. Step 6 rewrites the `shieldPhase1` comment, the comment above `BUDGET` and `docs/architecture.md:342`. `disk_usage` has its own op table entry (`MaxResult` 1 MiB for ≤ 2,000 images, 60 s timeout) | Footprint, step 6, D8, Go 13 |

## Review round 2

The re-review confirmed all 10 round-1 fixes and asked for two changes to the new repair pass.

| # | Item | Resolution | Where |
|---|---|---|---|
| 1 | The image list is cut at 2,000 with no flag, so the repair could mark images that are still on disk | `ImageListResult` gains `truncated bool`, set by both caps (`dockerapi.maxImages` and `agentops.MaxImageList`), and the repair is skipped when it is true. Today's read order is kept: `managed_images` is read before `ImageList`. `services.versions` notes the truncation. Go item 5 tests the flag, the skip and the read order | D3 (repair), step 1, Go 5 |
| 2 | The repair must not run in `cleanup.preview` | The repair is a separate step that runs only in `cleanup.run` (and `remove_versions`), under `removing`, after the busy check. `plan()` stays read-only. Go item 5 asserts that a preview writes nothing | D3 (repair), step 1, Go 5 |

Also added in round 1: **plan 0022** (the Docker resources page, being written) will reuse the `disk_usage` op and the `DiskUse` breakdown type. Its explicit prune-with-preview is the only path that may touch foreign resources (Out of scope, D8a).

## Review round 3 (security and systems, batches 1-2): what changed

- `services.versions`: `rollback` is as on `deploys.list` (`ready` for every listed non-live version, left out for the live one); the new `if_deleted` (`pull_again` or `unavailable`) is the delete warning, decided per deploy (`pull_again` only when every deploy of the image has a pullable digest). Batch 3 UI: read `if_deleted` for the warning, not `rollback`.
- Repair pass: skipped when a live image is missing from Docker's list ("repair skipped: Docker's image list looks incomplete"); runs right after the plan in `cleanup.run`; each write is guarded (no deploy of the image created since the list was read, no queued or running job, checked inside the transaction); it sets only the mark, never deletes `managed_images` rows.
- The busy rule runs before every image removal in `cleanup.run` and `services.remove_versions` ("a deploy started: N removed, the rest is left for the next run").
- Disk use: a flight from before an Invalidate is not reused or cached; a panic gives an incomplete answer; a flight older than 90 s + 30 s is given up on; incomplete answers are kept 15 s.
- Lowering Versions kept needs a signed-in admin session with fresh 2FA (see D2 above); `remove_versions` refuses an id ServerDock never recorded; `builds.clear_cache` shows fixed text in its 503s and bounds the volume removal at 5 minutes.
