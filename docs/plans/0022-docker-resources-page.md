# Plan 0022 — The Docker page: what Docker runs on this server, and prune with preview

**Status:** APPROVED (reviewer, 2026-12-11), revised after review round 1 (see the table at the end).

**Author:** planner (AI) · **Date:** 2026-12-11

**Roadmap:** the maintainer wants this in **v0.1.0, before the first release**. It serves the `docs/features.md` row "Docker resources view: all containers, images, volumes, networks on a server (incl. ones ServerDock didn't create), prune with preview", which moves from **P2 to P1 for the local server**. The Phase 2 roadmap line ("Docker resources view per server") stays for remote servers. It also finishes the story plan 0019 starts: 0019 shows *how much* disk foreign Docker objects use; this page shows *which* objects they are and lets an admin remove them on purpose.

**Related plans in this worktree (none edited by this plan):**
- **0019** (versions kept and disk use): this plan reuses its `disk_usage` op and `housekeeping.disk` action (the optional disk summary, D9), its single-flight helper, its `Housekeeping.removing` mutex, its `deploys_image` index and its `managed_images` handling. It **reconciles with 0019 D3a** (D10 below). It depends on 0019 batches 1 and 2 being merged first.
- **0020** (UX polish): this plan uses 0020's compact-row table pattern and does not change `ResponsiveTable` itself. 0020 was not in the worktree when this was written. The pattern is assumed to be "a two-line cell (main value, quiet second line), `cardsWhenTight`, no sideways scroll". If 0020 defines it differently, this plan follows 0020.
- **0021** (auto-update, still being written): nothing here overlaps its work. They share the binary and JS budgets (Footprint).
- **ADR numbers are fixed:** 0020 takes ADR 0023, 0021 takes ADR 0024, and this plan takes **ADR 0025**.

**Binding inputs:**
- `CLAUDE.md`, `docs/architecture.md` (footprint budgets, Background work, the lazy list), `docs/security.md` (rules 1, 5, 6, 7, 9, the A4 and A6 tables, "Unattended destructive actions"), `docs/ui.md`, `docs/features.md`.
- Code at `main` (`9819485`):
  - `internal/agent/dockerapi/containers.go`: `ContainerList` (a `call` with the 4 MiB body cap, `ourLabels`), `ContainerRemove` (**`v=1`: it removes anonymous volumes**);
  - `internal/agent/dockerapi/images.go` and `housekeeping.go`: `ImageList` (2,000 cap), `ImageRemove` (by id, never forced). **0019 D3a/R6 deletes `BuildCache`, `BuildCacheUsage`, `BuildCachePrune` and the `build_cache` op**, so this plan does not use them: it adds its own build-cache read and prune (D8, D9);
  - `internal/agent/dockerapi/volumes.go` and `network.go`: `VolumeInspect`, `VolumeRemove` (never forced, 5 min deadline), `ourLabels`;
  - `internal/agent/protocol.go`: the op table (`RemoteOK` false by default, `MaxResult`, `Timeout`); `internal/agentops/types.go` (`MaxList = 1000`), `internal/agentops/housekeeping.go`;
  - `internal/actions/policy.go`: the risk table (destructive = admin + fresh 2FA + `Confirm == Target`; tokens denied for destructive; MCP read-only and only `ScopeRead`; the system actor only with a `System` reason);
  - `internal/deploy/housekeeping.go`: `cleanup.preview` and `cleanup.run` (Target `images`, `System: CleanupReason`);
  - `internal/build/builder.go`: `serverdock.builder` labels, the cache volume;
  - `web/src/routes/(shell)/+layout.svelte` (the sidebar), `web/src/lib/ResponsiveTable.svelte`, `web/scripts/size-limits.mjs`.
- Memory rules: UI work starts from a mockup and ends with a visual review with screenshots. Use the lighter review process: steps are batched, with one combined review per batch. One combined PR at the end. Every PR updates the website data and screenshots.

## Goal

A **Docker** page that shows, read-only, everything Docker holds on this server: containers, images, volumes and networks, including what ServerDock did not create. Each object says whether it is ServerDock's (with a link to its service) or not. The page's only write is **prune with preview**: an admin reviews exactly what would go, ticks it, types a confirmation, and gives a fresh two-factor code. The removal checks every item again and removes only what was previewed and ticked.

## Out of scope

- **Any action on a single foreign container**: start, stop, restart, delete, exec, logs, inspect, edit. D11 recommends what to allow later.
- **Remote servers** (Phase 2). Every new op is `LocalOnly`, and the remote allowlist and its test do not change.
- **ServerDock's own objects in prune.** Service containers and volumes, rollback images (`managed_images`), the BuildKit container, image and cache volume, and project networks are never offered. They have their own tools: the reconciler, service delete, Housekeeping cleanup, 0019's Kept versions, and 0019's Empty build cache.
- **"Prune everything"** (a `docker system prune` equivalent). Each kind has its own preview and confirmation.
- **Any background work**: no polling, ticker or periodic Docker call. The one timer is the cache drop in D3, which exists only for 45 s after a read.
- **Container environment, command line, labels outside the allowlist, volume driver options, mountpoints and bind-mount host paths.** These are never read into a result (D5).
- **MCP access** to the inventory (open question 9).
- Adopting foreign containers as services (`docs/features.md` P2 row "Adopt existing Compose stacks/containers").
- Image vulnerability data, image layers and history, network IPAM details, and volume contents.
- Changing what the daily housekeeping job does. 0019 already defines it.

## Design

### D1. Where the page lives: a sidebar item, "Docker"

**Recommendation: a sidebar item named "Docker", placed after Databases and before ShieldDock.** The route is `/docker`, with one route per tab (D7).

- It is an inventory of the server. People open it while investigating ("what fills my disk?", "what is this container?"). Settings is where ServerDock itself is configured, and Settings › Housekeeping is about ServerDock's own data. Putting a host-wide view under Settings would hide it and blur that line.
- 0019's Disk use card links here from its foreign rows (step 7), and the Overview's disk ring can link here later. A sidebar entry gives those links an obvious place to land.
- The cost is one more sidebar item (six in all) and one icon (about 150 B of SVG). The phone menu gets one more row.

### D2. Who can read it: admin scope, not MCP

`docker.inventory` is **read risk, `ScopeAdmin`**. So it is open to a signed-in admin and to admin tokens, and denied to read and write tokens. MCP is denied too, because the registry lets MCP run only `ScopeRead` actions.

- Why admin and not read: the page lists software the operator runs beside ServerDock, its names, images, published ports and Compose project names. That is host reconnaissance data, beyond ServerDock's own services that `services.list` already shows. It also costs the Docker daemon real work (D3).
- Why not `AuditRead`: the data holds no secrets (D5), and an audit row per page open would be noise.

### D3. One read on page open, cached, no polling

**`docker.inventory`** takes no required input, plus an optional `fresh: bool`. It returns all four lists in one answer, so switching tabs costs nothing.

- **Cache:** the answer is kept **45 s**.
  - The page asks once when it opens. Tab switches use the loaded data.
  - **Refresh** sends `fresh: true`. That skips the cache only when the cached answer is older than **10 s**, so pressing Refresh again and again cannot hammer Docker. The page always shows "Read at 10:42:05 UTC" (`sampled_at`).
- **Single-flight:** a second caller during a miss waits for the same result, bounded by its own request context. This uses 0019's single-flight helper (`internal/deploy/diskuse.go`). Step 2 moves that helper to a small shared package if 0019 left it private.
- **What is cached is the classified form only:** the action's output (D6 applied, the agent's raw result already dropped), not the op result. Its worst case at the caps is bounded in D4 (at most 2 MiB, or the caps are lowered).
- **Dropping the cache:** 0019's 2 KB answer can stay in memory until the next read. This answer can be up to 2 MiB on a very large host (D4), so it must not stay in memory forever after one page visit. A **`time.AfterFunc(45 s)`** clears it.
  - The timer exists only while an answer is cached. It is created by the read that fills the cache, and stopped and replaced by the next fill.
  - **Generation guard:** each fill increments a generation counter, and its callback captures that number. The callback clears the entry only if the cache still holds that generation. So a callback that fires late (`Stop` returned false) after a newer fill can never clear the newer answer.
  - It gets a row in Background work (Footprint).
  - The alternative was a `weak.Pointer`, which the GC may clear. It was rejected because the timing would be unpredictable, which makes it harder to test.
- **Deadlines:** the op makes four list calls, each bounded at 30 s by the Docker client. The op's own timeout is **2 minutes**.
- **No volume sizes in this read.** Docker can report volume sizes only through `/system/df`, which walks every local volume and can take minutes on a large one. Sizes therefore come on demand (D6).

### D4. Agent op `docker_inventory` (new, `LocalOnly`, op protocol v1)

**`dockerapi` gains four streaming list calls.** They bypass `call`'s 4 MiB body cap, which a host with 500 Compose containers can exceed. Each one uses `streamWith` plus a `json.Decoder`, reads the array **one element at a time** into a minimal struct, and caps the body at 16 MiB like 0019's `DiskUsage`.

| Call | Docker endpoint | Fields read (nothing else is decoded) |
|---|---|---|
| `ContainerListAll` | `GET /containers/json?all=1` | `Id`, `Names`, `Image`, `ImageID`, `State`, `Status`, `Created`, `Ports` (IP, private, public, type), `Labels` (D5 allowlist only, plus a "has any `serverdock.*` key" flag computed with `policy.IsReservedLabelKey` *before* anything is dropped), `Mounts` (**`Type` and `Name` only, for `Type == "volume"`**), and the `NetworkSettings.Networks` names |
| `ImageListShared` | `GET /images/json?shared-size=1` (API 1.42 and later; older APIs omit the parameter, and `shared_size` is then unknown) | `Id`, `RepoTags`, `RepoDigests` (count only), `Size`, `SharedSize`, `Created`, the `serverdock.*` key flag |
| `VolumeListAll` | `GET /volumes` | `Name`, `Driver`, `CreatedAt`, `Scope`, `Labels` (the `serverdock.*` labels via `ourLabels`, plus the flag). **Never `Options` or `Mountpoint`.** |
| `NetworkListAll` | `GET /networks` | `Id`, `Name`, `Driver`, `Scope`, `Internal`, `Created`, `Labels` (as for volumes) |

**The op result** (`agentops.InventoryResult`):

