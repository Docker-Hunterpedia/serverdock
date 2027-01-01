# Plan 0065 — What already runs on a server (Phase 3D: D6)

**Status:** DRAFT, for review (second version: both reviews are worked in, see "Review changes"). Nothing built. **Author:** AI · **Date:** 2026-12-29
**Parent:** [plan 0048](0048-phase-3.md), part 3D, D6. **Builds on:** [plan 0049](0049-root-helper-and-server-pages.md). Shares its listener reader with [plan 0050](0050-server-firewall.md). Only step group B and part 2 need [plan 0062](0062-rollout-to-servers.md).

"To be proven (Sn)" marks a fact nobody has checked yet, with the step that checks it. No test, build or measurement was run for this plan.

## Goal

1. **Part 1:** a page shows what runs on a server **outside of Docker**: programs and services with their ports, for example an nginx or a PostgreSQL installed with apt. A person sees why port 80 is taken, and what would be lost if the server were set up anew.
2. **Part 2:** containers that already run on a **connected** server can be adopted, as on the panel's own server (plan 0044). It may never be built (step C1 decides).

**Three step groups. Group A, the list on the panel's own server, ships alone.** Group B brings the list to connected servers. Group C is part 2.

## Out of scope

- Taking over a system service into a container. ServerDock shows it and leaves it alone.
- Reading configuration files, or guessing which websites an nginx serves.
- Moving in beside another panel (ADR 0055 and its own plan).
- Watching for changes, history, alerts.
- Folders of the server and published ports on connected servers. The agent refuses them, and this plan does not change that.

## What exists

| Part | Where | Used for |
|---|---|---|
| List of services | `cmd/serverdock/hostread.go` `readServices`, `internal/hostjob/reads.go`, `parse.go` (`ShowProperties`, `ParseShow`) | The base of the list |
| Listeners with owner | `internal/checks/ports.go` (`portOwners`, `ParseProcNetTCP`, `maxFD`): TCP only, for given ports, without uid and unit | The start of D1's reader |
| Root reads | `rootReads` in `cmd/serverdock/hostjob.go` (`sshkeys.list`, `check.run`) | `runs` is one more |
| Containers and their ports | `container_list`, `container_ports`, the Docker page | Links |
| Adoption on the panel's server | `internal/adopt` (`run.go`, `return.go`, `byhand.go`), `internal/agentops/adoptops.go`, ops `adopt_*`, all local-only | Part 2 |
| Pages of a server | `web/src/routes/(shell)/servers/[name]/` (`services`, `check`), `JobsGate`, `ResponsiveTable`, `Card`, `Badge` | The page of D3 |

# Part 1 — The list

### D1 — One read, `runs`

A new **root read** of the job socket, without values. Seeing whose process a listener is needs root.

**One reader of listeners.** `internal/hostfw` gets the function `Listeners`: `/proc/net/{tcp,tcp6,udp,udp6}` with address, port, uid and inode, and the process, its control group and its program. Plan 0050 S1 needs the same. Whichever plan is built first makes it, and the other uses it. `internal/checks/ports.go` keeps its own small use.

**Whose is a listener?** Rules in this order. A name alone never counts: any user can choose the name of a program, a unit in his own session, or a path in his own view of the files.

| # | The process | Shown as |
|---|---|---|
| 1 | Its control group is a container's (`docker-<id>.scope`, or `/docker/<id>`) | The container, by id. The panel links it |
| 2 | It is Docker's `docker-proxy`: uid 0, under `docker.service`, the packaged program | The container that publishes this port, from `container_list`. No match: "Docker" |
| 3 | It is the system's first process (a socket unit waits for a connection, as `ssh.socket` does on some systems) | The service that the socket starts, matched by the socket unit's `Listen` and `Triggers` |
| 4 | Its control group lies under `/system.slice/` **and** systemd says that a loaded unit has exactly this `ControlGroup` | That unit |
| 5 | Its control group lies under `/user.slice/` | "Started by the user X". Also if a part of the path is called `cron.service` |
| 6 | Anything else | "Not known", with its port. Never left out |

The join in rule 4 is by `ControlGroup` from `systemctl show`, never by the name. Old systems without unified control groups: to be proven (A1), else rule 6.

**Which package?** Asked only if all of this is true: the file behind `/proc/<pid>/exe` is the same (device and inode) as the file at that path for root; it is root's and not writable for others; the path holds none of `* ? [ \`, since `dpkg -S` takes patterns. Otherwise empty. A program that was replaced since its start is "Program not known". At most 50 packages and 3 s in all.

**Descriptions.** `systemd-run` uses the whole command as the description, and commands hold passwords. So the unit's own description is given only if its file is not under `/run/systemd/transient/`. Otherwise: "Started by hand with systemd-run". Known names use our text. The read `services` has the same fault today: it is fixed in the shared code in the same step.

