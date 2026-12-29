package checks

import (
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Restart needed (plan 0023 D1). Files only, through FS: nothing is run and nothing is
// written. The service reads these as the unprivileged user under ProtectProc=invisible,
// ProtectKernelModules and ProtectSystem=strict, so no /proc/<pid> path and no /lib/modules.

// Paths the restart-needed check reads.
const (
	RebootFlagPath   = "/run/reboot-required"
	RebootPkgsPath   = "/run/reboot-required.pkgs"
	KernelOSRelease  = "/proc/sys/kernel/osrelease"
	BootDir          = "/boot"
	UptimePath       = "/proc/uptime"
	maxRebootPkgs    = 16 << 10
	maxOSReleaseRead = 4 << 10
	maxKernelRel     = 256
	keepRebootPkgs   = 50
)

// Reboot is the answer of RebootRequired.
type Reboot struct {
	State    Tri      // TriOn: a restart is requested; TriOff: none; TriUnknown
	Reason   string   // why unknown: a fixed text, never a path the admin wrote
	Packages []string // cleaned, de-duplicated, in file order, at most 50 kept
	More     int      // valid names beyond the 50 kept
	ListRead bool     // the .pkgs file was read
	Running  string   // the running kernel release ("" when not read)
	Newer    string   // the newest installed kernel release, set only when newer than Running
	Flag     bool     // the restart flag exists
	Ubuntu   bool     // the system is Ubuntu or says it is like Ubuntu
	// KernelRead is true when the kernel comparison could be made (either answer).
	KernelRead bool
	// Replaced: the running kernel's own file in /boot was changed after the server booted
	// (an in-place update, as Debian does for an upgrade of the same version string).
	Replaced bool
}

var rebootPatterns = sync.OnceValue(func() [2]*regexp.Regexp {
	return [2]*regexp.Regexp{
		regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]{0,99}$`),
		regexp.MustCompile(`^[0-9][A-Za-z0-9.+~_-]{0,99}$`),
	}
})

const (
	reasonContainer = "Not checked on this system: ServerDock runs in a container, so it cannot see the host's restart flag."
	reasonDistro    = "Not checked on this system: ServerDock reads the restart signals of Ubuntu and Debian."
	reasonUnread    = "Not checked on this system: neither the restart flag nor the installed kernels could be read."
)

func hasWord(s, w string) bool {
	for _, f := range strings.Fields(s) {
		if f == w {
			return true
		}
	}
	return false
}

// RebootRequired answers whether the host needs a restart to finish installed updates.
// The restart flag is a "yes" signal only (its absence is a "no" on Ubuntu alone); the
// second signal compares the running kernel with the newest installed /boot/vmlinuz-*.
func RebootRequired(fsys FS, inContainer bool) Reboot {
	return RebootRequiredAt(fsys, inContainer, time.Now())
}

// RebootRequiredAt is RebootRequired with the caller's clock (the boot time is now minus the uptime).
func RebootRequiredAt(fsys FS, inContainer bool, now time.Time) Reboot {
	if inContainer {
		return Reboot{State: TriUnknown, Reason: reasonContainer}
	}
	b, err := fsys.ReadFile(osReleasePath, maxOSReleaseRead)
	if err != nil {
		return Reboot{State: TriUnknown, Reason: reasonDistro}
	}
	o := ParseOSRelease(b)
	ubuntu := o.ID == "ubuntu" || hasWord(o.IDLike, "ubuntu")
	debian := ubuntu || o.ID == "debian" || hasWord(o.IDLike, "debian")
	if !debian {
		return Reboot{State: TriUnknown, Reason: reasonDistro}
	}
	r := Reboot{Ubuntu: ubuntu}

	// Signal A: the flag.
	flagNo := false
	_, ferr := fsys.Lstat(RebootFlagPath)
	switch {
	case ferr == nil:
		r.Flag = true
		r.readList(fsys)
	case isNotExist(ferr):
		flagNo = ubuntu
	}

	// Signal B: the kernel.
	r.kernel(fsys, now)

	switch {
	case r.Flag || r.Newer != "" || r.Replaced:
		r.State = TriOn
	case r.KernelRead || flagNo:
		r.State = TriOff
	default:
		r.State, r.Reason = TriUnknown, reasonUnread
	}
	return r
}

func (r *Reboot) readList(fsys FS) {
	b, err := fsys.ReadFile(RebootPkgsPath, maxRebootPkgs)
	if err != nil {
		return
	}
	r.ListRead = true
	re := rebootPatterns()[0]
	seen := map[string]bool{}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.Trim(line, " \t\r")
		if !re.MatchString(line) || seen[line] {
			continue
		}
		seen[line] = true
		if len(r.Packages) < keepRebootPkgs {
			r.Packages = append(r.Packages, line)
		} else {
			r.More++
		}
	}
}

func (r *Reboot) kernel(fsys FS, now time.Time) {
	re := rebootPatterns()[1]
	b, err := fsys.ReadFile(KernelOSRelease, maxKernelRel)
	if err != nil {
		return
	}
	run := strings.TrimSpace(string(b))
	if !re.MatchString(run) {
		return
	}
	names, err := readDirPrefix(fsys, BootDir, "vmlinuz-") // only the kernel names are kept
	if err != nil {
		return
	}
	runVer, runFlavour := splitKernel(run)
	newest, newestVer := "", ""
	for _, n := range names {
		rel, ok := strings.CutPrefix(n, "vmlinuz-")
		if !ok || !re.MatchString(rel) {
			continue
		}
		ver, fl := splitKernel(rel)
		if runFlavour != "" && fl != runFlavour {
			continue
		}
		if newest == "" || debVersionCompare(ver, newestVer) > 0 {
			newest, newestVer = rel, ver
		}
	}
	if newest == "" {
		return
	}
	r.Running, r.KernelRead = run, true
	if debVersionCompare(newestVer, runVer) > 0 {
		r.Newer = newest
	}
	// An in-place update replaces the running kernel's file under the same name: its change
	// time is then later than the boot. Only names and times are read, never the contents.
	if fi, err := fsys.Lstat(BootDir + "/vmlinuz-" + run); err == nil && fi.IsRegular() && fi.CtimeNS > 0 {
		if up, ok := uptime(fsys); ok && fi.CtimeNS > now.Add(-up).UnixNano()+int64(bootSlack) {
			r.Replaced = true
		}
	}
}

// bootSlack keeps a file written during the boot itself from counting as replaced.
const bootSlack = 30 * time.Second

// uptime reads /proc/uptime (the first number, seconds).
func uptime(fsys FS) (time.Duration, bool) {
	b, err := fsys.ReadFile(UptimePath, 64)
	if err != nil {
		return 0, false
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil || v < 0 || v > 1e9 {
		return 0, false
	}
	return time.Duration(v * float64(time.Second)), true
}

// Uptime is uptime for the restart watch.
func Uptime(fsys FS) (time.Duration, bool) { return uptime(fsys) }

// splitKernel splits "6.8.0-51-generic" into "6.8.0-51" and "generic": the flavour starts
// at the first dash-separated part (after the first) that contains a letter.
func splitKernel(rel string) (version, flavour string) {
	parts := strings.Split(rel, "-")
	for i := 1; i < len(parts); i++ {
		if strings.ContainsAny(parts[i], "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ") {
			return strings.Join(parts[:i], "-"), strings.Join(parts[i:], "-")
		}
	}
	return rel, ""
}

// debVersionCompare compares two versions with the dpkg algorithm: alternating non-digit
// and digit runs, digits as numbers, "~" before everything (even the end). It returns
// -1, 0 or 1.
func debVersionCompare(a, b string) int {
	for a != "" || b != "" {
		var na, nb string
		na, a = cutWhile(a, func(c byte) bool { return c < '0' || c > '9' })
		nb, b = cutWhile(b, func(c byte) bool { return c < '0' || c > '9' })
		if c := compareNonDigit(na, nb); c != 0 {
			return c
		}
		da, ra := cutWhile(a, func(c byte) bool { return c >= '0' && c <= '9' })
		db, rb := cutWhile(b, func(c byte) bool { return c >= '0' && c <= '9' })
		a, b = ra, rb
		da, db = strings.TrimLeft(da, "0"), strings.TrimLeft(db, "0")
		if len(da) != len(db) {
			if len(da) < len(db) {
				return -1
			}
			return 1
		}
		if da != db {
			if da < db {
				return -1
			}
			return 1
		}
	}
	return 0
}

func cutWhile(s string, f func(byte) bool) (head, rest string) {
	i := 0
	for i < len(s) && f(s[i]) {
		i++
	}
	return s[:i], s[i:]
}

func debOrder(c byte, end bool) int {
	switch {
	case end:
		return 0
	case c == '~':
		return -1
	case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
		return int(c)
	default:
		return int(c) + 256
	}
}

func compareNonDigit(a, b string) int {
	for i := 0; i < len(a) || i < len(b); i++ {
		var ca, cb byte
		if i < len(a) {
			ca = a[i]
		}
		if i < len(b) {
			cb = b[i]
		}
		oa, ob := debOrder(ca, i >= len(a)), debOrder(cb, i >= len(b))
		if oa != ob {
			if oa < ob {
				return -1
			}
			return 1
		}
	}
	return 0
}

// readDirPrefix keeps only the names with the prefix, where the file system can do that. The
// caller still looks at the names.
func readDirPrefix(fsys FS, dir, prefix string) ([]string, error) {
	if p, ok := fsys.(interface {
		ReadDirPrefix(name, prefix string) ([]string, error)
	}); ok {
		return p.ReadDirPrefix(dir, prefix)
	}
	return fsys.ReadDir(dir)
}
