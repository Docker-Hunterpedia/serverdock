package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// unit makes systemctl show answer for name.
func (r *jobRig) unit(name, active, fileState string, extra ...string) {
	r.prog.out["systemctl show --no-pager --property="+hostjob.ShowProperties+" -- "+name] = append([]string{
		"Id=" + name, "Names=" + name, "LoadState=loaded", "ActiveState=" + active, "UnitFileState=" + fileState,
		"FragmentPath=/lib/systemd/system/" + name}, extra...)
}

func (r *jobRig) write(abs, text string) {
	r.t.Helper()
	p := r.p(abs)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *jobRig) has(abs string) bool {
	_, err := os.Lstat(r.p(abs))
	return err == nil
}

func (r *jobRig) read(abs string) string {
	b, _ := os.ReadFile(r.p(abs))
	return string(b)
}

var jobSeq int

// job runs one job with a new request id and returns "" when it succeeded, else its reason.
func (r *jobRig) job(name string, values map[string]string) string {
	r.t.Helper()
	jobSeq++
	id := strings.Repeat("a", 24) + fmt.Sprintf("%08d", jobSeq)
	b, err := json.Marshal(hostjob.Request{ID: id, Job: name, Values: hostjob.Values(values)})
	if err != nil {
		r.t.Fatal(err)
	}
	r.prog.calls = nil
	_, res, err := r.run(string(b))
	if err != nil {
		r.t.Fatalf("%s: %v\n%s", name, err, r.out.String())
	}
	if res.State == hostjob.StateSucceeded {
		return ""
	}
	return res.Reason
}

func (r *jobRig) ran(prefix string) bool {
	return slices.ContainsFunc(r.prog.joined(), func(c string) bool { return strings.HasPrefix(c, prefix) })
}

func TestUnitJobs(t *testing.T) {
	r := newJobRig(t)
	stop := func(unit string) string { return r.job(hostjob.JobUnitStop, map[string]string{"unit": unit}) }
	r.unit("nginx.service", "active", "enabled")
	if got := stop("nginx.service"); got != "" || !r.ran("systemctl stop -- nginx.service") || r.ran("systemctl reset-failed") {
		t.Errorf("%q %v", got, r.prog.joined())
	}
	// Still active afterwards: not a success.
	r.prog.out["systemctl is-active -- nginx.service"] = []string{"active"}
	if got := stop("nginx.service"); got != hostjob.ReasonCommand {
		t.Errorf("still active: %q", got)
	}
	// Started and dead again a moment later.
	paused := 0
	r.env.Pause = func(_ context.Context, d time.Duration) {
		paused++
		if d != settle {
			t.Errorf("waited %v", d)
		}
	}
	for _, c := range []struct {
		active, sub, want string
	}{
		{"failed", "failed", hostjob.ReasonCrashed},
		{"activating", "auto-restart", hostjob.ReasonCrashed},
		{"inactive", "dead", ""}, // a oneshot that ended well
		{"active", "running", ""},
	} {
		r.unit("nginx.service", "active", "enabled")
		r.env.Pause = func(context.Context, time.Duration) {
			paused++
			r.unit("nginx.service", c.active, "enabled", "SubState="+c.sub)
		}
		for _, job := range []string{hostjob.JobUnitStart, hostjob.JobUnitRestart} {
			r.unit("nginx.service", "active", "enabled")
			if got := r.job(job, map[string]string{"unit": "nginx.service"}); got != c.want {
				t.Errorf("%s then %s/%s: %q", job, c.active, c.sub, got)
			}
		}
	}
	if paused == 0 {
		t.Error("no wait")
	}
	// Nothing is done for what root's own look says no to.
	r.unit("x.service", "inactive", "disabled")
	r.unit("alias.service", "active", "enabled", "Names=alias.service nftables.service")
	r.unit("other.service", "active", "enabled", "Names=other.service sshd.service")
	r.prog.out["systemctl show --no-pager --property="+hostjob.ShowProperties+" -- gone.service"] = []string{"Id=gone.service", "LoadState=not-found"}
	for unit, want := range map[string]string{
		"x.service": hostjob.ReasonNotStartable, "alias.service": hostjob.ReasonProtected, "gone.service": hostjob.ReasonNoUnit,
		"other.service": hostjob.ReasonNeedsCode,
	} {
		if got := r.job(hostjob.JobUnitRestart, map[string]string{"unit": unit}); got != want || r.ran("systemctl restart") {
			t.Errorf("%s: %q %v", unit, got, r.prog.joined())
		}
	}
}

