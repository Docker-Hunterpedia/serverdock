package main

import (
	"context"
	"crypto/md5" //nolint:gosec // ucf's record of a package's file is an MD5 sum
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// Automatic security updates (plan 0049 D6): two files of our own, one for apt and one for
// its timer. A file that a person or a package wrote is never changed. What is in force is
// read back from apt, and when it is not what was asked, ours are removed again.

const (
	autoAptDir    = "/etc/apt/apt.conf.d"
	autoAptFile   = autoAptDir + "/52serverdock-auto-upgrades"
	autoTimerDir  = "/etc/systemd/system/apt-daily-upgrade.timer.d"
	autoTimerFile = autoTimerDir + "/zz-serverdock.conf"
	autoTimerUnit = "apt-daily-upgrade.timer"
	autoListUnit  = "apt-daily.timer"
	// autoStamp is when the timer last ran: systemd runs a persistent timer at once when a
	// time of its new schedule passed since then.
	autoStamp   = "/var/lib/systemd/timers/stamp-" + autoTimerUnit
	autoProgram = "/usr/bin/unattended-upgrade"
	autoPackage = "50unattended-upgrades"
	ucfHashes   = "/var/lib/ucf/hashfile"

	autoAptHeader   = "// Written by ServerDock (automatic updates); replaced when they are changed in the panel."
	autoTimerHeader = "# Written by ServerDock (automatic updates); replaced when they are changed in the panel."

	autoOffText = autoAptHeader + "\nAPT::Periodic::Unattended-Upgrade \"0\";\n"
)

// securityOrigins are the only sources that are upgraded from by themselves.
func securityOrigins(ubuntu bool) []string {
	if ubuntu {
		return []string{
			"origin=Ubuntu,archive=${distro_codename}-security",
			"origin=UbuntuESMApps,archive=${distro_codename}-apps-security",
			"origin=UbuntuESM,archive=${distro_codename}-infra-security",
		}
	}
	return []string{
		"origin=Debian,codename=${distro_codename},label=Debian-Security",
		"origin=Debian,codename=${distro_codename}-security,label=Debian-Security",
	}
}

func autoAptText(ubuntu, reboot bool) string {
	var b strings.Builder
	b.WriteString(autoAptHeader + `
APT::Periodic::Update-Package-Lists "1";
APT::Periodic::Unattended-Upgrade "1";
// apt adds lists together, so what other files name is cleared first.
#clear Unattended-Upgrade::Allowed-Origins;
#clear Unattended-Upgrade::Origins-Pattern;
Unattended-Upgrade::Origins-Pattern {
`)
	for _, o := range securityOrigins(ubuntu) {
		b.WriteString("\t\"" + o + "\";\n")
	}
	b.WriteString("};\nUnattended-Upgrade::Automatic-Reboot \"" + strconv.FormatBool(reboot) + "\";\nUnattended-Upgrade::Automatic-Reboot-Time \"now\";\n")
	return b.String()
}

func autoTimerText(day, hour string) string {
	when := "*-*-* " + hour + ":00:00"
	if day != hostjob.DayDaily {
		when = strings.ToUpper(day[:1]) + day[1:] + " " + when
	}
	return autoTimerHeader + "\n[Timer]\nOnCalendar=\nOnCalendar=" + when + "\nRandomizedDelaySec=0\nPersistent=true\n"
}

var timerLine = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?m)^OnCalendar=(?:(Mon|Tue|Wed|Thu|Fri|Sat|Sun) )?\*-\*-\* ([0-2][0-9]):00:00$`)
})

// autoOurs says whether the file is there and whether it starts with our header.
func (e *installEnv) autoOurs(abs, header string) (exists, ours bool) {
	k, _, _ := lstatKind(e.p(abs))
	if k == "" {
		return false, false
	}
	if k != "file" {
		return true, false
	}
	b, err := readCapped(e.p(abs), 16<<10)
	return true, err == nil && strings.HasPrefix(string(b), header+"\n")
}

var handSetting = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)APT::Periodic|\bPeriodic\s*\{|Unattended-Upgrade(::|\s*\{|\s+")`)
})

