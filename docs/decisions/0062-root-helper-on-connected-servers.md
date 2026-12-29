# 0062. A shorter root helper on connected servers, agreed by their root

**Status:** accepted, being built (plan 0062). The program answers `ping` and `helper.update` only and is not released.

## Context

The panel's own server has a root helper (ADR 0054): a few named jobs, asked over a socket that systemd holds. A connected server has only the agent, which has no root and must not get it. To install updates, restart or manage services there, something there has to run as root, on the request of a panel on another machine.

## Decision

- **A program of its own, `serverdock-host`.** Root's folder and file, never a part of the agent: the agent's user can write the agent's program. The code for SSH keys, the terminal, folders and repair is not linked into it.
- **Its own list, refusing by default:** one map of names to the lowest level. A name that is not in it does not exist there.
- **Root on that server chooses, per panel.** `serverdock-host on [--level updates|care]` and `off`. The level holds for one CA fingerprint: a server that is connected to another panel allows nothing. `off` lasts over later installs.
- **It arrives only by root's own action or the job `helper.update`,** from the release address root's installer recorded, with its own signed manifest, never below a version floor. The panel sends no bytes, address or version.
- **Root downloads with `curl`, not with code of its own.** It runs as user and group 65534, writes into a pipe that root reads with its own limit, gets no file, no configuration and no environment, and speaks https only. Go's HTTP and TLS are not linked into the program: they are what took it over its size budget.
- **The agent passes requests on and keeps nothing.** Three ops (`host_job`, `host_read`, `host_record`); it accepts only names of the same list, and root decides again.
- **The panel believes nothing** an agent answers: one typed, bounded decoder for each kind of answer, used for its own server too.
- **One home per machine.** A machine with a panel of its own has that panel's buttons, not these.

## Consequences

- A compromised panel can do, on every server whose root chose a level, what that level names, and nothing else. With `updates`: install waiting updates and restart. With `care` also: read logs and settings, stop unprotected services, restart Docker and SSH, turn automatic updates off, change swap and time zone.
- A compromised agent gains nothing: it holds the Docker socket already.
- Whoever holds the release key can put a root program on every server, as with the panel itself.
- One more signed file in each release, and a second place where the list of jobs matters: a new name needs a security review.
- The helper needs `curl` at `/usr/bin/curl` to update itself, cannot update through a proxy, and cannot update where root cannot become another user. It keeps working in all three cases.
- Existing connected servers change nothing until their root runs a command.