func TestUnitJobSSHIsTestedFirst(t *testing.T) {
	r := newJobRig(t)
	r.unit("ssh.service", "inactive", "enabled")
	restart := func() string {
		return r.job(hostjob.JobUnitRestart, map[string]string{"unit": "ssh.service", "allow": hostjob.AllowImportant})
	}
	r.prog.exit["sshd -t"] = 255
	if got := restart(); got != hostjob.ReasonSSHConfig || r.ran("systemctl restart") {
		t.Errorf("%q %v", got, r.prog.joined())
	}
	if st, err := os.Stat(r.p("/run/sshd")); err != nil || st.Mode().Perm() != 0o755 {
		t.Errorf("/run/sshd for the test: %v", err)
	}
	r.prog.exit["sshd -t"] = 0
	if got := restart(); got != "" || !r.ran("systemctl restart -- ssh.service") {
		t.Errorf("%q %v", got, r.prog.joined())
	}
}

func TestUnitJobAptWhileDpkgIsLocked(t *testing.T) {
	r := newJobRig(t)
	r.unit("unattended-upgrades.service", "active", "enabled")
	r.write(dpkgLock, "")
	v := map[string]string{"unit": "unattended-upgrades.service", "allow": hostjob.AllowImportant}
	holder := execFlock(t, r.p(dpkgLock))
	for _, job := range []string{hostjob.JobUnitStop, hostjob.JobUnitRestart} {
		if got := r.job(job, v); got != hostjob.ReasonPackages || r.ran("systemctl stop") || r.ran("systemctl restart") {
			t.Errorf("%s: %q %v", job, got, r.prog.joined())
		}
	}
	_ = holder.Process.Kill()
	_ = holder.Wait()
	if got := r.job(hostjob.JobUnitStop, v); got != "" {
		t.Errorf("%q", got)
	}
}

func TestTimeZoneJob(t *testing.T) {
	r := newJobRig(t)
	r.prog.out["timedatectl list-timezones"] = []string{"Europe/Berlin", "Europe/Paris"}
	now := "Europe/Berlin"
	r.prog.during = func(argv []string) {
		if argv[1] == "set-timezone" {
			now = argv[3]
		}
		r.prog.out["timedatectl show --property=Timezone --value"] = []string{now}
	}
	set := func(z string) string { return r.job(hostjob.JobTimeZone, map[string]string{"zone": z}) }
	if got := set("Europe/Paris"); got != "" || !r.ran("timedatectl set-timezone -- Europe/Paris") {
		t.Errorf("%q %v", got, r.prog.joined())
	}
	if got := set("UTC"); got != "" {
		t.Errorf("UTC: %q", got)
	}
	if got := set("Mars/Olympus"); got != hostjob.ReasonZone || r.ran("timedatectl set-timezone") {
		t.Errorf("%q", got)
	}
	// The command says nothing but the zone stays: not a success.
	r.prog.during = func([]string) {
		r.prog.out["timedatectl show --property=Timezone --value"] = []string{"UTC"}
	}
	if got := set("Europe/Paris"); got != hostjob.ReasonCommand {
		t.Errorf("unchanged: %q", got)
	}
}

// Cleaning is the way out of a full disk: it runs without its record, every other job not.
func TestDiskCleanWithoutRecord(t *testing.T) {
	r := newJobRig(t)
	r.write(checks.HostJobsDir, "a file where the record's directory belongs")
	if got := r.job(hostjob.JobDiskClean, map[string]string{"what": hostjob.CleanLogs}); got != "" || !r.ran("journalctl --vacuum-time=14d") {
		t.Errorf("%q %v", got, r.prog.joined())
	}
	if got := r.job(hostjob.JobDiskClean, map[string]string{"what": hostjob.CleanPackages}); got != "" || !r.ran("apt-get -o DPkg::Lock::Timeout=300 clean") {
		t.Errorf("%q %v", got, r.prog.joined())
	}
	if got := r.job(hostjob.JobSwapRemove, nil); got != hostjob.ReasonNoRecord {
		t.Errorf("another job: %q", got)
	}
}

const mib = 1 << 20

func swapsText(lines ...string) string {
	return "Filename\tType\tSize\tUsed\tPriority\n" + strings.Join(lines, "\n") + "\n"
}

