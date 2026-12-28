# 0054 — Root jobs by button, through a small helper

**Status:** proposed, with the direction accepted by the maintainer on 2026-12-28 ("every server command becomes a button"). The detailed plan (0048, A1) needs the `security` and `systems` reviews. **Date:** 2026-12-28. **Changes:** point 3 of [0019](0019-abuse-and-host-protection.md) ("the panel never triggers root") and D15 of [plan 0015](../plans/0015-abuse-and-host-protection.md). Builds on [0028](0028-host-updates-from-the-panel.md).

**Context.** The service runs without root. Three fixed jobs (check, install updates, restart) are started through files that root watches; they take no values. A firewall rule, an SSH key or the name of a service is a value, so those jobs were printed as commands to run over SSH. People who do not use SSH cannot do them.

**Decision.**

1. A root helper, started by systemd when the service connects to its socket, does one job and ends. It uses no memory in between. Only the service's own user can connect. Logs are read by a second helper that has given up root (plan 0049, D1).
2. **A short list of jobs is compiled in.** Each takes typed values (an address, a port, one of a list), checked again by root. There is no job that runs a command.
3. **Never:** a shell, a command line built from text, a path that comes from the service, a file followed that the service can change, a reading of the database. **One exception takes a path:** the backup folder, below five fixed folders, with a narrow alphabet and a walk without links (plan 0049, D10).
4. Root runs only a verified copy of the program, as in ADR 0016.
5. Each risky job needs a session of an administrator and a code given in the last 5 minutes. Adding an SSH key and turning on the terminal need a code of their own. API tokens and AI clients cannot ask for any.
6. A change that can lock people out arms its way back first (plan 0015 D13) and is confirmed in the panel. For SSH the page says that the browser cannot prove SSH still works.
7. Installing and resetting a lost login stay commands.
8. Each job is written in the activity log and in the server's journal.
9. What was turned off at the console is turned on only at the console.
10. The timer of a way back sets its accuracy; systemd's default makes 60 seconds up to two minutes ([research 10](../research/10-phase-3a-proof.md)).

**Consequences.**

- Nobody needs SSH for daily work.
- Whoever takes over an administrator's session and a code can change the server's firewall and services. Before, that took SSH.
- A panel that is taken over could already become root through Docker. The helper adds no new kind of power there.
- Servers installed before this need one `serverdock upgrade` to get the helper.
- The list of jobs grows only with a security review.
- With the three buttons for it, [0047](0047-shell-on-the-server.md) (only the console turns the terminal on) and [0052](0052-two-factor-at-sign-in-counts-for-the-session.md) (installing updates and restarting need no code) change when plan 0049 ships.
