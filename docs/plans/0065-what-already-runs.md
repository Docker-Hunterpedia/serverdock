# Plan 0065 — What already runs on a server (Phase 3D: D6)

**Status:** DRAFT, for review. Nothing built. **Author:** AI · **Date:** 2026-12-29
**Parent:** [plan 0048](0048-phase-3.md), part 3D, D6. **Builds on:** [plan 0049](0049-root-helper-and-server-pages.md), [plan 0050](0050-server-firewall.md) (its list of listeners), [plan 0062](0062-rollout-to-servers.md) for connected servers.

"To be proven (Sn)" marks a fact nobody has checked yet, with the step that checks it. No test, build or measurement was run for this plan.

## Goal

1. A page shows what runs on a server **outside of Docker**: system services with their ports, for example an nginx or a PostgreSQL installed with apt. A person sees why port 80 is taken, and what would be lost if the server were set up anew.
2. Containers that already run on a **connected** server can be adopted, as on the panel's own server (plan 0044).

## Out of scope

- Taking over a system service into a container. ServerDock shows it and leaves it alone.
- Reading configuration files, or guessing which websites an nginx serves.
- Moving in beside another panel (ADR 0055 and its own plan).
- Watching for changes, history, alerts.
- Folders of the server and published ports on connected servers. The agent refuses them, and this plan does not change that.

## What exists

| Part | Where | Used for |
|---|---|---|
| List of services | `internal/hostjob/reads.go` (`ServicesData`), `cmd/serverdock/hostread.go` `readServices` | The base of the list |
| Listeners with owner | `internal/checks/ports.go`; plan 0050's read `firewall.read` (not built yet) | Ports |
| Containers and their ports | `docker_inventory`, `container_list` | Left out of the list, linked to the Docker page |
| Adoption on the panel's server | `internal/adopt` (`plan.go`, `run.go`, `return.go`), ops `adopt_read/policy/stop/start/copy/file`, all local-only | Part 2 |
| Root opt-ins on a connected server | `builder on` in `internal/agentcmd`, and the levels of plan 0062 D3 | The model for D4 |

## Design

### D1 — One read, `runs`

A new read of the root helper, no values. It joins two lists that root can already make:

1. services that are running or are enabled (`readServices`);
2. listeners from `/proc/net/{tcp,tcp6,udp,udp6}` with their process and its unit, by the code of plan 0050 S1. If that is not built yet, this plan builds that part first, in the same package, and plan 0050 uses it.

Seeing whose process a listener is needs root. So this is a **root read**, as `check.run` is, and not one of the read helper's own user.

The answer per entry: unit, a short description (ours for well-known names), the package that owns the program (`dpkg -S`, at most 50 and 3 s in all; else empty), state, starts with the server or not, and its ports with "everybody" or "this server only". At most 300 entries and 128 KiB. **No command lines:** they often hold passwords.

### D2 — What is shown

Three groups, in this order:

- **Installed by you:** services that do not belong to the system or ServerDock.
- **Ports without a service:** a program somebody started by hand. Name of the program and the user it runs as.
- **Part of the system:** closed at first. A fixed list (`systemd-*`, `ssh`, `cron` and so on), ServerDock's own units and Docker.

A unit that is not on the fixed list always goes into the first group. A wrong guess then shows too much, never too little.

Each row can lead to the pages Services and Logs (plan 0049). There are no buttons here. A port that is open to everybody says so. If ServerDock's firewall is on, the page adds whether it lets the port in; otherwise: "A firewall of your provider is not seen here."

The page reads when it is opened, and on "Read again". Nothing is stored.

### D3 — On a connected server

Through `host_read` of plan 0062. The read `runs` belongs to level `updates`: it changes nothing and tells names and ports only. Without the helper the page shows the command that turns it on. It never shows an empty list as if nothing ran there.

### D4 — Adopting on a connected server

The six adopt ops become `EnrolledOK` with the capability `adopt/1`, and the agent serves them **only** after root ran there:

`serverdock-agent adopt on` … `adopt off`, stored in `/etc/serverdock-agent/`, as `builder on` is.

Why root must agree: these ops read the variables of containers ServerDock did not make, stop them and copy their data. A panel that is taken over cannot do this on a connected server today. `adopt on` ends by itself after 24 hours, because adopting is done once. An adoption that has begun can always finish or go back.

- `adopt.plan`, `adopt.start`, `adopt.go_back` and `adopt.close` get a server. The adopted project belongs to that server.
- The copy is made there, from the old volume into the new one. The data does not travel through the panel.
- The values of variables pass through the panel, as they do for every app, and are sealed there.
- `adoptions/` with the commands to go back by hand is written on the panel's server. For a connected server, the page also shows these commands **before** the start, to be saved.