// autoByHand says somebody set, on the server, what ServerDock's files would set: another
// apt file that speaks of it, the package's own file changed, or an own schedule of the timer.
func (e *installEnv) autoByHand() bool {
	speaks := func(abs string) bool {
		b, err := readCapped(e.p(abs), 64<<10)
		if errors.Is(err, fs.ErrNotExist) {
			return false
		}
		if err != nil {
			return true // what cannot be read is not overridden without being asked
		}
		for l := range strings.Lines(string(b)) {
			if !strings.HasPrefix(strings.TrimSpace(l), "//") && handSetting().MatchString(l) {
				return true
			}
		}
		return false
	}
	if speaks("/etc/apt/apt.conf") {
		return true
	}
	// The files the packages ship; apt reads names without an extension, or .conf.
	packaged := []string{filepath.Base(autoAptFile), "10periodic", "20auto-upgrades", autoPackage}
	for _, n := range e.listNames(autoAptDir) {
		if ext := filepath.Ext(n); strings.HasPrefix(n, ".") || ext != "" && ext != ".conf" || slices.Contains(packaged, n) {
			continue
		}
		if speaks(autoAptDir + "/" + n) {
			return true
		}
	}
	if k, _, _ := lstatKind(e.p("/etc/systemd/system/" + autoTimerUnit)); k != "" {
		return true
	}
	for _, n := range e.listNames(autoTimerDir) {
		if strings.HasSuffix(n, ".conf") && n != filepath.Base(autoTimerFile) {
			return true
		}
	}
	// ucf keeps the sum of the package's own version of its file.
	file, err := readCapped(e.p(autoAptDir+"/"+autoPackage), 64<<10)
	hashes, herr := readCapped(e.p(ucfHashes), 1<<20)
	if err != nil || herr != nil {
		return false
	}
	sum := md5.Sum(file) //nolint:gosec // as ucf does
	for l := range strings.Lines(string(hashes)) {
		if f := strings.Fields(l); len(f) == 2 && f[1] == autoAptDir+"/"+autoPackage {
			return f[0] != hex.EncodeToString(sum[:])
		}
	}
	return false
}

// autoTouchStamp makes the timer count from now.
func (e *installEnv) autoTouchStamp() error {
	p := e.p(autoStamp)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|syscall.O_NOFOLLOW, 0o644)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	now := e.now()
	return os.Chtimes(p, now, now)
}

// autoLeft says one of our two files is there.
func (e *installEnv) autoLeft() bool {
	_, apt := e.autoOurs(autoAptFile, autoAptHeader)
	_, timer := e.autoOurs(autoTimerFile, autoTimerHeader)
	return apt || timer
}

