# 0067. Catch up missed pushes only where a push was shown to deploy

Date: 2027-01-02. Plan: [0066](../plans/0066-missed-pushes.md), part 2.

## Context

A push that arrives while ServerDock is down is lost. Since v0.3.0 the look after a start shows the newer commit with a **Deploy** button. Building it without being asked can put a version live that nobody chose: over a rollback, from a repository whose name passed to somebody else, or on an app whose webhook was removed at the host.

## Decision

ServerDock builds and deploys a missed commit only when every point holds; else it shows it.

- A verified push of this repository and branch reached the app less than 30 days ago (`git_sources.push_proven_at`). A change of source, switch or webhook, disconnecting the GitHub App, a move, a restore and an absence of more than 24 hours end the proof, and a catch-up uses it up. A push to the GitHub App proves only the apps it builds (the first 20 of a repository and branch).
- The absence is judged once at each start, before it writes anything, by what only the running server writes: the metrics rollups, and when a job was queued or started. The audit log and the end of a job do not count, as console commands on a stopped server write them. When the result cannot be written, the start catches up nothing and leaves `DATA/push-proofs-stale`, and the next start ends every proof.
- The repository's id is the known one.
- What runs and what was built last are ordinary builds of the branch, automatic builds are on, and nothing is queued or running. All asked again in the transaction that queues, and what runs once more with the deploy.
- The commit's message does not ask for no build. It is read with Git's `fetch` of that one commit (depth 1, no tree), which GitHub, GitLab, Codeberg and Bitbucket answered on 2027-01-02.

It goes through `builds.start` with the actor a push would have, so holds and locks refuse it, and it runs at low priority. There is no timer: one look after each start, not within 10 minutes of the last, and one more 5 minutes later for what could not be judged.

An older delivery that is sent again later is not checked: it is a person's act, and the guide says to use **Deploy** or send it again, not both. Previews are not caught up yet.

## Consequences

- An app whose pushes have not arrived in 30 days, or after a long absence, is only shown. This is meant.
- A webhook removed only at the Git host can cause one catch-up.
- A snapshot of the whole server that is less than a day old cannot be told from a restart.
- Whoever controls a self-hosted Git server can answer any id.
- The GitHub delivery is remembered by the hash of its body as well as by its number, two ids each, so the quota of ids is 40,000: 20,000 deliveries in 72 hours.
- A server whose apps all run elsewhere or are stopped writes no rollups. The start of its daily job is then its only sign of life, so a restart just before that job can end the proofs. This errs on the side of showing.
