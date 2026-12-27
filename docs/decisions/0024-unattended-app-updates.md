# 0024 — Unattended app updates run as the system, only under a human-approved policy

**Changed by [0052](0052-two-factor-at-sign-in-counts-for-the-session.md):** approving a policy needs the signed-in session, not a fresh code.

**Status:** Accepted 2026-12-11 (plan [0021](../plans/0021-auto-update-policies.md), approved by the reviewer; the maintainer accepted the recommended defaults). It amends [ADR 0012](0012-docker-client-and-op-protocol.md)'s rule that a queued job runs as the actor that queued it, with one exception. · **Date:** 2026-12-11

**Context.**

- ServerDock never updated an app by itself. It asked registries once a day and said "update available". Every comparable tool is asked for the next step: update the app inside a time window, with a backup first, and roll back when it does not come up (Portainer #3434, Komodo #314, #952, #979, Cloudron).
- Everything ServerDock runs as a job runs **as the actor that queued it**. The stored actor is checked again at run time, so a revoked token or an expired two-factor window takes effect then (`actions.Def.JobOnly`, `Actor.validate`, `jobs.run_deploy`). An unattended update has no actor at 03:00: the admin's session has expired, and a fresh-code rule cannot be met.
- The rejected way is to run the update as the admin who turned the policy on. It needs a stored credential or a session that outlives its own rules, which is the thing the actor model exists to prevent.

**Decision.**

1. **A policy is opt-in, per service, and approved by a human with a fresh two-factor code.**
   - `services.auto_update_set` and `services.auto_update_resume` are `Sensitive`: every API token, MCP client and webhook is denied. `services.auto_update_off` takes write scope and no code, because turning it off only removes unattended change.
   - The policy is bound to the **approved repository** (the normalised registry host and path at the time it was turned on). A different repository turns the policy off.
   - It covers registry images on a **version tag** (`1.2.3`, `17.2`, `v2.4.1-alpine`), patch or minor within the same major, never a major version; never git services or bind-mount services. (ServerDock updates itself through its own signed path, which publishes no registry image, so no repository is excluded by name.)
2. **One enqueue path accepts the system actor.**
   - `jobs.EnqueueAutoUpdateDeployTx` runs inside the caller's write transaction and writes only `deploys.kind = 'auto_update'` with `actor_kind = 'system'` and a job whose `actor_blob = 'system'`.
   - `EnqueueDeploy`, `EnqueueDelete` and `Enqueue` still refuse the system actor and refuse the kind (`TestOrdinaryEnqueueRefusesTheSystemActor`).
   - It **refuses** with `ErrServiceBusy` when any job of the service's lock key is queued or running, and never supersedes: a human's work always wins.
   - Only `autoupdate.run` calls it.
3. **One run path accepts it.** `Runner.Run` has a branch that runs **before** the actor is rebuilt: a deploy job whose actor is the system.
   - It reads the deploy by `deploys.job_id = job.id`, never from the job's payload.
   - It requires deploy kind `auto_update`, deploy actor `system` and the job's `actor_blob = 'system'`. Anything else is a denial: audited with an empty actor, logged, and the job fails `denied`.
   - It invokes `jobs.run_auto_update` (`ConsoleOnly`, with a System reason) through the one `SystemInvoker`.
4. **The run-time guards of `jobs.run_auto_update`**, read in one transaction just before the pipeline starts:
   - the job and the deploy are system and `auto_update`;
   - the policy is on and not paused;
   - the policy's `last_deploy_id` is this deploy and `last_outcome = 'running'`;
   - the approver (`set_by_kind = 'user'`) still exists and is still an admin;
   - the service's current repository **and** the snapshot's repository equal `approved_repo`;
   - the service still qualifies (no bind mount added, still a version tag, not git).

   When a guard fails, nothing is touched: the deploy ends `failed` with `policy_changed` (`app_safe = yes`) before any pull, and the policy is **paused** with a fixed reason, or turned **off** when the repository changed.
5. **Everything else is the normal deploy pipeline.** Pull **by digest**, the health gate, blue-green or stop-first, and the automatic rollback before the switch. `services.image_ref` changes at the commit (compare-and-swap), never at enqueue, so a failed update leaves the desired image as it was.
6. **A failure pauses the policy** until a human resumes it. A backup is taken first where one is possible; a failed backup skips the update.
7. **The audit trail names the approver.** Each run row carries `executor = system`, `policy_set_by` and `policy_set_at`. The deploy's actor reads "Auto-update" in the panel.
8. **No new background work.** Discovery is part of the daily housekeeping run. Application is one system job kind queued on the scheduler's existing timer.

**Consequences.**

- `docs/security.md` gets a supply-chain entry (a compromised upstream tag), with its mitigations and its honest limit: **a malicious or broken image that passes its health check stays live until a human acts.** ServerDock has no post-switch watch in v0.1.0 (a later plan), and no signature check of app images (cosign: a later item under Gaps).
- The sentence "`jobs.run_deploy` never runs as `system`" stays true: `jobs.run_auto_update` is the exception, and it is listed under [Unattended destructive actions](../security-unattended.md#unattended-destructive-actions) with the guards above.
- A test pins each guard (`TestOnlyAutoUpdateDeploysRunAsSystem`), and a second test pins that no other path accepts the system actor.
- The registry client that lists tags is a new outbound surface. It dials with the rule-10 address checks, judges each host (including the token realm) by its own `allow_private`, follows no redirects and uses no proxy.
- Policy changes are classified like ShieldDock's settings (ADR 0022): widening changes (on, minor, a longer window, resume) are `Sensitive` and recorded as such; the verdict goes into the audit row and one quiet alert names the actor.
