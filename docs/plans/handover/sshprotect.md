# Handover: SSH protection (plan 0060), paused

Branch `wip/sshprotect`, based on `5ab17ab`. Plan: [0060](../0060-ssh-protection.md). Decision: [ADR 0060](../../decisions/0060-ssh-protection-by-button.md). ADR numbers in use beside it: 0057 passkeys, 0058 shared variables, 0059 firewall.

## Stopped on 2026-12-31 at the maintainer's request (this section wins over older lines)

Ships in **v0.4.0**. The firewall is merged in (`feat/phase-3a` at `cc51bae1`), and SSH protection uses its lock, timer, file write and Keep bar; both guide pictures are in; Ubuntu 22.04 was tried, with a fault found and fixed there (`20276ddb`). "Before merge" 1 to 3 and "Waits for the firewall" are written, not reviewed. Everything builds. The last commit (`be7a7589`, the start counter of SSH before each restart) has passing unit tests; its container test with several changes within seconds was being written and is not there.

**Next:** 1. that container test; 2. merge `feat/phase-3a` again (networks and restore are missing) and check `serverdock ssh reset` beside the restore; 3. all tests; 4. security and systems reviews of everything since `cc51bae1`; 5. show the screens to the maintainer (not asked yet).

## State

The feature is built, with its page, guide text, unit tests and container scenario. The security, systems and accessibility code reviews all said "approved with required changes". All their changes are made except those that wait for the firewall. **It is not ready to merge**: see "Before merge".

The first two commits (password sign-in is not shown as "off" while keyboard-interactive still asks for it) are a fix that can ship alone.

## Done

- One file, `00-serverdock.conf`; a change goes back by itself after 3 minutes (timer, and a unit at boot); `serverdock ssh reset|enable`.
- What a change came to is read from the files and from whether sshd answers. No "kept" flag is stored. Keep writes nothing, so a full disk does not stop it.
- All review changes of security and systems: the table "Code review changes" in the plan says where each is solved and which test holds it.
- Accessibility points 2 to 5 and all six "should" points, on the page's own Keep bar.

## Before merge

1. **The firewall merges first.** Do not merge the firewall branch or `feat/phase-3a` into this branch before the firewall is in `feat/phase-3a`.
2. The work under "Waits for the firewall".
3. Guide pictures: the guide refers to `images/ssh-protection-page.webp` and `images/ssh-protection-confirm.webp`. Neither is in the repository. Take them with `site/scripts/guide-screens.mjs` (both shots are listed there) against a demo with example data only.
4. Run all tests again (see "Tested").

## Waits for the firewall

### Shared code (from the systems review)

A trial merge of the two branches conflicted in 20 files, 19 of them Go. Three things would be wrong even after a merge that looks clean:

1. **The gate in `runHostJob`** (`cmd/serverdock/hostjob.go`). Each branch lets its own `*.set` job through. Joined as "neither ssh.set nor firewall.set", `firewall.set` could run while an SSH change waits, because the firewall's apply looks only at its own folder. Make one gate: first end what is past its time, for both, then refuse **every** job while either change waits, with one reason (`change_waiting`). No job needs an exemption.
2. **`HostChangeArmed`** (`internal/checks/hostupdates.go`). Take this branch's version; the firewall's version reads only one path. Both branches define `TestHostChangeArmed` in package `checks` in different files: git reports no conflict, the compiler does. Keep one.
3. **The panel's half moved.** The firewall branch moved `Deps` and the actions to `internal/hostpanel`. `internal/hostjob/sshactions.go`, `fromhere.go` and their tests must go there. `sshfiles.go`, `signins.go` and the protocol stay in `hostjob`, which must link no SSH library (`deps_test.go`).

Then one small shared piece, plain functions, no interface:

- `HostChangeArmed` with both paths, the gate above, and one `changeArmed` with one text for upgrade, uninstall and self-update.
- One overdue rule for both (the firewall stores a deadline but had no rule, so a killed helper blocks every job until a restart). Here: `overdue` in `sshprotect.go`, `EndOverdue` in `sshactions.go`.
- One `quickTable` and one `answerQuick` with one signature.
- One copy of: the lock function (path as argument), arm and stop of the transient timer, the atomic write of a state file, CLOCK_MONOTONIC, the boot id.
- Stop the timer only when nothing waits any more.

Do not share: the lock files (a slow step of one would push the other's way back past its 30 s), the units and their text, the proof of Keep, the wait time and file formats, and no general "confirm or go back" engine.

After the merge, test: `ssh.set` is refused while a firewall change waits, and `firewall.set` while an SSH change waits.

### One Keep bar (accessibility, required point 1)

The firewall work makes the component in `web/src/lib/host/`. Do not build a second one. Take it over in `web/src/routes/(shell)/shield/ssh/+page.svelte` and pass this page's words to it:

- Required shape: props for what changed (one sentence), seconds left, "can this session keep", "why Keep is not possible yet", "connection lost", a snippet for the test instructions, `onkeep`, `onback`. Sticky under the top bar.
- Words: "Keep this change?" then the change; "It goes back by itself in M:SS."; buttons "Keep" and "Go back". Other session: "Another session made this change. Only it can keep it. You can press Go back." (no Keep button).
- Announced: once when it appears (with the real time left), when 60, 30 and 10 seconds are crossed, and at 0 "The time is over. Waiting for the server to say what happened."
- After: "The change is kept.", or "The change was not kept. The old settings are back." only when that is known, else "The wait is over. See the settings below."
- No answer: "ServerDock is not answering. Whether the change was kept is not known. If it was not, it goes back by itself."
- Only for SSH: the numbered test steps with one copyable `ssh <account>@<server address>` per account, the announcement of a new sign-in, "If it was not you, press Go back.", and the state "not finished" (only Go back).

My bar is not sticky yet; that comes with the component.

## Tested

- `go vet ./...` and `gofmt` clean at the end.
- `internal/hostjob`, `alerts`, `api`, `checks`, `actions`, `hostupdate`: passed after the last Go change. `internal/e2e` workflow test passed.
- `cmd/serverdock`, the SSH, job-table and uninstall tests as an ordinary user: passed. The whole package as root had 10 failures: the 8 known root-only ones, plus `TestSSHNeverLoosensTheServersOwn` and `TestSSHProtectionListsWhoPassed`, which also need a user that is not root.
- `TestE2EHostSSH` (service and socket, killed helper, failing restart, full disk, console): passed on Ubuntu 24.04 and Debian 13 with the final Go code.
- Page: `svelte-check`, node tests, and `ssh-protection.spec.ts` on desktop, phone-390, phone-320, zoom-200 and dark.

## Not tested

- **A full `go test ./...` at the last commit did not finish** (it was stopped for the pause).
- Ubuntu 22.04, 26.04 and Debian 12 since the review changes.
- The restart tests (`TestHostSSHBoot*`, run by hand, see the comment in `internal/e2e/scenarios_hostssh_test.go`) since the review changes. They passed on all five systems before them.
- The full Playwright suite (`ShieldTabs.svelte` changed, so the other ShieldDock pages too), the website build, the size budgets.
- How a container bridge is recognised (`containerBridge` reads `/sys/class/net`) has no test of its own.
- In the containers, the timer always won over a Keep in the last second; "Keep wins" is covered by unit tests only.
- A real server with a real restart, and a screen reader.

## Worth knowing

On Debian 12 and 13, `systemctl reload ssh` makes sshd exit while `ssh.socket` is active (the port is taken). So in socket mode the service is restarted after `sshd -t`, which keeps open sessions only with `KillMode=process`.

## Next step

Wait for the firewall in `feat/phase-3a`. Then merge it into this branch, do "Waits for the firewall", take the pictures, and run `go test ./...`, the container scenario on all five systems, the restart tests and the full Playwright suite.