// autoRemove removes our two files, where they are ours, and gives the timer its own
// schedule back.
func (e *installEnv) autoRemove(ctx context.Context, run func(context.Context, ...string) error) error {
	if _, ours := e.autoOurs(autoAptFile, autoAptHeader); ours {
		if err := removeIfExists(e.p(autoAptFile)); err != nil {
			return err
		}
	}
	if _, ours := e.autoOurs(autoTimerFile, autoTimerHeader); !ours {
		return nil
	}
	if err := e.autoTouchStamp(); err != nil {
		return err
	}
	if err := removeIfExists(e.p(autoTimerFile)); err != nil {
		return err
	}
	_ = os.Remove(e.p(autoTimerDir)) // only when nothing else is in it
	if err := run(ctx, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	return run(ctx, "systemctl", "try-restart", "--", autoTimerUnit)
}

func (h *hostJobEnv) aptConfig(ctx context.Context) (hostjob.AptConfig, error) {
	lines, err := h.lines(ctx, hostProgEnv, "apt-config", "dump")
	return hostjob.ParseAptConfig(lines), err
}

func (h *hostJobEnv) autoInstalled() bool {
	_, err := os.Lstat(h.Install.p(autoProgram))
	return err == nil
}

func (e *installEnv) ubuntuLike() bool {
	b, err := readCapped(e.p("/etc/os-release"), 64<<10)
	if err != nil {
		return false
	}
	o := checks.ParseOSRelease(b)
	return o.ID == "ubuntu" || slices.Contains(strings.Fields(o.IDLike), "ubuntu")
}

// securityOnly says the sources in force are exactly the ones ServerDock names.
func securityOnly(c hostjob.AptConfig, ubuntu bool) bool {
	got, want := slices.Clone(c.Origins), securityOrigins(ubuntu)
	slices.Sort(got)
	slices.Sort(want)
	return len(c.Allowed) == 0 && slices.Equal(got, want)
}

// writeAutoFile writes one of our files, readable by everyone whatever the umask.
func (e *installEnv) writeAutoFile(abs, text string) error {
	dir := e.p(filepath.Dir(abs))
	if err := os.Mkdir(dir, 0o755); err == nil {
		if err := os.Chmod(dir, 0o755); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrExist) {
		return err
	}
	return e.writeSystemFile(abs, []byte(text), 0o644)
}

// installAuto installs unattended-upgrades. The job runs with a umask that hides new files;
// a package's own scripts must not.
func (h *hostJobEnv) installAuto(ctx context.Context, out *hostjob.Output) bool {
	old := syscall.Umask(0o022)
	defer syscall.Umask(old)
	// Lists that could not be refreshed may still hold the package.
	_ = h.do(ctx, out, argvAptUpdate...)
	err := h.do(ctx, out, "apt-get", "-y", "-o", "DPkg::Lock::Timeout=300", "-o", "Dpkg::Options::=--force-confdef",
		"-o", "Dpkg::Options::=--force-confold", "install", "--", "unattended-upgrades")
	return err == nil && h.autoInstalled()
}

func runAutoUpdates(ctx context.Context, h *hostJobEnv, v map[string]string, step func(string), out *hostjob.Output) string {
	e := h.Install
	if !e.hostSupported() {
		return hostjob.ReasonUnsupported
	}
	for abs, header := range map[string]string{autoAptFile: autoAptHeader, autoTimerFile: autoTimerHeader} {
		if exists, ours := e.autoOurs(abs, header); exists && !ours {
			return hostjob.ReasonForeignFile
		}
	}
	if v["take_over"] != hostjob.Yes && e.autoByHand() {
		return hostjob.ReasonByHand
	}
	if v["state"] == hostjob.Off {
		step(hostjob.StepWorking)
		return h.autoOff(ctx, out)
	}
	step(hostjob.StepWorking)
	if !h.autoInstalled() && !h.installAuto(ctx, out) {
		if ctx.Err() != nil {
			return hostjob.ReasonStopped
		}
		return hostjob.ReasonInstall
	}
	ubuntu, reboot := e.ubuntuLike(), v["reboot"] == hostjob.Yes
	// The schedule first, the settings last: a job cut short in between has not turned
	// anything on that was not asked.
	err := e.autoTouchStamp()
	if err == nil {
		err = e.writeAutoFile(autoTimerFile, autoTimerText(v["day"], v["hour"]))
	}
	for _, argv := range [][]string{
		{"systemctl", "daemon-reload"},
		{"systemctl", "enable", "--", autoListUnit, autoTimerUnit},
		{"systemctl", "restart", "--", autoTimerUnit},
	} {
		if err == nil {
			err = h.do(ctx, out, argv...)
		}
	}
	if err == nil {
		err = e.writeAutoFile(autoAptFile, autoAptText(ubuntu, reboot))
	}
	var reason string
	if err == nil {
		var c hostjob.AptConfig
		if c, err = h.aptConfig(ctx); err == nil && (c.Lists != "1" || c.Unattended != "1" || !c.Updates() ||
			!securityOnly(c, ubuntu) || c.Reboot != strconv.FormatBool(reboot)) {
			reason = hostjob.ReasonNotAsAsked
		}
	}
	if err == nil && reason == "" {
		return ""
	}
	if reason == "" {
		reason = failedReason(ctx)
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupLimit)
	defer cancel()
	if rerr := e.autoRemove(cctx, h.runner(out)); rerr != nil {
		e.say("host-job: ServerDock's files of the automatic updates could not all be removed: %v", rerr)
	}
	return reason
}

// autoOff removes our files. Where the server would upgrade by itself without them, one
// file of ours stays that says no: "off" means off.
func (h *hostJobEnv) autoOff(ctx context.Context, out *hostjob.Output) string {
	e := h.Install
	if err := e.autoRemove(ctx, h.runner(out)); err != nil {
		return failedReason(ctx)
	}
	if !h.autoInstalled() {
		return ""
	}
	c, err := h.aptConfig(ctx)
	if err != nil {
		return failedReason(ctx)
	}
	if !c.Updates() {
		return ""
	}
	if err := e.writeAutoFile(autoAptFile, autoOffText); err != nil {
		return hostjob.ReasonCommand
	}
	if c, err = h.aptConfig(ctx); err == nil && !c.Updates() {
		return ""
	}
	_ = removeIfExists(e.p(autoAptFile))
	if err != nil {
		return failedReason(ctx)
	}
	return hostjob.ReasonNotAsAsked
}

// autoSettings is what updates by itself, as the pages show it.
func (h *hostJobEnv) autoSettings(ctx context.Context) (hostjob.AutoState, error) {
	e := h.Install
	s := hostjob.AutoState{Installed: h.autoInstalled(), ByHand: e.autoByHand(), Ours: e.autoLeft(), Origins: []string{}}
	c, err := h.aptConfig(ctx)
	if err != nil {
		return s, err
	}
	_, werr := os.Lstat(e.p("/etc/systemd/system/timers.target.wants/" + autoTimerUnit))
	s.On = s.Installed && c.Updates() && werr == nil
	s.SecurityOnly = securityOnly(c, e.ubuntuLike())
	s.Origins = append(append(s.Origins, c.Allowed...), c.Origins...)
	s.Reboot = c.Reboot == "true"
	if _, ours := e.autoOurs(autoTimerFile, autoTimerHeader); ours {
		if b, err := readCapped(e.p(autoTimerFile), 4<<10); err == nil {
			if m := timerLine().FindStringSubmatch(string(b)); m != nil {
				s.Day, s.Hour = strings.ToLower(m[1]), m[2]
				if s.Day == "" {
					s.Day = hostjob.DayDaily
				}
			}
		}
	}
	_, derr := os.Lstat(e.p("/var/lib/dpkg/info/docker.io.list"))
	s.DockerDistro = derr == nil
	return s, nil
}
