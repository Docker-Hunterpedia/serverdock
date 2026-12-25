# Plan 0045, step C1: what the proof showed, and the design of C2

Beside plan 0045. **The design is for the security review; no C2 code is written.** "Condition N" means the table under 45-C in the plan.

Run again (real Docker, root, the pinned BuildKit image, about 3 GB of disk):

    go test -tags c1proof -count=1 -v -timeout 40m ./internal/c1proof

`internal/c1proof` builds the agents as shipped and once more with prototype handlers (`testdata/proto.go.txt`, added with `go build -overlay`, so no product file changes), and enrolls them with a hub in the test. The prototype has the shape of `build_run` and `image_in`, not their checks. `SD_C1_MB` sets the image size (default 500).

## What was found

| # | Finding | What it means |
|---|---|---|
| 1 | BuildKit's archive is **sorted by name**: `blobs/`, every blob (in digest order: config, manifest and layers mixed), then `index.json`, `manifest.json`, `oci-layout`. containerd's exporter sorts its records (`images/archive/exporter.go`, `writeTar`) | What is needed is known only after the last blob. The check records every blob as it passes and compares at the end |
| 2 | **Docker fills a missing layer from another image** (29.10.1, containerd store). An archive for a new name that names another image's layer and leaves the blob out loads, and a container of it holds that image's file | Condition 2 is needed, and also **today**: `relayImage` does not check it, so a build that had taken over buildkitd could take a layer of another app's image whose digest it knows |
| 3 | **A load that fails to unpack answers 200 with no `error`**: `{"stream":"Loaded image: …"}` and then `{"stream":"Error unpacking image …"}`. The name stays, and `image inspect` succeeds | `dockerapi.ImageLoad` reports success today (builds too; a full disk during unpacking is such a case, not tried). Needs the rule under "After the load" |
| 4 | **A data op loses its end if the panel is busy.** The agent closes its stream after the result; yamux resets it 10 s later (`StreamCloseTimeout`) and the panel loses what it had not read, the result line included (`TestDataStreamAndABusyPanel`) | `build_run` must keep its stream until the panel closes it. The same holds for every data op, `volume_out` included (not tried there) |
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

`image_in`, request `{"ref":"serverdock.invalid/s<n>:b<n>"}`, then frames as `volume_in` has them (4-byte length, at most 64 KiB; zero ends; `abortFrame` gives up). The bytes are the docker archive. The result is `{"id":"sha256:…"}`. A refusal may come at any time; the panel then stops sending.

`build_run` (C3, only what C2 depends on): one data stream. Log lines and the archive must both cross it while the build runs and after, so each frame's first byte says which it is. `aliveFrame` every 15 s, `abortFrame` and a result line with a code on failure, the zero frame and `{}` on success. After its result line the agent waits for the panel to close (finding 4).

The panel opens `image_in` at the first archive byte, not before, so the target's clocks do not run during the build. It reads `build_run`'s result as soon as it has the zero frame, in the goroutine that reads the builder, not after the load.

### Who checks what, and when

