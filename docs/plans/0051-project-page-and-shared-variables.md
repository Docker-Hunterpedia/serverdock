# Plan 0051 — The project page and shared variables (Phase 3A: A9, A10)

Status: approved with changes (systems and security), all required changes in.

- Parent: [plan 0048](0048-phase-3.md) parts A9 and A10. A11 (networks) has its own plan.
- Builds on: environments (ADR 0037), pull request previews (ADR 0048), Compose (ADR 0041).
- Split off: **Stop and Start** is [plan 0052](0052-stop-and-start.md). It ships in v0.3.0.
- Decision to write with step S6: `docs/decisions/` next free number, "Shared variables".
- Screens: the approved click-through, project and service pages. An approved control is delivered
  unless it cannot be true or is unsafe.

## Goal

A project has one page: a canvas and a grid of its services, a Create menu and one menu per service
that work without leaving the page, shared variables, previews and settings. A service has a page
with a few sections and a filter. A value used by several services is written once.

## Out of scope

- Networks: the tab, menu items, "Show networks", "Test connection", "Who can reach this app",
  Docker > Networks (all A11).
- A "default" environment, domain on/off, volume sizes, Import (3B), MariaDB as a managed engine.
- Changing a project's address name.
- References to another service's variables, references inside shared values, in config files,
  commands, `serverdock.toml` or build arguments. Server-wide shared variables.
- Any graph, canvas or drag library. Groups or notes on the canvas.

## What exists

Services, state and domains (`services.list`), who uses whom (`projects.links`, from host names in
saved values), card order (`web/src/lib/projectgraph.ts`), environments as project rows, versioned
sealed variables frozen into the deploy snapshot, one-time codes on an action. New: card positions,
shared variables, title and description, empty environments.

## Design

### D1. Positions

- Table `service_positions(service_id PK → services ON DELETE CASCADE, x, y)`.
- **Shared, per environment** (each environment is a project row): one arrangement a team can talk
  about, and it survives a new browser. Members may move cards: it changes layout only.
- A service with no row goes to the first free place in `columnsOf` order. Arrange removes the
  project's rows, after asking.
- 100 entries a call, coordinates clamped to ±10000, services of that project only.
- `projects.links` also returns `positions`. `projects.layout_set` saves when a drag ends and 1 s
  after the last arrow key. A failed save says so.

### D2. Canvas and grid

- **Own code**, from the approved `Canvas.svelte`: HTML cards moved by transforms, one SVG for
  lines. A graph library is expected to add tens of KB (not measured) for features we do not use.
- Drag (4 px, 8 px on touch; no click after a drag), pan, pinch, Ctrl/Cmd + wheel zoom 0.3 to 2,
  Fit, `+ - 0`, arrow keys move the focused card (Shift for larger steps).
- One menu component: right click, "⋯", Shift+F10, Menu key. Entries depend on role and state.
- Cards are links in reading order, each with a hidden "Uses X and Y". A labelled group, not
  `role="application"`. State is a word. "Move left / right / up / down" in the menu serves a
  pointer user who cannot drag (WCAG 2.5.7). Grid shows everything the canvas shows.
- Phones: fitted at no less than 0.7, the canvas has its own height so the page scrolls around it.
  At 320 px and 200% text nothing else scrolls sideways. `app.css` already stops motion when asked.
- One service: one centred card. None: today's "new project" choices. The install allows 100
  services (`MaxServices`); tests render 200, without virtualisation.
