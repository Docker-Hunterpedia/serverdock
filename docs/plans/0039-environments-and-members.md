# Plan 0039 — Environments as a real part of a project, and a second kind of user: the member

**Status:** APPROVED after two review rounds (reviewer, security, systems, footprint). The security, systems, accessibility and footprint reviews of the diffs are still to come. **Author:** AI · **Date:** 2026-12-23

**Builds on:** [plan 0038](0038-operator-tools.md) (clone, promote, alert routing, change requests) and [plan 0003](0003-m2-auth-first-run-spa.md) (sign-in). **Migration:** `0023_environments_members.sql`, one file for both halves. 0024 to 0026 belong to plans 0040 to 0042. They land on the shared branch in this order: the runner refuses a gap and panics at start (`store/migrate.go`).

## Goal

| Track | Roadmap line |
|---|---|
| A | The migration and the fixed interfaces for the rest |
| B | "Environments": server side |
| C | "Minimal multi-user (admin + member)": server side |
| D | "Environments": panel |
| E | "Minimal multi-user (admin + member)": panel |
| F | A state restore that never gives an old id to a new app, and brings nobody back unseen |

After this plan a project can have production, staging and any other standing environment, each with its own variables, domains and databases, and a version moves from one to the next in one step. An admin can invite people. A member runs the apps that exist; an admin decides what exists.

## Out of scope

