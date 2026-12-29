package checks

import (
	"fmt"
	"path"
	"strings"
)

// The host checks of the D11 table that need no Docker.

func (r *runner) checkLinux() []Result {
	res := Result{ID: IDLinux, Title: titleOf(IDLinux)}
	if r.env.GOOS != "linux" {
		res.State = Refuse
		res.Detail = "ServerDock's install runs on Linux only. This is " + clean(r.env.GOOS, 20) + "."
		res.Fix = "Install on a Linux server (Debian 12 or 13, Ubuntu 22.04, 24.04 or 26.04)."
		return []Result{res}
	}
	b, err := r.env.fs().ReadFile("/proc/1/comm", 256)
	if err != nil {
		res.State = Unknown
		res.Detail = "Could not read which program is the system's first process (/proc/1/comm), so it is not known whether systemd runs here."
		return []Result{res}
	}
	if name := strings.TrimSpace(string(b)); name != "systemd" {
		res.State = Refuse
		res.Detail = "The system's first process is " + clean(name, 40) + ", not systemd. ServerDock installs itself as a systemd service."
		res.Fix = "Use a host that runs systemd (a normal Debian or Ubuntu server), not a container or a system with another init."
		return []Result{res}
	}
	res.State = Ok
	res.Detail = "Linux, and systemd is the first process."
	return []Result{res}
}

func (r *runner) checkArch() []Result {
	res := Result{ID: IDArch, Title: titleOf(IDArch)}
	switch r.env.GOARCH {
	case "amd64":
		res.State, res.Detail = Ok, "x86_64."
	case "arm64":
		res.State, res.Detail = Ok, "aarch64 (arm64)."
	default:
		res.State = Refuse
		res.Detail = "This processor type (" + clean(r.env.GOARCH, 20) + ") has no ServerDock release. Releases are built for x86_64 and aarch64."
		res.Fix = "Use an x86_64 or aarch64 server."
	}
	return []Result{res}
}

// supported lists the distributions this release is tested on (ADR 0016, decision 8).
func supported(id, version string) bool {
	switch id {
	case "debian":
		return version == "12" || version == "13"
	case "ubuntu":
		return version == "22.04" || version == "24.04" || version == "26.04"
	}
	return false
}

func (r *runner) checkOS() []Result {
	res := Result{ID: IDOS, Title: titleOf(IDOS)}
	b, err := r.env.fs().ReadFile(osReleasePath, maxOSRelease)
	if err != nil {
		res.State = Unknown
		res.Detail = "Could not read " + osReleasePath + ", so the distribution is not known."
		return []Result{res}
	}
	o := ParseOSRelease(b)
	name := o.Pretty
	if name == "" {
		name = o.ID + " " + o.VersionID
	}
	name = clean(name, 80)
	if supported(o.ID, o.VersionID) {
		res.State = Ok
		res.Detail = name + " is one of the tested distributions."
		return []Result{res}
	}
	res.State = Refuse
	res.Detail = name + " is not one of the tested distributions (Debian 12 and 13; Ubuntu 22.04, 24.04 and 26.04). It may still work, but it is untested."
	res.Fix = "Use a tested distribution, or run again with --skip-check os to install anyway (this is recorded)."
	return []Result{res}
}

func (r *runner) checkKernel() []Result {
	res := Result{ID: IDKernel, Title: titleOf(IDKernel)}
	b, err := r.env.fs().ReadFile("/proc/sys/kernel/osrelease", 256)
	if err != nil {
		res.State, res.Detail = Unknown, "Could not read the kernel version."
		return []Result{res}
	}
	ma, mi, ok := ParseKernel(string(b))
	if !ok {
		res.State, res.Detail = Unknown, "Could not read the kernel version from "+clean(strings.TrimSpace(string(b)), 40)+"."
		return []Result{res}
	}
	ver := fmt.Sprintf("%d.%d", ma, mi)
	if ma < 5 || (ma == 5 && mi < 12) {
		res.State = Warn
		res.Detail = "Kernel " + ver + " is older than 5.12. Read-only bind mounts for apps cannot be made non-recursive on it."
		res.Fix = "Update the kernel when you can."
		return []Result{res}
	}
	res.State, res.Detail = Ok, "Kernel "+ver+"."
	return []Result{res}
}