- Grid: search, type filter, sort by last deploy, name or state, in the browser.
- **No idle polling**: load on open, on return to the tab, on Refresh and after an action. Only
  while a card is deploying or restarting is `services.list` read again every few seconds, while
  visible. Because nothing else refreshes, each card says when its state was read ("Running, as of
  14:02").

### D3. Addresses

| Address | What happens |
|---|---|
| `/projects/{p}` | stays; it is Canvas |
| `/projects/{p}/grid`, `/variables`, `/previews`, `/settings` | new (A11 adds `/networks`) |
| `/services/previews?project={p}` | redirects to `/projects/{p}/previews`; without `project`, stays |
| `/services/environments?project={p}` | stays: compare, promote, adopt; linked from Settings and the switcher |
| `/services/new`, `/services/clone`, `/databases/…`, `/compose`, `/templates` | stay; "Open full page" opens them with `?project=` (added where missing) |
| `/services/{p}/{n}` and its sub-pages | stay |
| `/services/{p}/{n}/settings?part=…` | redirects to the matching section of `/services/{p}/{n}` |

### D4. Service page

Tabs: General; Deploys (with Builds); Logs (Terminal as a button); Monitoring (today's Requests page
plus each container's CPU and memory from `services.runtime`); Environment. General is today's
overview followed by today's settings parts, all shown: Source, Networking, Deploy, Resources,
Volumes, Backups, Schedules (link to Jobs), Danger zone. Networking lists domains with Check DNS and
links to Domains and Protection. The settings code moves into section components, not rewritten. The
filter hides sections and fields that do not match (hidden, not removed) and announces the count.
Members, static sites, previews and kept apps see what they see today.

### D5. Shared variables: storage and scope

- Table `shared_env_versions(id INTEGER PRIMARY KEY AUTOINCREMENT, project_id → projects ON DELETE
  CASCADE, scope 'project'|'environment', ciphertext, names_json, actor_kind, actor_id, created_at)`.
- **A version is known by its `id` only**, never by owner plus a number: after a name swap numbers
  would collide and a rollback could deploy other secrets. Snapshots, resolving, pruning and
  `base_version` use the id. The current set of (project, scope) is the highest id.
- AAD `shared_env_versions/<id>/<scope>`: **no project in it**, so a row can change owner without
  re-sealing. The id is taken as the table's sequence plus one inside the write transaction, so the
  row is still written once. A trigger refuses every update except of `project_id`. Registered in
  `secretbox/registry.go`; deleted by `admin reset --forget-app-secrets`.
- `project` scope lives on the production project's row and is seen by it and its environments
  (`environment_of` holds that project's **name**). `environment` scope is seen by one row only.
  The reference names the scope, so there is no precedence question. Preview projects hold none.
- Every shared value is a secret. Names as service variables (no `SD_`), 100 and 24 KiB per scope;
  per scope the newest 20 and every id that any deploy snapshot names are kept.

### D6. Syntax, marking and resolving

- Exactly `${{project.NAME}}` or `${{environment.NAME}}`, anywhere in a value, several allowed. Any
  other `${{` is literal; `$${{project.NAME}}` gives the literal text. `$(NAME)` in commands is
  Docker's and applies after.
- **Each variable is marked, not the document**: `envDocVar` gets `ref` (omitted when false).
  A document-wide mark fails twice: `insertEnvVersion` always writes `v:1` and is used by several
  writers, so references would reach containers as text; and changing one variable would turn old
  literals into references. The document version stays 1.
- `ref` is set only when `services.env_set` stores a **new or changed** value that holds the syntax
  or the escape. An unchanged value keeps its mark. `sameVars` compares it. `services.env_get`
  returns it. To make an old literal a reference, the user changes the value.
- **Adding or changing a marked value needs a signed-in administrator** (session), like setting
  shared values: a token is refused by `env_set`, also through `compose.deploy`. Keeping, removing
  and carrying a mark are not "adding".
- Every writer of a version carries the mark, each with a test:

| Writer | Mark |
|---|---|
| `env.go` set (also `compose.deploy`, which calls it) | decides it |
| `services.go` create | false: values are literal; the form says to add references on Environment |
| `clone.go` (copy project, environment copy, move copy) | carried |
| `railpack.go` (adds a port) | carried |
| `previewkit.go` copy | carried; a preview's own `SetEnv` is false |
| `adopted.go` | false |

  `goback.go` `savedAgain` only repoints a snapshot to an existing id (D10); it writes no version.
- **One pass**: a shared value holding a reference is refused on save, so there are no cycles.
- **Resolved at deploy, never at save or read.** The stored value and `env_reveal` show the
  reference. The snapshot records `shared_project_id` and `shared_environment_id`; deploy and
  redeploy take the current ones, rollback its target's. A queued deploy does not change.
- A missing name fails the deploy before anything is touched, naming it. Saving such a value is
  allowed and the page warns. The expanded set passes today's size checks.
- **Managed databases may not use references**: refused on save, and `databases.register` refuses a
  service whose variables hold one. Backups, explorer, poolers and upgrades stay untouched.
- Compose: `$${{project.NAME}}` in the file saves the reference; the refusal of `${{` says so.
- **Never expanded** in `[env]` of `serverdock.toml`.

### D7. Previews and forks

A preview project **never** resolves a reference, from any source, fork or not: its branch can write
Compose variables, so this line keeps production values from pull request code. The deploy fails
with "Previews cannot read shared variables; set the value in the preview variables". The same for a
listed service variable that is marked `ref`. ADR 0048 stands.

### D8. Who reads variables

One helper, `resolve(vars, project id, environment id)`, is used wherever the effective value
matters. All consumers, checked in the code:

| Consumer | Reads |
|---|---|
| `rundeploy.go` `loadEnv`: deploys, before/after commands (`tasks.go`), `cron.go` jobs and one-off commands, `static.go` | resolved |
| `buildrun.go` build secrets, Railpack variables (versions current at build start) | resolved |
| `envgate.go` `effectiveEnv`, and so `rollbackEnvGate` and the rollback token rules | resolved (D9) |
| `links.go`; `moveplan.go` `moveSiblings`; `databases/pooler.go` consumer scan | resolved: they search values |
| `clone.go` password swaps | shared values go through the same swaps (D11) |
| `deploy/secrets.go` For, ForService, ForProject (deploy logs, live and host logs, AI logs) | the redaction rules below |
| `cmd/serverdock/bundlesecrets.go` (support bundle) | a decoder for `shared_env_versions.ciphertext` (a test demands one) and a second pass with the rules below |
| `adminreset.go`, `secretbox/registry.go` (re-key), state backup and restore | rows; delete or re-seal; the archive holds the database |
| `agentops/remote.go` `opSecrets`, agent builds | no change: they see the resolved `Env` of the request |
| `dbrules.go`, `backuphooks.go`, `opendb.go`, backup dump, restore, upgrade, explorer | databases only: no references |
| `env_get`, `env_reveal`, `compose` diff and apply, `Current`, `previewkit`, `gobackplan.go` comparison | saved text on purpose; the comparison also compares marks and shared ids |
| `adopt/start.go` (adoption) | literal |
| `environments.get` and `.diff` | names only; `get` is built from services and must also list empty environments |
| API answers, OpenAPI, CLI, MCP, audit | no action returns a shared value except reveal |

Values under 8 characters are not hidden, as today; the add dialog says so. There is no other export
of variables in the code.

**Redaction rules** (one helper for `secrets.go` and the support bundle):

- Shared values are those whose ids the service's **kept snapshots** name, plus the current sets;
  not "what the project sees", because after a swap or go-back the old app still runs old values.
- Every variable that is secret or marked is also hidden **resolved**. For a marked one, each
  literal piece around a reference and any URL password are hidden too: `envSecrets` searches only
  the saved text today, so a literal password beside a reference would stay in the journal. A piece
  that is only a scheme, or too short or common to derive from, is left out.
- **Bounded**: only the (env version, shared ids) pairs of kept snapshots plus current are
  resolved, once each, and expansion **stops when the size limit is reached**, not after.
- Resolved composites are added as exact values, with no derived encodings (their pieces already
  have them), so `redact.ForOutside` cannot reach `ErrTooManySecrets` because of them. Values are
  deduplicated before the bundle's 5,000 limit.
- Tests: canaries (also a literal password beside a reference, in the bundle) and the largest
  allowed sets against both limits.

### D9. Rollback gates, used by, deploy needed

- Today the non-admin rollback rule compares only `env_version_id` (`deployactions.go`). It also
  compares the shared ids: when they differ from the current ones, the **resolved** set of the
  target is compared with the resolved set a redeploy would use, and any difference needs an
  administrator. So a member or token cannot bring back an old secret. `rollbackEnvGate` compares
  resolved values, so an old `PATH` or `NODE_OPTIONS` beside a server folder needs a signed-in
  administrator.
- **Both gates fail closed**: if either side does not resolve (missing name, pruned id, too large,
  unreadable), only an administrator may roll back. There is no lenient comparison.
- Approvals and plans notice a shared change: the ids go into `movePlanHash` (and so
  `copyPlanHash`), `changes/plan.go` `configSQL` and the go-back comparison.
- **Used by**: a scan of the current variables of the services that see the scope; names only.
- **Deploy needed**: a live service whose live marked variables use a name whose value differs
  between the id in its snapshot and the current one. `services.get` adds "shared variables" to
  `pending_changes`. "Deploy N services" redeploys each (current settings; the confirm says so).
  A changed build secret is listed as "build again".

### D10. A project row that owns shared versions

- Today three places delete a project row with its last service (`delete.go` twice, `moveleft.go`).
  They call one function that **keeps the row** when it owns shared versions and either has
  environments or a deploy snapshot names one of them. It stays as an empty project. Otherwise it
  is deleted as today, and the confirm says how many variables go with it.
- **An environment's last service** still removes its row, also one that was created empty: its
  versions are named only by deploys that are deleted with the service. The confirm says that the
  environment and its variables go. So an environment is empty only when created empty and unused.
- **Name swap** (`swapnames.go`: only when the last app leaves; production with environments can
  swap). In the commit transaction, the row that takes over the project's public name receives
  every shared version of both scopes (`project_id` updated, same ids), the title and the
  description. The set that was current on the row giving up the name stays current: should the
  receiving row hold a higher id, that set is inserted again. Go back does the same the other way.
  Snapshots keep opening their ids wherever the rows are.
- `queueMove` gives a **new** destination row copies of both current sets first, because the app
  deploys before the swap. An **existing** destination keeps its own values; the move plan lists
  referenced names that are missing or differ and asks for a tick.
- A moved app's snapshot carries the **destination's** shared ids, never the source's (tested).
- Go back's `savedAgain` repoints a snapshot's shared ids to the current ones when an id is gone,
  as it does for the env version.
- `swapGuard` refuses actions naming a project during a swap; the new actions pass through it.

### D11. Copy, delete, downgrade

- New environment (copy): environment scope is copied; project scope is shared. Copy project: both.
  Copied shared values go through the database password swaps, like service variables; with "names
  only" they are not copied and deploys say what is missing.
- An environment copy shares project scope with production. If a referenced project value holds the
  password of a source database, the copy is refused until the request names those variables as
  accepted (a tick in the form that lists them).
- `environments.set` refuses to adopt a project that has project variables. Detaching says that
  `${{project.…}}` will be missing.
- A variable has no rename. Deleting one lists who uses it and asks.
- **Downgrade**: v0.2.0 refuses a database with an unknown migration. Going back means restoring
  `DATA/backups/pre-migrate-*.db` with the old program; what was made since is lost. One additive
  migration: two tables, `projects.title` and `projects.description`.

### D12. Actions

| Action | Risk, scope | Member | Pin and notes |
|---|---|---|---|
| `projects.links` (changed) | read, write | yes | adds positions; only names leave |
| `projects.layout_set` | mutate, write | yes | audited: project, repeats merged (below); arrange has a row of its own |
| `projects.about_set` | mutate, admin | no | title (60) and description (500), plain text, no control or bidi characters |
| `projects.variables` | read, write | yes | names, ids, used by, stale; **never a value** |
| `projects.variables_set` | mutate, admin | no | sensitive, session only; `scope`, `base_version` (409), `set`, `remove`; values `sd:"secret"`; audit names |
| `projects.variables_reveal` | read, admin | no | sensitive, session only, own code, read audited; one scope |
| `projects.delete` | destructive, admin | no | session only; an **empty** project row, rechecked in its transaction |
| `services.delete` (changed) | as today | no | `of_project: true`: refused in its transaction while the project has environments, previews on or open |
| `environments.create` (changed) | as today | no | `empty: true` |
| `environments.delete` (changed) | as today | no | accepts an environment with no services |

A code on a read action works without changing the registry: `Register` requires only a matching
`pinned.go` entry. Add a `pinnedReads` entry (`ScopeAdmin, sensitive, sessionOnly, auditRead,
ownCode`), put it in `TestPinnedReadScopes`, and let `Execute` check and use up the code as
`terminal.open_host` does.

`variables` has write scope, so it is not an AI tool. Setting is session only: one write changes
what many services run. "Edit as .env" is reveal, then set with the difference. No new agent message.

**Merged layout rows.** The audit log is append-only and hash chained, so rows cannot be rewritten.
Instead a new registry field, pinned and allowed for `layout_set` only, writes no rows when the log
already has a successful one for the same person and project in the last 5 minutes.

**Lists to extend, each with its test**: `heldRules` and `previewRules` (refused) for `layout_set`,
`about_set`, `variables_set` and `projects.delete`; `member.go` and `testdata/member.golden` for
`layout_set` and `variables`; `pinned.go`, `TestPinnedReadScopes`. The description is returned only
by `projects.links` (write scope): it is in no MCP tool and no alert or notice.

### D13. Title, description, environments, Delete project

- **Title and description** belong to the production row. The name in addresses and host names
  stays fixed. Settings shows "Address name: shop (used in addresses and by other services; cannot
  be changed)" and "Title (only a label)". The title heads the project page and its card on
  Projects, with the address name under it. Nothing is identified by it.
- **New environment: empty or a copy.** Empty inserts the row with production's server (fixed once
  written) and calls `notify.AlsoCover`, as a copy does. It shows in the switcher with "no services
  yet" and takes services through Create. Every list built from services must show it.
- **Deleting an empty environment** deletes its row in a transaction that checks again that it is
  empty and an environment. **Server removal** already refuses while any project row names the
  server, empty ones too; its message says how to delete them.
- **Environments card**: Open, Rename and Delete (not production). Delete is closed while it has
  services, as on the screen; deleting one with its services stays on the environments page.
- **Delete project**: one button, a dialog listing services, databases, domains, volumes and shared
  variables, with "also delete volumes" and "keep DNS records" as today, and the typed project name.
  It says what is kept: volumes unless ticked, server folders, backups stored elsewhere.
  `projects.delete` queues the delete of every service at once, apps before databases, as
  `environments.delete` does (changed after the systems review: no loop in the browser); the
  project goes with its last service, and asking again queues what a restart cut off. It is
  refused, **by the server**, while the project has environments, previews are on or open, or an
  app of another project runs (or is about to run) with its shared variables. A project that
  another one was deployed with stays, empty, and the next delete says that those versions cannot
  be rolled back to.

### D14. Dialogs on the project page

Create application, database and Compose, and Logs, Variables and Terminal, open over the canvas.
Each page body moves into a component with props (`project` or `service`, `done`); the route becomes
a thin wrapper around it. The component is imported when the dialog opens. Each dialog has "Open
full page".

- Reused: new application (535 lines), new database (213), Compose (426), terminal (68); Logs and
  Environment (296 and 500) get the same `ServiceCtx` from the dialog.
- **Template** is a link to the full page, labelled "Template (new project)": `templates.reserve`
  refuses an existing project, so it cannot add to this one.
- Size: at most `min(60rem, 100% - 2rem)` wide and 85% of the height; full screen under 56.25rem.
- After create the dialog closes and the new card is shown, focused. Closing with typed or unsaved
  text asks. Closing a terminal ends its session and says so. Focus returns to the opener.

### D15. Stop and Start

See [plan 0052](0052-stop-and-start.md). Until it lands, menus and the danger zone have Restart
only; it adds Stop and Start to both.

## The approved screens: what still differs

| On the screen | Why | Change |
|---|---|---|
| Stop, Start | plan 0052 | built; Start stands at the top, Stop above Delete |
| "Make default", "Default" hint | no behaviour would follow from it | removed |
| Domain On/Off switch | a domain that is added is served | removed; edit or delete |
| Volume size | not measured; measuring walks the disk | column removed |
| Template dialog | templates make a new project | a link "Template (new project)" |
| Import | 3B | hidden until then |
| Networks tab and items | A11 | hidden until then |
| MariaDB 11 in the database list | not a supported engine | list what `databases.list` offers |
| `role="application"` | hides the canvas from screen reader reading | labelled group |
| Delete a used variable without asking | unsafe | confirm with the users |
| A new service's page opens after create | the person asked from this page | stays here, the new card shown and focused |
| Delete project names only the project | what goes must be seen before it is typed | lists the services |
| Project name only | the address name cannot change | address name, plus a title |
| One reveal for all variables | each scope is its own code and audit entry | reveal per card |
| A value field or Change button on every row | secrets stay hidden until asked | a form in a dialog, from the row's menu |
| Domains as fields in General | DNS check and certificates have their own page | a list with a link there |
| No Guide link in the header | every page has its guide | header has Guide |
| Fewer things in General | they exist and are used | overview cards first, header buttons, "Volumes and backups" together, Copy project, Compare and promote |
| Section list follows the scrolling | not built: the list jumps, it does not track | none |
| Narrower cards, no "Uses" line in Grid | long image names; lines need a text form | wider cards that wrap, "Uses" line |
| A short variables dialog | pasting a whole file is the common case | the .env editor as well |

Added: four Move entries, "Open full page", "as of" times, the warnings above. MariaDB as an engine
would need its own plan (image, readiness, dump and restore, restore test, explorer, password,
access from outside, upgrades). A11 finds ready: tabs and card menu are arrays; canvas lines come
from a list with room for a second layer.

## Threats

| # | Threat | Answer | What stays |
|---|---|---|---|
| 1 | Pull request code asks for a production secret | previews never resolve (D7), every path tested | a listed plain copy is the admin's choice |
| 2 | A repository names a secret in `serverdock.toml` or Compose | `[env]` never expands; Compose text is saved by an admin | an admin can paste a hostile file |
| 3 | A shared or composed value in a log, AI request or bundle | D8 redaction, canary tests | short or transformed values |
| 4 | A token or AI tool reads or changes values | reveal, set and new references are session only; the list has no values | the reveal code is **no boundary** against a stolen admin session or an admin token: either can change what a service runs and have it print a value |
| 5 | A member reads a value by deploying code that prints it | accepted in ADR 0037 | as service variables |
| 6 | A member rolls back to an old secret or `PATH` | D9 compares resolved values | equal values pass |
| 7 | Staging reads a production secret through project scope | by design; the guide and "Where" say so; copy tick | use environment scope |
| 8 | Old literal text becomes a reference, or one is planted to read a secret | marked per variable; only a session adds or changes one | the reveal code is **no boundary** against a stolen admin session (it can add a reference and deploy) or an admin token (it can change what an already marked service runs) |
| 9 | A forged layout call moves other projects' cards | ids checked, numbers clamped | untidy layout |
| 10 | A move or row deletion loses or swaps secrets | ids, D10 rules, both directions tested | an existing target keeps its own, after a tick |
| 11 | A row changes owner by editing the database | the AAD does not name the project | needs database write access, which already controls deploys |
| 12 | Delete project takes more than was shown | typed name, list, server-side refusals, stops on failure | a service added meanwhile keeps the project |

## Footprint

- Idle RAM and CPU: **0**. No timer, goroutine or cache.
- Database: a few rows per project; a shared version is at most 24 KiB sealed.
- Panel JavaScript (lazy; first load unchanged, under 50 KB): canvas and grid ≤ 14 KB; shell,
  dialogs, previews and settings ≤ 11 KB; variables ≤ 9 KB; service page ≤ 5 KB net. Total ≤ 39 KB,
  counted in the `newDashboard` track of `size-limits.mjs`, which already runs up to the 800 KB the
  maintainer set, so there is no new track. Measured with S1, S2 and S10 to S12 built: 703.4 KB
  of 800 (651.1 KB before).
- Program: ≤ 120 KB gzip in the release, UI included. The server release had about 0.55 MB free on
  2026-12-26 (27.45 of 28 MB), so every step reports the size; past the budget, stop and report.

## Steps

| Step | Content | Done when |
|---|---|---|
| S1 (M) | Project shell and tabs, Grid, card and menu, previews moved, redirects | tabs work by keyboard; old addresses lead there |
| S2 (M) | Migration (all of it), `layout_set`, positions in `links`, Canvas | positions persist and cascade; 200-card test; size measured |
| S3 (M) | Service page: sections, filter, five tabs, `/settings` redirect | every old setting reachable and saves as before |
| S4 (M) | Create dialogs, template link, "Open full page" | page and dialog both pass today's create tests |
| S5 (M) | Logs, Variables and Terminal dialogs | unsaved and session warnings; focus returns |
| S6 (M) | Store by id, seal, triggers, registry, admin reset, bundle decoder; three variable actions; limits; ADR | no value in answer, log or audit; 409; pins and golden |
| S7 (M) | Syntax **and the `ref` mark with every writer**, snapshot ids, `resolve` in loadEnv and builds; previews, databases, register refused; redaction | one test per writer; canary never printed; preview paths refused |
| S8 (M) | Rollback gates, links, siblings, pooler scan, plan hashes, used by, deploy needed | member cannot roll back to an old secret or `PATH` |
| S9 (M) | Kept rows, name swap, move copies and tick, copy and environment rules | swap with environments and go back deploy the right values |
| S10 (M) | Title and description, Settings, Environments card, empty environment | appears in every list, gets alerts, takes a service, deletes |
| S11 (S) | Delete project: dialog, `of_project`, `projects.delete` | server refuses with environments or previews; stops on failure |
| S12 (M) | Variables tab, dialogs, reveal with code, banner, Environment tab hints | full flow in a browser test |
| S13 (S) | Guides, pictures, website data, Guide links, API and CLI docs, `openapi.json`, types | site builds; links work |

Review together: S1 to S5 (reviewer, accessibility, footprint); S6 to S9 (reviewer, security,
systems); S10, S11 (reviewer, systems); S12, S13 (reviewer, accessibility, footprint).

## Tests

- **Unit:** every form of syntax and escape; the mark per writer, kept when unchanged, old literals
  stay when another variable changes; a token refused a new reference; redaction bounds; gates with
  an unresolvable side; a moved snapshot's ids; merged layout rows; missing, size, nesting; each consumer in D8; snapshot old and
  new, rollback, redeploy, queued; ids after swap and go back; pruning; kept rows at the three
  delete sites; previews and databases refused; layout limits; title limits; empty environment
  create, list, alerts, server, delete and a racing service create; roles, tokens, pins, codes.
- **Integration:** real Docker: set, deploy, change, "deploy needed", redeploy, rollback; a build
  secret; a remote server; move with and without name swap, with environments, go back after an
  edit, into an existing project; upgrade from a v0.2.0 database with a literal `${{project.X}}`.
- **Browser:** tabs and redirects; menu by right click, button and keys; drag, arrows, Arrange,
  reload; 1, 100, 200 cards; each dialog and its full page; delete project with a forced failure;
  phone, 320 px, 200% text, reduced motion, forced colours; service filter; variables add, reveal,
  change, delete used; a member sees no admin control.
- **Accessibility:** axe on each new page, menu and dialog in both themes; a manual keyboard and
  screen reader pass of canvas, dialogs and filter.
- **Manual, 1 GB VPS:** upgrade, open a project with a Compose stack, use each dialog, change a
  shared variable, redeploy; idle memory is as before.

## Docs and guide

Guides in `docs/guides/`: "canvas and grid" (with the dialogs), "project settings and environments"
(title, empty environment, Delete project) and "shared variables" (previews, databases, Compose,
downgrade), all in `site/src/data/guides.ts` with pictures, a Guide link on each project tab,
`features.md`, `architecture.md` and the release notes.

## Reviews required

Reviewer (plan and each group), security (D5 to D12, threats), systems (ids, kept rows, swap, copy,
empty environment, downgrade), accessibility (canvas, menus, dialogs, service page, variables),
footprint (each group).

## Questions for the maintainer

None.

## Notes from the build

- A **new** app of a Compose file is created with `services.create`, which stores values as
  literal text, so the check refuses a reference in a new app's values instead of running its
  text. The user adds the reference on the app's variables afterwards.
- Shared variables are ADR 0065 and the migration is 0037 (0035 is Stop and Start's, 0036 the memory warning's).
- **Differences from the steps above.** Variable values are revealed one card at a time, because one
  two-factor code works once. "Deploy N services" leaves out stopped services and services built
  from an upload, and says so. The project description is marked secret in the audit arguments.
  `environments.delete` also takes an empty list, to delete an environment with no service. A value
  under 8 characters works but is not hidden in logs, and the page says so. The JavaScript size is
  counted in the `newDashboard` track.
- **Service page.** Monitoring shows CPU and memory of all containers together, as the API has no
  per-container figures. "Check DNS" is a link to the Domains page. The side menu does not follow
  the scroll. Domains, Protection and Jobs stay pages of their own under General.
- **Stop and Start** (plan 0052) are on the card menu of Canvas and Grid, on the service page and in
  its Danger zone.
