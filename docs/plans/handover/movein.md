# Handover: moving in (plan 0056)

Branch `wip/movein`, with `feat/phase-3a` merged in.

## Stopped on 2026-12-31 at the maintainer's request (this section wins over older lines)

Ships in **v0.5.0 or later**. A change for the five required points of the [security review of the records](reviews/movein-security.md) is committed (`d6cc8143`) and has not been looked at again. After it, and with networks merged in at `31e1e8e7`: old host names replaced whole and the networks of old apps planned (`d81e2845`), one internal way to make a database that came from another panel (`016dc721`), `movein.choose` with sealed values (`492c7373`), no preview for a moved app (`167f4246`). That is **a part of S6b**; everything builds, but the tests of these last commits were not reported.

**Next:** 1. compare `d6cc8143` with the five points; 2. the tests; 3. finish S6b, then security looks at it; 4. S7, S10 and the rest. The migration must get the next free number.

## State

ServerDock can be installed beside another panel. A signed-in administrator can, by the API only, look at what the other panel runs and read Dokploy's records. There is no page yet and no app can be moved.

| Step | State |
|---|---|
| S1 guest install | Done, with a guide (its two pictures are missing) |
| S2 installer | Done |
| S3 look at the old panel | Done: `old_look`, the `movein` tables (migration 0041), `movein.look`, `movein.get` |
| S4 records | Done: `old_records`, `movein.read_records`, `movein.forget_records` |
| S5 verdicts, groups, room, asking the old route | Done; used by look and get (room is not used yet) |
| S6a values of the old apps | Done (`old_values`). Nothing calls it |
| S6b to S13 | Not started |

## The security review of the code (at 2df988c)

Approved with four required changes. All four are written, each with a test. Security has not looked at them again.

| Point | What was done | Commit |
|---|---|---|
| R1 a lock in the old files could be missed | keys without regard to case, known keys listed, everything else makes the report incomplete; unknown TLS options lock the host | f1b51c58 |
| R2 an app could be "moves" though its route has a sign-in | a name keeps all its apps; a locked name of no app stops every "moves" | f1b51c58 |
| R3 one label could hang the server | each middleware once, at most 64 references and 2000 routes | f1b51c58 |
| R4 `old_values` took a changed service | the service's version is compared; an update or mixed containers: refused | the commit after it |

Of its optional points, 5xx and 407 and the route to `api@internal` are done; the sentence in `checkNeighbours` is not.

Stopped here for v0.3.0 (scope closed). Moving in is v0.4.0.

## Open

- Volume sizes are not asked yet (they show as -1) and the memory an app uses is not measured: S6b or S8 need both.
- Records are read from Dokploy v0.32.1 only (229 migrations). Another version is said to be unknown. A further version is added by running the integration test with its migrations (`SD_DOKPLOY_SCHEMA`).
- The activity entry of `movein.read_records` names the action and the server, not the panel's version and tables as the plan says.
- D9: after a restore of state, open moves should show as ended by the restore. Not done.
- `movein.cancel` is not made (S8); records of an ended move are swept.
- The migration is 0041, after networks.
- S6b needs plan 0053 (networks). S7 needs 0057 (branch `wip/loaddata`). Sealing of choices in S6b and the route file of plan 0058 go back to security.
- The agent's list of reserved ports is read once at start: an app that already has 8443 keeps being served, but its port settings cannot be saved again.
- For plan 0058: reset the start time of the certificate wait of waiting domains at the finish.
- Pictures: `docs/guides/images/beside-another-panel-domain.webp` and `beside-another-panel-webhook.webp`.

## Not tested

A real running Dokploy, Coolify, Traefik or machine: the look runs against a fake Docker (one hand check showed that Docker's archive call reads a bind mount of a never-started container, mode 600 files too). The records SQL ran against a real Postgres with Dokploy v0.32.1's migrations, without rows of a real install. `old_values` against a real Docker; the install kill-after-step scenarios with the step `front`; the install end-to-end test since `old_values`; browser tests; the site build.
