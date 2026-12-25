# 0045 — Adoption reads the values and single files of the containers it takes over

**Status:** Accepted (plan 0044, approved; the reading by the dry run ruled 2026-12-25). Amends [0025](0025-foreign-docker-objects.md), decision 4. · **Date:** 2026-12-25

**Context.** ADR 0025 says that what ServerDock reads of a foreign Docker object never includes environment variables, command lines, bind sources or image config. An adoption (plan 0044) makes a ServerDock app of containers that run already. It cannot do that without their settings. And what a deploy would refuse must be found before the old app is stopped, not during the outage.

**Decision.**

1. For the containers a signed-in admin names, and no others, `adopt.plan`, `adopt.start` and the steps of an adoption may read their `Config` and `HostConfig`, the values of their variables and the single files mounted into them.
2. Values and file contents stay in the server's memory in the dry run. They are never in an answer, a job input, a log, an error, an audit row or the plan's digest. They are stored only when the adoption starts, in sealed columns.
3. The operations are local only: an enrolled server is never asked for them.
4. A command is stored readable, as for every app. Parts that look like a secret are moved to a variable; the dry run says at each command that the rest stays readable.
5. The old containers are stopped and their restart policy set to `no`. Nothing of them is ever removed or renamed, and no volume, folder, image or network of theirs is deleted. Going back starts them again; that one step runs with nobody at the keyboard when an adoption fails.

**Consequences.** ADR 0025 stands for everything else: the Docker page and every other path still read no values. Until an adoption is finished or returned, `docker.prune` refuses the old containers and the new volumes.