// swapRig is a server with no swap, an ext4 disk with much room and swap files of MiB.
func swapRig(t *testing.T) *jobRig {
	r := newJobRig(t)
	r.env.GiB = mib
	r.env.Statfs = func(string) (int64, uint64, error) { return magicExt, 100 * mib, nil }
	r.write(procSwaps, swapsText())
	r.write(procMemInfo, "MemTotal: 2000000 kB\nMemAvailable: 1000000 kB\n")
	r.prog.during = func(argv []string) {
		switch strings.Join(argv, " ") {
		case "systemctl enable --now -- " + swapUnit:
			r.write(procSwaps, swapsText(swapFile+" file 1024 0 -2"))
		case "systemctl stop -- " + swapUnit, "swapoff -- " + swapFile:
			r.write(procSwaps, swapsText())
		}
	}
	return r
}

func (r *jobRig) swapMake(size string) string {
	return r.job(hostjob.JobSwapMake, map[string]string{"size": size})
}

func (r *jobRig) noSwapLeft() bool { return !r.has(swapFile) && !r.has(swapUnitPath) }

func TestSwapJobs(t *testing.T) {
	r := swapRig(t)
	if got := r.swapMake("2"); got != "" {
		t.Fatalf("%q\n%s", got, r.out.String())
	}
	st, err := os.Stat(r.p(swapFile))
	if err != nil || st.Size() != 2*mib || st.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", st, err)
	}
	if r.read(swapUnitPath) != swapUnitText || !r.ran("mkswap -- "+swapFile) {
		t.Errorf("%q %v", r.read(swapUnitPath), r.prog.joined())
	}
	// Twice: done already; another size: remove it first.
	if got := r.swapMake("2"); got != "" || r.ran("mkswap") {
		t.Errorf("again: %q %v", got, r.prog.joined())
	}
	if got := r.swapMake("4"); got != hostjob.ReasonSwapOurs {
		t.Errorf("another size: %q", got)
	}
	// What is in it does not fit in memory: it stays, on.
	r.write(procSwaps, swapsText(swapFile+" file 2048 900000 -2"))
	if got := r.job(hostjob.JobSwapRemove, nil); got != hostjob.ReasonSwapMemory || r.noSwapLeft() || r.ran("systemctl disable") {
		t.Errorf("no memory: %q %v", got, r.prog.joined())
	}
	// It cannot be turned off: the file stays.
	r.write(procSwaps, swapsText(swapFile+" file 2048 10 -2"))
	during := r.prog.during
	r.prog.during = nil
	if got := r.job(hostjob.JobSwapRemove, nil); got != hostjob.ReasonCommand || !r.has(swapFile) || !r.has(swapUnitPath) {
		t.Errorf("still on: %q", got)
	}
	// Stopped first, then swapoff; and still enabled, so it comes back after a restart.
	want := []string{"systemctl stop -- " + swapUnit, "swapoff -- " + swapFile}
	if got := r.prog.joined(); !slices.Equal(got, want) {
		t.Errorf("after a failure: %v", got)
	}
	r.prog.during = during
	if got := r.job(hostjob.JobSwapRemove, nil); got != "" || !r.noSwapLeft() {
		t.Fatalf("remove: %q %v", got, r.prog.joined())
	}
	if got := r.prog.joined(); !slices.Equal(got, []string{"systemctl stop -- " + swapUnit, "systemctl disable -- " + swapUnit, "systemctl daemon-reload"}) {
		t.Errorf("remove: %v", got)
	}
	for range 1 {
		if got := r.job(hostjob.JobSwapRemove, nil); got != "" || !r.noSwapLeft() {
			t.Errorf("remove: %q %v", got, r.prog.joined())
		}
	}
}

