package main

import (
	"context"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// A stop or a restart reaches what needs the unit, through any number of units.
func TestUnitJobFollowsTheHolders(t *testing.T) {
	r := newJobRig(t)
	show := func(name string, holds ...string) []string {
		return []string{"Id=" + name, "Names=" + name, "LoadState=loaded", "ActiveState=active", "UnitFileState=enabled",
			"FragmentPath=/x", "RequiredBy=" + strings.Join(holds, " ")}
	}
	set := func(name string, holds ...string) {
		r.prog.out["systemctl show --no-pager --property="+hostjob.ShowProperties+" -- "+name] = show(name, holds...)
	}
	set("base.service", "mid.target")
	set("mid.target", "base.service", "docker.service")
	set("docker.service")
	v := map[string]string{"unit": "base.service"}
	if got := r.job(hostjob.JobUnitRestart, v); got != hostjob.ReasonNeedsCode || r.ran("systemctl restart") {
		t.Errorf("restart: %q %v", got, r.prog.joined())
	}
	v["allow"] = hostjob.AllowImportant
	if got := r.job(hostjob.JobUnitStop, v); got != hostjob.ReasonProtected || r.ran("systemctl stop") {
		t.Errorf("stop: %q", got)
	}
	if got := r.job(hostjob.JobUnitRestart, v); got != "" || !r.ran("systemctl restart -- base.service") {
		t.Errorf("with the code: %q %v", got, r.prog.joined())
	}
	// More holders than can be judged: not touched.
	var many []string
	for i := range hostjob.MaxHolders + 1 {
		many = append(many, "h"+strconv.Itoa(i)+".service")
	}
	set("base.service", many...)
	slices.Sort(many)
	r.prog.out["systemctl show --no-pager --property="+hostjob.ShowProperties+" -- "+strings.Join(many, " ")] = nil
	if got := r.job(hostjob.JobUnitRestart, v); got != hostjob.ReasonProtected || r.ran("systemctl restart") {
		t.Errorf("too many: %q", got)
	}
}

func TestReadServicesFollowsTheHolders(t *testing.T) {
	r := newJobRig(t)
	r.prog.out["systemctl list-units --all --type=service,timer --no-legend --plain --no-pager --full"] = []string{"base.service loaded active running x"}
	p := "systemctl show --no-pager --property=" + hostjob.ShowProperties + " -- "
	r.prog.out[p+"base.service"] = []string{"Id=base.service", "LoadState=loaded", "ActiveState=active", "UnitFileState=enabled", "FragmentPath=/x", "RequiredBy=mid.target"}
	r.prog.out[p+"mid.target"] = []string{"Id=mid.target", "LoadState=loaded", "BoundBy=docker.service"}
	r.prog.out[p+"docker.service"] = []string{"Id=docker.service", "LoadState=loaded"}
	var d hostjob.ServicesData
	if reason := r.ask(hostjob.ReadServices, nil, &d); reason != "" || len(d.Services) != 1 {
		t.Fatalf("%q %+v", reason, d)
	}
	if s := d.Services[0]; !s.Important || !s.CutsOff || s.CanStop || !s.CanRestart {
		t.Errorf("%+v", s)
	}
}

// What was there before comes back byte for byte when turning on fails.
func TestAutoUpdatesPutBack(t *testing.T) {
	r, _ := autoRig(t)
	if got := r.job(hostjob.JobAutoUpdates, autoOn()); got != "" {
		t.Fatal(got)
	}
	// Somebody's bytes of ours, not what this version writes.
	apt, timer := r.read(autoAptFile)+"// kept\n", r.read(autoTimerFile)+"# kept\n"
	r.write(autoAptFile, apt)
	r.write(autoTimerFile, timer)
	r.write("/etc/systemd/system/timers.target.wants/"+autoTimerUnit, "")
	r.prog.out["systemctl is-active -- "+autoTimerUnit] = []string{"active"}
	during := r.prog.during
	r.prog.during = func(argv []string) {
		during(argv)
		r.prog.out["apt-config dump"] = append(r.prog.out["apt-config dump"], `Unattended-Upgrade::Origins-Pattern:: "origin=*";`)
	}
	if got := r.job(hostjob.JobAutoUpdates, autoOn("day", "daily")); got != hostjob.ReasonNotAsAsked {
		t.Fatalf("%q", got)
	}
	if r.read(autoAptFile) != apt || r.read(autoTimerFile) != timer {
		t.Errorf("not put back:\n%s\n%s", r.read(autoAptFile), r.read(autoTimerFile))
	}
	if r.ran("systemctl disable -- "+autoTimerUnit) || !r.ran("systemctl disable -- "+autoListUnit) {
		t.Errorf("the timers: %v", r.prog.joined())
	}
	got := r.prog.joined()
	if got[len(got)-1] != "systemctl restart -- "+autoTimerUnit {
		t.Errorf("the timer that ran: %v", got)
	}
}

func TestAutoUpdatesFailsAfterInstalling(t *testing.T) {
	r, _ := autoRig(t)
	_ = os.Remove(r.p(autoProgram))
	during := r.prog.during
	r.prog.during = func(argv []string) {
		if slices.Contains(argv, "install") {
			r.write(autoProgram, "#!")
		}
		during(argv)
	}
	r.prog.exit["systemctl restart -- "+autoTimerUnit] = 1
	if got := r.job(hostjob.JobAutoUpdates, autoOn()); got != hostjob.ReasonInstalled || r.has(autoAptFile) || r.has(autoTimerFile) {
		t.Errorf("%q", got)
	}
}

func TestUpdatesSetJob(t *testing.T) {
	r := newJobRig(t)
	r.write("/etc/os-release", "ID=ubuntu\n")
	// The requests directory is given to the service user, which only root can do for another.
	r.peer = os.Getuid()
	r.users[serviceUser] = userInfo{UID: r.peer, GID: os.Getegid()}
	if err := os.MkdirAll(r.p(instData), 0o700); err != nil {
		t.Fatal(err)
	}
	set := func(state string) string { return r.job(hostjob.JobUpdatesSet, map[string]string{"state": state}) }
	unit := checks.UnitPath(checks.UpdateKinds[0], "path")
	if got := set(hostjob.On); got != "" || !r.has(unit) || r.has(checks.HostUpdatesOffMarker) {
		t.Fatalf("on: %q\n%s", got, r.fakeHost.out.String())
	}
	if got := set(hostjob.Off); got != "" || r.has(unit) || !strings.HasPrefix(r.read(checks.HostUpdatesOffMarker), checks.HostUpdatesPanelOff+"\n") {
		t.Errorf("off: %q", got)
	}
	if got := set(hostjob.On); got != "" || !r.has(unit) || r.has(checks.HostUpdatesOffMarker) {
		t.Errorf("on again: %q", got)
	}
	// What the console turned off stays off, and stays the console's.
	if code := runHostUpdatesCmd(context.Background(), r.env.Install, "disable"); code != 0 {
		t.Fatal(r.fakeHost.out.String())
	}
	console := r.read(checks.HostUpdatesOffMarker)
	if got := set(hostjob.On); got != hostjob.ReasonUpdatesConsole || r.has(unit) || r.read(checks.HostUpdatesOffMarker) != console {
		t.Errorf("console: %q", got)
	}
	if got := set(hostjob.Off); got != "" || r.read(checks.HostUpdatesOffMarker) != console {
		t.Errorf("off over the console's: %q", got)
	}
	// Somebody else's unit file is in the way.
	if err := os.Remove(r.p(checks.HostUpdatesOffMarker)); err != nil {
		t.Fatal(err)
	}
	r.write(unit, "[Path]\n")
	if got := set(hostjob.On); got != hostjob.ReasonForeignFile {
		t.Errorf("foreign: %q", got)
	}
}

// Following a log must not fill the journal it reads; failures still show.
func TestReadUnitLogsLittle(t *testing.T) {
	text := hostJobUnits()[hostReadService]
	if !strings.Contains(text, "\nLogLevelMax=notice\n") || !strings.Contains(text, "\nSyslogLevel=notice\n") {
		t.Error(text)
	}
}

func TestAutoUpdatesMaskedTimer(t *testing.T) {
	for _, timer := range []string{autoListUnit, autoTimerUnit} {
		r, _ := autoRig(t)
		_ = os.Remove(r.p(autoProgram))
		if err := os.Symlink("/dev/null", r.p("/etc/systemd/system/"+timer)); err != nil {
			t.Fatal(err)
		}
		// Refused before "set by hand", before anything is installed or written.
		if got := r.job(hostjob.JobAutoUpdates, autoOn()); got != hostjob.ReasonTimerMasked || r.has(autoAptFile) || r.has(autoTimerFile) || len(r.prog.calls) != 0 {
			t.Errorf("%s: %q %v", timer, got, r.prog.joined())
		}
		var s hostjob.Settings
		r.env.Statfs = func(string) (int64, uint64, error) { return magicExt, 1, nil }
		r.write(procSwaps, swapsText())
		r.prog.out["apt-config dump"] = []string{`APT::Periodic::Unattended-Upgrade "1";`}
		r.prog.during = nil
		if reason := r.ask(hostjob.ReadSettings, nil, &s); reason != "" || !slices.Equal(s.AutoUpdates.Masked, []string{timer}) || s.AutoUpdates.On {
			t.Errorf("%s: %q %+v", timer, reason, s.AutoUpdates)
		}
	}
}

func TestAutoUpdatesEnableOff(t *testing.T) {
	r, _ := autoRig(t)
	if !strings.Contains(autoAptText(true, false), `APT::Periodic::Enable "1";`) {
		t.Fatal("our file does not enable the periodic work")
	}
	// A file read after ours turns it off again: the failure names it.
	r.write(autoAptDir+"/99off", `APT::Periodic::Enable "0";`+"\n")
	during := r.prog.during
	r.prog.during = func(argv []string) {
		during(argv)
		r.prog.out["apt-config dump"] = append(r.prog.out["apt-config dump"], `APT::Periodic::Enable "0";`)
	}
	if got := r.job(hostjob.JobAutoUpdates, autoOn()); got != hostjob.ReasonByHand {
		t.Errorf("without take over: %q", got)
	}
	if got := r.job(hostjob.JobAutoUpdates, autoOn("take_over", "yes")); got != hostjob.ReasonNotAsAsked || r.has(autoAptFile) {
		t.Errorf("%q", got)
	}
	want := "APT::Periodic::Enable in " + autoAptDir + "/99off"
	rec := r.record()
	if d := rec.Jobs[len(rec.Jobs)-1].Detail; d != want {
		t.Errorf("recorded %q", d)
	}
}

// systemd refuses the sixth start within ten seconds: the timer's count is cleared before
// each restart, on and off.
func TestAutoUpdatesClearsTheStartLimit(t *testing.T) {
	r, _ := autoRig(t)
	if got := r.job(hostjob.JobAutoUpdates, autoOn()); got != "" {
		t.Fatalf("on: %q\n%s", got, r.fakeHost.out.String())
	}
	calls := r.prog.joined()
	reset := slices.Index(calls, "systemctl reset-failed -- "+autoTimerUnit)
	restart := slices.Index(calls, "systemctl restart -- "+autoTimerUnit)
	if reset < 0 || restart != reset+1 {
		t.Errorf("on: %v", calls)
	}
	r.prog.calls = nil
	if got := r.job(hostjob.JobAutoUpdates, map[string]string{"state": hostjob.Off, "take_over": hostjob.Yes}); got != "" && got != hostjob.ReasonNotAsAsked {
		t.Errorf("off: %q", got)
	}
	calls = r.prog.joined()
	reset = slices.Index(calls, "systemctl reset-failed -- "+autoTimerUnit)
	if restart = slices.Index(calls, "systemctl try-restart -- "+autoTimerUnit); reset < 0 || restart != reset+1 {
		t.Errorf("off: %v", calls)
	}
}
