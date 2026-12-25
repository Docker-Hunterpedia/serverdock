# Plan 0045, step C1: what the proof showed, and the design of C2

Beside plan 0045. **Systems approved the design with edits (D1 to D8, all in it now); security's verdict is separate. No C2 code is written.** "Condition N" means the table under 45-C in the plan.

Run again (real Docker, root, git, the pinned BuildKit image, about 3 GB of disk; `web/build` built, for the full agent):

    go test -tags c1proof -count=1 -v -timeout 60m ./internal/c1proof

The figures below are C1's, measured with prototype handlers that had the shape of `build_run` and `image_in`, not their checks. `internal/c1proof` has since been rewritten on the real operations: the builder is on, fetches from a git server of the test's own and sends through the panel's relay. It holds the six measurements of C2's footprint review, and one with builder and target on the same slim agent. `SD_C1_MB` sets the image size (default 500); the other settings are in the package's comment. Its figures replace the ones in `docs/architecture.md` once they are measured.

## What was found

| # | Finding | What it means |
|---|---|---|
| 1 | BuildKit's archive is **sorted by name**: `blobs/`, every blob (in digest order: config, manifest and layers mixed), then `index.json`, `manifest.json`, `oci-layout`. containerd's exporter sorts its records (`images/archive/exporter.go`, `writeTar`) | What is needed is known only after the last blob. The check records every blob as it passes and compares at the end |
| 2 | **Docker fills a missing layer from another image** (29.10.1, containerd store). An archive for a new name that names another image's layer and leaves the blob out loads, and a container of it holds that image's file | Condition 2 is needed, and also **today**: `relayImage` does not check it, so a build that had taken over buildkitd could take a layer of another app's image whose digest it knows |
| 3 | **A load that fails to unpack answers 200 with no `error`**: `{"stream":"Loaded image: …"}` and then `{"stream":"Error unpacking image …"}`. The name stays, and `image inspect` succeeds | `dockerapi.ImageLoad` reports success today (builds too; a full disk during unpacking is such a case, not tried). Needs the rule under "After the load" |
| 4 | **A data op loses its end if the panel is busy.** The agent closes its stream after the result; yamux resets it 10 s later (`StreamCloseTimeout`) and the panel loses what it had not read, the result line included (`TestDataStreamAndABusyPanel`) | Every data op, `volume_out` included (systems ran it). Fixed for all of them on `w2/stream-close` (the agent's close timeout and the result's write limit), so no op needs a rule of its own (D5) |
| 6 | **Docker takes a claimed layer ID's files from its store** (29.10.1 containerd store and 25.0.5): see "Who checks what" | The relay unpacks every layer and compares. Fixed on `w2/relay-checks` |
| 5 | The builder's `buildctl` writes the archive while the panel sends it on, so **the sending counts against the build's time limit** (1800 s by default), not only against the 60 minutes. From the code (`run.go`, `bctx`), not run | C3 must end the build's own clock at the first byte of the archive |

## Measurements

