# Handover: the update button (plan 0054, part B)

## State

Built and merged into `feat/phase-3a` (heartbeat test fixed, guide pictures taken). On `wip/updatebtn`, on top of that: `make release` (`build/release.sh`) signs, uploads and checks the news file when the build wrote one, and `RELEASING.md` says the same. To merge into `feat/phase-3a`.

## Still to do

- Refresh the website screenshots from the CI artifact if the `screens` check reports stale.
- The two full-disk scenarios of `install-e2e` have not run in CI.

## Left out on purpose

- No "Updating" label on the button while the dialog is closed.
- Every try of the update trial counts, also one that failed only on a full disk (plan 0054, D13).
- Nothing serves while the disk is full. A way back to a version without the wait, on a disk still filling, can end at systemd's start limit (`sudo systemctl reset-failed serverdock`).

## Not tested

A real release or real signing of the news file; `release.sh` on macOS itself; a real update watched in a browser; a screen reader and 200% zoom; XFS and btrfs; arm64 and other distributions.

## Note

`.github/scripts/release_test.sh` reads the machine's global git config. With `gpg.format=ssh` or `push.negotiate=true` there, it fails (also on `main`); `GIT_CONFIG_GLOBAL=/dev/null` makes it pass.