func (r *runner) checkCgroup() []Result {
	res := Result{ID: IDCgroup, Title: titleOf(IDCgroup)}
	fsys := r.env.fs()
	if _, err := fsys.Lstat("/sys/fs/cgroup/cgroup.controllers"); err == nil {
		res.State, res.Detail = Ok, "Control groups version 2."
		return []Result{res}
	}
	if st, err := fsys.Lstat("/sys/fs/cgroup/memory"); err == nil && st.IsDir() {
		res.State = Warn
		res.Detail = "Control groups version 1. Memory limits on apps and on the service work best on version 2."
		res.Fix = "Boot with systemd.unified_cgroup_hierarchy=1, or use a newer distribution."
		return []Result{res}
	}
	res.State, res.Detail = Unknown, "Could not tell which control group version is mounted."
	return []Result{res}
}

// memory reads /proc/meminfo once.
func (r *runner) memory() (Meminfo, bool) {
	if !r.meminfoOK {
		r.meminfoOK = true
		b, err := r.env.fs().ReadFile("/proc/meminfo", maxMeminfo)
		r.meminfoErr = err
		if err == nil {
			m := ParseMeminfo(b)
			r.meminfo = &m
		}
	}
	if r.meminfo == nil {
		return Meminfo{}, false
	}
	return *r.meminfo, true
}

// Memory thresholds (plan 0009 D11).
const (
	memRefuse  = 512 << 20
	memWarn    = 800 << 20 // a guess until step 1's V13 measures a real 1 GB plan
	swapMemMax = 1536 << 20
)

func (r *runner) checkMemory() []Result {
	res := Result{ID: IDMemory, Title: titleOf(IDMemory)}
	m, ok := r.memory()
	if !ok || !m.HasMemTotal {
		res.State, res.Detail = Unknown, "Could not read the memory size (/proc/meminfo)."
		return []Result{res}
	}
	avail := "The amount available now could not be read."
	if m.HasMemAvailable {
		avail = "About " + mib(m.MemAvailable) + " is available now."
	}
	total := mib(m.MemTotal) + " of memory. " + avail
	if r.env.Mode == ModeInstall && r.env.Beside && m.HasMemAvailable && m.MemAvailable < besideMinAvailable {
		res.State = Refuse
		res.Detail = total + " Installing beside another panel needs " + mib(besideMinAvailable) + " available now."
		res.Fix = "Free some memory, or move to a server with more."
		return []Result{res}
	}
	switch {
	case m.MemTotal < memRefuse:
		res.State = Refuse
		res.Detail = total + " ServerDock needs at least 512 MiB."
		res.Fix = "Use a server with more memory (1 GB or more)."
	case m.MemTotal < memWarn:
		res.State = Warn
		res.Detail = total + " That is tight: ServerDock and your apps may run out of memory. 1 GB or more is recommended."
		res.Fix = "Use a server with more memory, or keep the number of apps small."
	default:
		res.State, res.Detail = Ok, total
	}
	return []Result{res}
}

func (r *runner) checkSwap() []Result {
	res := Result{ID: IDSwap, Title: titleOf(IDSwap)}
	m, ok := r.memory()
	if !ok || !m.HasMemTotal || !m.HasSwapTotal {
		res.State, res.Detail = Unknown, "Could not read the swap size (/proc/meminfo)."
		return []Result{res}
	}
	switch {
	case m.SwapTotal == 0 && m.MemTotal < swapMemMax:
		res.State = Warn
		res.Detail = "There is no swap and the server has under 1.5 GiB of memory, so one busy moment can end in the system killing processes."
		res.Fix = "Add a swap file (for example 1 GiB) if you can."
	case m.SwapTotal == 0:
		res.State, res.Detail = Ok, "No swap, and the server has 1.5 GiB of memory or more."
	default:
		res.State, res.Detail = Ok, mib(m.SwapTotal)+" of swap."
	}
	return []Result{res}
}