- **Full roles, organizations, access per project, SSO, and a required second person's approval:** Phase 4. A member sees every project.
- **A read-only person ("viewer"):** Phase 4. A read token covers scripts today.
- **PR previews**, with their own table, expiry, limits, seed data and fork approval: another Phase 2 plan (see "Room for previews").
- **Promoting a whole environment at once.** Each service has its own health gate, so a half-promoted set is possible and there is no honest single answer.
- **Promoting between servers.** The image would have to travel; that belongs with "move or copy an app between servers". An environment may be on another server only by adopting an existing project; promoting it is then refused with the reason.
- **Copying data between environments.** A new environment starts with empty volumes and databases, as a clone does.
- **Sending invitations by e-mail.** The admin passes the link on.
- **Renaming a project or an environment's project.** The name is in container names and CLI paths.
- **A browsable audit log.** What the panel shows (Recent activity, a deploy's "by") gets names.

## Where each must-fix finding went

R = reviewer, S = security, Y = systems.

| Finding | Section |
|---|---|
| R1 rollback of a promoted version | B, "The same program" |
| R2, S7, Y4 which build an image comes from | B, "The same program" |
| R3, S11 token ids used twice | C, "Whose name is shown" |
| R4 the panel hard-codes `production` | D |
| R5 tracks and shared files | "Files each track owns" |
| R6 `admin reset` names the people first | C, "`serverdock admin reset`" |
| S1 bind mounts and builds | C, "Builds" |
| S2 no commit input for members | C, "Builds" |
| S3 invitations for members only | A (table), C "Invitation" |
| S4 any role change ends old credentials | C, "Managing people" |
| S5 the role is a required argument | A, "Fixed interfaces"; C, "Who may do what" |
| S6 join endpoints and the panel's address | C, "Invitation" |
| S8 no `services.update`; rollback and ports | C, "Who may do what"; B, "The same program" |
| S9 one-off commands of admins | C, "Who may do what" |
| S10 who asks in a change request | C, "Session, token and job" |
| S12 a restore brings people back | F |
| S13 the caller is checked again in the write | C, "Managing people" and "Invitation" |
| Y1 a project as its own environment | A (CHECK), B "Actions" |
| Y2 rollback text, and ids after a restore | "Upgrade and rollback", F |
| Y3 pressing delete twice | B, `environments.delete` |
| Y5 a new setting nobody copies | B, "Nothing is forgotten by a copy" |
| Y6 migrations first | top of this plan, "Steps" |
| Y7 `SD_ENV` in jobs changes earlier | B, "`SD_ENV`" |

## A. Migration and shared types

An environment **is** a row in `projects`. Nothing that uses a project's id or name (container names, the project network, labels, `project/service` in the API, the CLI and URLs, alert routing) changes its meaning.

The whole file `internal/store/migrations/0023_environments_members.sql`:

```sql
-- 0023: environments and members (docs/plans/0039). Never edited once merged: later
-- changes are 0024 and up (the runner checks this file's checksum).
--
-- An environment is a project row. environment_of holds the production project's NAME, not
-- its id: a project's row goes with its last service, and staging has to outlive that. A
-- project that stands alone is 'production', and only such a project is. That an
-- environment is never the parent of another one is checked in the write transaction
-- (internal/deploy/environments.go), because a CHECK cannot look at other rows.
ALTER TABLE projects ADD COLUMN environment TEXT NOT NULL DEFAULT 'production';
ALTER TABLE projects ADD COLUMN environment_of TEXT COLLATE NOCASE
	CHECK ((environment_of IS NULL) = (environment = 'production'))
	CHECK (environment_of IS NULL OR environment_of <> name);
CREATE UNIQUE INDEX projects_environment ON projects(environment_of, environment) WHERE environment_of IS NOT NULL;

-- users.scope is the role: 'admin' is an administrator, 'write' a member. A removed person
-- keeps the row, so the id in the audit log never means somebody else.
ALTER TABLE users ADD COLUMN removed_at INTEGER;
ALTER TABLE users ADD COLUMN removed_name TEXT
	CHECK ((removed_name IS NULL) = (removed_at IS NULL));

-- An invitation always makes a member. Times are INTEGER unix seconds, as in 0003.
CREATE TABLE member_invites (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	username        TEXT    NOT NULL UNIQUE COLLATE NOCASE,
	token_hash      BLOB    NOT NULL UNIQUE,              -- SHA-256 of the link's token
	expires_at      INTEGER NOT NULL,
	enrollment_hash BLOB,                                 -- SHA-256 of the enrollment_id
	pending_seed    BLOB,                                 -- secretbox, AAD member_invites/<id>/pending_seed
	invited_by      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	created_at      INTEGER NOT NULL
) STRICT;
```

**State of this SQL:** run on 2026-12-23 in a scratch copy after 0001 to 0022, empty and with data: ids and names unchanged, `foreign_key_check` empty, and each bad row refused. Two forms in it have a precedent that runs today: `ADD COLUMN` with a `CHECK` over other columns (0020, 0022), and the partial unique index (0020). Before the commit it must pass the test under "Tests, A".

**The same commit has to change two more files, or the existing tests fail:**

- `internal/secretbox/registry.go`: `member_invites.pending_seed` in `AdminColumns()`. `TestSecretLookingColumnsAreListedInSecretboxColumns` refuses any `_seed` column that is not listed.
- `internal/store/migrate_test.go`, `TestAuthMigrationColumns`: `removed_at removed_name` at the end of the columns of `users`.

Notes on the design:

- **Existing projects need no data change.** The defaults make each the production of itself.
- **Why a name:** with a foreign key, deleting production's last service would fail or take staging with it. With a name, `shop-staging` stays "staging of shop" while `shop` is gone, and a new `shop` is its production again. Names cannot be changed, so the reference does not go stale.
- **`services.create` needs no change:** its `INSERT OR IGNORE` makes a `production` row, which cannot collide with the index.
- **`member_invites` is its own table** because `SetupComplete` takes over the first `users` row that has no password. An invited person in `users` could become the admin that way.
- **`environment_kind` is left out.** Nothing here needs it, and the previews plan has its own table.

**Fixed interfaces**, merged right after the migration so B to F can start:

- **The role is a required argument.** `actions.Role` has `RoleAdmin` and `RoleMember`; its zero value is neither. `UserActor`, `UserSessionActor`, `TokenActor` and `MCPActor` take it, and with an unknown role they return the empty actor, which `authorize` refuses. So a place that forgets the role fails closed and does not compile. `ActorFromJob` leaves the role empty; only `RefreshJobActor` sets it, from the database. Callers: `api/rest.go`, `auth/jobactor.go`, `mcp/mcp.go`, `changes/changes.go` and about 75 test files (a mechanical change). The first three pass `RoleAdmin` until C1 reads the real role. `Actor.Admin()` is true for a signed-in admin or an admin's token with admin scope.
- `internal/actions/member.go`: the one list of what a member may run (C), with its golden file and its test. B adds the `environments.*` names together with the actions.
- `deploy.EnvironmentOpts{Of, Name, Project, Secrets}` and `createEnvironment(ctx, tx, call, opts)`.
- `ProjectOut` and each row of `services.list` get `environment` and `environment_of` (empty for production).
- `jobs.NewDelete` gets the `InTx` hook that `NewDeploy` has.
- `validInput` in `internal/api/rest_test.go` first looks into a map that each track fills from its own test file.
- Capability `environments/1` in `internal/agent/serverinfo.go`.

## B. Environments, server side

### What an environment owns

| It has its own | How |
|---|---|
| Services, variables, secrets, config files, limits, commands, jobs | they hang on the service, which belongs to the project row |
| Domains | they belong to a service; none is copied |
| Databases | own container, volume and **new** passwords, as in `projects.clone` |
| Private network | named after the project's id, so staging cannot reach production's database by name |
| Backups, webhook, automatic deploys, automatic updates | per service; off or absent in a new environment |
| Alert routing | per project id |

Nothing is inherited at run time. A variable changed in production does not change in staging, and `environments.diff` shows the difference. Inheritance would make one save alter two environments.

### Actions

- **`environments.create`** `{project, name, project_name?, secrets: "copy"|"names", from?}`: Sensitive, admin.
  - It is `projects.clone`'s code with the two columns set, in the same transaction, with the same notes. `from` picks the environment to copy (default: production).
  - `project_name` defaults to `<project>-<name>`. If that is over 30 characters the call is refused and asks for one.
  - `name`: 1 to 20 characters under the rules of `policy.ValidateName`. Refused: `production`, `preview`, and `pr-` with digits.
  - **Alerts:** a channel that lists the original project also gets the new one, and the answer says so. A plain clone keeps today's behaviour (a note only).
- **`environments.set`** `{project, of, name}`: mutate, admin. Makes an existing project (for example an earlier clone) an environment of another; an empty `of` makes it stand alone again. Detaching needs no agent capability and works while the server is offline, because `production` is what every agent accepts.
- **Refused by both, inside the write transaction:** an `of` that does not exist, that is itself an environment, or that is the project itself; a name already used there; and a project name that an existing row has as its `environment_of` (this is how a second level would arise after production was deleted). `environments.set` also refuses a project that has environments.
- **Production is gone, staging is left:** `environments.create` is refused, since the original does not exist. The answer names the two ways out: create the project again, or `projects.clone` from staging to that name. Both make it staging's production again.
- **`environments.get`** `{project}`: read risk, read scope. The services of all environments side by side: image, commit, live deploy number, state and server. A missing production is said. It is added to `remoteTextActions`, since it carries text from a remote agent.
- **`environments.diff`** `{from, to}`: read risk, **write** scope, like `services.env_get`. Per service: names of variables and paths of files that only one side has, and services that only one side has. It reads `names_json` and `paths_json`; nothing is decrypted and no value is compared or returned.
- **`environments.delete`** `{project, services, delete_volumes}`: destructive, admin, session only by the existing rules; the confirmation is the project's name.
  - `services` is the list the person saw. If the project has a service that is not in it, nothing is deleted and the answer says so.
  - It refuses production, and checks that again in each service's own enqueue transaction (`InTx`).
  - It runs `services.delete`'s own code for each service, the databases last.
  - **It can be pressed again.** "Already being deleted" and "no longer exists" count as done; it stops only on another error and answers which services were queued. This matters because two workers can take longer than the five minutes of fresh two-factor: a delete that waited too long is flagged `delete_confirm_again`, as today, and the second call queues only what is left.
  - On a revoked server it is refused and points to "forget", which exists per service.
- **`projects.clone`** stays: an independent copy. **`services.promote`** keeps its input.

**What the delete dialog and the guide say:** the environment goes with its last service, and a service created there again makes a project that stands alone, with `SD_ENV=production`. A channel that lists only this project gets every alert afterwards (`liveProjects` in `notify/actions.go`), so the dialog names such channels.

### Nothing is forgotten by a copy

`clone.go` lists columns and tables by hand. Two settings are already lost without a note: `databases.restore_test_days` and `git_sources.status_credential_id`. Both get a note (the first is a choice about backups, which are off in a copy; the second is a token). A new test walks over every column of `services`, `git_sources`, `databases`, `cron_jobs`, `path_redirects` and `service_volumes`, and over every table with a `service_id`, and fails unless each is marked copied, reset or noted. A new setting then has to decide.

### The same program

Today every image built here needs an admin and `ack_other_image`, so the ordinary step from staging to production asks to "replace the program" each time, and rolling it back is refused to everyone but an admin. One helper, `sameProgram`, answers for **promote and rollback**: may this image run on this service without the admin's acknowledgement?

1. **The same image repository:** yes, as today.
2. **An image built here** (`serverdock.invalid/s<service>:b<number>`): yes when **all** of these hold. The build is found from the tag, not from `builds.deploy_id`, because that column holds one deploy and a redeploy makes another.
   - the build's row exists and succeeded;
   - its service has the same name as the target and belongs to an environment of the same project, production included;
   - the repository (`sameRepo`), Dockerfile and context folder it was built from are the target's present ones. A build records the three (`builds.source_repo`, `source_dockerfile`, `source_dir`) in the transaction that reads the source it builds. A build from before migration 0023 has none, and needs an administrator. *(Changed after the review of the code: comparing the time of the last save refused builds that were fine, and let a retired source's build through.)*
