# 0060 — SSH sign-in is made stricter by button, with a way back

**Status:** accepted with plan [0060](../plans/0060-ssh-protection.md). **Date:** 2026-12-29. **Changes:** point 4 of [0019](0019-abuse-and-host-protection.md) (the deadman) and D14 and D15 of [plan 0015](../plans/0015-abuse-and-host-protection.md) (`serverdock ssh` commands). Builds on [0054](0054-root-helper-for-buttons.md).

**Context.** Turning password sign-in off is the most useful SSH hardening, and a mistake locks a person out of the server. The panel could not do it.

**Decision.**

- The panel asks root's helper for one of two settings: password sign-in (`off` or the server's own) and root's sign-in (`keys`, `off` or the server's own). Root renders one file, `00-serverdock.conf`, from these words. No text of the caller reaches sshd.
- The change is refused unless a key sign-in of an account that can act as root is sure to work and SSH is healthy.
- A stricter change goes back by itself after 3 minutes: the old file is renamed back by a timer, or by a unit at boot before SSH starts. It needs no free space and no ServerDock program.
- Keep is a short request of the session that made the change. It needs a sign-in the journal shows, from outside the server and its containers, or a tick that SSH was not tested.
- What a change came to is read from the files and from what sshd answers: nothing stores "kept".
- While an SSH change or a firewall change waits, no other job, update of ServerDock, restore, upgrade or uninstall starts. The two share the lock code, the timer, the file write and the Keep bar, and nothing else (no common "confirm or go back" engine).
- The way out is `sudo serverdock ssh reset`, or removing the one file by hand.

**Consequences.** The `serverdock ssh` hardening commands of 0015 are not built; only `reset` and `enable` exist. Address blocking (fail2ban, CrowdSec) is not part of this. ServerDock cannot prove from a browser that SSH works from outside, and says so.