func TestSwapRefusalsAndFailures(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(r *jobRig)
		want string
	}{
		"other swap": {func(r *jobRig) { r.write(procSwaps, swapsText("/swapfile file 1024 0 -2")) }, hostjob.ReasonSwapExists},
		"another file system": {func(r *jobRig) {
			r.env.Statfs = func(string) (int64, uint64, error) { return 0x9123683E, 100 * mib, nil }
		}, hostjob.ReasonSwapFS},
		"2 must stay free": {func(r *jobRig) {
			r.env.Statfs = func(string) (int64, uint64, error) { return magicXFS, 3*mib - 1, nil }
		}, hostjob.ReasonSwapSpace},
		"a unit of somebody else": {func(r *jobRig) { r.write(swapUnitPath, "[Swap]\n") }, hostjob.ReasonForeignFile},
		"mkswap fails":            {func(r *jobRig) { r.prog.exit["mkswap -- "+swapFile] = 1 }, hostjob.ReasonCommand},
		"enable fails":            {func(r *jobRig) { r.prog.exit["systemctl enable --now -- "+swapUnit] = 1 }, hostjob.ReasonCommand},
		"not on afterwards":       {func(r *jobRig) { r.prog.during = nil }, hostjob.ReasonCommand},
	} {
		r := swapRig(t)
		c.set(r)
		if got := r.swapMake("1"); got != c.want {
			t.Errorf("%s: %q\n%s", name, got, r.out.String())
		}
		if name != "a unit of somebody else" && !r.noSwapLeft() {
			t.Errorf("%s: something was left", name)
		}
	}
	// What a killed job left is cleared by the next one.
	r := swapRig(t)
	r.write(swapFile, "half")
	if got := r.swapMake("1"); got != "" {
		t.Errorf("after a kill: %q", got)
	}
}

const ubuntuDump = `APT::Periodic::Enable "1";
APT::Periodic::Update-Package-Lists "1";
APT::Periodic::Unattended-Upgrade "1";
Unattended-Upgrade::Allowed-Origins "";
Unattended-Upgrade::Origins-Pattern "";
Unattended-Upgrade::Origins-Pattern:: "origin=Ubuntu,archive=${distro_codename}-security";
Unattended-Upgrade::Origins-Pattern:: "origin=UbuntuESMApps,archive=${distro_codename}-apps-security";
Unattended-Upgrade::Origins-Pattern:: "origin=UbuntuESM,archive=${distro_codename}-infra-security";
Unattended-Upgrade::Automatic-Reboot "false";`

// autoRig is an Ubuntu with unattended-upgrades and a fake apt that reads our file; base
// is what apt says without it.
func autoRig(t *testing.T) (r *jobRig, base *[]string) {
	r = newJobRig(t)
	r.write("/etc/os-release", "ID=ubuntu\n")
	r.write(autoProgram, "#!")
	r.write(autoAptDir+"/20auto-upgrades", `APT::Periodic::Unattended-Upgrade "1";`+"\n")
	r.write(autoAptDir+"/"+autoPackage, `Unattended-Upgrade::Allowed-Origins { "x"; };`+"\n")
	if err := os.MkdirAll(r.p("/etc/systemd/system"), 0o755); err != nil {
		t.Fatal(err)
	}
	base = &[]string{`APT::Periodic::Unattended-Upgrade "1";`}
	r.prog.during = func(argv []string) {
		out := *base
		switch text := r.read(autoAptFile); {
		case text == autoOffText:
			out = []string{`APT::Periodic::Unattended-Upgrade "0";`}
		case text != "":
			out = strings.Split(ubuntuDump, "\n")
		}
		r.prog.out["apt-config dump"] = out
	}
	return r, base
}

func autoOn(over ...string) map[string]string {
	v := map[string]string{"state": "on", "day": "sun", "hour": "04", "reboot": "no", "take_over": "no"}
	for i := 0; i < len(over); i += 2 {
		v[over[i]] = over[i+1]
	}
	return v
}

var autoOffValues = map[string]string{"state": "off", "take_over": "no"}