**Never in the answer:** command lines, arguments, environment, working folders.

**Limits.** 300 rows. Before cutting: system units first, then root's processes, then others; at most 50 rows for one user, because any user can open 300 ports. The number of processes, open files and the total time (10 s) are capped. An answer that was cut says so and says how many rows are missing where that is known. 256 KiB in all.

### D2 — Three groups

- **Installed on this server:** units and programs that are neither the system's nor ServerDock's.
- **Started by hand or by a user:** rules 5 and 6, and units under `/run/systemd/transient/`.
- **Part of the system:** closed at first. A row lands here only if **all** is true: its name is on a fixed list (`ssh`, `cron`, `systemd-*`, `docker` and so on), rule 3 or 4 confirmed the unit, and its file is not transient. ServerDock's own units too.

A wrong guess then shows too much, never too little.

Containers are not a group. Their ports are a short list of links under the groups, so that "who has port 80" always has an answer.

### D3 — The screen

There is no approved mock for D6. This is the description to show the maintainer **before step A3 is built**.

**Where:** Servers → This server → Services, button **"Programs and ports"**. Address `/servers/local/runs`. No new tab: there are seven already. The result of the server check for ports 80 and 443 links here too.

**Head:** the server's head and tabs as on every page. Guide link "What already runs on a server".

```
Programs and ports                                   [ Read again ]
What runs on this server outside of ServerDock. Read at 14:20.
Nothing here is changed or watched.

[ Search a name or a port        ]

+- Installed on this server ------------------------------- 3 -+
| Program              Ports                    State    Boot  |
| nginx                80 TCP   Everybody       Running  Yes   |
|  Web server          443 TCP  Everybody                      |
|  Package nginx                                               |
| postgresql@16-main   5432 TCP This server     Running  Yes   |
|  PostgreSQL 16       only                                    |
|  Package postgresql-16                                       |
| backup-agent         No ports                 Failed   Yes   |
|  No package                                                  |
+--------------------------------------------------------------+
+- Started by hand or by a user --------------------------- 1 -+
| node                 3000 TCP Everybody       Running  No    |
|  Started by the user deploy                                  |
|  It does not come back after a restart of the server.        |
+--------------------------------------------------------------+
> Part of the system (24)
+- Ports of containers ------------------------------------ 2 -+
| 8080 TCP   shop-web        Open on the Docker page           |
| 25 TCP     mail            Open on the Docker page           |
+--------------------------------------------------------------+
```

**Columns** (the table component that turns into cards on a narrow screen):

| Column | Content |
|---|---|
| Program | Name in bold (the unit without `.service`, or the program). Below, small: the description, then "Package …", "No package" or "Program not known" |
| Ports | One line each: number, TCP or UDP, and **"Everybody"** or **"This server only"**. Otherwise the one address. "No ports" |
| State | Badge with word and symbol: Running, Stopped, Failed, Starting. The same words as on the page Services |
| Starts at boot | Yes, No, When needed, Not known. For programs without a unit: No |
| (last) | Menu: "Open in Services", "View log". Only for confirmed units. No button changes anything |

**Search** looks in names, descriptions, packages, users and port numbers, in all groups and in the ports of containers. A group that is closed opens if something in it matches. "80" finds the port 80, not 8080: a number is compared as a whole.

**About "Everybody":** one note above the first group: "Everybody means: the program accepts connections from every address. A firewall of your provider is not seen here." If plan 0050 is built and on, each row gets "Let in" or "Closed by the firewall".

**States of the page:**

| State | Words |
|---|---|
| Reading | "Looking at what runs on this server…" The button is disabled |
| Nothing in the first two groups | Card "Installed on this server": "Nothing was found besides the system, ServerDock and containers." |
| No containers with ports | The card is left out |
| Search without a match | "No program and no port matches." For a number: "Nothing listens on port 81." |
| Cut | "The first 300 are shown. 40 more were found, most of them of the user deploy." Without a number: "The list is not complete: the server has too many open files to look at all of them." |
| Docker did not answer | "Docker did not answer, so ports of containers may be shown as 'Docker'." |
| Server buttons are off | The usual card (`JobsGate`) with the command. No empty list |
| The read failed | "What runs here could not be read." with the reason. An older list stays, with its time and "This list is from 14:20." |

**For screen readers and keyboard:** each group is a heading and a table with a caption; the closed group is a button with `aria-expanded`; "Read again" announces "The list is up to date."; no word is told by colour alone.

### D4 — On a connected server (step group B)

The same page under `/servers/<name>/runs`, through `host_read` and the decoders of plan 0062 D6. `runs` belongs to level `updates`: it changes nothing and tells names and ports. Root agreed to a short list, so this read is **named** in `serverdock-host status`, in the text of `on` and in the "Add a server" dialog. A helper that is older does not know it: "Update the helper of this server." Without the helper: the command. Never an empty list.