// checkDisks checks the file system that holds DATA and Docker's data root. Two paths
// on one file system (the same st_dev) are reported once, as one line.
func (r *runner) checkDisks() []Result {
	data := r.env.Data
	if data == "" {
		data = "/var/lib/serverdock"
	}
	dRes := Result{ID: IDDiskData, Title: titleOf(IDDiskData)}
	kRes := Result{ID: IDDiskDocker, Title: titleOf(IDDiskDocker)}

	// DATA may not exist yet (a fresh install): ask the nearest directory that does.
	probe := data
	var free, dev uint64
	var err error
	for {
		free, dev, err = r.env.fs().FreeSpace(probe)
		if err == nil || probe == "/" || probe == "." {
			break
		}
		probe = path.Dir(probe)
	}
	dataKnown := err == nil
	if !dataKnown {
		dRes.State, dRes.Detail = Unknown, "Could not read the free space for "+clean(data, 120)+"."
	}

	var root string
	var kFree, kDev uint64
	kKnown := false
	if f, ferr := r.docker(); ferr == nil && f.DataRoot != "" {
		root = f.DataRoot
		var kerr error
		kFree, kDev, kerr = r.env.fs().FreeSpace(root)
		kKnown = kerr == nil
	}
	switch {
	case root == "":
		kRes.State, kRes.Detail = Unknown, "Docker's data root is not known (Docker did not answer), so its free space was not checked."
	case !kKnown:
		kRes.State = Unknown
		kRes.Detail = "Could not read the free space of Docker's data root " + clean(root, 120) + ". This needs root."
	}

	switch {
	case dataKnown && kKnown && dev == kDev:
		// One file system: one line. Docker's warning level is the higher one. A skipped
		// id never hides the other's threshold: with disk-data skipped the line is
		// Docker's, with disk-docker skipped it is DATA's, and the skipped one is listed.
		line := Result{ID: IDDiskData, Title: "Free disk space for ServerDock's and Docker's data (one file system)",
			Detail: gib(free) + " free where " + clean(data, 120) + " and Docker's data root " + clean(root, 120) + " both are."}
		switch {
		case r.skip[IDDiskData] && !r.skip[IDDiskDocker]:
			line.ID, line.Title, line.State = IDDiskDocker, titleOf(IDDiskDocker), DockerRootDiskState(free)
			line.Detail += " (Free space for ServerDock's data was skipped on request; Docker's own threshold still applies.)"
			line.Fix = diskFix(line.State)
			return []Result{skipped(IDDiskData), line}
		case r.skip[IDDiskDocker] && !r.skip[IDDiskData]:
			line.State = DataDiskState(free)
			line.Fix = diskFix(line.State)
			return []Result{line, skipped(IDDiskDocker)}
		}
		st := DataDiskState(free)
		if st == Ok {
			st = DockerRootDiskState(free)
		}
		line.State = st
		line.Fix = diskFix(st)
		return []Result{line}
	}
	if dataKnown {
		dRes.State = DataDiskState(free)
		dRes.Detail = gib(free) + " free for " + clean(data, 120) + "."
		dRes.Fix = diskFix(dRes.State)
	}
	if kKnown {
		kRes.State = DockerRootDiskState(kFree)
		kRes.Detail = gib(kFree) + " free for Docker's data root " + clean(root, 120) + "."
		kRes.Fix = diskFix(kRes.State)
	}
	return []Result{dRes, kRes}
}

func diskFix(s State) string {
	if s == Ok {
		return ""
	}
	return "Free some disk space (remove unused images with " + DiskCommand + ", old logs and backups), or use a bigger disk."
}

// DiskAdvice and DiskCommand are diskFix in two parts, for the API: the panel leads with its
// own cleanup button, so the advice it shows names no command. The CLI prints diskFix.
const (
	DiskAdvice  = "Free some disk space (unused images, old logs and backups), or use a bigger disk."
	DiskCommand = "docker image prune"
)