- **Caps:**
  - 1,000 containers, 1,000 images, 1,000 volumes and 250 networks. Each list carries `total` and `truncated`. Docker returns containers and images newest first, so the cap keeps the newest; the UI says so.
  - Text is cleaned and cut with `agent.CleanText`: names 128 bytes, image references 256, the status text 64, Compose values 128.
  - At most 4 tags per image are **shown** (with `tags_more`); this display cap has nothing to do with removal, which uses the tag-list hash (D8). At most 8 published ports, 8 networks and 8 volume names per container.
- **Size:** `MaxResult` is **4 MiB**. The worst case at the caps is estimated at about 3 MiB for the op result, and 500 containers plus 500 images come to about 0.4 MiB (both measured in step 1).
- **Typed client:** the control plane checks every reply like the other ops. Ids must be 64-hex (`sha256:` for images), numbers must be ≥ 0 or the unknown flag, list lengths must be within the caps, and text is cleaned again. Anything else is `bad(...)`.

**Measuring the memory cost (step 1, required).** A test gated by `SD_MEASURE=1` runs against the real daemon:
- It creates **500 containers** with `docker create` of a small image, each with 12 Compose-style labels and 2 volumes, and **500 distinct images** with `POST /commit` of one created container.
- It reads `runtime/metrics` heap-in-use before the op, at its peak (sampled), after the action's JSON encode, and after one GC. It also reads RSS through `internal/memstat`.
- **Targets at 500 + 500:**
  - transient peak heap ≤ 12 MiB;
  - the cached answer ≤ 1 MiB;
  - RSS within 4 MB of the baseline 60 s after the cache dropped.
- **A second run at the caps** (1,000 containers, 1,000 images, 1,000 volumes, 250 networks), with every text field at its maximum length (names 128 bytes, references 256, 4 tags, 8 ports, 8 networks and 8 volume names per container). It may use a fake Docker that streams generated JSON, because 1,000 real images of maximum-length names are slow to create. It measures the worst-case op result, the peak heap and the **cached classified answer**.
  - **Targets at the caps:** cached answer ≤ 2 MiB, peak heap ≤ 24 MiB.
  - If the cached answer is over 2 MiB, the implementer lowers the caps (first images and volumes to 500, then the text caps) until it fits, and the plan and the UI wording follow.
- Both runs' numbers go in the PR. **`docs/architecture.md` states the worst case** (the cached size and the peak at the caps) in the lazy list line, not only the typical case. If a peak target fails, the implementer lowers the caps before raising anything.

### D5. What is never returned (secrets and hostile text)

Container environment variables, command lines, labels and volume options can all hold secrets: a `DATABASE_URL` in the env, `--password=…` in a command, a token in a label, an NFS password in a volume's `o=` option. **The rule is "never read", not "redact afterwards":** the decode structs have no field for them.

- **Env:** never read. The list endpoint does not return env, and no per-container inspect is made.
- **Command, entrypoint, args:** not read.
- **Labels:**
  - Only an **allowlist** is returned: `com.docker.compose.project`, `com.docker.compose.service` and `com.docker.compose.oneoff`.
  - ServerDock's own `serverdock.*` labels are used **inside** the control plane to classify the object (D6), and are never sent to the browser.
  - Nothing else is returned, not even a count.
- **Volumes:** no `Options`, no `Mountpoint`. Containers' bind mounts are skipped entirely (no host paths).
- **Images:** no labels, no `Config`. Digests are counted, not listed.
- **Hostile text:** every name, tag, status and Compose value is attacker-controlled (any container can name itself anything). It passes through `agent.CleanText` in the agent and again in the typed client (which drops C0 and C1 controls, bidi overrides and format characters). The SPA renders it as text only. The sentinel test (Go test 6) plants a secret in an env value, a label, a command argument and a volume option, and fails if the secret appears in any response, audit row or log.

### D6. Classifying each object ("Managed by")

The control plane classifies each object from the agent's facts and its own database:

| Class (UI word) | Rule | Link | Prunable |
|---|---|---|---|
| **ServerDock: `<project>/<service>`** | a container or volume of this install (`serverdock.instance` = `meta.install_id`), with its service id resolved to a row; an image in `managed_images` (its services come from the `deploys_image` index, at most 3 names plus "and N more"); a project network | yes, to the service page | **no** |
| **ServerDock: builder** | the `serverdock.builder` labels (the BuildKit container), the cache volume by exact name **and** label, and the pinned BuildKit image by its recorded id | Settings › Builds | **no** |
| **ServerDock: no longer in use** | this install's labels, with a service id that has no row (an orphan the next resync removes) | — | **no** (the reconciler owns it) |
| **Another ServerDock install** | any `serverdock.*` key with another instance id, or with dropped (unclean) `serverdock.*` labels | — | **no** |
| **Docker's own** | the networks `bridge`, `host` and `none`, and swarm's `ingress` and `docker_gwbridge` | — | **no** |
| **Not ServerDock's** | everything else | — | yes, when unused (D8) |

Images tagged `serverdock.invalid/…` are always ServerDock's, even when `managed_images` has no row for them.

**Used by** is worked out from the one container list:
- an image's users are the containers whose `ImageID` equals the image's id;
- a volume's users are the containers with a volume mount of that name;
- a network's users are the containers that list it.

**Containers in every state count as users.** That matches Docker: a stopped container keeps its image, volumes and networks. Up to 5 names are shown, plus "and N more".

**When the container list was cut** (more than 1,000 containers, `containers_truncated`), "used by" cannot be trusted: a user may be among the containers that were not listed. Then:
- every image, volume and network shows **"◌ Unknown (container list cut)"** in Used by, never "Not used by any container";
- the clean-up bar counts for images, volumes and networks say "◌ Unknown until you open the preview";
- the previews of those kinds do **not** use the inventory's list. They take each candidate's users from **filtered per-item reads** (`GET /containers/json?all=1&filters={"ancestor"|"volume"|"network":[…]}`, the same reads the removal re-check uses, D9), bounded by the 200-item preview cap and the preview's own deadline.

### D7. Screens

**Shared rules:** the panel-v2 look, tokens only, and one breakpoint at 900 px.
- From 900 px a real table. It must not scroll sideways at **1456 px** (content width about 1,160 px) or at 1280 px, using 0020's compact-row pattern: two-line cells, so each table has 5 columns.
- Below 900 px, card lists (`ResponsiveTable`, `cardsWhenTight`).
- The mockup is in [docs/design/docker-page/](../design/docker-page/) (step 0).

**Page frame** (`/docker` redirects to `/docker/containers`):
- **Heading** "Docker". The sub-line: "Everything Docker runs on this server, including what ServerDock did not create · Read at 10:42:05 UTC". Then a **Refresh** button.
- **A short note**, always shown: "Read-only. ServerDock removes something here only when you review it, tick it, and confirm with a two-factor code. Its daily cleanup never touches what ServerDock did not create."
- **Tabs** are links in a `<nav aria-label="Docker resources">` with `aria-current="page"`, the pattern of the service tabs. The labels carry the counts: "Containers (14)", "Images (22)", "Volumes (9)", "Networks (6)". A layout load fetches the inventory once, and the child routes read it, so a tab switch sends no request.
- **Toolbar**, on every tab:
  - a labelled search box ("Filter by name, image or Compose project"), client-side, matching any visible text;
  - a **"Show"** select: All, ServerDock's, Not ServerDock's;
  - on Containers only, a **"State"** select: Any, Running, Stopped;
  - one persistent `role="status"` line, "Showing 14 of 14", updated 500 ms after typing stops.
- **Rows:**
  - The first **100** matching rows are rendered. A **"Show 100 more"** button adds the next 100 and moves focus to the first new row.
  - Both of `ResponsiveTable`'s representations are in the DOM, so 1,000 rows would mean 2,000 DOM subtrees.
  - When the server truncated a list, a line says "Showing the newest 1,000 of 1,240 containers (Docker's order). Filters apply to these only."
- **A clean-up bar** above each table: a button per prune kind of that tab, with its count, for example "Review stopped containers (3)". The count comes from the inventory, worked out with the same rules as the preview. With nothing to clean, it says "Nothing to clean up here" and shows no button.
- **States:** loading ("Reading Docker…"); Docker not answering ("Status unknown: could not read Docker. Use Refresh to try again.", never an empty list); a partial answer (one list failed: that tab says unknown, and the others show).

**Containers tab** (5 columns):

| Column | Main line | Second line |
|---|---|---|
| Name | the name | Compose: `<project>` / `<service>` |
| State | Badge: "● Running", "○ Stopped", "◆ Restarting", "◌ Paused", "▲ Dead" (word and glyph) | Docker's own status text, for example "Up 3 hours (healthy)" or "Exited (137) 2 days ago". That covers uptime, without a per-container inspect |
| Image | the `repo:tag` as `<code>` with `<wbr>` | — |
| Ports | "0.0.0.0:8080 → 80/tcp", up to 2, then "and N more"; "None published" | — |
| Managed by | "ServerDock: shop/api" (a link) or "Not ServerDock's" | — |

**Images tab** (5 columns):

| Column | Main line | Second line |
|---|---|---|
| Image | `repo:tag`, or "Untagged (dangling)" | the short id, "and 2 more tags" |
| Size | "142 MB" | "about 31 MB of it shared" when known |
| Created | the date in UTC | — |
| Used by | names, or "Not used by any container" | — |
| Managed by | the D6 word | — |

Under the table: "Sizes include layers that images share, so they add up to more than the disk holds. **Disk use** in Settings › Housekeeping has Docker's real total."

**Volumes tab** (5 columns):

| Column | Main line | Second line |
|---|---|---|
| Name | the name | "anonymous" for a 64-hex name |
| Driver | `local`, or the driver name | — |
| Size | "◌ Not read yet" | — |
| Used by | names, or "Not used by any container" | — |
| Managed by | the D6 word | — |

A **"Show sizes"** button above the table calls `docker.volume_sizes` (D9):
- it says "Reading volume sizes… this can take a while on large volumes";
- it fills the column;
- a volume Docker does not size (a non-local driver, size −1) reads "◌ Not reported by Docker", **never 0**.
- A volume whose driver is not `local`, or whose `CreatedAt` is empty, shows "not offered: driver `<x>`" (or "not offered: no creation time") in its Managed by second line, because it can never be pruned (D8).

**Networks tab** (4 columns):

| Column | Main line | Second line |
|---|---|---|
| Name | the name | "internal" when set |
| Driver | `bridge`, `overlay` and so on | the scope |
| Attached containers | names, or "None" | — |
| Managed by | the D6 word, including "Docker's own" | — |