It is a root read, and plan 0062 D2 gives the connected helper none so far. It gets into its list with this one name, and its answer is made of cleaned fields only.

# Part 2 — Adopting on a connected server

**Built only if C1 says so.** Then this part becomes a plan of its own, with the rules below as its start. Security would rather not have it, and part 1 does not need it.

### D5 — What root agrees to

These ops read a container's variables, copy its volumes and folders, stop it and start it. With `volume_out` the copies can leave the server. A taken-over panel cannot do this on a connected server today. So:

- **Named apps only:** `serverdock-host adopt on <compose project or container>…`. It prints which containers match, with their volumes and folders, and asks. The panel's page shows the finished command. No `--all`.
- The text of the command, the page and the guide: "Until <time> the panel can read the variables, files, volumes and folders of these apps, copy them away, and stop and start them."
- **Stored in `/etc/serverdock-agent/`**, in a file that only root can write and the agent can read, with the names and the end as an absolute time, 24 hours ahead. Not in the agent's data folder, where `builder.json` is. The agent reads it at **every** op. Unreadable, wrong, or an end more than 24 hours ahead: off.
- The command belongs to root's own program (plan 0062 D4), not to a file that the agent's user can change.
- **`--docker-page` does not change.** In the mode `own` the panel cannot see foreign containers. An own op `adopt_list` gives id, name, image and Compose project of the named containers only, and ends with the window. `docker_inventory` stays as it is, held by a test.
- **Folders:** the rules are made on the agent from its own paths (`internal/policy/bind.go`), with Docker's folder, the agent's data and `/etc/serverdock-agent`. Never from the request. Without them the ops are not served.

### D6 — The agent remembers what it stopped

Before the first `adopt_policy` or `adopt_stop` of a container the agent writes a record to its data folder, on disk before it goes on: id, creation time, whether it ran, its restart policy.

| | Window open | Window over | `adopt off` |
|---|---|---|---|
| `adopt_start`, and `adopt_policy` back to the **recorded** policy | Named apps | Recorded ones, always | Recorded ones, always |
| `adopt_read`, `adopt_copy`, `adopt_file` | Named apps | Recorded ones, until 24 hours after the record | No |
| Everything else | Named apps | No | No |

`adopt.close` and a finished way back remove the record. A record that cannot be read counts as none, and the page names the command of D7. A clock set back does not open a window: an end more than 24 hours ahead is off.

### D7 — If something breaks

- **One rule, as today:** a failure goes back (`jobs.ReturnTx`). A cut line is a failure. Nothing is resumed, because `adopt_copy` refuses a volume that is not empty.
- The way back waits up to an hour for the server, as it waits for Docker today (`awaitDocker`). After that the state is "needs attention". **When that server connects again, the way back is queued once more**, once for each connection.
- **On the server itself:** `serverdock-host adopt status` prints from the record which containers were stopped and the commands that bring them back. The record belongs to the agent's user, so only ids and names of the strict form are printed. No variables. The page names this command before the start.

### D8 — What is refused there, with the reason