func TestAutoUpdatesOnAndOff(t *testing.T) {
	r, base := autoRig(t)
	theirs := r.read(autoAptDir + "/20auto-upgrades")
	if got := r.job(hostjob.JobAutoUpdates, autoOn()); got != "" {
		t.Fatalf("%q\n%s", got, r.out.String())
	}
	apt, timer := r.read(autoAptFile), r.read(autoTimerFile)
	for _, want := range []string{"#clear Unattended-Upgrade::Allowed-Origins;", "#clear Unattended-Upgrade::Origins-Pattern;",
		"archive=${distro_codename}-security", `Automatic-Reboot "false";`} {
		if !strings.Contains(apt, want) {
			t.Errorf("no %q in\n%s", want, apt)
		}
	}
	for _, want := range []string{"OnCalendar=\nOnCalendar=Sun *-*-* 04:00:00\n", "RandomizedDelaySec=0\n", "Persistent=true\n"} {
		if !strings.Contains(timer, want) {
			t.Errorf("no %q in\n%s", want, timer)
		}
	}
	// The stamp says it ran now, so that the restart does not start an upgrade at once.
	if st, err := os.Stat(r.p(autoStamp)); err != nil || time.Since(st.ModTime()).Abs() > 24*time.Hour && !st.ModTime().Equal(r.env.Install.now()) {
		t.Errorf("stamp: %v", err)
	}
	if !r.ran("systemctl restart -- apt-daily-upgrade.timer") || r.ran("apt-get") {
		t.Errorf("%v", r.prog.joined())
	}
	// Off where the server would go on by itself: one file that says no, theirs untouched.
	if got := r.job(hostjob.JobAutoUpdates, autoOffValues); got != "" || r.read(autoAptFile) != autoOffText || r.has(autoTimerFile) {
		t.Errorf("off: %q %q", got, r.read(autoAptFile))
	}
	// Off where it was off before: nothing of ours is left.
	*base = []string{`APT::Periodic::Unattended-Upgrade "0";`}
	if got := r.job(hostjob.JobAutoUpdates, autoOffValues); got != "" || r.has(autoAptFile) {
		t.Errorf("off again: %q", got)
	}
	if r.read(autoAptDir+"/20auto-upgrades") != theirs {
		t.Error("another file was changed")
	}
}

func TestAutoUpdatesThatDidNotTake(t *testing.T) {
	r, _ := autoRig(t)
	// A later file that names another source: apt reports more than was asked.
	during := r.prog.during
	r.prog.during = func(argv []string) {
		during(argv)
		r.prog.out["apt-config dump"] = append(r.prog.out["apt-config dump"], `Unattended-Upgrade::Origins-Pattern:: "origin=*";`)
	}
	if got := r.job(hostjob.JobAutoUpdates, autoOn()); got != hostjob.ReasonNotAsAsked || r.has(autoAptFile) || r.has(autoTimerFile) {
		t.Errorf("%q", got)
	}
	r.prog.during = during
	// The restart of the timer fails: both files go again.
	r.prog.exit["systemctl restart -- "+autoTimerUnit] = 1
	if got := r.job(hostjob.JobAutoUpdates, autoOn()); got != hostjob.ReasonCommand || r.has(autoAptFile) || r.has(autoTimerFile) {
		t.Errorf("%q", got)
	}
}

func TestAutoUpdatesSetByHand(t *testing.T) {
	for name, set := range map[string]func(r *jobRig){
		"a file of their own": func(r *jobRig) { r.write(autoAptDir+"/99mine", "Unattended-Upgrade::Mail \"a\";\n") },
		"in apt.conf":         func(r *jobRig) { r.write("/etc/apt/apt.conf", "APT::Periodic { Unattended-Upgrade \"0\"; };\n") },
		"a timer of their own": func(r *jobRig) {
			r.write(autoTimerDir+"/override.conf", "[Timer]\n")
		},
		"the package's file changed": func(r *jobRig) {
			r.write(ucfHashes, "00000000000000000000000000000000  "+autoAptDir+"/"+autoPackage+"\n")
		},
	} {
		r, _ := autoRig(t)
		set(r)
		if got := r.job(hostjob.JobAutoUpdates, autoOn()); got != hostjob.ReasonByHand || r.has(autoAptFile) {
			t.Errorf("%s: %q", name, got)
		}
		if got := r.job(hostjob.JobAutoUpdates, autoOn("take_over", "yes")); got != "" {
			t.Errorf("%s, taken over: %q", name, got)
		}
	}
	// What the system ships speaks of periodic stamps and is nobody's hand.
	r, _ := autoRig(t)
	r.write(autoAptDir+"/15update-stamp", `APT::Update::Post-Invoke-Success {"touch /var/lib/apt/periodic/update-success-stamp";};`+"\n")
	r.write(autoAptDir+"/99note", "// Unattended-Upgrade::Mail \"a\";\n")
	if got := r.job(hostjob.JobAutoUpdates, autoOn()); got != "" {
		t.Errorf("%q", got)
	}
	r.write(autoTimerFile, "[Timer]\n")
	if got := r.job(hostjob.JobAutoUpdates, autoOn()); got != hostjob.ReasonForeignFile {
		t.Errorf("a foreign file of our name: %q", got)
	}
}