One run of the whole proof on 2026-12-25 (4 shared cores, Docker 29.10.1, not the bench's 1 GB VM; MiB; agents run as the release builds and runs them, `GODEBUG=disablethp=1`). The image is 500 MB of random data: 526 MB of archive.

| | Slim as shipped | Slim with prototype | Full `--proxy` as shipped | Full `--proxy` with prototype | Line in the plan |
|---|---|---|---|---|---|
| Binary, gzip | 4,181,656 B | +90 KB | 24,845,448 B | +27 KB | +85 KB slim |
| Idle, `VmRSS`, 90 to 110 s after connecting | 11.0 | 10.9 | 37.2 | 42.8 | 20 MB / 50 MB |
| Idle, own memory (`RssAnon`) | 3.2 | 3.3 | 10.4 | 11.2 | |
| Idle, highest since start | 12.1 | 12.3 | 52.0 | 53.0 | |
| Building and sending, peak `VmRSS` (`RssAnon`) | | **25.1** (15.1) | | 69.2 (33.8) | none |
| Receiving and loading, peak `VmRSS` (`RssAnon`) | | 18.7 (9.9) | | 50.6 (15.6) | none |
| 30 s after, `VmRSS` | | 16.4 to 18.6 | | 50.6 to 51.9 | |

- **Idle: the slim agent is inside its line, and unchanged.** For the full agent the number moves by more than the change does: the same shipped binary read 37, 48 to 51 and 51 to 53 MiB in three runs (its file's pages, not its own memory). The unchanged binary is above 50 MB (47.7 MiB) in part of them, so this machine cannot settle that line; CI's bench can (it read 48.8).
- **Busy: a building slim agent peaks at 25.1 MiB (26 MB).** The budgets of `docs/architecture.md` are for idle, so no written line is passed; the figure is above the idle row's 20 and 25 MB. Its own memory stays under the 20 MiB soft limit. It was 25.9 MiB with a 20 MB image, so it does not grow with the image.

The transfer: 29 s from the start of the build to the answer, 13 s of them sending (slim builds, full receives). In the other direction the panel held the sending to 6 MiB/s (84 s) and the target was silent for 76 s after the last byte; it succeeded. **No 60 s or other timer ends a long load** between the hub and an agent, and `dockerapi` sets none on the load request.

## Design of C2

### On the wire

`image_in`, request `{"ref":"serverdock.invalid/s<n>:b<n>"}`, then frames as `volume_in` has them (4-byte length, at most 64 KiB; zero ends; `abortFrame` gives up). The bytes are the docker archive. A built name carries no install id, so two ServerDocks on one Docker would take each other's names; that setup is not supported. The result is `{"id":"sha256:…"}`. A refusal may come at any time; the panel then stops sending.

`build_run` (C3, only what C2 depends on): one data stream. Log lines and the archive must both cross it while the build runs and after, so each frame's first byte says which it is. `aliveFrame` every 15 s, `abortFrame` and a result line with a code on failure, the zero frame and `{}` on success. No wait of its own at the end (D5).

The panel opens `image_in` at the first archive byte, not before, so the target's clocks do not run during the build. **The end, in this order (D6):** the panel reads the builder's zero frame, then its result line, and sends the target the zero frame only after an OK result, otherwise `abortFrame`. A builder that fails after its own zero frame never leaves a loaded image.

**Either side going away wakes the other (D7).** Both streams run under one context. The first failure cancels it, so a panel blocked reading a quiet builder (the target refused) or blocked writing to the target (the builder died) returns.

**A second caller (D4).** `image_in` and `built_images_remove` take the agent's one image lock without waiting: while it is held, both answer "busy" at once. The load fails with that; the clean-up runs again later.

**`built_images_remove` (D1, D8, S1).** The request gets `below`: `{"service", "below": <n>, "keep": [ids]}`. `below` is the number of the service's **oldest build that has not ended**, otherwise the next number, and `keep` includes the images of queued and running deploys; the panel reads both **in one read transaction**, and the agent removes only names whose `b` is smaller. A build gets its number when it is queued, so the next number alone would let a clean-up take the image of a build that is loading. It takes a name only when all of this holds: it is in the agent's own list, it parses as a built name with exactly this service, its `b` is below `below`, neither the listed id nor the id Docker has for it is in `keep`, and no container, running or not, uses that id. It is removed by name and unforced, so an image with another name too loses only ours. It is sent after a deploy, and by **the daily job for every service on an enrolled server**, so that what a crash left goes even without another deploy; servers that are away are skipped. Of a service's names for one image id the newest stays, and an older one goes even while a container uses the image (Docker 29.10.1 and 25.0.5 both allow removing a name that is not the last one). A name whose listed id is not the one Docker has for it was given by somebody else (the names carry no install id): it is neither overwritten nor removed, only the list entry goes. The daily job also untags, on the panel's server, the names of builds that failed in the last two days (the older store's late loads).

**What waits and what cuts.** An agent update and a certificate renewal of the builder or the target wait while a transfer runs, at most as long as the transfer's own limit (60 minutes). **Removing or revoking a server does not wait: it closes that server's session at once, which cuts the transfer** and cancels the load there (S4).

**The list of names (M2).** A file of the agent's own, next to the pulled ids: name and, after the load, id; at most 512 entries. A name leaves it only when Docker says the name is gone (removed, or not found). When it is full, names Docker no longer has are dropped, and if it is still full the load is refused; an entry is never dropped to make room. A container is created from an id that is in this list or among the pulled ids.

### Who checks what, and when

One function in `internal/build` (today's `relayImage`, extended), run by the panel while it relays and again by the receiving agent; the load on the panel's own server goes through it too (conditions 1, 12).

| When | Check | On failure |
|---|---|---|
| Before the build (panel) | target attached, has `image/1`, processor | nothing is built |
| Request (agent) | `ref` form; one `image_in` at a time, under the lock `built_images_remove` takes; `ref` absent or in the agent's own list; then the name is saved (5, 6) | refused, no byte taken |
| Each entry, as it comes | today's allow-list, each once, fresh header; at most 4096 entries | pipe broken |
| Each blob, as it passes | SHA-256 equals the name, and its size is kept; JSON blobs of at most 1 MiB are kept, 4 MiB in all. **Panel only:** a gzip or zstd blob is unpacked and the digest of the result kept; a zstd window over **8 MiB** is refused by name; what the image takes on a disk has a limit (R1): every blob's bytes, and of every layer its unpacked bytes, 4 KiB for each entry and a sparse file at its full length, since Docker writes the holes (a 10 KB PAX sparse layer became 512 MiB on 29.10.1 and on 25.0.5) | pipe broken |
| `index.json`, `manifest.json`, `oci-layout` | at most 1 MiB each, **held back, not written to Docker** | pipe broken |
| End of the data (the zero frame and the tar's end) | `index.json`: one image manifest, no index, the name is `ref`, its blob is carried. Manifest and config of the OCI or Docker v2 types; `manifest.json`: the same config and layers in the same order, `RepoTags` is `ref`. **Every digest named is carried, with the stated size** (2, 3); at most 127 layers (4); layer types exactly OCI or Docker `tar`, `+gzip`, `+zstd`; no `urls`. An uncompressed layer's `diff_id` is its digest; **on the panel every layer unpacks to the `diff_id` the config claims**. The held config has no reserved label and names Linux and the target's processor (S2). Only `ref` itself, never `docker.io/<ref>` | pipe broken; Docker never saw a manifest |
| Only then | **ServerDock writes the three metadata files itself** from the checked values (nothing else of the builder's metadata goes on), then the closing blocks | — |
| Docker's answer | every line is `Loaded image: <ref>` (or the older store's "already exists, renaming"), with no error; any other line is a failure (finding 3) | `ref` is removed by name, if it was not there before; kept in the list if that fails |
| After the load | inspect `ref`: no reserved label, the right processor, and the id is this archive's manifest digest (containerd store) or config digest (classic store) (9, S3); the id goes into the list (6) | `ref` is removed **by name**, unforced, never by id, if it was not there before |

The same image may have a second name (the same commit built for two apps, or a rebuild from cache), so other names are not a reason to refuse (M1); the archive can name only `ref`, and Docker's answer is checked.

The panel records the id the target reports (8), checks it against the archive it relayed the same way, and cleans and redacts the builder's log again (15).

Holding the metadata back is what makes "before the archive ends" simple: until the last check has passed, Docker holds content with nothing that names it.

**The config's `diff_ids` must be checked** (the first version of this text said Docker would catch a wrong one; it does not). Docker, on both image stores, keeps the files it already has for a claimed layer ID and never looks at the carried blob: an archive whose own layer is present and rightly named, with another image's ID in its config, gets that image's files. The relay checks all of the above since the fixes on `w2/relay-checks`; C2 builds on that function and adds what the table says. **The unpacking is done on the panel only** ([ADR 0044](../decisions/0044-slim-agent-does-not-unpack.md), S5): with it the slim agent is over its 4.25 MB. Layers may be uncompressed, gzip or zstd: BuildKit passes a base image's compression on.

**The 8 MiB window (D2).** BuildKit's encoder declares at most 8 MiB at every level, 22 included (seen on real output); RFC 8878 asks decoders to support 8 MB and encoders not to need more; the `zstd` program stays within it up to level 19 (from its documentation, not run here). A base image made with `--long` or `--ultra` is refused with that reason.

### Limits (condition 10), on an agent and on the panel's own server alike (12, M4)

One function in `internal/build` does the load, for `image_in` and for a build loaded on the panel's own server:

- 10 GB of archive; 60 minutes (the agent: from the request; the panel's own server: from the first byte, the build before it has its own limit).
- 60 s **of waiting for bytes**, until the data's end (D3): the timer runs only while a read is pending, so a slow disk, where Docker stops reading and so does ServerDock, is not blamed on the link; the 60 minutes cover the rest. The protocol's `InputIdle` is 6 minutes, so this is a timer of its own, and `aliveFrame` does not reset it.
- **The disk (11, M3)** is watched from the first byte until Docker has answered: the load is cancelled when less than 5 % of the disk (at least 1 GB, at most 5 GB) is free on Docker's data root or on containerd's directory. containerd's directory: Docker says whether it uses the containerd store and where containerd's socket is. A containerd that Docker runs itself (socket under `/run/docker` or `/var/run/docker`) keeps its data under the data root. Otherwise it is the `root` of `/etc/containerd/config.toml`, or `/var/lib/containerd`. A root set only by a flag or an imported file is not seen.
- **When the figures cannot be read, the load is refused.** The one exception is the panel's own server when ServerDock runs in a container, which cannot see the host's directories: the load goes on and the build log says the disk was not watched.
- **On Docker's older image store the watch and the limits cannot stop an unpacking that has begun** (25.0.5; the containerd store does stop). What keeps the disk then is the unpacked limit, which only the panel can apply: its relay to another server (C3) takes it from that server's free space, not from its own.
- The unpacked limit of the panel (R1): what is free on those disks less that margin, at the first byte.
- The load's context is the op's: any end above cancels the request to Docker.
- The after-load checks above apply on the panel's own server too.

### How it fails

| What happens | What is left, and what is said |
|---|---|
| Builder's side cut or `build_run` fails | panel sends `abortFrame`; no closing blocks (13); `transfer_failed` or the build's own code |
| Target's side cut, or target refuses | panel closes `build_run`, which ends the build; the agent's reason |
| A check fails | pipe closed with the error before any metadata; `image_load`, with the reason |
| Too slow, too big, too long, disk low | `stalled`, `invalid`, `timeout`, `disk_full` |
| Agent killed during the load | the name is in the list; the next clean-up removes it if it exists (crash point 11) |
| Cancelled, timed out or out of disk **after the last byte, on Docker's older image store** | **Docker goes on and gives the name later** (seen on 25.0.5: the whole image a minute after the cancel). The agent keeps the name on the list; a name whose last load did not end well is dropped only when Docker does not have it two hours after that load began (the load itself may take one of them); every attempt starts the two hours again, and a failed attempt takes a name off the list only if that attempt put it there. On the panel's own server the build log says so |
| Panel killed before the target has everything | both streams end; as a cut |
| Panel killed after the target's OK, before the id is stored | the build is failed and the image stays on the target until a clean-up: the daily job's at the latest (crash point 11, with a test) |

### Memory and CPU (D2)

On the panel and on each agent that receives: a pipe and copy buffers, the kept JSON blobs (4 MiB at most), 3 metadata files of 1 MiB, the list of digests, and on the panel the unpacking: a few hundred KiB for gzip, up to the 8 MiB window for zstd, one layer at a time. Nothing is written to a file by ServerDock.

The check itself, on one core of the development machine (`docs/architecture.md` on `w2/relay-checks` has the table): 1.2 s of CPU for 150 MB of programs in gzip, 3.1 s for 500 MB, 0.8 s for 500 MB of random data, 0.4 s for 150 MB in zstd; memory grew by 4 MiB (gzip) and 11 MiB (zstd).

**Weight on the slim agent (S5).** Its file limit is 4,250,000 bytes gzipped. Without C2 it is 4,182,685; with the check's unpacking linked in, before any `image_in` code, 4,283,327. So the agents do not unpack; the panel does ([ADR 0044](../decisions/0044-slim-agent-does-not-unpack.md)).

**The busy figures above are without any of this.** The prototype hashed blobs and unpacked nothing. `internal/c1proof` now sends to the real `image_in`, so a run of it measures "receiving" with the real checks; it has not been run since (the machine's queue), and `docs/architecture.md` says so beside the figures. "Building" is measured with `build_run` (C3).

### Tests C2 adds beyond the plan's list

Finding 2 as a refusal (the archive of `TestMissingBlobIsFilledByDocker` through `image_in`); finding 3 (a wrong `diff_id` on real Docker fails the panel's load and leaves no name); 128 layers; a foreign layer; D1 (a load between the panel's `keep` and the removal); D3 (a Docker that stops reading for more than 60 s); D4; D6 (a builder that fails after its zero frame); D7 in both directions; M1 (a second name on the same image is taken); M2 (a full list refuses); M3 (cancelling a load stops the unpacking and frees the space, on real Docker); S1 (a name a container uses stays); S3; S4 (revoking the server cuts a load).

## Not shown by this proof

- A real unpacking longer than 60 s. The 75 s were silence put into the prototype after Docker had answered. It shows that the stream and the hub wait, not that Docker does.
- Findings 2 and 3 on Docker's classic image store (they were seen on the containerd store only; finding 6 was confirmed on 25.0.5).
- Memory on the bench's 1 GB VM.
- An image with a base from a registry. The proof's image is `FROM scratch`, so which layer media types BuildKit passes on from a base image is not seen.
- The panel's memory during a transfer.
