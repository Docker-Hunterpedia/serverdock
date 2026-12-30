# Handover: moving in (plan 0056)

Branch `wip/movein`, with `feat/phase-3a` merged in.

## State

ServerDock can be installed beside another panel. No app can be moved yet: there is no page and no action for moving.

| Step | State |
|---|---|
| S1 guest install | Done, with a guide (its two pictures are missing) |
| S2 installer | Done |
| S3 look at the old panel | Part only: the report's types and the reading of the old proxy's rules (`internal/movein`) |
| S4 records | Not started |
| S5 verdicts, groups, room, asking the old route | Done as plain functions. Nothing calls them |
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

- S3: the Swarm reads for the look, `old_look`, the `movein` tables, `movein.look`. The proxy's files may be read with a never-started helper, under the conditions now in D5.
- For the caller of `ReadRules`: `ProxyRead` is its `Complete`; drop the rules that lead to the old panel itself before `SignIns`, or they count as a host of no app; set `Unread` when the file folder of the static settings is not the one read.
- For the caller of `Ask`: the address is the old proxy's published port on this machine, never one from a label, file or record. Bound how many hosts are asked.
- An entry point is public by the port inside the container: hold it against the published addresses.
- S6b needs plan 0053 (networks), which is not in `feat/phase-3a`. S7 needs 0057. Sealing in S6b and the route file of plan 0058 go back to security.
- The agent's list of reserved ports is read once at start: an app that already has 8443 keeps being served, but its port settings cannot be saved again.
- For plan 0058: reset the start time of the certificate wait of waiting domains at the finish.
- Pictures: `docs/guides/images/beside-another-panel-domain.webp` and `beside-another-panel-webhook.webp`; no shot is defined in `site/scripts/guide-screens.mjs`.

## Not tested

The last commit (webhook note, warning text, guide) was stopped before its checks ended: `npm run check` on the final card (its only failure before, a warning glyph, is fixed), the full `go test ./internal/deploy` (the guest and webhook tests passed), the site build with the new guide (its two pictures are missing), and `cmd/serverdock` since the merge.

A real Dokploy, Coolify, Traefik or machine; `old_values` against a real Docker; the install kill-after-step scenarios with the step `front`; the install end-to-end test since `old_values`; browser tests.