**Optional disk summary.** A disclosure at the top of the page, "Disk use by Docker", closed by default. Opening it calls 0019's **`housekeeping.disk`** (the same action, so its 60 s cache and single-flight are shared). It shows only the Docker rows: images (`LayersSize`), containers' own files, volumes, build cache, each with its reclaimable part, and a link to the full breakdown. It loads nothing until it is opened, because a miss of `housekeeping.disk` walks volumes. **If the JS budget is tight, this is cut first** (Footprint).

### D8. Prune: five previews, one write

The five kinds, and what "unused" means for each. These rules are the same in the preview, in the inventory's counts, and in the re-check at removal:

| Kind | Listed when | Never listed | Preselected |
|---|---|---|---|
| **Stopped containers** (`containers`) | Not ServerDock's (D6), and state is `exited`, `created` or `dead` | running, restarting, paused, removing; any ServerDock class | **yes, all** |
| **Unused images** (`images`) | Not ServerDock's, and no container in any state uses it. Each item is marked "dangling (untagged)" or "tagged" | in `managed_images`, `serverdock.invalid/…`, the BuildKit image, anything used by a container | **dangling only**. Tagged ones are listed unticked, with "can be pulled again from its registry" when the tag has a registry host |
| **Unused volumes** (`volumes`) | Not ServerDock's, **`Driver == "local"` and a non-empty `CreatedAt`**, and no container in any state mounts it | this install's volumes, **detached service volumes included** (data kept on purpose), the build cache volume, another install's volumes, **any volume of another driver or with no creation time** (shown in the inventory as "not offered: driver `<x>`": a plugin volume may live on remote storage that other hosts share, and without `CreatedAt` there is no fingerprint) | **never** |
| **Unused networks** (`networks`) | Not ServerDock's, not Docker's own, and no container in any state lists it | project and app networks, predefined and swarm networks | **yes, all** |
| **Docker's build cache** (`build_cache`) | exactly the records `/build/prune` removes with the flags this plan sends (below): not in use, last used before the cutoff, **all records, shared and internal ones included** | — (this is the daemon's builder cache. ServerDock's own BuildKit cache is 0019's Empty build cache) | the one aggregate item, ticked |

**`docker.prune_preview`** is **read risk, `ScopeAdmin`**. Input `{kind}`. It reads Docker and is never served from the inventory cache, but:
- it is **single-flight per kind**: a second caller for the same kind during a read waits for the same result, bounded by its own context;
- it has a **10 s floor per kind**: an answer under 10 s old is returned as is (with its `sampled_at`). Admin tokens may call it, and `size=1` and the volume df make Docker do real work, so a loop must not be able to hammer the daemon.

The output:
- `sampled_at`;
- `items[]`, at most **200** (with `total` and `truncated`; the dialog says "the first 200; run it again for the rest"). Each item has:
  - `ref`: the container id, image id, volume name or network id;
  - `fingerprint`: the creation time (`Created`/`CreatedAt`). **For images, the fingerprint is instead `tags_sha256`: the lowercase hex SHA-256 of the image's full tag list, sorted and joined by `\n`** (an untagged image hashes the empty string). That keeps every item about the same small size however many tags an image has, so 200 items always fit in the registry's 64 KiB `MaxInputBytes` (`internal/actions/actions.go`, `MaxInputBytes` and the check in `Invoke`). It also removes any cap on the number of tags;
  - a display `label`;
  - `bytes?` and `bytes_known`;
  - `detail`: for example "Exited (0) 3 months ago · Compose: blog", "dangling", or "not used by any container";
  - `preselect`;
- `bytes_estimate` (with "about"/"up to" wording rules);
- for `build_cache`, `entries`, `bytes` and `cutoff` (the read time).

What each kind's preview reads:
- **containers:** `GET /containers/json?all=1&size=1&filters={"status":["exited","created","dead"]}`. `size=1` makes Docker add up each listed container's writable layer, so the filter keeps that cost to the stopped ones. `SizeRw` is the estimate: the writable layer is what removing the container frees, and **its anonymous volumes are kept** (D9).
- **images:** the inventory reads, made fresh. Each image's estimate is `Size − SharedSize` ("about"). With `SharedSize` unknown it is `Size` ("up to").
- **volumes:** `docker.volume_sizes` (D9), made fresh unless that answer is under 60 s old. Only `local` volumes with a `CreatedAt` are candidates.
- **networks:** no size. The note says "Networks use no disk space."
- **images, volumes and networks with a cut container list:** users come from filtered per-item reads (D6).
- **build cache:** a new `dockerapi.BuildCacheRecords` read, placed next to `BuildCachePruneUntil` (0019 R6 deletes the old `BuildCache`). It makes one `GET /system/df?type=build-cache` and decodes each record into a struct with **only** `ID`, `InUse`, `Shared`, `Type`, `Size`, `CreatedAt` and `LastUsedAt`. **There is no `Description` field**, because descriptions hold `RUN` command lines, which can hold build-time secrets. 0019's `disk_usage` aggregates are not reused: they do not apply this plan's cutoff rule.
  - **The preview counts exactly the set the prune removes:** records not in use and last used before the cutoff, **shared and internal records included**, because the prune sends `all=true` and no `shared`, `private` or `type` filter (D9). The preview applies the same predicate to the decoded records as the daemon applies, so the count and size agree with what `/build/prune` removes.
  - The preview says "214 cache entries not in use, about 3.4 GB" and the oldest and newest last-used dates.

**`docker.prune`** is **destructive risk, `ScopeAdmin`**:
- **No `System` reason:**
  - the `SystemInvoker` is denied by the registry, so it is never unattended;
  - it never appears in the "Unattended destructive actions" list. The list gets a line saying so on purpose (step 4).
- The registry denies **every API token** (admin included), **MCP** and webhooks. A signed-in admin needs a **fresh two-factor code**.
- **Input:** `{kind, items: [{ref, fingerprint}] (1..200; volumes 1..20), cutoff? (build_cache only)}`. `Validate` checks:
  - the ref shape per kind: 64-hex container and network ids, `sha256:<64 hex>` images, volume names per `isName`;
  - the fingerprints: RFC 3339 times, or for images a 64-hex `tags_sha256`;
  - no duplicates, and the caps.
  - **Size bound:** the largest item is a 128-byte volume name plus a time, about 200 B with the JSON keys. So 200 items come to about 40 KiB, under the registry's 64 KiB `MaxInputBytes`, whatever the images' tags are. Go test 15 pins this with 200 items at the maximum length.
- **Target and the typed confirmation** (`Confirm` must equal `Target`, as the registry already enforces):
  - **The Target is built from the input as sent:** `N` is `len(items)` in the request, never the number left after the server's own drops. The admin confirms the number they ticked, and every one of those items gets a per-item outcome (step 2 below), so the confirmed count always equals the number of outcomes returned.
  - `containers`, `images`, `networks`: `prune <N> <kind>`, for example `prune 3 containers`. Typing the count makes the admin read it.
  - `build_cache`: `prune build cache`.
  - **`volumes`, the stronger form (data loss):**
    - With exactly one volume, the Target is **the volume's name**.
    - With more, it is `delete <N> volumes`.
    - In both cases the dialog also needs a ticked "I understand: the data in these volumes is deleted for good, and ServerDock has no backup of it" (client-side; the server rule is the Target plus the 20-item cap).
- **Audit:** intent first, then outcome, written by the registry. The intent row records the input, which is the exact list (refs, labels are not in the input, fingerprints); none of it is secret (D5). `AuditExtra` adds `{kind, count}`. The outcome row records the per-item outcomes.

**How it runs**, synchronously in the request, like `cleanup.run` and 0019's `services.remove_versions`:

1. **One removal at a time.**
   - It takes 0019's `Housekeeping.removing` mutex with **`TryLock`**. When the mutex is busy, the answer is 409: "a cleanup or another removal is running; try again when it ends". So a Docker-page prune, `cleanup.run` and `services.remove_versions` never interleave.
   - The sets are disjoint, but serialising is simpler to reason about than proving they are.
   - **A prune can hold the mutex for up to 10 minutes** (the total bound below), so the other holders must not block on it. **Step 4 changes 0019's code:**
     - `services.remove_versions` takes the mutex with `TryLock` too, and answers 409 with the same text.
     - `cleanup.run` run by a user ("Clean up now") does the same.
     - `cleanup.run` run by **the daily housekeeping job** waits for the mutex, bounded by its own context (the job's deadline). If the context ends first, the task records **"skipped: a removal was running"** in the housekeeping summary and removes nothing. It is not an error, and the next daily run tries again.
2. **The control plane's own checks:**
   - It drops any item that is ServerDock's by its database: an image in `managed_images`, a volume or network name of this install. **A dropped item is not silently left out:** it gets the per-item outcome `kept: "it is ServerDock's"` in the result, in its input position, and counts in `kept`.
   - It reads `meta.install_id` for the agent.
   - It **never adds** an item, and the agent only ever receives items from the input.
3. **For each item, in input order:** one agent op, `docker_remove_foreign` (D9), with a per-item bound. The outcome is one of:
   - `removed`;
   - `gone`: already missing; counted as done;
   - `kept` with a reason in fixed words: "running now", "in use now" (with the user's name), "changed since the preview", "it is ServerDock's", or "Docker refused: <cleaned, cut text>";
   - an error that is not about the item (Docker unreachable, a timeout with unknown outcome) **stops the loop**: "Stopped: N removed before it; the rest were not tried."
4. **Total time bound: 10 minutes.** Past it, the rest are "not tried (time limit)" and the summary says so.
5. **Output:**
   - the per-item outcomes;
   - `removed`, `kept` and `not_tried` counts;
   - `freed_estimate`: the sum of the previewed estimates of the removed items, worded "about" or "up to";
   - for `build_cache`, Docker's `SpaceReclaimed`, which is an actual figure;
   - a `summary` sentence, for example "Done: 3 containers removed (about 210 MB). 1 kept: it is running now."
6. **After the call:** the inventory cache is dropped (and its timer stopped). So the page's reload after a prune always reads fresh.

### D9. The removal re-checks, in the agent

**`docker_remove_foreign`** is a new `LocalOnly` agent op. Input `{kind, ref, fingerprint, instance_id}`.

**It re-checks everything itself** before it touches Docker. The control plane is not trusted here: the agent is the last line before an irreversible call. **Every rule applies to the object's current state, read in the same op:**

| Kind | Re-check (all must hold) | Removal |
|---|---|---|
| containers | Inspect by full id. The `Created` time equals the fingerprint. **No `serverdock.*` key at all** (the flag from before label dropping). State is `exited`, `created` or `dead`. | **`DELETE /containers/{id}?v=0&force=0`**, a new `ContainerRemoveKeep`. **`v=0` keeps its anonymous volumes**, unlike the existing `ContainerRemove` (`v=1`, correct only for ServerDock's own containers). The kept volumes then show as unused volumes, with the stronger confirmation. This matches `docker container prune`. |
| images | Inspect by id. No `serverdock.*` label, and no tag under `serverdock.invalid/`. **No container in any state uses it**: a fresh `GET /containers/json?all=1&filters={"ancestor":[id]}`, checked against `ImageID` exactly, because `ancestor` also matches descendants. **The SHA-256 of the image's current full tag list (sorted, joined by `\n`) equals the fingerprint's `tags_sha256`.** This check comes **first, before any untag**: if any current tag is not covered by the previewed list (a tag added, or one removed and another added), the hash differs and **no tag at all is removed**. The outcome is "kept: its tags changed since the preview". | With **no tags** (the hash of the empty list): `DELETE /images/{id}?force=0&noprune=0` (the existing `ImageRemove`). **With tags:** every current tag, in sorted order, with `DELETE /images/{repo:tag}?force=0`, a new `ImageUntag` that checks each reference with `validRef`. Removing the last tag removes the image. Docker refuses an image with several tags by id without force, which is why tags are removed one by one and force is never used. **A half-done untag is reported honestly:** if an untag after the first one fails, the loop over this image's tags stops. The outcome is `kept` with the exact count, for example "kept: 1 of 2 tags removed, then Docker refused: <cleaned, cut text>". If the failure is not about the image (Docker unreachable), the whole prune stops (D8 step 3) with the same count in this item's outcome. The tags already removed are not put back, and the outcome says so. |
| volumes | `VolumeInspect`. **`Driver == "local"` and `CreatedAt` is not empty**, and `CreatedAt` equals the fingerprint. **No `serverdock.*` key.** Not the build cache volume name. **No container in any state mounts it**: `GET /containers/json?all=1&filters={"volume":[name]}`, and the count must be zero. Any other driver, or an empty `CreatedAt`, gives "kept: not offered: driver `<x>`" (or "no creation time"). | `VolumeRemove` (never forced, 5 min deadline). A timeout means the outcome is unknown, so it inspects again: missing means `removed`, present means the loop stops. |
| networks | Inspect by full id. The name and `Created` equal the fingerprint. Not predefined (`bridge`, `host`, `none`) and not swarm-scoped. **No `serverdock.*` key.** **No container in any state references it**: `GET /containers/json?all=1&filters={"network":[id]}`, and the count must be zero. Docker itself allows removing a network that only stopped containers use, and those containers then cannot start, so this check matters. | `DELETE /networks/{id}`, a new `NetworkRemoveForeign`, separate from the ServerDock network removal so neither one's rules leak into the other. |
| build_cache | `cutoff` is in the past, and no older than 1 hour (an older preview must be run again). | A new `dockerapi.BuildCachePruneUntil` (0019 R6 deletes the old `BuildCachePrune`): `POST /build/prune?all=true` with `filters={"until":["<now − cutoff, in seconds>s"]}` and **no** `shared`, `private`, `type` or `inuse` filter. It removes only records **last used before the preview was read**, shared and internal records included, which is exactly the set the preview counted (D8). Records created or used since the preview survive. Records in use are never pruned by Docker. Docker's `SpaceReclaimed` is returned. **Step 1 verifies against a real daemon:** (a) that `all=true` with no other filter removes shared and internal records and that the preview's predicate counts exactly what is removed (count and bytes, in an integration test with shared and internal records present); (b) that `until` accepts a seconds duration and compares against each record's last use (or its creation time when it was never used); (c) whether the `id` filter matches record ids exactly. If the `id` filter is exact, the preview's record ids are sent instead (capped at 1,000) and this row is updated. If (a) or (b) differs from this text, the step updates both the preview predicate and this row before batch 2. |

**No-race argument (for `systems`):**
- Ids are unique and never reused, and creation times pin names. So "changed since the preview" catches a volume or network that was deleted and created again under the same name.
- Between the agent's re-check and Docker's removal there is a window of milliseconds:
  - Docker itself refuses a running container, an image used by any container, and a volume used by any container (no force, so a 409). Those cases are safe whatever happens in the window.
  - The one Docker-side gap is a **network** that a container is attached to inside the window. Docker refuses the removal when the container is running (active endpoint). If the container is only created, Docker may remove the network, and that container then cannot start. **Accepted and documented:** the window is milliseconds, and it needs a container to be created in it on a network that has no other users.
- **`volume_sizes`** is read risk, `ScopeAdmin`, with no input. It makes one `GET /system/df?type=volume` (API 1.42 and later, own 2-minute deadline), through an agent op `docker_volume_sizes` that returns `{name, size, size_known}` pairs only (capped at 1,000). The answer is kept 60 s, single-flight. **It shares a one-slot "df gate" with 0019's `disk_usage`**, so two volume walks never run at once (a second one waits on the gate, bounded by its context). Step 3 adds the gate in the control plane, around both callers.

### D10. How this fits plan 0019 D3a

0019 D3a says cleanup touches only ServerDock's own data, and its Out of scope says foreign objects are "shown with a hint only". **Both stay true for everything automatic.** This plan adds exactly one path that can remove a foreign object, and states the rule:

> **ServerDock never removes a Docker object it did not create by itself.** The daily housekeeping job, `cleanup.run` ("Clean up now" included), the reconciler and every other unattended path touch only ServerDock's own objects. The one exception is `docker.prune`: a human admin opens a preview, sees exactly what would go, ticks it, types a confirmation, and gives a fresh two-factor code. It is never unattended (no `System` reason, so the registry denies the system actor), never available to tokens or MCP, re-checks every item, and removes only what was previewed and ticked.

- This rule goes into **ADR 0025** (step 4), into `docs/security.md` (the unattended list says on purpose that `docker.prune` is not on it), and into the Docker page's note.
- **0019's Disk use card hints** for foreign rows ("ServerDock never removes this. To check it yourself: …") become "**ServerDock never removes this by itself.** Review and remove it on the Docker page, or check it yourself: …". The link goes to the matching tab.
  - This is a wording change to 0019's screen. It is made in this plan's step 7 if 0019 batch 3 has merged by then; otherwise it goes into 0019's batch 3 (open question 11).
  - The commands in the hints stay, for people who prefer the shell.
- 0019 D3a stopped the daily job pruning **Docker's build cache**. This plan brings that prune back only as an explicit human action. The two plans agree: unattended no, explicit yes.

### D11. Start and stop for foreign containers later (recommendation only)

**Not in v0.1.0.** When it is added, **recommend that it ships with the Phase 2 "Adopt existing containers" work**, not before:
- **Start**: a mutate, admin, audited, no step-up (it cannot lose data).
- **Stop and restart**: a mutate, admin, **session-only with fresh two-factor**, typed name. These are outages of software ServerDock does not supervise, and ServerDock cannot tell whether it is a database mid-write.
- **Never** delete, exec, edit, or anything on another install's containers.

Until then the page has no per-row action, which keeps v0.1.0's surface read-only plus prune.

### API and RPC summary

| Action | Change | Risk / scope |
|---|---|---|
| `docker.inventory` | new. All four lists, cached 45 s, single-flight, `fresh` honoured after 10 s | read / **admin** (MCP denied) |
| `docker.volume_sizes` | new. Cached 60 s, single-flight, the shared df gate | read / admin |
| `docker.prune_preview` | new. `{kind}`, single-flight per kind, 10 s floor per kind, at most 200 items | read / admin |
| `docker.prune` | new. `{kind, items[], cutoff?}`. Target `prune <N> <kind>`, `prune build cache`, a volume's name, or `delete <N> volumes` | **destructive / admin**: fresh 2FA, every token, MCP and webhook denied, no `System` reason |
| agent op `docker_inventory` | new, `LocalOnly`, `MaxResult` 4 MiB, timeout 2 min | — |
| agent op `docker_volume_sizes` | new, `LocalOnly`, timeout 2.5 min | — |
| agent op `docker_prune_preview` | new, `LocalOnly`, timeout 2.5 min (the containers `size=1` list and the volume df) | — |
| agent op `docker_remove_foreign` | new, `LocalOnly`, timeout 6 min (a volume removal of up to 5 min plus the inspects) | — |
| `dockerapi` | new: `ContainerListAll`, `ImageListShared`, `VolumeListAll`, `NetworkListAll` (streaming), `ContainerRemoveKeep` (`v=0`), `ImageUntag`, `NetworkRemoveForeign`, `NetworkInspectAny`, `VolumeSizes`, `BuildCacheRecords` (no `Description` field) and `BuildCachePruneUntil` (`all=true`, `until` in seconds). The old `BuildCache`, `BuildCacheUsage`, `BuildCachePrune` and `build_cache` op are deleted by 0019 R6 and not brought back. | — |
| 0019's code | `services.remove_versions` and a user's `cleanup.run` take `removing` with `TryLock` (409, same text); the daily `cleanup.run` waits bounded by its context and records "skipped: a removal was running" | unchanged risk and scope |

Regenerate the OpenAPI golden and `api-types.ts` (`make openapi`, `make web-types`).

## Footprint budget

| Item | Expected | Gate |
|---|---|---|
| Idle RAM (S2, S4) | **No change.** No goroutine, ticker or cache lives at idle. The inventory cache holds the classified answer only: a few KB on a small host, ≤ 1 MiB at 500 + 500, and **≤ 2 MiB in the worst case at the caps** (D4, measured; the caps are lowered if not). It lives at most 45 s after a read and is then cleared by its generation-guarded `AfterFunc`. The `volume_sizes` answer is tiny (pairs) and uses 0019's lazy pattern. The per-kind preview answers (10 s floor) hold at most 200 items each, a few tens of KB, until the next read of that kind. | Bench S2 and S4, median of 3, batch 1 |
| Idle CPU | **No change.** Nothing runs unless a page asks. | bench |
| New timer | **One `time.AfterFunc`**, only while an inventory answer is cached (≤ 45 s after a read). Background work gets a row: "Docker inventory cache drop (`internal/dockerview`, one `AfterFunc` 45 s after a fill, replaced by the next fill; none while nothing is cached)". It is not a periodic wakeup. | `footprint` review; `TestInventoryCacheIsDroppedAndNoTimerRemains` |
| Per request | Inventory miss: four streaming list calls; transient heap ≤ 12 MiB at 500 + 500 and ≤ 24 MiB at the caps with maximum-length text (targets, measured in step 1). Typical 1 GB VPS (20 containers, 30 images): well under 1 MiB. Previews: one list (containers with `size=1` on the stopped ones only), one df for volumes (Docker's I/O, through the shared gate), one build-cache df. Prune: per item, one inspect, one filtered list and one remove. | Step 1's measurement is recorded in the PR and in `docs/architecture.md` |
| Docker daemon load | At most one inventory miss per 10 s, one preview read per kind per 10 s, one volume df per 60 s (shared with 0019's), and no load while nobody has the page open. | — |
| Go binary | About +60 KB gzip (four streaming decoders, four ops, four actions, the classifier), with no new module. The ceiling is 22 MB; 21.79 MB was measured, so about 206 KB is left, and this plan plus 0019's about +30 KB fit. | **Measured with the release build image** (linux/amd64 `-tags spa`, `-trimpath -ldflags "-s -w"`, `gzip -9`), not a local stdlib build; the PR states the delta and the total. |
| SPA JS | **Estimate: +5.5 KB gzip (range 4.5 to 7 KB).** The Docker layout and four tab routes with their tables and filters (about 3.0 KB), the prune dialog with five kinds, the volume confirmation and the result list (about 1.8 KB), the sidebar item and icon (about 0.2 KB), the optional disk summary (about 0.5 KB). It reuses `ResponsiveTable`, `Badge`, `FormDialog`, `StepUpDialog`, `withStepUp`, `sizeText` and 0020's row pattern, with no new library. | `size-check.mjs` |
| SPA CSS | About +0.4 KB, inside the 8 KB CSS allowance. | `size-check.mjs` |
| Disk | None (no migration, no table). | — |

**The JS budget, and how this page fits.** All of it is lazy route chunks (nothing in the first load), but `size-limits.mjs` counts the total gzip of every chunk. After 0019, `BUDGET` is at most 254,500 B, and 0020 may also use room. So step 7 does this:
1. **Measure** the total gzip JS on the same build, before and after the batch 3 UI.
2. **E** is the measured delta rounded up to the next 100 B. Add **`JS_TRACKS.dockerPage = E`**. Its comment names this plan and the screens.
3. **The new `BUDGET` is the smallest multiple of 500 B that is at or above the current `BUDGET` + E** (0019's rule). Example: with `BUDGET` 254,500 and E = 5,600, the new `BUDGET` is 260,500. **Cap: the raise (new `BUDGET` − current `BUDGET`) is at most +7,000 B.** The maintainer approves the measured raise. The reason goes in the `BUDGET` comment and in the "SPA first load" row of `docs/architecture.md`: "plan 0022: the Docker page (four read-only tabs and prune with preview), needed before v0.1.0 so small servers can see and free what Docker holds; maintainer approved <date>".
4. **If the raise would be over +7,000 B, cut code instead.** Cut in this order:
   - the optional disk summary (D7);
   - the State select on Containers (the search box still matches state words);
   - the "Show sizes" button. Volume sizes would then appear only in the volumes preview.

**Docs.** `docs/architecture.md`:
- the lazy list adds "`docker.inventory` (kept 45 s and then dropped by one `AfterFunc`; four streaming list calls per miss; single-flight; `fresh` after 10 s), `docker.volume_sizes` (kept 60 s; one `/system/df?type=volume`; shares the df gate with `housekeeping.disk`), `docker.prune_preview` (single-flight and a 10 s floor per kind)". It states **both** the typical figures (500 + 500) and the **worst case at the caps: the cached classified size (≤ 2 MiB) and the peak heap (≤ 24 MiB)**, as measured;
- Background work gets the `AfterFunc` row;
- the repository layout gets `internal/dockerview/`.

## Security notes

**New inputs:**
- `kind`: an enum.
- Refs: shape-checked per kind.
- Fingerprints: RFC 3339 times, or a 64-hex `tags_sha256` for images. Tags themselves are never sent by the client; the agent reads them from its own inspect and checks each with `validRef` before an untag.
- `cutoff`: a time in the last hour.
- `fresh`: a bool.
- Caps: 200 items, or 20 volumes.

No input is ever put in a shell. Every Docker call is a fixed path with a validated id or name, or a JSON filter built with `json.Marshal`.

**Permissions:**
- The reads are admin scope: no read or write token, and no MCP.
- `docker.prune` is destructive: admin session only, fresh 2FA, typed `Confirm == Target`, audited intent-first. Every token (admin included), MCP and webhook is denied by the existing policy table.
- **It has no `System` reason**, so the unattended list does not grow. `TestEveryUnattendedDestructiveActionIsListedInTheThreatModel` still passes, and a new test asserts that the `SystemInvoker` is denied `docker.prune`.

**Docker socket surface:**
- Four new `LocalOnly` ops. The remote allowlist test (`TestRemoteOKAllowlistIsHelloAndLogs`) is unchanged and still passes.
- **The removal op re-checks in the agent** (D9). That is defence in depth against a control-plane bug, a forged request or a race.
- **Nothing is ever forced**, and container removal keeps anonymous volumes (`v=0`).
- An image tag is removed only when it is in the fingerprint and still points at the previewed id.

**Data never returned (D5):** env, command lines, labels outside the three Compose keys, volume options and mountpoints, bind sources, image config, and build cache descriptions. A sentinel test covers it.

**Hostile text:** foreign names, tags and status texts are cleaned twice and rendered as text only. Fuzz targets cover the new streaming decoders: `FuzzContainerListStream`, `FuzzImageListStream`, `FuzzVolumeListStream` and `FuzzNetworkListStream`. Their seeds run in CI.

**Exhaustion:**
- Streamed decoding with a 16 MiB body cap, row caps, a 4 MiB op result cap and 100 rendered rows at a time.
- Single-flight plus the 10 s `fresh` floor, so one admin cannot make Docker walk its data in a loop.
- The shared df gate.

**Threat model additions to `docs/security.md`** (step 4):
- **A4:** "a container names itself to attack the panel (XSS, bidi, terminal escapes)";
- **A6:** "a stolen admin session prunes foreign data". The mitigation is fresh 2FA, a typed count or name, 20 volumes at most, never preselected, and audit;
- "a control-plane bug removes ServerDock's or an in-use object". The mitigation is the agent re-checks, no force and `v=0`;
- "foreign metadata leaks secrets". The mitigation is "never read" (D5);
- "a resource is swapped between preview and prune". The mitigation is fingerprints. The accepted network window from D9 is recorded;
- "a large host exhausts the panel". The mitigation is the caps and the measurement.

The **Unattended destructive actions** section adds one sentence: "`docker.prune` is deliberately not here: it has no `System` reason and only a human admin with fresh two-factor can run it (plan 0022, ADR 0025)." The action lines list the four new actions with their risk and scope.

**Reviews:** **`security` review is required for batches 1 and 2.**

## Steps

There are three batches. Each is one PR with one combined review (the lighter review process), all merged into one combined PR at the end. Each step fits one implementer session. **Prerequisite:** 0019 batches 1 and 2 are merged, for the `removing` mutex, the single-flight helper, `housekeeping.disk` and the `deploys_image` index.

### Batch 1 — the read side (Go)

**Step 1. Streaming lists and the `docker_inventory` op.**
- In `dockerapi`: `ContainerListAll`, `ImageListShared`, `VolumeListAll` and `NetworkListAll`. Each is streamed, capped and decoded into the minimal structs of D4 and D5. The `serverdock.*` flag is computed before labels are dropped. Add the fuzz targets.
- The `docker_inventory` op (`LocalOnly`, 4 MiB, 2 min) and its typed client validation.
- **Verify against a real daemon, and write the results into the PR and this plan's D9 row:**
  - `shared-size=1` on the CI engine;
  - `/build/prune` with `all=true` and no other filter: it removes shared and internal records, and the preview predicate on `BuildCacheRecords` counts exactly what it removes (count and bytes);
  - the `until` semantics of `/build/prune`: a seconds duration is accepted, and it compares against each record's last use (or its creation when never used);
  - the exactness of `/build/prune`'s `id` filter.
- `BuildCacheRecords` and `BuildCachePruneUntil` are written here (the read is needed in step 3, and the verification needs both).
- **The `SD_MEASURE=1` memory tests** (D4): at 500 + 500, and at the caps with maximum-length text. The cached-size result decides whether the caps stay.
- Test: Go items 1–4.

**Step 2. `docker.inventory` in the control plane.**
- A new package, `internal/dockerview`, holds:
  - the D6 classifier, which uses the database for service names, `managed_images`, the builder ids and the install id;
  - the "used by" join;
  - the 45 s cache of the classified answer, with the generation-guarded `AfterFunc` drop, the 10 s `fresh` floor, and single-flight (0019's helper, moved to a shared package if needed);
  - "◌ Unknown (container list cut)" for every Used by when the container list was truncated;
  - the action (read, admin).
- Docs: the `docs/architecture.md` Background work row and lazy-list line; the golden and the types.
- Bench: S2 and S4 idle RSS and CPU against `main` (median of 3), and the binary delta.
- Test: Go items 5–9.

### Batch 2 — prune (Go)

**Step 3. Previews and volume sizes.**
- `docker_volume_sizes` and `docker.volume_sizes`, behind the shared df gate around 0019's `disk_usage` caller too.
- `docker_prune_preview` and `docker.prune_preview` for the five kinds, with the D8 rules shared as one function with the inventory's counts; single-flight and the 10 s floor per kind; filtered per-item user reads when the container list was cut; the image `tags_sha256` fingerprint; local volumes with a `CreatedAt` only.
- Test: Go items 10–13.

**Step 4. `docker.prune` and the agent re-checks.**
- `docker_remove_foreign` with the D9 table, plus `ContainerRemoveKeep`, `ImageUntag`, `NetworkRemoveForeign` and `BuildCachePruneUntil`.
- `docker.prune`:
  - Target rules (built from `len(items)` as sent);
  - the 200 and 20 caps;
  - `TryLock` on 0019's `removing`;
  - **0019's holders:** `services.remove_versions` and a user's `cleanup.run` switch to `TryLock` with the same 409 text; the daily `cleanup.run` waits bounded by its context and records "skipped: a removal was running";
  - the database drop of ServerDock items, each returned as `kept: "it is ServerDock's"`;
  - the image untag rule: hash check first, then all tags, with the honest half-done outcome;
  - the per-item loop with stop rules and the 10-minute bound;
  - the outcomes;
  - dropping the inventory cache.
- **ADR 0025** (`docs/decisions/0025-foreign-docker-objects.md`; the number is fixed, 0023 and 0024 belong to plans 0020 and 0021): "Foreign Docker objects: shown always, removed only by an explicit, previewed human action". Context, decision and consequences, following D10.
- `docs/security.md`: the threat rows, the unattended-list sentence and the action lines.
- The golden and the types.
- Test: Go items 14–22, and the integration list.

### Batch 3 — screens, budget, docs (web)

**Step 0 (done as a draft with this plan). Mockups** in [docs/design/docker-page/](../design/docker-page/):
- `containers.html` (the Containers tab: desktop at 1456 px, the phone cards, the large-host truncation line, the Docker-unreachable state);
- `images.html` (the Images tab, with the shared-size note);
- `prune-preview.html` (the stopped-containers preview, the images preview with only dangling ones ticked, the **volumes preview with nothing ticked and the stronger confirmation**, the step-up dialog, and the results: done, partly kept, stopped, network error).
- Each one is self-contained, with a theme toggle (`?theme=dark` and `?theme=light`; the default follows the system), in the panel-v2 style, and labelled as a preview.
- **The maintainer signs them off visually before step 5 starts.**

**Step 5. The page and the read-only tabs.**
- The sidebar item and its icon.
- `/docker` with a layout load and the four tab routes.
- The toolbar: search, Show, State, and the status line.
- The tables in 0020's compact rows, and the cards below 900 px.
- "Show 100 more", the truncation line, the loading, unknown and partial states, Refresh with `fresh`.
- "Show sizes" on Volumes.
- The optional disk summary (a disclosure, `housekeeping.disk`).
- Test: e2e items 1–8.

**Step 6. The prune dialogs.**
- The clean-up bar per tab.
- A `FormDialog` per kind:
  - the item list is a fieldset of checkboxes in a focusable, labelled scroll box;
  - "Select all" and "Select none", **except for volumes**;
  - the total, worded "about" or "up to";
  - the typed confirmation, with the exact text shown;
  - the volume acknowledgement checkbox.
- `withStepUp`, then the live-region summary and the per-item outcomes list, and the reload.
- Test: e2e items 9–15.

**Step 7. Budget, docs, screenshots.**
- Measure, then add `JS_TRACKS.dockerPage`, and raise `BUDGET` by the approved measured amount, with the reason in `size-limits.mjs` and in the `docs/architecture.md` budget row.
- **`docs/features.md`:** move the "Docker resources view" row to the right section as **P1 (local server) / P2 (remote servers)**, worded: "Docker resources view: containers, images, volumes and networks on the server, including ones ServerDock didn't create; read-only, with prune by preview, typed confirmation and two-factor (never automatic)".
- **`docs/roadmap.md`:** a Phase 1 line for the local server. The Phase 2 line reads "… per remote server".
- **0019's Disk use hints** get the D10 wording and links, if 0019 batch 3 has merged (open question 11).
- **`docs/ui.md`:** add the Docker page to the screens table.
- **CHANGELOG `## Unreleased`:** a "Docker page (plan 0022, ADR 0025)" section. It says that removal of foreign objects exists only as an explicit, previewed, two-factor action, and that the daily cleanup is unchanged.
- **Website** (`site/src/pages/features/index.astro`): a feature card `{ id: 'docker', title: 'See everything Docker runs, and clean up on purpose', text: 'A Docker page lists every container, image, volume and network on the server, including the ones ServerDock did not create, and marks which are ServerDock’s. Cleaning up shows exactly what would be removed first, never selects volumes for you, and needs a typed confirmation and a two-factor code. ServerDock never removes what it did not create by itself.' }`. Add the Docker page to the M8 or Phase 1 text where the site lists Phase 1 screens.
- **Screenshots:** mock the four actions in `screens.capture.ts` and add the Containers tab (desktop and phone) to the capture list, so the website screenshots refresh. Put the batch screenshots in `docs/design/docker-page/shots/`.
- Test: e2e item 16, and the capture.

## Test plan

**Go unit tests** (`go test ./...`, `make lint`, the OpenAPI golden):

1. **Streaming decoders** (fixtures):
   - the fields of D4 only;
   - the `serverdock.*` flag is set for a case-variant key (`ServerDock.instance`, a long s) and for a dropped, unclean value;
   - the caps on rows, tags, ports, networks and text, with `total` and `truncated`;
   - a body over 16 MiB is refused;
   - a malformed element fails the whole list (never a silent partial);
   - `shared-size` absent leaves `shared_size` unknown, not 0.
2. **Never read** (D5): fixture bodies with `Env`, `Command`, `Labels.secret_token`, volume `Options.o=…password=` and bind `Source` paths. Decode, marshal the op result, and assert that **none of those bytes** appear.
3. **Op result:** the typed client refuses non-64-hex ids, negative sizes, over-cap lists and unclean text. `docker_inventory` is `LocalOnly`, the remote allowlist test is unchanged, and the remote agent process refuses the op.
4. **Fuzz** the four decoders (seeds in CI).
5. **Classifier (D6):**
   - this install's service container, with a link;
   - an orphan (no row);
   - the builder container and volume;
   - a cache-volume look-alike without the label, which is foreign;
   - another install's labels;
   - dropped labels, which count as another install;
   - `managed_images` and `serverdock.invalid/` images;
   - the predefined and swarm networks;
   - a project network;
   - everything else is foreign.
6. **Sentinel (action level):** a fake agent returns objects. The inventory, preview and prune responses, the audit rows and the server log contain no sentinel planted in fields the fake *also* sends (an env value, a label value), which proves the agent-side drop and the control-plane re-clean.
7. **Used by:** a stopped container counts for its image, volume and network; the "and N more" counts.
7a. **Used by with a cut container list** (`TestUsedByIsUnknownWhenTheContainerListIsCut`): with `containers_truncated` set, every image, volume and network reads "unknown (container list cut)" and never "not used"; the clean-up counts are unknown; and the images, volumes and networks previews take users from the filtered per-item reads. The fake asserts one filtered read per candidate, and **a candidate whose only user is outside the cut list is not offered**.
8. **Cache:**
   - within 45 s no second op (the fake counts calls);
   - `fresh` under 10 s is served from the cache, and over 10 s reads again;
   - two concurrent callers produce one op;
   - the cache holds the classified answer, not the op result;
   - the `AfterFunc` clears the entry, and **no timer remains after it fires** (`TestInventoryCacheIsDroppedAndNoTimerRemains`, which counts goroutines and timers through a test hook);
   - **the generation race** (same test): fill A, then make A's callback fire late (a test hook delays it until after fill B, as when `Stop` returns false). The late A callback leaves B's answer in place, and B's own callback clears it later;
   - the goroutine count is stable over 100 calls.
9. **Policy:** an admin session and an admin token may read; read and write tokens, MCP and webhooks are denied (the route matrix gains the four actions).
10. **Preview rules (D8)**, each kind:
    - included and excluded objects;
    - preselect flags: images dangling only, **volumes never**;
    - **volumes: only `Driver == "local"` with a non-empty `CreatedAt` are offered**; a plugin-driver volume and a volume with an empty `CreatedAt` are left out of the preview and shown in the inventory as "not offered: driver `<x>`" (or "no creation time");
    - images carry `tags_sha256` (the hash of the sorted full tag list; the empty list for an untagged image), and an image with 40 tags produces an item of the same size as one with 1;
    - the 200 cap with `total`;
    - estimates labelled "about" or "up to";
    - build cache: the record struct has no `Description` field (a reflection test), no description reaches the output, and the preview counts shared and internal records not in use and last used before the cutoff, exactly the set the prune flags select (a fixture with each record type);
    - **single-flight and the 10 s floor per kind:** two concurrent previews of one kind make one read; a second call within 10 s makes none; a call for another kind is not blocked by the first;
    - the inventory counts equal the preview counts on the same fixture (one shared function).
11. **`volume_sizes`:** a size of −1 gives `size_known: false`, never 0; the 60 s cache; single-flight.
12. **The df gate:** `volume_sizes` and `housekeeping.disk` misses never overlap (`-race`, the fake blocks the first call); the second waits, bounded by its context.
13. **Preview policy:** admin only; MCP denied.
14. **`docker.prune` policy:**
    - every API token (admin included), MCP and webhook is denied;
    - a session without fresh 2FA gets `mfa_required`;
    - a wrong `Confirm` gets `confirm`. The Targets: `prune 3 containers`, a single volume's name, `delete 2 volumes`, `prune build cache`;
    - **the `SystemInvoker` is denied** (no `System` reason);
    - the action is not in the unattended list;
    - there is an intent row and an outcome row with per-item outcomes.
15. **Validate:** bad ref shapes per kind; over 200 items, or over 20 volumes; duplicates; a bad fingerprint (a time that is not RFC 3339, a `tags_sha256` that is not 64 hex); a `cutoff` in the future or older than an hour; `cutoff` set on another kind. **Size:** 200 items at the maximum length of each kind (128-byte volume names) encode to under 64 KiB and pass `MaxInputBytes`.
16. **The confirmed count equals what is processed:**
    - the Target is built from `len(items)` as sent: with 3 items of which 1 is a `managed_images` id, the Target is `prune 3 images`, and `prune 2 images` is refused with `confirm`;
    - the control plane drops ServerDock items (a `managed_images` id, this install's volume) **before** the agent is called, and the agent gets no call for them;
    - **each dropped item comes back as an outcome `kept: "it is ServerDock's"`** in its input position, so the result has exactly 3 outcomes and `removed + kept + not_tried == 3`;
    - the control plane never adds an item.
17. **Agent re-checks (D9)** with a fake Docker, each refusal sending **no removal call**:
    - a container that runs now;
    - a different `Created` time;
    - any `serverdock.*` key;
    - an image used by a stopped container;
    - an image whose current tag list hashes differently (a tag added; and a tag removed with another added): **no tag at all is untagged**, and the outcome is "kept: its tags changed since the preview";
    - a volume mounted by a stopped container;
    - a re-created volume (another `CreatedAt`);
    - a volume with a driver other than `local`, and one with an empty `CreatedAt`: "kept: not offered: …";
    - a network with a stopped container;
    - a predefined network.
18. **Removal calls:**
    - containers go with `v=0&force=0`, asserted by the fake;
    - images with tags go tag by tag, every current tag in sorted order once the hash matched, never by id with force; an image with 6 tags is fully removed (no tag cap);
    - **the hash check comes first:** with a changed tag list the fake records **zero** untag calls;
    - **a half-done untag:** with 2 tags where the second untag gets a 409, the outcome is "kept: 1 of 2 tags removed, then Docker refused: <text>", and the loop goes on to the next item; with the second untag failing because Docker is unreachable, the prune stops and this item's outcome carries the same "1 of 2" count;
    - an untagged image goes by id, `force=0`;
    - a volume removal timeout leads to an inspect, and missing means `removed`;
    - the build cache: `BuildCachePruneUntil` sends `all=true`, the `until` computed from the cutoff, and no `shared`, `private`, `type` or `inuse` filter.
19. **Outcomes and stopping:** `gone` counts as done. Docker's 409 gives `kept` with the cleaned text. An unreachable Docker stops the loop with "N removed before it". The 10-minute bound gives "not tried (time limit)" (a fake clock). The summary sentence is checked for each case.
20. **Concurrency** (`-race`): `docker.prune`, `cleanup.run` and `services.remove_versions` serialise on `removing`. While a prune holds it (the fake blocks inside the loop):
    - a second `docker.prune` gets 409 at once with "a cleanup or another removal is running; try again when it ends";
    - `services.remove_versions` gets 409 at once with the same text (0019's code now uses `TryLock`);
    - a user's `cleanup.run` gets the same 409;
    - **the daily `cleanup.run`** (through the `SystemInvoker`, as the housekeeping job runs it) waits; when its context ends first it removes nothing and the housekeeping summary records "skipped: a removal was running"; when the prune ends first it takes the mutex and runs normally.
21. **The cache is dropped after a prune:** the next inventory call reads fresh.
22. **Docs tests:** `TestEveryUnattendedDestructiveActionIsListedInTheThreatModel` passes, and a new test asserts the security.md sentence names `docker.prune`.

**Integration tests against a real Docker daemon** (`integration` tag, CI's engine and `integration-rc`). **Every foreign object is created by the test** with a per-run random prefix and a cleanup that removes only that prefix, so the tests never touch anything else on the runner.

1. **Inventory:** the test creates:
   - a running container and a stopped one (Compose labels, a published port);
   - a created container;
   - an image by commit;
   - a dangling image (build, then re-tag the name onto another image);
   - a volume with a file in it;
   - a volume mounted only by the stopped container;
   - a network used only by the stopped container, and an unused one;
   - a container labelled with this install's instance (via the real deploy path, `TestIntegration…` harness) and one with another instance id.

   Then:
   - all appear with the right class, "used by" and state;
   - the env and command sentinels set on the foreign containers are in no response;
   - none of the runner's own objects is classified as ServerDock's.
2. **Previews:**
   - stopped containers lists the stopped and created foreign ones, not the running one nor ServerDock's;
   - images lists the commit image (tagged, unticked) and the dangling one (ticked);
   - volumes lists only the unused volume, unticked, with a size from `volume_sizes`;
   - networks lists only the unused network;
   - the build cache shows a count after a test build (`POST /build` of a two-line Dockerfile).
3. **Prune, the happy path:** each kind removes exactly the ticked items. A removed container's **anonymous volume still exists** afterwards and appears as an unused volume. An image with two tags is removed by its tags.
4. **Prune races**, each item kept with the right reason and nothing else touched:
   - start the stopped container between preview and prune: "running now";
   - re-create the unused volume with the same name: "changed since the preview";
   - attach a created container to the unused network: "in use now";
   - add a tag to the image: "its tags changed since the preview", and **both** of its tags still exist afterwards (no tag removed);
   - remove one of an image's two tags and add a different one (same count, different list): the same outcome, nothing removed;
   - **half-done untag:** an image with two tags, where the second tag is re-pointed at another image between the hash check and its untag (a test hook in the agent pauses between untags). Docker then refuses or reports the tag gone, and the outcome is honest, for example "kept: 1 of 2 tags removed, then Docker refused: …", with `docker image ls` showing exactly one tag gone;
   - label a foreign volume `serverdock.x` by re-creating it: "it is ServerDock's".

   (Non-`local` volume drivers need a plugin that CI does not have, so that case is covered by Go tests 10 and 17 only.)
5. **Build cache:**
   - a cache record used after the preview survives the prune (a second build after the preview, then prune with the old cutoff, then the record is still listed);
   - with shared and internal records present (a multi-stage build), the preview's count and bytes equal the records `/build/prune?all=true` with the `until` filter removes (the step 1 verification, kept as a test).
6. **Memory** (`SD_MEASURE=1`, run in the batch 1 PR and recorded): 500 containers and 500 images, and the run at the caps with maximum-length text; the D4 targets.
7. **The remote agent** refuses all four new ops (`ErrLocalOnly`), with the existing harness.

**Playwright e2e** (mocked actions, all eight projects, zero axe violations, zero CSP violations):

1. The sidebar has "Docker" after Databases with `aria-current` on `/docker/*`. `/docker` goes to Containers.
2. Tabs are links with counts. Switching tabs sends **no request** (request count).
3. Containers columns:
   - the two-line cells (Compose second line, Docker's status text);
   - the badges with word and glyph;
   - the ports with "and N more";
   - "ServerDock: shop/api" links to the service;
   - "Not ServerDock's";
   - **no sideways scroll at 1456 and 1280 px**;
   - cards at 390 and 320 px with `dt` labels.
4. Search, Show and State filter on the client. The status line says "Showing 3 of 14" once, 500 ms after typing stops.
5. With 250 mocked rows, 100 are rendered. "Show 100 more" adds 100 and moves focus to row 101. The truncation line is shown when `truncated`.
6. Images: "Untagged (dangling)", "and 2 more tags", the shared-size second line, and the note with its link to Housekeeping.
7. Volumes: "◌ Not read yet", then "Show sizes" fills the column; −1 reads "◌ Not reported by Docker", **never "0 B"**.
8. States:
   - loading;
   - Docker not answering: "Status unknown…", never an empty table;
   - partial (images failed, the other tabs show);
   - Refresh sends `fresh: true` and updates "Read at";
   - the disk summary is closed, sends nothing until opened, then shows the Docker rows;
   - **the idle request count is zero over 30 s.**
9. The clean-up bar shows counts, or "Nothing to clean up here".
10. Containers preview:
    - all ticked;
    - Select none and Select all;
    - the total updates;
    - the confirm button is `aria-disabled` and described until the typed text equals `prune 3 containers` exactly (case and spaces);
    - the step-up is asked;
    - the request carries the ticked refs and fingerprints and `confirm`.
11. Images preview: only dangling ones are ticked, and the tagged ones show the pull-again note.
12. **Volumes preview:**
    - **nothing is ticked**;
    - no Select all;
    - more than 20 ticked is refused with a message;
    - one volume needs its name typed; two need `delete 2 volumes`;
    - the acknowledgement checkbox is required;
    - the warning text is the checkbox's description.
13. Networks preview: "Networks use no disk space." Build cache: the count and size, and **no record descriptions**.
14. Results:
    - the live region announces the server's summary;
    - the per-item list shows the kept reasons;
    - the page reloads fresh;
    - "Stopped: N removed before it" shows;
    - a `network` error gives "may or may not have happened: use Refresh to check";
    - a 409 "another removal is running" shows the server's text.
15. Keyboard only: the scroll box is focusable and named; the focus order runs list, totals, confirmation field, buttons; Escape returns focus to the button that opened the dialog; 44 px targets; 200 % zoom; forced colours keep the badges and the disabled state readable.
16. **Size:** `size-check` passes with `dockerPage` and the approved `BUDGET`.

**Visual:** desktop at 1456 and 1280 px, phone at 390 and 320 px, light, dark and forced colours, set beside the step 0 mockup. All go in the batch 3 PR.

**Manual check on a 1 GB VPS** (the maintainer's test host, after batch 3):
- Compare the Docker page with `docker ps -a`, `docker image ls -a`, `docker volume ls` and `docker network ls`: the counts match, and ServerDock's objects carry the right links.
- Compare "Show sizes" with `docker system df -v`.
- Create a stopped `busybox` container, a dangling image, an unused volume holding a file, and an unused network. Preview and prune each:
  - only those go (`docker … ls`);
  - the volume needs its name typed and was not preselected;
  - the audit log has the intent and outcome rows.
- Start the stopped container after the preview: the prune keeps it with "running now".
- Check that the daily housekeeping run on the next day removed nothing foreign (its summary, and `docker … ls`).
- `serverdock bench`: S2 idle RSS and CPU unchanged within noise. RSS after a page visit is back within 4 MB after 60 s.

## Recommended defaults

| Question | Recommendation |
|---|---|
| Where the page lives | **A sidebar item "Docker"** after Databases (D1). |
| Who can read it | **Admin scope.** Admin sessions and admin tokens; no read or write token, no MCP (D2). |
| Loading | On page open and on Refresh only. **Cached 45 s**, `fresh` honoured after 10 s, single-flight, cleared by a one-shot timer. No polling (D3). |
| Large hosts | Streamed decode; caps of 1,000 containers, images and volumes and 250 networks (the newest kept); 100 rows rendered at a time; memory measured at 500 + 500 (D4). |
| Secrets | **Never read** env, commands, non-allowlisted labels, volume options, mountpoints, bind paths or build cache descriptions. Labels shown: the three Compose keys only (D5). |
| Uptime | Docker's own status text ("Up 3 hours"), without a per-container inspect (D7). |
| Volume sizes | **On demand** ("Show sizes", and in the volumes preview), through the df gate shared with 0019 (D7, D9). |
| Disk summary | An optional closed disclosure that reuses 0019's `housekeeping.disk`. The first thing cut if JS is tight (D7). |
| Prune kinds and defaults | Five separate previews. **Preselected:** stopped containers, unused networks, dangling images, the build cache. **Not preselected:** tagged unused images. **Never preselected and no select-all:** volumes (D8). |
| Confirmation | Fresh 2FA always. Type `prune <N> <kind>` or `prune build cache`. **Volumes:** at most 20 per run; type the name (one) or `delete <N> volumes`; tick an "I understand" box. Tokens and MCP are always denied (D8). |
| Re-check | In the agent, per item, against the current state and the preview's fingerprint. Never forced. Container removal keeps anonymous volumes (`v=0`). An image's tags are removed only when the hash of its current full tag list equals the previewed hash, and then all of them; a half-done untag is reported with its count (D9). Only `local` volumes with a creation time are offered. |
| Build cache precision | Removes records last used before the preview (Docker's `until`). Exact record ids if step 1 shows Docker's `id` filter is exact (D9). |
| Relationship to 0019 D3a | Unattended paths never touch foreign objects. Only the explicit, previewed, 2FA'd `docker.prune` can. Recorded in ADR 0025 (D10). |
| Foreign start and stop | Not in v0.1.0. Later, with "Adopt existing containers" (P2): start is admin and audited; stop and restart need a session with fresh 2FA; never delete or exec (D11). |
| JS budget | Its own measured `dockerPage` entry E (the delta rounded up to 100 B). `BUDGET` becomes the smallest multiple of 500 at or above the current `BUDGET` + E, raised by at most +7,000 B. **Estimate +5.5 KB (4.5 to 7 KB).** The maintainer approves the measured raise (Footprint). |
| The removal lock | `docker.prune` and the user-run removals use `TryLock` (409); the daily cleanup waits bounded by its context and records "skipped: a removal was running" (D8). |

## Open questions (each with a recommended answer)

1. **Sidebar or Settings?** Recommend a **sidebar item** (D1). The alternative is Settings › Docker, next to Housekeeping, which keeps the sidebar at five items but hides a host-wide inventory under configuration.
2. **Should admin tokens read the inventory?** Recommend **yes**: it is a read, admin tokens can already run more, and scripts may want it. Alternative: `SessionOnly`.
3. **Cache length.** Recommend **45 s with a 10 s Refresh floor**. A longer cache makes Refresh feel stale right after a `docker run` in a terminal.
4. **Should stopped containers be preselected?** Recommend **yes**. It matches `docker container prune`, the list is reviewed anyway, and their writable layer is shown as a size. The alternative is none preselected, as for volumes, which is safer but tedious on hosts with many leftover containers.
5. **Tagged unused images unticked by default?** Recommend **yes**. It matches `docker image prune` without `-a`, and the "pulled again" note tells the admin what ticking costs.
6. **Is the volume confirmation strong enough?** Recommend the D8 form: a cap of 20, no select-all, the name for one, the count for several, and an acknowledgement. The stronger alternative is typing every name, which makes 20 volumes impractical, and so pushes people to the shell, where there is no preview at all.
7. **Build cache by cutoff or by ids?** Recommend the **cutoff**, unless step 1 shows Docker's `id` filter is exact. Then use ids (capped at 1,000).
8. **The network window in D9** (a created, not started, container attached in the milliseconds between re-check and removal). Recommend **accepting and documenting it**. Closing it would need a daemon-side lock ServerDock does not have.
9. **MCP access to the inventory?** Recommend **no in v0.1.0**. Revisit with Phase 2's MCP investigation tools, probably as a redacted summary (counts and sizes, no foreign names).
10. **Should prune also be offered from Housekeeping's Disk use rows?** Recommend **links only** (D10). One place for the preview and confirmation flow keeps the code and the JS small.
11. **Who changes 0019's Disk use hint wording?** Recommend: whichever of the two batch 3s lands second makes the change, so neither plan edits the other's unmerged screen. The wording is fixed in D10.
12. ~~ADR number.~~ **Settled by the coordinator:** ADR 0025 (0020 takes 0023, 0021 takes 0024).
13. **Show Docker's predefined networks?** Recommend **yes**, marked "Docker's own" and never prunable, so the list matches `docker network ls`.

## Reviews

| Batch | Steps | Required reviews |
|---|---|---|
| 1 | 1, 2 | `reviewer`; **`security`** (the four new `LocalOnly` ops, "never read" fields, streaming decoders and fuzzing, admin scope and MCP denial, hostile text); **`footprint`** (the 500 + 500 memory measurement, the cache and its `AfterFunc` row, the bench, the binary delta) |
| 2 | 3, 4 | `reviewer`; **`security`** (the destructive `docker.prune` and its policy, the agent re-checks, `v=0`, tag-wise image removal, the Targets and the volume caps, the ADR, the threat-model rows and the unattended-list sentence); **`systems`** (the fingerprints and the race argument, the shared `removing` mutex and `TryLock`, partial failure and the stop rules, the 10-minute bound, the build-cache cutoff semantics, the shared df gate with 0019) |
| 3 | 0, 5, 6, 7 | `reviewer`; **`accessibility`** (tabs as links, filter status, the tables at 1456 and 1280 px and the cards, "Show 100 more" focus, the dialogs' checkbox lists and scroll box, typed confirmations, `aria-disabled` with reasons, live-region results, 44 px targets, 200 % zoom, forced colours); **`footprint`** (the measured `dockerPage` entry, the `BUDGET` raise and its recorded reason, the idle request count); and a **visual design review with screenshots** against the step 0 mockup, signed off by the maintainer |

Batch 1's `footprint` review also covers the at-caps measurement and the generation guard. Batch 2's `systems` review also covers the tag-hash rule and the half-done untag, the build-cache prune flags, the per-kind preview floor, and the change to 0019's lock holders.

## Review round 1

The plan review came back CHANGES NEEDED with 10 items, and the coordinator fixed the ADR numbers. How each was resolved:

| # | Finding | Resolution | Where |
|---|---|---|---|
| 1 | The prune input could exceed `MaxInputBytes` (64 KiB) with many tagged images | An image's fingerprint is now `tags_sha256`, the SHA-256 of its sorted full tag list, not the tags. The agent untags only when the hash of the current tags matches, and then removes all of them, so the 4-tag cap on removal is gone (4 tags remain a display cap only). The largest item is about 200 B, so 200 items are about 40 KiB; Go test 15 pins it at maximum length. | D4, D8 (preview output, Validate, size bound), D9 images row, Security notes, Go tests 10, 15, 18 |
| 2 | Half-done untagging | The hash check comes first: if any current tag is not covered, no tag at all is removed ("kept: its tags changed since the preview"). If a later untag fails, the outcome gives the count, for example "kept: 1 of 2 tags removed, then Docker refused: …"; an unreachable Docker stops the prune with the same count. | D9 images row; Go tests 17 and 18; integration test 4 |
| 3 | Volumes of other drivers or without a creation time | Only `Driver == "local"` volumes with a non-empty `CreatedAt` are prunable. Others show "not offered: driver `<x>`" (or "no creation time") and are re-checked as such in the agent. | D7 Volumes tab, D8 volumes row, D9 volumes row, Go tests 10 and 17 |
| 4 | Build cache: 0019 R6 deletes `BuildCache`, `BuildCacheUsage`, `BuildCachePrune` and the `build_cache` op | A new `BuildCacheRecords` read (no `Description` field) sits next to `BuildCachePruneUntil`; nothing deleted by 0019 is used or brought back. The prune sends `all=true` with only an `until` filter, and the preview counts exactly that set (shared and internal records included). Step 1 verifies the flags and the `until` semantics against a real daemon, and the result is kept as an integration test. | Binding inputs, D8 build cache row and preview, D9 build_cache row, API table, step 1, Go tests 10 and 18, integration test 5 |
| 5 | "Used by" when the container list is cut at 1,000 | Every image, volume and network reads "◌ Unknown (container list cut)" and the clean-up counts are unknown. The previews of those kinds take users from filtered per-item reads, not the cut list. | D6, D8, step 2, step 3, Go test 7a (`TestUsedByIsUnknownWhenTheContainerListIsCut`) |
| 6 | `docker.prune_preview` could be looped by admin tokens (`size=1`, the volume df) | Single-flight per kind and a 10 s floor per kind. | D8, API table, Footprint (daemon load), Go test 10 |
| 7 | Memory at the caps, cached size, and the `AfterFunc` generation race | A second measurement runs at the caps (1,000/1,000/1,000/250 rows, maximum-length text). Only the classified answer is cached, with targets of ≤ 2 MiB cached and ≤ 24 MiB peak; the caps are lowered if they fail. `docs/architecture.md` states the worst case. The `AfterFunc` callback clears only its own generation, tested in `TestInventoryCacheIsDroppedAndNoTimerRemains`. | D3, D4, Footprint (idle RAM, per request, Docs), step 1, step 2, Go test 8, integration test 6 |
| 8 | The `removing` lock can be held for up to 10 minutes by `docker.prune` | Step 4 changes 0019's code: `services.remove_versions` and a user's `cleanup.run` use `TryLock` with the same 409 text. The daily `cleanup.run` waits bounded by its context and records "skipped: a removal was running". | D8 step 1, API table, step 4, Recommended defaults, Go test 20 |
| 9 | JS rounding | 0019's rule: E is the measured delta rounded up to 100 B; `BUDGET` becomes the smallest multiple of 500 at or above the current `BUDGET` + E; the raise is capped at +7,000 B. | Footprint (JS budget), Recommended defaults |
| 10 | The confirmed count must match what is processed | The Target `prune <N> <kind>` is built from `len(items)` as sent. Items the control plane drops come back as per-item outcomes `kept: "it is ServerDock's"`, so the number of outcomes always equals the confirmed count. | D8 (Target, step 2), step 4, Go test 16 |
| — | ADR numbering | Fixed: this plan writes **ADR 0025** (`docs/decisions/0025-foreign-docker-objects.md`); 0020 takes 0023 and 0021 takes 0024. Open question 12 is settled. | Header, D10, Security notes, step 4, step 7, Recommended defaults, open question 12 |
| — | Binary size | About 206 KB is left under the 22 MB ceiling, and this plan plus 0019 fit. The PR measures it with the release build image. | Footprint (Go binary) |

## Review round 3 (security and systems, 2026-12-11): fixes applied and follow-ups

Applied on branch `docker-page`: the daily cleanup tries the removal slot once and records "skipped: a removal was running" (no alert); a confirmed prune runs on the server's lifetime context and writes its audit pair on a detached context; images re-check `busyJobs` and `managed_images` before each item and mark `image_removed_at` like cleanup; Docker's own list cut is said ("at least N, from the first N Docker listed"); networks are checked by id and by name (agent and control plane); the untag checks that the tag still names the previewed image; the image `ancestor` check compares the exact `ImageID` while streaming; Docker's refusal text is replaced by fixed words; an agent `CodeInvalid` is "not tried" with its reason; the volume re-inspect runs on a fresh short context; an unusual tag is "not offered"; one total bound; one exported `LockRemovals(ctx, wait)`; an `OnRemoved` hook drops the page's caches after any removal.

Follow-ups, not done here: Sys 10 (one shared `cell[T]` with 0019's flights), Sys 13 (a heap measurement of the classified cache on a real daemon), Sys 14 and Sys 15 (see the systems review).