**What is refused there, with the reason:**

| The app has | Why |
|---|---|
| A database that ServerDock would manage | Databases exist on the panel's server only. It can be adopted there as a plain app with a volume, without backups by ServerDock. The page says that |
| A shared network with other containers | As in plan 0044 |
| A published port that visitors use | Not carried over, as today. Domains need an agent that serves websites (the edge kind) |
| A folder of the server | Copied into a volume, as today; never mounted |

How many real apps this leaves is not known. S4 answers it on five common Compose projects before the rest is built. If fewer than three can be adopted, part 2 stops there and the page only lists.

### D5 — If the line drops in an adoption

The runner already keeps its state in the database and each op names one container by id and creation time. A lost server is waited for up to 30 minutes, then the adoption "needs attention", with the commands to go back. The old app may be stopped in that time, and the page says so in its first line. Going back starts when the server is there again; it is never started twice, because the agent answers with the state it finds.

## Data model

Migration: next free number. `adoptions.server` (empty: the panel's own). Nothing for part 1.

## Actions

| Action | Who |
|---|---|
| `host.runs` | Administrator, session only. No token, no MCP: it is a map of what can be attacked |
| `adopt.*` with a server | As today: administrator, session only, the project's name typed |

## The screen: what cannot be true

There is no approved mock for D6. The page is a list in the style of the page Services, under **Servers → a server → What runs here**. The screen is shown to the maintainer before S3 is built.

## Threats

| # | Threat | Answer | What stays |
|---|---|---|---|
| T1 | The list helps an attacker | Session of an administrator only, not stored | A taken-over panel can read it |
| T2 | Names of programs or units carry harmful text | Cleaned and cut by root, shown as text | — |
| T3 | Command lines with passwords | Never read | — |
| T4 | A taken-over panel reads and stops foreign containers on a connected server | `adopt on` by that root, 24 hours, one container by id | Within these hours it can. The command says so |
| T5 | A process disguises itself with a known name | The unit comes from its control group, the package from its path. Unknown stays unknown | Root on that server can lie |

## Failure modes

| What happens | What the user sees |
|---|---|
| The helper is off | The command, no list |
| A process ends during the read | It is missing, or "Program not known" |
| `dpkg -S` is slow | The package is left empty |
| More than 300 entries | "The first 300 are shown" |
| The agent is too old | "Update the agent of this server" |
| `adopt on` has run out | The command again. A running adoption goes on |

## Footprint

- 0 while idle on both sides. One read on demand; time and memory on a 1 GB server to be proven (S1), aim under 2 s and 20 MB for that moment.
- Slim agent: the adopt handlers are probably not in it. Their size decides (S4). It has about 0.2 MB left. If they do not fit, adoption is offered only on servers with the full agent, and the page says so.
- The panel: at most 0.1 MB more. No new dependency.

## Steps

| Step | Content | Done when |
|---|---|---|
| **S1** (M) | The read `runs` on the panel's server | nginx, PostgreSQL and a program started by hand are found on each supported system; no command line in the answer |
| **S2** (S) | Groups, well-known names | Table tests; an unknown unit is always in the first group |
| **S3** (M) | The page, for both kinds of server (connected: after plan 0062 S6) | Accessibility review |
| **S4** (M) | Proof for part 2: agent size, and five Compose projects judged by `adopt.plan` | Numbers in the PR. Decision: go on or stop |
| **S5** (M) | `adopt on/off`, capability, ops `EnrolledOK` | Refused without it and after 24 hours, by the agent itself; pinned test |
| **S6** (M) | `internal/adopt` with a server, lost line, going back | A cut in every state; the old app always runs again |
| **S7** (S) | Guides, links, footprint run | — |

S1 to S3 and S4 to S6 do not need each other.

## Tests

- **Unit:** parsing `/proc/net` (fuzz), joining listeners and units, groups, limits.
- **Integration:** real services in a VM in CI; adoption on a second Docker host with a connected agent, the line cut in every state.
- **By hand on a 1 GB test server:** the read beside running apps; one real adoption and the way back.

## Guide

New: "What already runs on a server". Changed: "Adopting an app that already runs" gets connected servers and `adopt on`. In `docs/guides/` and `site/src/data/guides.ts`, with pictures and a Guide link on each page.

## Reviews required

Security (S1, S5, S6), systems (S6), footprint (S1, S4), accessibility (S3).

## Only a person can test

- A server that has been in use for years: is the first group useful, or full of noise?
- An adoption on a real connected server with real data.

## Questions for the maintainer

1. **Should adoption on connected servers be built if S4 shows that few apps qualify?** Recommended, and planned: no. The list (part 1) ships in any case.
