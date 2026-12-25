# 0047 — A shell on the server, turned on at the console

**Date:** 2026-12-25 · **Status:** proposed (plan 0047, track B) · **Amends:** [0028](0028-host-updates-from-the-panel.md)

## Context

The roadmap asks for a host shell behind 2FA and typing the server's name. The service cannot give one and must not: its unit has `NoNewPrivileges`, `ProtectSystem=strict`, `NoExecPaths=/` and a system call filter, which protect every other feature. A privileged container is what `internal/policy` forbids. A root helper that listens all the time is what 0028 refused.

## Decision

- **Only root turns it on, on the server:** `sudo serverdock host-shell enable --user NAME`, after typing `yes`. Nothing in the panel, the API or the network CLI can. It is off after an install.
- **systemd holds the socket** (`/run/serverdock-host-shell.sock`, `root:serverdock`, 0660, one connection), and starts one process per connection. Nothing of ServerDock runs for it while no shell is open.
- The process starts as root, checks that the caller is the user `serverdock` and that the account may still have a shell, starts the login shell on a pseudo-terminal, and **gives up root before it reads the first byte**. No root process parses what the panel sends, unless a root account was chosen.
- **An account that is root in practice needs `--allow-root`:** user id 0; an empty password; `sudo` without a password (`NOPASSWD`, `!authenticate`, the `exempt_group`, or an answer that cannot be read) or with one remembered for all terminals (`timestamp_type=global`); the groups `docker`, `lxd`, `incus-admin`, `incus`, `libvirt`, `microk8s`, `disk`, or the group of the Docker socket.
- **Locked** means a password that was locked (`!` before a password hash) or an expired account. An account that never had a password (`!` or `*` alone, as on cloud images) is not locked.
- **No PAM session** is opened and no PAM file is changed. Limits and rules that PAM modules set do not apply to this shell.
- `disable` stops the socket and every running shell, and says "off" only when systemd lists none. Install and upgrade rewrite the two units only if they exist. Uninstall removes them.

## Consequences

- The code the panel asks for protects against a stolen browser session, **not against a panel that has been taken over**: it can use the socket directly. It can already become root through Docker (accepted risk), so this adds no new kind of power.
- The journal holds each start and end. A taken-over panel can delete that too, through Docker.
- Work handed to cron, `systemd-run` or another login, and a shell started with `sudo -i` or `su -`, is in another control group: `disable` does not find it.
- After a rollback to a version without this feature, its units stay. No shell opens, because that program does not know the command; the guide says how to remove them.