func (r *runner) checkFirewall() []Result {
	res := Result{ID: IDFirewall, Title: titleOf(IDFirewall)}
	if r.env.Run == nil {
		res.State, res.Detail = Unknown, "Could not look at the firewall."
		return []Result{res}
	}
	out, err := r.env.Run.Run(r.ctx, "ufw", "status")
	if err != nil && len(out) == 0 {
		if isNotFound(err) {
			res.State, res.Detail = Ok, "ufw is not installed; ServerDock does not look at other firewalls."
			return []Result{res}
		}
		res.State, res.Detail = Unknown, "Could not read the ufw firewall's status (it needs root)."
		return []Result{res}
	}
	active, p80, p443, profile := parseUFW(string(out))
	if active && r.guest() {
		return []Result{guestFirewall(res, string(out))}
	}
	switch {
	case !active:
		res.State, res.Detail = Ok, "ufw is installed but not active."
	case p80 && p443:
		res.State, res.Detail = Ok, "ufw is active and allows ports 80 and 443."
	case profile:
		res.State = Unknown
		res.Detail = "ufw is active and has rules named by application profile, which ServerDock cannot read, so it is not known whether ports 80 and 443 are open."
	default:
		res.State = Warn
		res.Detail = "ufw is active and does not allow both ports 80 and 443. Port 80 is needed for Let's Encrypt and 443 for the panel."
		res.Fix = "Run: ufw allow 80/tcp and ufw allow 443/tcp (or keep 443 closed and use an SSH tunnel to the panel)."
	}
	return []Result{res}
}

func isNotFound(err error) bool {
	for e := err; e != nil; {
		if e == ErrNotFound {
			return true
		}
		u, ok := e.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		e = u.Unwrap()
	}
	return false
}

// parseUFW reads `ufw status`: whether it is active, whether ports 80 and 443 are
// allowed in, and whether a rule is named by application profile.
func parseUFW(s string) (active, p80, p443, profile bool) {
	return readUFW(s, nil)
}

// ufwAllows says whether an incoming rule names the TCP port by its number.
func ufwAllows(s string, port int) (allowed bool) {
	readUFW(s, func(part string) { allowed = allowed || inPortSpec(part, port) })
	return allowed
}

// readUFW is parseUFW, with extra called for every port entry of an incoming TCP rule.
func readUFW(s string, extra func(part string)) (active, p80, p443, profile bool) {
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "Status:"); ok {
			active = strings.TrimSpace(v) == "active"
			continue
		}
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		// To  Action  From: "80/tcp ALLOW Anywhere", "Nginx Full ALLOW Anywhere", "443 (v6) ALLOW Anywhere (v6)"
		ai := -1
		for i, w := range f {
			if w == "ALLOW" || w == "ALLOW-FWD" {
				ai = i
				break
			}
		}
		if ai < 1 {
			continue
		}
		if len(f) > ai+1 && f[ai+1] == "OUT" {
			continue
		}
		to := strings.Join(f[:ai], " ")
		to = strings.TrimSpace(strings.ReplaceAll(to, "(v6)", ""))
		if to == "" {
			continue
		}
		if to[0] < '0' || to[0] > '9' {
			profile = true
			continue
		}
		spec, proto, _ := strings.Cut(to, "/")
		if proto != "" && proto != "tcp" && proto != "any" {
			continue
		}
		for _, part := range strings.Split(spec, ",") {
			if extra != nil {
				extra(part)
			}
			if inPortSpec(part, 80) {
				p80 = true
			}
			if inPortSpec(part, 443) {
				p443 = true
			}
		}
	}
	return
}

func inPortSpec(part string, port int) bool {
	lo, hi, isRange := strings.Cut(part, ":")
	var a, b int
	if _, err := fmt.Sscanf(lo, "%d", &a); err != nil {
		return false
	}
	if !isRange {
		return a == port
	}
	if _, err := fmt.Sscanf(hi, "%d", &b); err != nil {
		return false
	}
	return a <= port && port <= b
}

func (r *runner) checkClock() []Result { return []Result{ClockResult(r.env.fs())} }

func (r *runner) checkRoute() []Result {
	res := Result{ID: IDRoute, Title: titleOf(IDRoute)}
	b, err := r.env.fs().ReadFile("/proc/net/route", maxProcNet)
	if err != nil {
		res.State, res.Detail = Unknown, "Could not read the IPv4 routes (/proc/net/route)."
		return []Result{res}
	}
	if hasDefaultRoute(b) {
		res.State, res.Detail = Ok, "There is an IPv4 default route."
		return []Result{res}
	}
	res.State = Warn
	res.Detail = "There is no IPv4 default route. GitHub and many image registries are reachable over IPv4 only."
	res.Fix = "Add IPv4 connectivity, or install from a mirror with --base-url."
	return []Result{res}
}