func TestAutoUpdatesInstallTheProgram(t *testing.T) {
	r, _ := autoRig(t)
	_ = os.Remove(r.p(autoProgram))
	if got := r.job(hostjob.JobAutoUpdates, autoOn()); got != hostjob.ReasonInstall || r.has(autoAptFile) {
		t.Errorf("%q", got)
	}
	during := r.prog.during
	r.prog.during = func(argv []string) {
		if slices.Contains(argv, "install") {
			r.write(autoProgram, "#!")
		}
		during(argv)
	}
	if got := r.job(hostjob.JobAutoUpdates, autoOn()); got != "" || !r.ran("apt-get -y") {
		t.Errorf("%q %v", got, r.prog.joined())
	}
}

func TestUninstallTakesSwapAndAutomaticUpdatesAway(t *testing.T) {
	r := swapRig(t)
	if got := r.swapMake("1"); got != "" {
		t.Fatal(got)
	}
	r.write(autoAptFile, autoAptText(true, false))
	r.write(autoAptDir+"/20auto-upgrades", "theirs\n")
	// The read helper's user is the units' tests' business.
	r.write("/etc/passwd", "")
	e := r.env.Install
	if !e.hostJobsLeft() {
		t.Fatal("nothing left")
	}
	// The swap cannot be turned off (the fake systemctl leaves it on): it stays, said.
	r.write(procSwaps, swapsText(swapFile+" file 1024 999999999 -2"))
	if err := e.removeHostJobs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !r.has(swapFile) || r.has(autoAptFile) || !r.has(autoAptDir+"/20auto-upgrades") {
		t.Errorf("%s", r.fakeHost.out.String())
	}
	for _, cmd := range []string{"sudo swapoff " + swapFile, "sudo systemctl disable '" + swapUnit + "'",
		"sudo rm -- " + swapFile + " '" + swapUnitPath + "'", "sudo systemctl daemon-reload"} {
		if !strings.Contains(r.fakeHost.out.String(), "  "+cmd+"\n") {
			t.Errorf("no %q in\n%s", cmd, r.fakeHost.out.String())
		}
	}
	r.write(procSwaps, swapsText())
	if err := e.removeHostJobs(context.Background()); err != nil || !r.noSwapLeft() {
		t.Errorf("%v", err)
	}
}

// read asks the read helper and decodes its answer into into.
func (r *jobRig) ask(read string, values map[string]string, into any) string {
	r.t.Helper()
	uid, gid := 0, 0
	r.env.Geteuid, r.env.Getegid = func() int { return uid }, func() int { return gid }
	r.env.Drop = func(u, g int) error { uid, gid = u, g; return nil }
	b, _ := json.Marshal(hostjob.Request{ID: jobID, Job: read, Values: hostjob.Values(values)})
	c, s := unixPair(r.t)
	send(r.t, c, string(b))
	done := make(chan struct{})
	var res hostjob.Result
	var err error
	go func() { res, err = hostjob.ReadAnswer(c, nil); close(done) }()
	runHostRead(r.env, s)
	<-done
	if err != nil {
		r.t.Fatal(err)
	}
	if res.State != hostjob.StateSucceeded {
		return res.Reason
	}
	if len(res.Data) > hostjob.MaxOutput*7 || json.Unmarshal(res.Data, into) != nil {
		r.t.Fatalf("%d bytes", len(res.Data))
	}
	return ""
}

func TestReadServices(t *testing.T) {
	r := newJobRig(t)
	r.prog.out["systemctl list-units --all --type=service,timer --no-legend --plain --no-pager --full"] = []string{
		"ssh.service loaded active running x", "x.service loaded inactive dead x", "gone.service not-found inactive dead x"}
	r.prog.out["systemctl show --no-pager --property="+hostjob.ShowProperties+" -- ssh.service x.service gone.service"] = []string{
		"Id=ssh.service", "Names=ssh.service sshd.service", "Description=theirs", "LoadState=loaded", "ActiveState=active", "UnitFileState=enabled", "FragmentPath=/a", "",
		"Id=x.service", "Names=x.service", "Description=\x1b[31mX\u202e", "LoadState=loaded", "ActiveState=inactive", "UnitFileState=static", "FragmentPath=/b", "",
		"Id=gone.service", "LoadState=not-found"}
	var d hostjob.ServicesData
	if reason := r.ask(hostjob.ReadServices, nil, &d); reason != "" || len(d.Services) != 2 {
		t.Fatalf("%q %+v", reason, d)
	}
	ssh, x := d.Services[0], d.Services[1]
	if !ssh.Important || ssh.CanStop || !ssh.CanRestart || ssh.CanStart || ssh.Description == "theirs" {
		t.Errorf("%+v", ssh)
	}
	if x.Important || x.CanStart || x.CanRestart || x.CanStop || x.Description != "X" {
		t.Errorf("%+v", x)
	}
}

