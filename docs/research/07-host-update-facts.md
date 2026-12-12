# 07 — Host update facts (for plan 0023, host update awareness)

Researched 2026-12-11. Package versions are what sources.debian.org listed on that date. Numbered 07 because 07 was the next free number (01–06 were taken).

---

## F1 — Is `/run/reboot-required` reliable after kernel, libc and systemd updates?

**Answer:** It is reliable on Ubuntu but not on stock Debian 12 or 13.

- **Ubuntu 22.04 / 24.04, kernel updates:** Yes. Two default packages ship a kernel hook in `/etc/kernel/postinst.d/` that touches the flag and appends to `.pkgs`:
  - `update-notifier-common` (`update-notifier` hook, linked to `notify-reboot-required`)
  - `unattended-upgrades`
- **Ubuntu, libc6 and dbus:** Yes. Canonical's packaging guide lists the kernel, `dbus`, `libssl` and `libc6` as packages that raise the flag. libc6 has done so for all updates since glibc 2.23-0ubuntu3 (2016).
  - Exception: Livepatch with the `livepatch-aware` policy may *remove* the flag after a kernel install, when Livepatch already covers the fixed CVEs.
- **Debian 12 (bookworm, linux-base 4.12.1~deb12u1) and Debian 13 (trixie, linux-base 4.12.1):** Kernel updates write the flag **only if `unattended-upgrades` is installed**, because its kernel hook writes `/var/run/reboot-required` and `.pkgs`.
  - `linux-base` gained a `touch-reboot-required` kernel postinst hook only in **4.13** (July 2025, Debian bug #1010699).
  - Version 4.13 or later (4.17 on the date checked) is in forky/sid and trixie-backports. It is not in bookworm or trixie stable.
- **Debian libc6:** No flag. The trixie `libc.postinst` (2.41-12+deb13u5):
  - restarts NSS-using services
  - runs `systemctl daemon-reexec`
  - prints a "please reboot" message
  - never touches `reboot-required`
- **systemd (both distros):** No evidence of the flag being written. A 2019 Debian policy thread found nothing in libc6 packaging, and Canonical's guide does not list systemd. I did not read Ubuntu's or Debian's current `systemd.postinst`.
- **Minimal Debian without unattended-upgrades:** No flag after a kernel update. The debian-user thread (Feb 2024) confirms this: no kernel package wrote it, and only u-u did.
- **The convention itself:** Debian Policy §9.12 (added via #919507) says "There are no guarantees provided by the /run/reboot-required convention".

**Confidence:**
- Debian kernel/libc behaviour: high (read from package sources).
- Ubuntu kernel behaviour: high.
- Ubuntu libc6 behaviour: medium. I could not fetch the current noble postinst because Launchpad git returned HTTP 421, so this rests on the 2016 bug fix and the 2023 Canonical guide.
- systemd: low (not verified either way).

**Implication for 0023:** Treat the flag as a positive signal only. On Debian, also compare the running kernel (`uname -r`) with the newest installed `linux-image-*` / `/boot/vmlinuz-*`, and flag "reboot recommended" if they differ. For libc and systemd, use a "processes mapping deleted libraries" check (needrestart-style, approach only), or don't claim to detect them.

**Sources:**
- linux-base versions per suite: https://sources.debian.org/src/linux-base/
- linux-base 4.17 hook (GPL-2.0; approach described, not copied): https://sources.debian.org/src/linux-base/4.17/kernel/postinst.d/touch-reboot-required/
- linux-base 4.12.1 tree (no `kernel/` hooks dir): https://sources.debian.org/src/linux-base/4.12.1/
- linux-base changelog (4.13, closes #1010699): https://sources.debian.org/src/linux-base/4.17/debian/changelog/
- Debian bug #1010699: https://bugs.debian.org/1010699
- unattended-upgrades 2.12 kernel hook: https://sources.debian.org/src/unattended-upgrades/2.12/kernel/postinst.d/unattended-upgrades/
- Debian libc.postinst (trixie): https://sources.debian.org/src/glibc/2.41-12+deb13u5/debian/debhelper.in/libc.postinst/
- Debian Policy §9.12: https://www.debian.org/doc/debian-policy/ch-opersys.html
- Policy #919507 discussion (2019-01-17): https://lists.debian.org/debian-policy/2019/01/msg00043.html
- debian-user, 2024-02-12: https://lists.debian.org/debian-user/2024/02/msg00516.html
- Canonical maintainer-script guide (2023-06-07): https://discourse.ubuntu.com/t/ubuntu-deb-package-maintainer-scripts-hooks-triggers-tips-tricks/36174
- Ubuntu glibc LP #1546457 (2016): https://bugs.launchpad.net/ubuntu/+source/glibc/+bug/1546457
- update-notifier-common kernel hook link: https://bazaar.launchpad.net/~ubuntu-core-dev/update-notifier/ubuntu/view/607/debian/update-notifier-common.links
- Livepatch reboot-marker suppression (undated): https://ubuntu.com/security/livepatch/docs/client/explanation/architecture/reboot-marker-suppression/

**Not verified:**
- Whether Debian cloud images or default d-i installs include unattended-upgrades.
- Current Ubuntu libc6 and systemd postinst text.

---

## F2 — What does `apt upgrade` of docker-ce / containerd.io do to running containers?

**Answer:** The two packages behave differently.

- **docker-ce:** Its postinst restarts `docker.service` once.
  - Packaging uses `dh_installsystemd --name=docker` at debhelper-compat 12, which means restart-after-upgrade: the unit is not stopped in prerm and is restarted when the upgrade finishes.
- **Without `live-restore`:** "By default, when the Docker daemon terminates, it shuts down running containers." When dockerd comes back, containers follow their restart policy:

  | Policy | After the daemon restarts |
  |---|---|
  | `always` | Restarted |
  | `unless-stopped` | Restarted, unless it was stopped manually before |
  | `on-failure` | Not restarted ("It doesn't restart the container if the daemon restarts") |
  | `no` | Stays stopped |

  So every container has downtime, and some stay down.
- **With `"live-restore": true`:** Containers keep running while dockerd restarts, and the daemon reconnects. This is supported only across **patch** releases (YY.MM.x). Across a major/minor jump or skipped releases the daemon may fail to reconnect, and containers must be stopped by hand. It also fails if daemon-level settings (bridge IP, storage driver) changed. It does not apply to Swarm services.
- **containerd.io:** Its postinst does a hard `restart` of `containerd.service` (`dh_systemd_start --restart-after-upgrade`, plus a rewrite of try-restart to restart). Running containers should survive, for these reasons:
  - Both unit files use `KillMode=process`, so the per-container shims are not killed.
  - `docker.service` only `Wants=` (not `BindsTo=`) containerd, so dockerd is not stopped with it.
- **Both at once (usual `apt upgrade`):** The dockerd restart dominates, so the docker-ce rules above apply.

**Confidence:**
- docker-ce restart and the live-restore semantics: high.
- Containers surviving a containerd-only restart: medium. This is inferred from the unit files and packaging. I did not find a Docker doc that states it.

**Implication for 0023:** Before offering "apply updates", say so if `docker-ce` or `containerd.io` is in the upgrade set. Read `live-restore` from `docker info` and warn:
- without it: all containers restart, and `on-failure`/`no` containers stay down
- with it: non-patch upgrades may need a manual stop

**Sources:**
- Live restore docs: https://docs.docker.com/engine/daemon/live-restore/
- Restart policies: https://docs.docker.com/engine/containers/start-containers-automatically/
- docker-ce packaging rules: https://github.com/docker/docker-ce-packaging/blob/master/deb/common/rules
- docker-ce control (debhelper-compat 12; Depends containerd.io >= 2.1.5): https://github.com/docker/docker-ce-packaging/blob/master/deb/common/control
- dh_installsystemd(1), compat 10+ default: https://manpages.debian.org/trixie/debhelper/dh_installsystemd.1.en.html
- containerd.io packaging rules: https://github.com/docker/containerd-packaging/blob/main/debian/rules
- docker.service: https://github.com/moby/moby/blob/master/contrib/init/systemd/docker.service
- containerd.service: https://github.com/containerd/containerd/blob/main/containerd.service

**Not verified:** I did not run an upgrade test on a real host. Run one on a test VPS before relying on the containerd-only claim.

---

## F3 — Is USER_HZ 100 on amd64 and arm64, so that starttime / 100 gives seconds since boot?

**Answer:** Yes, in practice.
- The kernel's generic UAPI header sets `__USER_HZ` to 100.
- arm64's `asm/param.h` just includes the generic header.
- x86 has no arch-specific UAPI `param.h`, so it uses the generic one.
- Only alpha overrides it (1024).
- `/proc/<pid>/stat` field 22 (starttime) is "expressed in clock ticks (divide by sysconf(_SC_CLK_TCK))". USER_HZ is fixed at kernel build time and is separate from the configurable kernel HZ (100, 250 or 1000).
- Reading it at runtime is a little safer, but it isn't needed on our targets.
  - The cheap runtime read in Go without cgo is `AT_CLKTCK` from `/proc/self/auxv`, the same value `sysconf(_SC_CLK_TCK)` returns.
  - prometheus/procfs hardcodes 100 for this reason: "USER_HZ is actually hardcoded to 100 on all Go-supported platforms".
- Recommendation: read `AT_CLKTCK` once at startup and fall back to 100.

**Confidence:** High.

**Sources:**
- proc_pid_stat(5), man-pages 6.19: https://man7.org/linux/man-pages/man5/proc_pid_stat.5.html
- time(7) (USER_HZ via sysconf): https://man7.org/linux/man-pages/man7/time.7.html
- getauxval(3), AT_CLKTCK: https://man7.org/linux/man-pages/man3/getauxval.3.html
- Generic param.h: https://github.com/torvalds/linux/blob/master/include/uapi/asm-generic/param.h
- arm64 param.h: https://github.com/torvalds/linux/blob/master/arch/arm64/include/uapi/asm/param.h
- alpha param.h (1024): https://github.com/torvalds/linux/blob/master/arch/alpha/include/uapi/asm/param.h
- prometheus/procfs userHZ (Apache-2.0): https://github.com/prometheus/procfs/blob/master/proc_stat.go

**Not verified:** I inferred x86's use of the generic header from the missing arch UAPI file (404). I did not read the Kbuild `generic-y` line.