3. **Anything else** is today's rule: an admin, and `ack_other_image` for a promote. That includes a build whose row is gone. Only the newest 50 builds of a service are kept, and without the row nothing proves where the image came from.

- This covers dev to staging to production (the building service is dev's), a promote after a redeploy, and production's own builds. It refuses an image that an admin promoted in from another project.
- **It is checked again inside the transaction**, for both actions.
- **The other rules stay.** For promote: `bindGate`, one server, no databases. For rollback: `bindGate` whenever the image repository differs, also when `sameProgram` says yes, and again inside the transaction (today it runs only before it). For rollback without admin: the same variables, the same files, and the port rule, which now also counts for a service with a **domain**, because the domain's route follows the container port of the live version just as a public port does (`domainroutes.go`).
- Where the helper says yes, promote does not turn automatic updates off, as today for the same repository.
- The refusals that say "needs an admin token or a signed-in session" (`promote.go`, `deployactions.go`, `services.go`) say "needs an administrator", because a member's session is a signed-in session too.
- **Rolling back to the service's own build** needs an administrator only when the recorded repository is no longer the service's source, or when the service now runs an image from another image repository and the rule above does not hold.
- **The guide says:** saving the git source again, or changing its branch, changes nothing. A member cannot promote after the target's repository, Dockerfile or folder changed, nor with a build whose record is gone or older than the upgrade: build again.

### `SD_ENV`

- The value becomes the environment's name. It is read from the project when the container is made, for services and for their tasks (`applyM3b` serves both).
- **When it changes.** After `environments.set`, a service sees the new value at its next deploy, but a scheduled job or a one-off command sees it at its **next run**. The answer and the dialog say so and offer to redeploy, so both agree again.
- `checkEnvList` refuses anything but `production` today, **in the agent as well**. It accepts a valid environment name from now on. An enrolled server with an older agent would refuse the container, so an environment other than production needs `environments/1`: `environments.create`, `environments.set`, the deploy's check stage and the start of a job or one-off command (beside `canRunTasks`) answer `server_agent_old` before anything changes. Production works with every agent.
- The size reserve for the context variables does not grow, so no stored variable set becomes too large by the upgrade. A set at the very limit that no longer fits is refused at the check stage, with the reason, while the old version runs on.

### Room for previews

The previews plan calls `createEnvironment` and adds its own table keyed by `project_id … ON DELETE CASCADE`. It has to do three things itself: shorten names (a project name has at most 30 characters), keep a preview's project out of the alert channels, and **exclude images built by a preview from `sameProgram`**, because a preview can hold a fork's code. Unattended deletion needs its own `System` reason and a line in `docs/security.md`.

### CLI

`serverdock app envs <project>` prints `environments.get`. `serverdock app promote <project>/<service> [--to <project>/<service>]` finds the default target from `projects.list`, prints it, and follows the deploy like `app deploy`. `to` stays required in the API, so the audit row always names its target.

## C. Members, server side

### Who may do what

**One rule, in one place.** `authorize()` gets one check, after ConsoleOnly, JobOnly and SessionOnly and before the switch on the actor's kind: *a member's session, token or MCP client may run an action only if its name is in `member.go`.* A new action is therefore refused to members until someone adds its name. A user, token or MCP actor whose role is neither admin nor member is refused everything; the check never asks only "is it a member?".

The list has two groups:

- **Apps:** the name must be in the list **and** the action's normal scope check must pass with write scope. So adding `services.env_set` here by mistake still gives nothing.
- **Own account:** these actions carry admin scope, so for a member's **session** the list replaces the scope check. Only this group does that, and a test fixes its names.

Every other rule (fresh two-factor, confirmation, no sensitive action by token) stays.

| | Actions |
|---|---|
| **See the apps** | `projects.list`, `environments.get`, `environments.diff`, `services.list`, `.get`, `.versions`, `.runtime`, `.site`, `.env_get`, `.files_get`, `deploys.list`, `.get`, `builds.list`, `.get`, `cron.list`, `.runs`, `domains.list`, `databases.list`, `backups.list`, `updates.list`, `metrics.service`, `.top`, `investigate.overview`, `.deploy`, `.changes`, `system.info`, `system.host` |
| **Read logs and output** | `builds.log`, `deploys.log`, `logs.live`, `logs.search`, `services.command_output` |
| **Run the apps** | `services.deploy`, `.redeploy`, `.rollback`, `.restart`, `.promote`, `.set_maintenance`, `builds.start`, `.cancel`, `deploys.cancel`, `cron.run`, `.stop`, `updates.check` |
| **Their jobs** | `jobs.run_deploy`, `jobs.run_restart`, `jobs.run_build` |
| **Own account** (own rows only) | `auth.session_info`, `.sessions_list`, `.sessions_revoke`, `.password_change`, `.totp_reenroll_begin`, `.totp_reenroll_confirm`, `.recovery_regenerate`, `.passkeys_list`, `.passkey_register_begin`, `.passkey_register`, `.passkey_remove`, `tokens.list`, `.create`, `.revoke` |

**Everything else is refused**, in particular: creating, cloning or deleting anything; variables, files, commands, volumes, limits, sources, ports and domains; revealing a secret; one-off commands (any program with the app's secrets); backups and restores; certificates, registries, git tokens, webhooks and GitHub; change requests; notifications, housekeeping, Docker, servers, ShieldDock, updates of ServerDock and of the host; other people.

- **`services.update` is not in the list:** it can move the container port or weaken the health check. A new tag of the same image goes through `services.deploy`, which already takes one.
- **`services.command_runs` is not in the list:** it shows the text of admins' one-off commands. `services.command_output` answers "not found" to a member for a run of that kind.
- `services.env_get` and `files_get` show plain values and the names of secrets, as to a write token. The invitation dialog says so.
- **Two places ask only "is it a signed-in user?"** and must also ask `Actor.Admin()` (keeping their `KindUser` test, so an admin token gets today's refusal): `bindPerson` (`volumes.go`) and `privileged` (`cmd/serverdock/offsite.go`). `KeepVersions` in `services.go` asks for admin already, and `uploadGate` guards only actions that members do not have. A test greps for new comparisons with `KindUser` outside a known list.

### Builds

- **A member cannot name a commit.** `builds.start` refuses `commit` for a member's session or token, and so does a change request asked by a member's token. A commit id is not checked against the branch, and on some hosts it can be a fork's commit, so the field would run a stranger's code with production's secrets. A member builds the branch's newest commit. A **write token of an admin** keeps the field: it can already deploy any commit, which is an existing power and stays documented.
- **Bind mounts.** Unlike every deploy, a build never asks `bindGate`, so today a write token can change what runs beside a bind mount by building. Both places now check it:
  - `BuildEngine.start`: the full gate, so an admin's session with fresh two-factor. Members and all tokens are refused.
  - `queueBuilt`, inside its transaction: only **who**, not when. It accepts an admin's session or a webhook. A job keeps the two-factor window it was queued with (`RefreshJobActor`), and a build can outlast those five minutes, so asking again would fail every longer build of an admin.
  - Webhooks stay as they are.
- **This changes something for write tokens that exist:** a script that builds a service with a bind mount is refused after the upgrade. The changelog names it.

### Session, token and job

- `LookupSession` and `VerifyToken` return the owner's role, read from the database **on each request**. The live-log socket uses the same function and re-checks its session every 30 seconds as today. The MCP handler gets only a token id, so the role travels with it from `routes.go`.
- `tokens.create`: a member may choose read or write. `can_propose` is allowed, since an admin decides each request. MCP lists only the tools a member may use when the token is a member's.
- **A change request shows its owner's name and role** beside the token's name, which the member chose. The limit of 5 open requests counts per owner, not per token.
- `RefreshJobActor` reads the role again for users **and for the owner of a token**. The stored job blob does not change, so jobs queued before the upgrade run.
- A person sees and ends only their own sessions and tokens; an admin sees counts, and ends all of them at once with `members.sign_out`.

### Invitation

An invitation always makes a **member**. A link that is a 72-hour key to the whole server is not worth the saved click: a second admin is a member who joined, set up two-factor, and was then promoted.

1. **`members.invite`** `{username}`: Sensitive, session only. Answers once with `https://<address>/join#<token>`: 256 random bits, stored as SHA-256, valid 72 hours. The address is the committed panel domain when there is one, otherwise the one the admin uses. The token is after the `#`, so it is in no request line or log; the page removes it from the address bar. At most 10 open invitations and 20 people.
2. `POST /api/v1/join/begin` `{token}`: the user name, a new authenticator secret and an enrolment id. `POST /api/v1/join/complete` `{token, enrollment_id, password, code}`: checks first, then hashes, then one transaction that deletes the invitation by compare-and-delete, writes the user, the sealed secret, ten recovery codes and the first session. This is setup's order and code; the shared part is taken out of `SetupEnroll` and `SetupComplete`, not copied, and takes the scope as a **required** parameter, because the column's default is `admin`.
3. Both endpoints have their own `AuthKind`, setup's limits per address, the Host allowlist, and the refusal of a token in a URL. Both are in `refusedRoutes` (`panelguard.go`), so they answer "sign in at" on an address where signing in is off. A wrong, used or expired token gives one and the same answer.
4. In the completing transaction the inviter is checked again: not removed, can sign in, admin. A name that is taken, or invited, is refused at step 1.
5. An alert `person_joined` (name) goes out.

**Two-factor is not optional for anyone.** A `users` row never exists without a confirmed authenticator. Fresh two-factor, passkeys and recovery codes work as for an admin.

### Managing people

- **Every `members.*` write checks its caller again in its own transaction:** the session's row still exists, and the person is not removed, can sign in and is an admin. Two admins acting against each other are then settled by the order of the writes.
- **`members.list`**: read risk, admin, session only. Name, role, joined, last seen, passkeys, number of sessions and tokens, open invitations, and how many automatic-update policies the person approved.
- **`members.invite_cancel`** `{id}` and **`members.sign_out`** `{id}` (every session and token of that person, and the jobs those queued): mutate, session only, `RemovesAccess`.
- **`members.set_role`** `{id, role}`: Sensitive, session only.
  - **In either direction**, one transaction deletes the person's sessions and pending sign-ins, revokes the tokens and cancels queued jobs. Otherwise a token made as a member, perhaps on a careless machine, would gain an admin behind it.
  - A promotion to admin sends a **loud** alert.
  - A demotion also deletes the invitations the person made, and stops the automatic updates that person approved (`autoupdateApprover` asks for an admin). The dialog says how many.
- **`members.remove`** `{id}`: destructive, so fresh two-factor and the typed user name; session only.
  - One transaction: the same as above, and passkeys, recovery codes, known addresses and invitations deleted, password and authenticator cleared, running jobs of the sessions and tokens cancelled (a new query on `actor_kind` and `actor_id` for tokens). Tokens are **revoked, not deleted**.
  - **The row stays**, with `removed_at`, the name in `removed_name`, and `username` set to `removed:<id>`, which `ValidateUsername` refuses. The old name can be invited again and gets a new id.
  - The dialog says how many automatic updates stop, and what removal cannot undo: a former admin may still know secrets, webhook addresses and server enrolment tokens that are still open, and a one-off command that is running goes on. Change the ones that matter.
- **The last admin:** removing or demoting is refused inside the transaction unless another admin with a password and a confirmed authenticator remains. Nobody can remove or demote themselves.
- **A lost authenticator and lost codes** of a member: remove and invite again. A separate reset would be a second way into an account.
- **Guessing names at sign-in.** All unknown names share one back-off bucket today, so an attacker with several addresses can fill it and then tell an invented name (429) from a real one (401). `docs/security.md` accepted that for one admin. The bucket is now keyed by a hash of the typed name, in its own map of at most 1,024 entries. When it is full, the oldest unknown name goes and a real person's entry stays; it never refuses a new name because it is full, or strangers could lock everyone out. The error says "ask an administrator" first, and `serverdock admin reset` second.

### `serverdock admin reset`

It clears every user today and keeps doing so: it is the answer to a lost key or a possible break-in, where a half-kept set of accounts is worse.

- **Above the prompt** it prints the names and roles it will remove, and "these people have to be invited again". With `--yes` the same list is in the result.
- It marks **everyone** as removed, skipping rows that already are, and deletes the invitations. Setup then inserts a new row instead of taking over the old one, so the next person does not inherit the first admin's history.
- `SetupComplete` still reuses a row without a password when it has `scope = 'admin' AND removed_at IS NULL`: an install may have been reset just before this upgrade.

### Where "a user" means "the admin" today

| Place | Change |
|---|---|
| `adminExists` (`auth/store.go`) | count admins only; a member never closes or replaces setup |
| `cmd/serverdock/statuscmd.go` | `scope = 'admin'` with password and authenticator. **Not** `removed_at`: this command also opens an older schema, read-only. A removed person has no password, so the answer is right |
| `UserRecord.Admin`, `LookupSession`, `VerifyToken`, `CompleteLogin`, passkeys, `mayAsk` (`changes.go`), `RefreshJobActor` | the test stays (password and authenticator); renamed "can sign in", and texts like "no longer an administrator" with it |
| `settingssum.go` (`ORDER BY id LIMIT 1`) | the caller's own row |
| `OnReenrolled`, `OnReenrollBegun` (the re-secure checklist of the panel domain) | only when an admin re-enrols |

### Whose name is shown

- The audit log is unchanged: it records the actor's kind and id, never a name, and its hash chain stays valid.
- **An id must never mean two people.** `users` rows are not deleted any more. `api_tokens` rows are: `CreateToken` drops old revoked tokens, the column is not `AUTOINCREMENT`, and so the highest id can come back. The cleanup now never deletes the row with the highest id.
- One resolver (`auth.ActorNames`) turns ids into names at read time, for `1` and `user:1` alike: "alice", "bob (removed)", "alice, token ci". A token whose row is gone is "a deleted token".
- `activity.recent`: `by` stays `you` for the caller's own entries and becomes `user` or `api_token` with `by_name` for others. Its fixed list gets `environments.create`, `.set` and `.delete` (subject: the project's name) and `members.invite`, `.set_role` and `.remove` (without a subject). Typed names of failed sign-ins are still never shown.
- `deploys.list` and `deploys.get` get `by`, **only for a signed-in session**: they are also MCP tools, and people's names are not sent to an AI client.
- An approved change request is recorded under the approving admin, as today.

## D. Panel: environments

- **Services:** the environments of a project follow it directly, each with a label "staging of shop". One link "Environments" replaces "Clone project".
- **`/services/environments?project=shop`** (new, lazy): a table with one row per service and one column per environment; on a phone, one card per service. Each cell has the state, the version and, where it applies, "Promote to production…". Below: "Add an environment", "Use an existing project as an environment", "Clone as a separate project", and "Delete this environment…" for each one that is not production. After a delete that stopped halfway the page shows what is left, with the same button.
- **`/services/clone`** becomes one form for both; `?as=environment` asks for the environment's name and shows the resulting project name. The result page with the notes stays.
- **Promote card:** the production service of the same name is preselected. Before the confirmation it shows the names from `environments.diff` that production lacks: "production has no variable `MAIL_KEY`".
- **The Environment tab shows the real `SD_ENV`.** `web/src/lib/env.ts` has `production` written in it, and the tab shows that. `CONTEXT_VARS` becomes a function of the service's environment, and D's browser test reads the value on a staging service.
- The service page's breadcrumb shows the environment when it is not production.

## E. Panel: people and roles

- **Settings › People** (`/settings/people`, new, lazy): the list, "Invite someone…" (a dialog that says what a member can see and do, and shows the link once, with Copy), change role, sign out everywhere, remove.
- **`/join`** (new, lazy): the steps of setup without the setup token and the panel address, with the same components (`PasswordField`, `Qr`, `OtpInput`, `RecoveryCodes`).
- **One source for what a member sees:** `GET /api/v1/auth/session`, which every page load already makes, gets `role` and `may`, the allowed action names. A small `me.svelte.ts` offers `can('services.deploy')`. The sidebar leaves out what a member cannot use. A page opened by its address says "This page needs an administrator" with a link back, instead of a failed request. Cards and buttons whose action is not allowed are left out; tabs with nothing left disappear.
- Settings › Security works for a member as for an admin. The token dialog leaves out Admin.
- The Overview for a member shows the services, the busiest ones and the server's CPU and memory.
- The sign-in page's help says "Ask an administrator" first.
- The server decides in every case; hiding is only for clarity.

## F. A state restore that is safe with ids and people

**The fault, today.** Docker names and labels use ids: a volume is `sd-<install>-s<service id>-<name>`. Migration 0004 promises that an id is never used twice. `serverdock state restore` breaks that promise: the archive brings its old `sqlite_sequence` back. An app made after the archive had id 12; after the restore its containers are removed as unknown, its **volume stays**, and the next new app gets id 12 again. If it has a volume of the same short name, it starts on the other app's data. Plan 0005 noted this for later.

`statebackup.Restore` gets one step between the integrity check and moving the files, on the **extracted copy**, so that a crash never leaves an unprepared database in service. The copy is closed with no `-wal` left, because `RestoreSnapshot` moves only the main file:

1. **Ids.** For every `AUTOINCREMENT` table of the copy, set its counter to the largest of its value now, the present Unix time and the archive's own creation time. A table without a counter row gets one.
   - The replaced database is not needed for this, so it also works on a new machine, with a damaged old file, and for apps on enrolled servers that only a lost database knew. A second restore lands higher again.
   - Ids become ten digits long. Every check allows 18 (`policy.MaxObjectID`, the label and name patterns).
2. **People.** Delete all sessions, pending sign-ins and invitations, revoke every API token, and cancel every queued job. An archive can hold somebody who was removed, or a token that was revoked, after it was made. A table that an older archive lacks is skipped.

`statecmd.go` then prints, after the migrations, the **names and roles of everyone who can sign in**, and "remove anyone who should not be here in Settings › People", and that API tokens have to be made again. The prompt says the last part before the restore. The changelog names it, because scripts stop working after a restore.

The automatic rollback of a failed self-update also puts a snapshot back, but from before the new version was ready, so nothing was created in between; it stays as it is.

## Files each track owns

| Track | Files |
|---|---|
| A | `internal/store/migrations/0023_*` and the store tests, `internal/secretbox/registry.go`, `internal/actions/{policy,member}*.go`, the callers of the four constructors (tests too), `jobs.NewDelete.InTx`, the input map in `internal/api/rest_test.go`, the field additions named above |
| B | `internal/deploy/{environments,sameprogram,clone,promote,deployactions,delete,services,spec,rundeploy,tasks,oneoff,deploycommands}*.go`, `internal/deploy/cron.go` (not `cronactions.go`, which is C's), `internal/policy/env.go`, `internal/agent/serverinfo.go`, `internal/agentops/serverinfo.go`, `internal/notify`, `internal/appcli`, `internal/api/rest_environments_test.go`; its names in `member.go` |
| C | `internal/auth`, `internal/limits`, `internal/api` (all else, `rest_test.go` and `openapi_presession.json` included), `internal/mcp`, `internal/changes`, `internal/jobs/store.go` (after A) and `internal/jobs/scheduler.go`, `internal/deploy/{activity,deployreads,volumes,cronactions,builds,buildrun}.go`, `internal/settingssum`, `internal/alerts`, `cmd/serverdock/{server,deploywiring,statuscmd,offsite,admin}.go` |
| D | `web/src/routes/(shell)/services/{+page,clone,environments}`, `services/[project]/[name]/(service)/+layout.svelte` (breadcrumb) and `(service)/environment/+page.svelte`, `web/src/lib/{PromoteCard.svelte,serviceslist.ts,env.ts}` |
| E | `web/src/routes/(shell)/+layout.svelte`, `(shell)/settings/{+page,+layout}.svelte`, `settings/people`, `settings/security/tokens`, `(auth)/{join,login}`, `web/src/lib/{me.svelte.ts,api.ts,settings.ts,observe.ts}`, the Overview |
| F | `internal/statebackup/restore.go`, `cmd/serverdock/statecmd.go` and their tests |

- **B, C and F run side by side after A** and share no file. D follows B's types, E follows C's; they share none either. The `can()` checks on the service pages are E's, made after D is merged.
- **Generated files:** each track regenerates `docs/api/openapi.json` and `api-types.ts` in its own branch, or `TestOpenAPIGolden` fails there. The merge never resolves them by hand; it regenerates them again. `size-limits.mjs` changes only at the merge.
- **At the merge:** the one line for `environments.get` in `remoteTextActions` (`mcp.go`), which needs both B and C.
- **Other plans:** 0042 also edits `deploy/clone.go` (its track E) and `cmd/serverdock/offsite.go` (its track A); step B1 and step C1 land first. 0040 adds three names to `member.go` after A.

## Upgrade and rollback

- **Upgrade:** the migration only adds columns, an index and a table; the usual backup is taken first. Nobody is signed out, no container is touched, and the one user stays admin. Queued jobs and existing tokens keep working.
- **An enrolled server** needs a new agent only for an environment other than production.
- **Rollback:** an older version refuses schema 23 (exit 78), as for every migration, so it can never treat a member as an admin. Going back means putting back the pre-migration backup. The release notes say what that does:
  - People who joined and environments made since are not in it.
  - At the next start, containers and networks of services that the old database does not know are **removed** as orphans, on enrolled servers too. That includes every app made since, not only environments.
  - **Their volumes stay.** Once the server has started, `docker volume ls --filter dangling=true --filter label=serverdock.service` lists the ServerDock volumes that no container uses, on each server. Look at each before removing it: the volume of an app that is only stopped can be in the list too.
  - **The ids start again at the old place**, so a new app can meet such a volume and start on its data. The older version does not have track F, whether the file is put back by hand or with its own `state restore`. Copy or remove those volumes before creating anything.

## Budgets

- **Idle RAM and CPU: no change.** No goroutine, timer or container. An invitation's expiry is checked when it is read, and expired ones are deleted when the next is made. The role is one more column in the query each request already makes. The sign-in back-off map is empty when nobody fails to sign in, and at its limit of 1,024 entries about 0.1 MB (estimate).
- **Binary (estimate):** +110 to +150 KB gzip on about 21.7 MB. No new module; the growth is eleven actions, two endpoints and their schemas, `sameProgram`, and the restore step.
- **Panel JS (estimate):** +10 KB on about 367 KB: People 3, join 2, environments 3, clone and promote 0.7, roles 1.3. All in lazy route chunks except the sidebar's filter and `me.svelte.ts`, about +0.6 KB of first load. CSS about +0.5 KB.
- The reason for the growth is two roadmap features with their own screens. The coordinator reports that the maintainer has approved raising both ceilings for Phase 2, so nothing here is cut to fit. The measured numbers and that approval go into the ADR and `size-limits.mjs` at the merge.

## Security notes

- **New input without a session:** the two join endpoints. A 256-bit single-use token, limits before hashing, one answer for every bad token, no user name revealed without the token. What it gives is a member, never an admin.
- **New secret at rest:** `member_invites.pending_seed`, in `secretbox.AdminColumns()`, so re-key, the start check and the reset cover it. The invitation link is returned once and never logged; the audit row has the name.
- **A second password now exists.** `docs/security.md` says "One admin" under user enumeration: that row and its accepted risk are rewritten. `TestNoUserEnumeration` runs with a member, a removed person and an invited name too.
- **What a member can still do, stated in the guide:** a deploy runs new code with the app's secrets, and logs can print them. The role protects the server, the settings and the other people; it does not hide an app's secrets from someone who can push to its repository.
- Demotion and removal work at the next request, for sessions, tokens, MCP, the live-log socket (at most 30 seconds) and queued jobs.
- **Closed on the way,** each open today: builds past a bind mount by a write token, a rollback that moves the port behind a domain, reused API token ids, and reused service ids after a restore. The changelog names the ones a script can notice: builds with a bind mount, the rollback rule, and tokens revoked by a restore.
- The promote and rollback rule, the wider `SD_ENV` check and the restore step each get a line in the threat model.

## Tests

- **A, the migration, before it is committed:** 0023 on a fresh database and on a filled schema 22 with several projects, one of them on an enrolled server (`server_name`), and a user. Every project is `production`, ids and names are unchanged, `foreign_key_check` is empty. Refused: an environment without `of`, `production` with `of`, `of` equal to its own name in another case, the same name twice under one project (also in another case of the project's name), `removed_at` without `removed_name`, an invitation from nobody. Allowed: `staging` under two different projects.
- **A, the list:** a table test asks `authorize` for every name in `member.go`, as a member's session and as a write token, since the policy matrix runs only reads. The golden list is compared with the server's real registry: an unknown name fails, no listed action is destructive or console-only, every name of the apps group needs at most write scope, and the names of the own-account group are fixed. A test registers a new action and checks that a member is refused. An actor made with an empty role is refused everything: one from each constructor, and one from `ActorFromJob` that never went through `RefreshJobActor`.
- **B, unit:** each refusal named above; create, adopt, detach, also offline; the second level after production was deleted; `environments.delete` called again while one delete is pending, after one is gone, and with a service the person did not see; the copy test over all columns; `diff` returns no value (a sentinel secret).
- **B, `sameProgram`, as a member and as a write token:** staging to production; dev to staging to production; promote after a redeploy on staging; promote v1, then v2, then **roll back to v1**; production's own build. Refused: an image promoted in from another project, the source changed after the build and **while** it ran, another repository, another Dockerfile, a service of another name, a failed build, a build row that was pruned, and each of these arising between the check and the transaction. Rollback to another container port with only a domain is refused. Rollback of a service with a bind mount to an image another service built is refused to a member and a write token, also when `sameProgram` says yes.
- **B, real Docker:** production and staging of one app with a database: other networks, other passwords, `SD_ENV` right in the container and in a job before and after a redeploy, promote of a built image by a write token, delete of staging while production serves. Against an agent without `environments/1`: production deploys, staging and its jobs are refused.
- **C, the whole registry:** `TestRESTActionPolicyMatrix` gets three columns: member (stale two-factor), member (fresh), member's write token.
- **C, unit:** invitation used twice, twenty at once, expired, the inviter demoted or removed between begin and complete; a joined member has scope `write`; join refused off the panel domain; setup after `admin reset` inserts a new id and never takes a member's row; the names above the prompt and with `--yes`; the last admin under two concurrent removals; a removed admin's request that was already running; a role change in both directions ends sessions, tokens and queued jobs; `commit` refused by session, token and change request; a build with a bind mount by a member, a token, an admin (also one that takes longer than five minutes) and a webhook; the output of a one-off command; five requests from two tokens of one owner; the highest token id is not given again, and a deleted token's name; names in activity, none in an MCP answer.
- **F:** first a test that shows the fault: archive, new service with a volume, restore, new service, the same id. Then with the step: a higher id for projects, services, deploys and runs; a table that was empty in the archive; the same archive restored twice; an archive of an older schema (without asserting job ids before schema 7, whose rebuild of `jobs` drops the counter); a removed person's session and token dead; a stop before the files are moved leaves the old state in place.
- **Playwright with axe**, all layouts: People, join (with keyboard only), environments, promote with a missing variable, `SD_ENV` on a staging service, and a member's walk through every route in the sidebar and by address.
- **By hand:** a 1 GB VPS with one app in two environments, idle RAM of ServerDock before and after; a second person joining from a phone.

## Reviews required

`security` (C, F, `sameProgram`, `SD_ENV`, join), `accessibility` (D, E), `systems` (A, B, F, removal and demotion with queued jobs, `admin reset`), `footprint` (the numbers), `reviewer` (this plan and every diff).

## Steps

Each is one implementer session with its tests.

1. **A1:** migration 0023 with its two companion edits and its test, on the shared branch, followed by 0024 to 0026 of the other plans.
2. **A2:** the role as a required argument, `member.go` and the check in `authorize`, the other fixed interfaces.
3. **B1:** `createEnvironment` out of the clone code; the copy test; `environments.create`, `.set`; fields in the lists; alert channels.
4. **B2:** `SD_ENV` in policy, spec and tasks, the capability and its refusals.
5. **B3:** `environments.get`, `.diff`, `.delete`; the CLI verbs.
6. **B4:** `sameProgram` in promote and rollback; the port rule; the texts.
7. **C1:** the role in sessions, tokens, MCP, jobs and change requests; `bindPerson` and `privileged`; builds; the table "Where a user means the admin"; the registry matrix. *After this step a member would be safe, and none can exist yet.*
8. **C2:** invitations and the join endpoints.
9. **C3:** `members.*`, role change, removal, the last admin, the sign-in back-off.
10. **C4:** `admin reset`, names, activity, the token cleanup.
11. **F:** the test that shows the fault, then the restore step and the printed list.
12. **D**, then **E1** (People, join) and **E2** (what a member sees).
13. Merge, generated files, sizes, real-Docker and browser runs, reviews and fixes.
14. Documents: `docs/guides/environments.md` and `people.md`, `security.md`, `architecture.md` (the data model line is now true), `features.md`, `roadmap.md`, changelog, and one ADR ("an environment is a project row; a member is an allow-list"), numbered at the merge.

Steps 3 to 6, 7 to 10, and 11 run in parallel.

## Questions for the maintainer

Each has a default that the plan is written with. Security has looked at all of them.

1. **May members see plain (not secret) variables and config files?** Default: yes, as a write token does; the invitation dialog says so.
2. **May members promote to production?** Default: yes, when `sameProgram` agrees. The alternative is a switch per project, which starts Phase 4's roles.
3. **`serverdock admin reset` removes the other people too.** Default: yes, and it names them before it asks.
4. **Does a new environment send alerts to the original project's channels?** Default: yes. The alternative is quiet until chosen.

The former fifth question, inviting an admin directly, is answered: no. Security called it unsafe.
