# Handover: Stop and Start (plan 0052)

## State

Complete on branch `wip/stopstart`, ready to merge into `feat/phase-3a`, which it already contains.
The last code commit is `b8a9bb76`. The third systems review's required points 1 and 2 and its
should points 1 and 3 are done; should 2 is in the guide under "Not available".
The database migration is `0035_stop_and_start.sql`. A migration is never edited once it is merged.

## Open

- The guide's picture `docs/guides/images/stop-and-start-dialog.webp` is not on this branch.
- The website was not built for the changed guide.
- "It is stopped: this also starts it." is also shown by the other deploy dialogs after a Stop
  that failed, where the app still runs. Only the failed-deploy card was changed.
