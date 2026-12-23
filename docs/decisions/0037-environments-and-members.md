# 0037 — An environment is a project of its own, and a member is an allow-list

**Status:** accepted for plan 0039. **Date:** 2026-12-23. **Builds on:** [ADR 0036](0036-operator-tools.md) (promote, clone).

**Context.** People need staging beside production, and a second person who can run the apps without owning the server. Both could have been built as new layers: an environment table between projects and services, or roles with permissions per action and per project. Either would change what names and ids mean across the program, and add rules that are hard to check.

**Decision.**

1. **An environment is a project row** with two more columns: the environment's name and the name of its production project. Container names, networks, the API, the CLI and alert routing keep their meaning. There is one level only. Nothing is inherited at run time: a change in production does not change staging.
2. **`SD_ENV` is the environment's name**, `production` for any other project. It is set when a container is made, so a changed project place reaches an app at its next deploy and a job at its next run. An enrolled server needs the newer agent for any value other than `production`.
3. **A version moves by promotion**, one service at a time: the same image, the target's own settings. Without an administrator this works only when ServerDock can show that the image is the target's own program. A rollback asks the same question.
4. **There are two roles: administrator and member.** A member runs the apps that exist; an administrator decides what exists. What a member may run is one list (`internal/actions/member.go`, repeated in a golden file). An action that is not on it is refused, so a new action starts refused. An actor without a known role is refused everything.
5. **A member never** creates or deletes anything, changes settings of the server or of a service, sets variables or reveals a secret, runs a command of their own choosing, names a commit to build, restores a backup, handles people, or brings a new image beside a folder of the server.
6. **People join by a one-time link.** It is valid for 72 hours, works once, and always makes a member: an administrator is a member who joined with two-factor and was then promoted. No account exists without a confirmed authenticator. ServerDock sends no e-mail.
7. **A change of role, a sign-out and a removal end that person's sessions and API tokens.** A removed person's row stays, so an id in the audit log never means somebody else. The last administrator cannot be removed or made a member.

**Consequences.**

- A member sees every project. Roles per project, a read-only role and SSO are not part of this.
- The role does not hide an app's secrets from a member: a deploy runs code that has them, and logs can show them.
- Promoting between servers is refused, and a whole environment is not promoted at once.
- A write token can now promote a build between environments of one project, which needed an administrator before. In the other direction, no token can build a service with a folder of the server.
- A state restore brings back the people of the backup's date, without their sessions and tokens. It raises the id counters, so a new app never gets an old app's volume.
- Nothing new runs at idle: no timer, goroutine or container, and no new module.
- The panel's JavaScript grew by 26.1 KB for the two sets of screens (367.4 to 393.5 KB, in lazy route chunks), under the ceiling of 500 KB. The maintainer approved the higher measured allowances for Phase 2 in writing (2026-12-23).