func journalEntry(n int, text string) string {
	b, _ := json.Marshal(map[string]any{"__CURSOR": "s=1;i=" + strconv.Itoa(n), "__REALTIME_TIMESTAMP": strconv.Itoa(1798000000000000 + n), "MESSAGE": text, "_SYSTEMD_UNIT": "ssh.service"})
	return string(b)
}

const journalFixed = "journalctl --no-pager --quiet --output=json --output-fields=MESSAGE,PRIORITY,_SYSTEMD_UNIT,SYSLOG_IDENTIFIER,_TRANSPORT"

func TestJournalArguments(t *testing.T) {
	now := time.Unix(1000000, 0)
	for name, c := range map[string]struct {
		v    map[string]string
		want string
	}{
		"newest": {map[string]string{"source": "signins", "range": "1h", "level": "all"},
			" --since=@996400 --reverse --lines=20000 SYSLOG_FACILITY=4 SYSLOG_FACILITY=10"},
		"follow": {map[string]string{"source": "service", "unit": "x.service", "range": "all", "level": "error", "after": "s=1;i=2"},
			" --priority=err --after-cursor=s=1;i=2 --unit=x.service"},
		"follow from a time": {map[string]string{"source": "kernel", "range": "all", "level": "warning", "since": "5"},
			" --priority=warning --since=@5 _TRANSPORT=kernel"},
		"a wide read": {map[string]string{"source": "docker", "range": "all", "level": "all", "wide": "yes"},
			" --reverse --lines=20000 --unit=docker.service"},
	} {
		argv, _ := journalArgv(c.v, now)
		if got := strings.Join(argv, " "); got != journalFixed+c.want {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func TestReadJournal(t *testing.T) {
	r := newJobRig(t)
	now := r.env.Install.now()
	values := func(over ...string) map[string]string {
		v := map[string]string{"source": "docker", "range": "all", "level": "all"}
		for i := 0; i < len(over); i += 2 {
			v[over[i]] = over[i+1]
		}
		return v
	}
	argv := func(v map[string]string) string { a, _ := journalArgv(v, now); return strings.Join(a, " ") }
	// Newest first from journalctl, oldest first on the page; the newest cursor goes on.
	r.prog.out[argv(values())] = []string{journalEntry(3, "three NEEDLE \x1b[2J"), "not json", journalEntry(2, "two"), journalEntry(1, "one needle")}
	var d hostjob.JournalData
	if reason := r.ask(hostjob.ReadJournal, values(), &d); reason != "" {
		t.Fatal(reason)
	}
	if len(d.Lines) != 3 || d.Lines[0].Text != "one needle" || d.Lines[2].Text != "three NEEDLE " || d.Cursor != "s=1;i=3" || d.Truncated || d.Persistent {
		t.Errorf("%+v", d)
	}
	// The helper is never given what is searched for.
	if reason := r.ask(hostjob.ReadJournal, values("search", "needle"), &d); reason != hostjob.ReasonBadValue {
		t.Errorf("a search was taken: %q", reason)
	}
	// A full page: the newest 500, and it says so.
	var many []string
	for i := 700; i > 0; i-- {
		many = append(many, journalEntry(i, "x"))
	}
	r.prog.out[argv(values())] = many
	r.write(journalDir+"/machine/system.journal", "")
	if r.ask(hostjob.ReadJournal, values(), &d); len(d.Lines) != 500 || !d.Truncated || d.Cursor != "s=1;i=700" || !d.Persistent {
		t.Errorf("%d %v %s", len(d.Lines), d.Truncated, d.Cursor)
	}
	// Following: the cursor is that of the last line given, so the 501st is not skipped.
	slices.Reverse(many)
	follow := values("after", "s=0;i=0")
	r.prog.out[argv(follow)] = many
	d = hostjob.JournalData{}
	if r.ask(hostjob.ReadJournal, follow, &d); len(d.Lines) != 500 || d.Cursor != "s=1;i=500" || !d.Truncated {
		t.Errorf("%d %v %s", len(d.Lines), d.Truncated, d.Cursor)
	}
	// Nothing new: the same place.
	r.prog.out[argv(follow)] = nil
	d = hostjob.JournalData{}
	if r.ask(hostjob.ReadJournal, follow, &d); len(d.Lines) != 0 || d.Cursor != "s=0;i=0" {
		t.Errorf("%+v", d)
	}
	// A wide read gives more, for the panel to search.
	r.prog.out[argv(values("wide", "yes"))] = many
	d = hostjob.JournalData{}
	if r.ask(hostjob.ReadJournal, values("wide", "yes"), &d); len(d.Lines) != 700 || d.Truncated {
		t.Errorf("wide: %d %v", len(d.Lines), d.Truncated)
	}
	// Large lines: at most 1 MiB in all.
	var big []string
	for i := 500; i > 0; i-- {
		big = append(big, journalEntry(i, strings.Repeat("<", 4000)))
	}
	r.prog.out[argv(values())] = big
	d = hostjob.JournalData{}
	if r.ask(hostjob.ReadJournal, values(), &d); !d.Truncated || len(d.Lines)*4000 > hostjob.MaxOutput {
		t.Errorf("%d lines", len(d.Lines))
	}
	// The program fails: a reason, not an empty page.
	r.prog.out[argv(values())] = nil
	r.prog.exit[argv(values())] = 1
	if reason := r.ask(hostjob.ReadJournal, values(), &d); reason != hostjob.ReasonCommand {
		t.Errorf("%q", reason)
	}
	// Nothing of a line or a search reaches the helper's own log.
	if out := r.fakeHost.out.String(); strings.Contains(out, "needle") || strings.Contains(out, "three") {
		t.Errorf("logged: %s", out)
	}
}

func TestReadSettings(t *testing.T) {
	r, _ := autoRig(t)
	r.env.GiB = mib
	r.env.Statfs = func(string) (int64, uint64, error) { return magicExt, 5 * mib, nil }
	r.write(procSwaps, swapsText("/swap\\040one partition 1024 0 -2"))
	r.write(swapFile, "left")
	r.write(procMemInfo, "MemTotal: 2000 kB\nMemAvailable: 1000 kB\n")
	r.write(autoTimerFile, autoTimerText("daily", "23"))
	r.write("/etc/systemd/system/timers.target.wants/"+autoTimerUnit, "")
	r.write(aptArchives+"/a.deb", "12345")
	r.write("/var/lib/dpkg/info/docker.io.list", "")
	r.prog.out["timedatectl show --property=Timezone --value"] = []string{"UTC"}
	r.prog.out["journalctl --disk-usage"] = []string{"Archived and active journals take up 8.0M in the file system."}
	r.prog.out["apt-config dump"] = strings.Split(ubuntuDump, "\n")
	r.prog.during = nil
	var s hostjob.Settings
	if reason := r.ask(hostjob.ReadSettings, nil, &s); reason != "" {
		t.Fatal(reason)
	}
	a, w := s.AutoUpdates, s.Swap
	if s.TimeZone != "UTC" || s.JournalBytes != 8<<20 || s.CacheBytes != 5 || !a.Installed || !a.On || !a.SecurityOnly || a.ByHand ||
		a.Day != "daily" || a.Hour != "23" || !a.Ours || !a.DockerDistro || w.Active || !w.Leftover || !w.Supported ||
		len(w.Other) != 1 || w.Other[0].Path != "/swap one" || w.Memory != 2000<<10 {
		t.Errorf("%+v", s)
	}
}

func TestReadSettingsWithoutDBus(t *testing.T) {
	r, _ := autoRig(t)
	r.prog.exit["timedatectl list-timezones"] = 1
	r.prog.exit["timedatectl show --property=Timezone --value"] = 1
	r.prog.out["journalctl --disk-usage"] = []string{"Archived and active journals take up 8.0M in the file system."}
	var s hostjob.Settings
	if reason := r.ask(hostjob.ReadSettings, nil, &s); reason != "" || len(s.TimeZones) != 0 || s.TimeZone != "" || s.JournalBytes != 8<<20 {
		t.Errorf("%q %+v", reason, s)
	}
}

func TestEveryReadOfTheTableRuns(t *testing.T) {
	if len(hostReads) != len(hostjob.Reads()) {
		t.Errorf("%d and %d", len(hostReads), len(hostjob.Reads()))
	}
	for _, n := range hostjob.Reads() {
		if hostReads[n] == nil {
			t.Errorf("%s does nothing", n)
		}
	}
}