One function in `internal/build` (today's `relayImage`, extended), run by the panel while it relays and again by the receiving agent; the load on the panel's own server goes through it too (conditions 1, 12).

| When | Check | On failure |
|---|---|---|
| Before the build (panel) | target attached, has `image/1`, processor | nothing is built |
| Request (agent) | `ref` form; one `image_in` at a time, under the lock `built_images_remove` takes; `ref` absent or in the agent's own list; then the name is saved (5, 6) | refused, no byte taken |
| Each entry, as it comes | today's allow-list, each once, fresh header; at most 134 blobs (127 layers, config, manifest, spare) | pipe broken |
| Each blob, at its end | SHA-256 and size as streamed equal the name; a blob that starts with `{` and is at most 1 MiB is kept in memory, **at most 2** of them | pipe broken |
| `index.json`, `manifest.json`, `oci-layout` | at most 1 MiB each, **held back, not yet written to Docker** | pipe broken |
| End of the data (the zero frame and the tar's end) | `index.json`: one image manifest, no index, the name is `ref`, its blob is one of the kept two. Manifest: config and at most 127 layers; manifest and config types as BuildKit wrote them here (`application/vnd.oci.image.*`) or Docker's v2 forms; layer types `tar+gzip`, `tar+zstd` or Docker's `rootfs.diff.tar.gzip` only (so no layer starts with `{`); no `urls`, no foreign types. **Every digest named is in this archive with the stated size, and there is no blob that is not named.** `manifest.json`: the same config and the same layers in the same order, `RepoTags` is `ref` (2, 3, 4). **Only `ref` itself**: today `fullTag` also takes `docker.io/<ref>`, and for a name with a dotted host that is another image, one that `ref` neither finds nor removes (seen with a hand-made archive) | pipe broken; Docker never saw a manifest |
| Only then | write the three metadata files and the closing blocks | — |
| Docker's answer | **every** line must be `Loaded image: <ref>` or `Loaded image ID: sha256:…`; any other line is a failure (finding 3; an allow-list, not a search for "Error") | image removed by id, never forced; name kept if that fails |
| After the load | inspect: no reserved label, the right processor, no other name (9); the id goes into the list (6) | as above |

The panel records the id the target reports (8), and cleans and redacts the builder's log again (15).

Holding the metadata back is what makes "before the archive ends" simple: until the last check has passed, Docker holds content with nothing that names it.

**The config's `diff_ids` must be checked too** (corrected after the first version of this text, which said Docker would catch a wrong one). Docker, on both image stores, keeps the files it already has for a claimed layer ID and never looks at the carried blob: an archive whose own layer is present and rightly named, with another image's ID in its config, gets that image's files. So every layer is unpacked (gzip, zstd) as it passes and its digest compared. The relay does this since the fix on branch `w2/relay-checks`, which also holds findings 2 and the exact-name rule; C2 builds on that function.

### Limits (agent's own, condition 10)

- 10 GB counted on the frames' payload; 60 minutes from the request.
- 60 s without an archive byte, until the zero frame. A timer of its own: the protocol's `InputIdle` is 6 minutes. `aliveFrame` does not reset it. After the zero frame only the 60 minutes.
- The disk is watched with `watchDisk` (as `volume_in`) until Docker has answered, for Docker's data root and containerd's directory (11).
- The load's context is the op's: any end above cancels the request to Docker.

### How it fails

| What happens | What is left, and what is said |
|---|---|
| Builder's side cut or `build_run` fails | panel sends `abortFrame`; no closing blocks (13); `transfer_failed` or the build's own code |
| Target's side cut, or target refuses | panel closes `build_run`, which ends the build; the agent's reason |
| A check fails | pipe closed with the error before any metadata; `image_load`, with the reason |
| Too slow, too big, too long, disk low | `stalled`, `invalid`, `timeout`, `disk_full` |
| Agent killed during the load | the name is in the list; the next clean-up removes it if it exists (crash point 11) |
| Panel killed | both streams end; as a cut |

### Memory

On either end: one pipe and copy buffers, at most 2 kept JSON blobs and 3 metadata files of 1 MiB, and a map of at most 134 digests. Nothing is written to a file by ServerDock.

### Tests C2 adds beyond the plan's list

Finding 2 as a refusal (the archive of `TestMissingBlobIsFilledByDocker` through `image_in`); finding 3 (a wrong `diff_id` on real Docker fails the load and leaves no name); a third `{` blob; an extra blob; a `tar` (uncompressed) layer type.

## Not shown by this proof

- A real unpacking longer than 60 s. The 75 s were silence put into the prototype after Docker had answered. It shows that the stream and the hub wait, not that Docker does.
- The same on Docker's classic image store (findings 2 and 3 were seen on the containerd store only).
- Memory on the bench's 1 GB VM.
- An image with a base from a registry. The proof's image is `FROM scratch`, so which layer media types BuildKit passes on from a base image is not seen.
- The panel's memory during a transfer.