A database that ServerDock would manage (it can come as a plain app with a volume, without ServerDock's backups); a published port that visitors use (a domain needs the edge kind of agent); a network shared with other containers. A folder of the server is copied into a volume, as today.

## Data model

Part 1: nothing. Part 2: `adoptions.server` (empty: the panel's own), next free migration number.

## Actions

| Action | Who |
|---|---|
| `host.runs` | Administrator, session only. No token, no MCP: it is a map of what can be attacked |
| `adopt.*` with a server (part 2) | As today: administrator, session only, the project's name typed |

## Threats

| # | Threat | Answer | What stays |
|---|---|---|---|
| T1 | The list helps an attacker | Session of an administrator only, not stored | A taken-over panel can read it |
| T2 | Names carry harmful text | Cleaned and cut by root and again by the panel, shown as text | — |
| T3 | Command lines with passwords, also as a description | D1: never read; transient units get our words | — |
| T4 | A local user hides a program behind a known name, or pushes real rows out | Rules of D1 and D2, limit for each user | A program can hide from the list only as root |
| T5 | Part 2: a taken-over panel reads, copies, stops and starts foreign apps | D5: named apps, 24 hours, root's own command | Within these hours, for these apps, it can. After them it can start what was stopped |

## Failure modes

| What happens | What the user sees |
|---|---|
| The helper is off | The command, no list |
| A process ends during the read | It is missing, or "Program not known" |
| `dpkg -S` is slow | The package is left empty |
| Too much to look at | "The list is not complete" (D3) |
| Part 2: the line is cut for 2 minutes | The adoption goes back, and the old app runs again |
| Part 2: the line is cut for 2 hours | "Needs attention. The old app may be stopped." It goes back when the server is there again |

## Footprint

- 0 while idle on both sides. One read on demand: aim under 2 s and 20 MB. Measured as the peak of the helper's unit on a 1 GB server with 300 units and 2,000 sockets (A1).
- The panel: at most 0.1 MB more. No new dependency.
- Part 2: C1 measures the slim agent **with the ops of plans 0062 and 0063 in it**, or with their limits taken off (0.04 and 0.06 MB of the 0.22 MB that are left). If the adopt handlers do not fit, part 2 stops. A higher ceiling or "only with the full agent" would need an ADR.

## Steps

| Step | Content | Done when |
|---|---|---|
| **Group A: the panel's own server. Ships alone** | | |
| **A1** (M) | `Listeners` in `internal/hostfw`, the rules of D1, the read `runs`, the fix in `readServices` | Fixtures for every rule: host network, `docker-proxy`, Docker without it, a socket unit, a user unit named `cron.service`, a process in its own mount namespace, a path with `*`. `systemd-run` with a known word: the word is in no answer, also not of `services`. nginx, PostgreSQL and a program started by hand are found on each supported system. Time and memory written down |
| **A2** (S) | Groups, known names, limits, the action | An unknown unit is never in the closed group. 300 ports of one user do not push nginx out |
| **A3** (M) | The page of D3, **after the maintainer has seen it**; guide, links | Every state of D3; keyboard, 390 px, dark mode; accessibility review. **Can be released** |
| **Group B: connected servers. After plan 0062 S6** | | |
| **B1** (S) | `runs` in the list of `serverdock-host`, level, words of `on`, `status` and the dialog, decoder with fuzz, the page | On a real second server; an old helper gives its sentence. **Can be released** |
| **Group C: part 2. Any time after plan 0062 S5** | | |
| **C1** (M) | Proof: size of the slim agent, and five common Compose projects judged by `adopt.plan` with the rules of D8 | Numbers in the PR. Fewer than three, or no room: part 2 ends here and this plan says so |
| **C2** | A plan of its own from D5 to D8 | Reviewed |

What that plan has to test, so that it is not lost: an id without a record after 24 hours; a recorded one after 24 hours; a clock set back; `adopt off` in the middle of a copy, and the way back still works; mode `own` with `adopt on`; the line cut for 2 minutes and for 2 hours in each state. It names what is local today and needs the server: `QueueStep`, `Clear`, `Runs` and `Resync` (`internal/adopt/adopt.go`), the inventory and the disk reads.

## Tests

- **Unit:** parsing `/proc/net` (fuzz), each rule of D1, groups, limits, order before cutting.
- **Integration:** real services in a VM in CI on each supported system.
- **By hand on a 1 GB test server:** the read beside running apps.

## Guide

"What already runs on a server" with A3, extended for connected servers with B1. In `docs/guides/` and `site/src/data/guides.ts`, with pictures and a Guide link on the page, in the same PR.

## Reviews required

Security (A1, B1; part 2 as a whole), footprint (A1, C1), accessibility (A3), systems (part 2). `docs/security.md` names the read with A1; the row "adopt on" under "A compromised hub drives an enrolled agent" comes with part 2.

## Only a person can test

- A server that has been in use for years: is the first group useful, or full of noise?
- Whether "Everybody" and "This server only" are understood.

## Review changes

| Change | Solved in |
|---|---|
| Security R1: a description can be a command line | D1 (descriptions), T3, A1 |
| Security R2: unit and package can be faked | D1 (rules, package), D2, T4, A1 |
| Security R3 and systems 2: the agent keeps the record | D6 |
| Security R4: `adopt on` and `--docker-page own` | D5 (`adopt_list`) |
| Security R5: what root agrees to, named apps, folders | D5, T5 |
| Systems 1: no waiting, no resuming | D7 |
| Systems 3: the commands on the server itself | D7 (`adopt status`) |
| Systems 4: where the choice is stored | D5 |
| Systems 5: containers are not "by hand" | D1 (rules 1 to 3), D3 (ports of containers), A1 |
| Systems 6: size decides early | Footprint, C1 |
| "Should" points of both | D1 (limits, one reader), D4, groups A, B and C, D7, Footprint |

**Where the two reviews differ:** security allows recorded containers to be read and copied for 7 days, systems for 24 hours; the shorter one is taken. Systems lets them be read after `adopt off`, security does not; off means off, and only the way back stays. `adopt on --all` (security: "may exist") is left out.

## Questions for the maintainer

1. **Is the screen of D3 right?** It has no approved mock. Recommended: a page behind "Programs and ports" on Services, not an eighth tab.
2. **Should adoption on connected servers be built if C1 shows that few apps qualify?** Recommended, and planned: no. Both reviews: safe to build on.
