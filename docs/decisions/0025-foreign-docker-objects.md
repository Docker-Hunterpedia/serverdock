# 0025 — Foreign Docker objects: shown always, removed only by an explicit, previewed human action

**Changed by [0052](0052-two-factor-at-sign-in-counts-for-the-session.md):** `docker.prune` needs the signed-in session and the typed confirmation, not a fresh code.

**Status:** Accepted (plan 0022 approved 2026-12-11). · **Date:** 2026-12-11

**Context.** A server that runs ServerDock also runs other things: containers, images, volumes and networks that ServerDock did not create. They fill the disk, and the admin has no view of them in the panel. Plan 0019 shows how much disk they use and says that cleanup touches only ServerDock's own data (its D3a). The maintainer wants one page that shows what Docker holds, and a way to free it on purpose. The danger is a rule that removes something a person still needs, or a path that removes it without a person: a prune is irreversible, and for a volume it deletes data with no backup.

**Decision.**

1. **ServerDock never removes a Docker object it did not create by itself.** The daily housekeeping job, `cleanup.run` ("Clean up now" included), the reconciler and every other unattended path touch only ServerDock's own objects (plan 0019 D3a stays true).
2. **The one exception is `docker.prune`.** A human admin opens a preview, sees exactly what would go, ticks it, types a confirmation and gives a fresh two-factor code:
   - destructive risk, admin scope, **no `System` reason**: the `SystemInvoker` is denied, it is not in the unattended list;
   - every API token (admin included), MCP client and webhook is denied, by the existing policy table;
   - `Confirm` must equal a Target built from the items as sent: `prune <N> <kind>`, `prune build cache`, the volume's name (one volume) or `delete <N> volumes`. At most 200 items, volumes at most 20, volumes never preselected and with no select-all;
   - audited intent first, with the exact list, then the outcome, with the per-item outcomes.
3. **The agent re-checks every item** against its current state and the preview's fingerprint before it touches Docker (the control plane is not trusted for an irreversible call): no `serverdock.*` key on a labelled object or build tag in any case (the agent's check covers labelled objects and ServerDock's build tags; an image ServerDock pulled carries no label, and is protected by the control plane's `managed_images` check, read again before each image), a container not running, no container in any state using an image, volume or network, only `local` volumes with a creation time, never Docker's own networks. Nothing is forced. A container's anonymous volumes are kept (`v=0`). An image's tags are removed one by one, and only when the SHA-256 of the current full tag list equals the previewed one; a half-done untag is reported with its count.
4. **Reading is separate from removing.** The inventory lists everything, read-only, admin scope, never to MCP. Labels are read in the agent and never sent beyond it. It never reads environment variables, command lines, labels outside three Compose keys, volume options, mountpoints, bind sources, image config or build cache descriptions: the decoders have no field for them.
5. **One removal at a time.** `docker.prune`, `cleanup.run` and `services.remove_versions` share one slot. A user-run removal that finds it busy answers 409; the daily job tries it once, never waits, and records "skipped: a removal was running".

**Consequences.**

- The page is read-only plus one write, so the surface stays small and reviewable. A foreign container cannot be started, stopped or inspected from it (plan 0022 D11 recommends that this arrives with "adopt existing containers", and not before).
- A prune can hold the removal slot for up to 10 minutes, so the other removals answer 409 instead of waiting.
- A network that a container is attached to in the milliseconds between the agent's re-check and Docker's removal can be removed. Docker refuses it while the container runs; a container that is only created can then not start. This is accepted and recorded in `docs/security.md`: closing it would need a daemon-side lock ServerDock does not have.
- Docker's build cache can be pruned from the page, as a human action only (plan 0019 D3a stopped the daily job doing it). The prune sends `all=true` with an `until` filter and no other filter, so it removes records last used before the preview was read, shared and internal ones included.
- A foreign object that a later ServerDock release learns to label is protected by the label check without a change here.
