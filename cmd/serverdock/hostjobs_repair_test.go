package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostpanel"
)

const activeCmd = "systemctl is-active -- serverdock.service"

// repairRig is a complete install with the server buttons, the helper of the same version and
// a release server that has that version.
type repairRig struct {
	*jobRig
	up *upFix
}

func newRepairRig(t *testing.T) *repairRig {
	t.Helper()
	r := &repairRig{jobRig: newJobRig(t)}
	h := r.fakeHost
	h.debian()
	// Root may give files away, and the helper refuses root as its caller.
	uid := jobSvcUID
	if os.Getuid() != 0 {
		uid = os.Getuid()
	}
	h.users[serviceUser] = userInfo{UID: uid, GID: os.Getgid(), Home: instData}
	h.users[checks.JournalUser] = userInfo{UID: jobReadUID, GID: 190, Home: "/nonexistent"}
	r.peer = uid
	h.completeAt("0.1.0", "0.1.0")
	if err := os.MkdirAll(h.p("/run/systemd/system"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.up = newUpFix(t, h)
	// The installed files are those of that release, and the helper is its verified copy.
	bin := string(r.up.publish("0.1.0", "0.1.0", h.key))
	at, list := "/releases/download/v0.1.0/serverdock-release.txt", instData+"/bin/serverdock-release-0.1.0.txt"
	r.write(instData+"/bin/serverdock", bin)
	r.write(list, string(r.up.files[at]))
	r.write(list+".sig", string(r.up.files[at+".sig"]))
	r.write(instCLI+"/cache/copy", bin)
	h.env.SelfPath = h.p(instCLI + "/cache/copy")
	// The downloaded program is run as the real one: the installer of this version.
	r.up.onRun = func(self string, args []string) {
		e := *h.env
		e.SelfPath = self
		e.Out = &bytes.Buffer{}
		r.up.runCode = runInstall(context.Background(), &e, installOpts{Stage: args[2], Manifest: args[4], Sig: args[6], Yes: true, Reinstall: true})
	}
	r.prog.out[activeCmd] = []string{"active"}
	// The release page is not reached from a test: every download goes to the test's server.
	h.env.Life.HTTP.Transport = rewriteTo(t, r.up.srv.URL, h.env.Life.HTTP.Transport)
	return r
}

func (r *repairRig) diff() (differs, foreign []string) {
	r.t.Helper()
	differs, foreign, ok := r.env.installDiff(context.Background())
	if !ok {
		r.t.Fatal("not compared")
	}
	return differs, foreign
}

func (r *repairRig) found() []string {
	rec := r.record()
	if rec == nil || len(rec.Jobs) == 0 {
		r.t.Fatal("no record")
	}
	var last hostjob.Entry
	for _, e := range rec.Jobs {
		if e.ID > last.ID {
			last = e
		}
	}
	return last.Found
}

// Each part of the install that is changed or gone is found, put back, and named.
func TestRepairPutsBackWhatDiffers(t *testing.T) {
	r := newRepairRig(t)
	if d, f := r.diff(); len(d) != 0 || len(f) != 0 {
		t.Fatalf("a complete install: differs %v, foreign %v", d, f)
	}
	if got := r.job(hostjob.JobRepair, nil); got != "" || len(r.up.ran) != 0 || len(r.found()) != 0 || r.up.requested("") != 0 {
		t.Fatalf("nothing to repair: %q, ran %v, found %v", got, r.up.ran, r.found())
	}
	program := instData + "/bin/serverdock"
	list := instData + "/bin/serverdock-release-0.1.0.txt"
	button := checks.HostJobsUnitPath("serverdock-host-job@.service")
	update := checks.UnitPath("check", "service")
	key := filepath.Join(instKeys, r.keys.Keys[0].ID+".pem")
	add := func(abs string) func() {
		return func() {
			f, err := os.OpenFile(r.p(abs), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.WriteString("\n# changed\n"); err != nil {
				t.Fatal(err)
			}
		}
	}
	gone := func(abs string) func() {
		return func() {
			if err := os.Remove(r.p(abs)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, c := range map[string]struct {
		do   func()
		part string
	}{
		"program changed":     {add(program), hostjob.PartProgram},
		"program gone":        {gone(program), hostjob.PartProgram},
		"signed list changed": {add(list), hostjob.PartManifest},
		"signature gone":      {gone(list + ".sig"), hostjob.PartManifest},
		"wrapper changed":     {add(instWrapper), hostjob.PartWrapper},
		"wrapper gone":        {gone(instWrapper), hostjob.PartWrapper},
		"wrapper's mode":      {func() { _ = os.Chmod(r.p(instWrapper), 0o644) }, hostjob.PartWrapper},
		"unit changed":        {add(instUnit), hostjob.PartUnit},
		"not enabled":         {func() { r.enabled = false }, hostjob.PartAutostart},
		"key gone":            {gone(key), hostjob.PartKeys},
		"key changed":         {add(key), hostjob.PartKeys},
		"floor gone":          {gone(instFloor), hostjob.PartFloor},
		"button unit changed": {add(button), hostjob.PartButtonUnits},
		"button unit gone":    {gone(button), hostjob.PartButtonUnits},
		"update unit changed": {add(update), hostjob.PartUpdateUnits},
	} {
		r.up.ran = nil
		c.do()
		want := []string{c.part}
		if c.part == hostjob.PartAutostart {
			want = append(want, hostjob.PartUpdateUnits) // the fake systemd knows one answer for both
		}
		if d, f := r.diff(); !slices.Equal(d, want) || len(f) != 0 {
			t.Errorf("%s: differs %v, foreign %v", name, d, f)
		}
		if got := r.job(hostjob.JobRepair, nil); got != "" {
			t.Fatalf("%s: %s\n%s", name, got, r.out.String())
		}
		if len(r.up.ran) != 1 || !slices.Contains(r.up.ran[0], "--reinstall") || slices.Contains(r.up.ran[0], "--allow-below-floor") {
			t.Errorf("%s: ran %v", name, r.up.ran)
		}
		if got := r.found(); !slices.Equal(got, want) {
			t.Errorf("%s: recorded %v", name, got)
		}
		if d, _ := r.diff(); len(d) != 0 {
			t.Errorf("%s: still differs %v", name, d)
		}
	}
	if r.up.requested("latest") != 0 {
		t.Errorf("another release than the installed one was asked for: %v", r.up.reqs)
	}
}

// What ServerDock did not write is never changed, and a repair that would need to says so.
func TestRepairLeavesWhatIsNotOurs(t *testing.T) {
	r := newRepairRig(t)
	unit := r.read(instUnit)
	mine := "[Unit]\nDescription=mine\n"
	for _, abs := range []string{instUnit, instWrapper} {
		old, st := r.read(abs), os.FileMode(0o644)
		if abs == instWrapper {
			st = 0o755
		}
		r.write(abs, mine)
		if got := r.job(hostjob.JobRepair, nil); got != hostjob.ReasonForeignFile || r.read(abs) != mine || len(r.up.ran) != 0 {
			t.Errorf("%s: %q, ran %v", abs, got, r.up.ran)
		}
		r.write(abs, old)
		_ = os.Chmod(r.p(abs), st)
	}
	// A link in the unit's place, to a file with our very text.
	r.write("/root/unit", unit)
	_ = os.Remove(r.p(instUnit))
	if err := os.Symlink(r.p("/root/unit"), r.p(instUnit)); err != nil {
		t.Fatal(err)
	}
	if got := r.job(hostjob.JobRepair, nil); got != hostjob.ReasonForeignFile || len(r.up.ran) != 0 {
		t.Errorf("a link: %q", got)
	}
	_ = os.Remove(r.p(instUnit))
	r.write(instUnit, unit)
	// One foreign unit of the buttons does not stop the rest from being put back.
	button := checks.HostJobsUnitPath("serverdock-host-read@.service")
	r.write(button, mine)
	if got := r.job(hostjob.JobRepair, nil); got != hostjob.ReasonForeignFile {
		t.Errorf("only a foreign unit: %q", got)
	}
	_ = os.Remove(r.p(instFloor))
	if got := r.job(hostjob.JobRepair, nil); got != "" || r.read(button) != mine || !r.has(instFloor) {
		t.Errorf("a foreign unit beside a missing floor: %q\n%s", got, r.out.String())
	}
}

// The program's place in DATA belongs to the service: links and pipes there are not followed.
func TestRepairDoesNotFollowTheServicesLinks(t *testing.T) {
	r := newRepairRig(t)
	program := instData + "/bin/serverdock"
	good := r.read(program)
	r.write("/root/copy", good)
	_ = os.Remove(r.p(program))
	if err := os.Symlink(r.p("/root/copy"), r.p(program)); err != nil {
		t.Fatal(err)
	}
	if d, f := r.diff(); !slices.Contains(f, hostjob.PartProgram) {
		t.Errorf("a linked program: %v %v", d, f)
	}
	list := instData + "/bin/serverdock-release-0.1.0.txt"
	text := r.read(list)
	r.write("/root/list", text)
	_ = os.Remove(r.p(program))
	r.write(program, good)
	_ = os.Remove(r.p(list))
	if err := os.Symlink(r.p("/root/list"), r.p(list)); err != nil {
		t.Fatal(err)
	}
	if d, _ := r.diff(); !slices.Equal(d, []string{hostjob.PartManifest}) {
		t.Errorf("a linked list: %v", d)
	}
}

// What the console turned off is not missing.
func TestRepairRespectsTheMarkers(t *testing.T) {
	r := newRepairRig(t)
	r.write(checks.HostUpdatesOffMarker, "off\n")
	for abs := range hostUnitFiles() {
		_ = os.Remove(r.p(abs))
	}
	if d, f := r.diff(); len(d) != 0 || len(f) != 0 {
		t.Errorf("updates off: %v %v", d, f)
	}
	_ = os.Remove(r.p(instFloor))
	if got := r.job(hostjob.JobRepair, nil); got != "" {
		t.Fatal(got)
	}
	for abs := range hostUnitFiles() {
		if r.has(abs) {
			t.Errorf("%s came back", abs)
		}
	}
}

// Updates that were never set up are not damage, and a group chosen at the install stays.
func TestRepairKnowsTheInstall(t *testing.T) {
	r := newRepairRig(t)
	for abs := range hostUnitFiles() {
		_ = os.Remove(r.p(abs))
	}
	if d, f := r.diff(); len(d) != 0 || len(f) != 0 {
		t.Errorf("updates never set up: %v %v", d, f)
	}
	r.write(instUnit, unitText("containers"))
	if d, f := r.diff(); len(d) != 0 || len(f) != 0 || r.env.Install.unitDockerGroup() != "containers" {
		t.Errorf("another group: %v %v %q", d, f, r.env.Install.unitDockerGroup())
	}
	r.write(instUnit, "[Service]\nSupplementaryGroups=containers\n")
	if g := r.env.Install.unitDockerGroup(); g != "" {
		t.Errorf("the group of a unit that is not ours: %q", g)
	}
	r.write(instUnit, unitText("docker"))
	r.write(build.UserNSRestrictSysctl, "1\n")
	r.write(build.AppArmorProfilePath, "old")
	if d, _ := r.diff(); !slices.Equal(d, []string{hostjob.PartBuildProfile}) {
		t.Errorf("another profile: %v", d)
	}
}

// holdDpkg makes another process hold dpkg's lock: a lock of this one would not count.
func holdDpkg(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c := exec.Command(os.Args[0], "-test.run=^TestHoldDpkgHelper$")
	c.Env = append(os.Environ(), "SD_HOLD_DPKG="+path)
	out, err := c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Process.Kill(); _ = c.Wait() })
	if _, err := out.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
}

func TestHoldDpkgHelper(t *testing.T) {
	path := os.Getenv("SD_HOLD_DPKG")
	if path == "" {
		t.Skip("only as a helper of another test")
	}
	if _, err := lockDpkg(path); err != nil {
		t.Fatal(err)
	}
	_, _ = os.Stdout.WriteString("x")
	time.Sleep(time.Minute)
}

func TestRepairFailures(t *testing.T) {
	r := newRepairRig(t)
	damage := func() { _ = os.Remove(r.p(instFloor)) }

	// No download: nothing changed, and the lock is free again.
	r.silent = true
	damage()
	if got := r.job(hostjob.JobRepair, nil); got != hostjob.ReasonNoCompare || len(r.up.ran) != 0 {
		t.Errorf("systemd does not answer: %q", got)
	}
	r.silent = false
	files := r.up.files
	r.up.files = map[string][]byte{}
	damage()
	if got := r.job(hostjob.JobRepair, nil); got != hostjob.ReasonDownload || r.has(instFloor) || len(r.up.ran) != 0 {
		t.Errorf("no release: %q", got)
	}
	// A release signed by somebody else.
	r.up.files = map[string][]byte{}
	for k, v := range files {
		r.up.files[k] = v
		if strings.HasSuffix(k, ".sig") {
			r.up.files[k] = append([]byte("x"), v[1:]...)
		}
	}
	if got := r.job(hostjob.JobRepair, nil); got != hostjob.ReasonDownload || len(r.up.ran) != 0 {
		t.Errorf("a bad signature: %q", got)
	}
	r.up.files = files

	// The installer fails and leaves ServerDock down: it is started again.
	run := r.up.onRun
	r.up.onRun = func(string, []string) {
		if unlock, err := r.env.Install.acquireLock(); err != nil {
			t.Errorf("the installer cannot have the lock: %v", err)
		} else {
			unlock()
		}
		r.up.runCode = 1
	}
	_ = r.job(hostjob.JobRepair, nil)
	r.up.onRun = func(string, []string) { r.up.runCode = 1 }
	r.prog.out[activeCmd] = []string{"inactive"}
	if got := r.job(hostjob.JobRepair, nil); got != hostjob.ReasonUnfinished || !r.ran("systemctl start -- serverdock.service") {
		t.Errorf("a failed installer: %q %v", got, r.prog.joined())
	}
	r.prog.out[activeCmd] = []string{"active"}
	// It says 0 and put nothing back.
	r.up.onRun = func(string, []string) { r.up.runCode = 0 }
	if got := r.job(hostjob.JobRepair, nil); got != hostjob.ReasonStillDiffers {
		t.Errorf("nothing put back: %q", got)
	}
	// Put back, and ServerDock does not stay up.
	r.up.onRun = run
	r.env.Pause = func(context.Context, time.Duration) { r.prog.out[activeCmd] = []string{"failed"} }
	if got := r.job(hostjob.JobRepair, nil); got != hostjob.ReasonCrashed || !r.has(instFloor) {
		t.Errorf("crashed: %q", got)
	}
	// This program cannot say what it is.
	r.env.Install.Version = "dev"
	if got := r.job(hostjob.JobRepair, nil); got != hostjob.ReasonNoCompare {
		t.Errorf("no version: %q", got)
	}
}

const (
	dpkgAsk       = "dpkg-query -W -f=${db:Status-Status}\n"
	dpkgConfigure = "dpkg --force-confdef --force-confold --configure -a"
)

func TestRepairPackages(t *testing.T) {
	r := newJobRig(t)
	r.debian()
	do := func() string { return r.job(hostjob.JobPackages, nil) }
	state := func(s ...string) { r.prog.out[dpkgAsk] = append([]string{"installed", "config-files"}, s...) }

	state()
	if got := do(); got != "" || r.ran("dpkg --") || len(r.record().Jobs[len(r.record().Jobs)-1].Found) != 0 {
		t.Errorf("nothing half installed: %q %v", got, r.prog.joined())
	}
	for _, s := range []string{"unpacked", "half-configured", "triggers-pending", "triggers-awaited"} {
		state(s)
		r.prog.during = func(argv []string) {
			if strings.Join(argv, " ") == dpkgConfigure {
				state()
			}
		}
		if got := do(); got != "" || !r.ran(dpkgConfigure) {
			t.Errorf("%s: %q %v", s, got, r.prog.joined())
		}
	}
	// dpkg stopped before it wrote its database.
	r.write(checks.DpkgUpdatesDir+"/0001", "x")
	r.prog.during = func(argv []string) {
		if argv[0] == "dpkg" {
			_ = os.Remove(r.p(checks.DpkgUpdatesDir + "/0001"))
		}
	}
	if got := do(); got != "" || !r.ran(dpkgConfigure) {
		t.Errorf("updates left: %q", got)
	}
	// It ran and did not help.
	r.prog.during = nil
	state("half-configured")
	r.prog.exit[dpkgConfigure] = 1
	if got := do(); got != hostjob.ReasonPackagesBroken {
		t.Errorf("still broken: %q", got)
	}
	// It ended well, and another program has begun to install since: done, not broken.
	delete(r.prog.exit, dpkgConfigure)
	r.prog.during = func(argv []string) {
		if strings.Join(argv, " ") == dpkgConfigure {
			holdDpkg(t, r.p(dpkgLock))
		}
	}
	if got := do(); got != "" {
		t.Errorf("busy afterwards: %q", got)
	}
	if got := do(); got != hostjob.ReasonPackages || r.ran("dpkg") {
		t.Errorf("busy before: %q", got)
	}
	_ = os.Remove(r.p(dpkgLock))
	r.prog.during = nil
	// A package that has to be installed again is not ours to choose.
	state("half-installed")
	if got := do(); got != hostjob.ReasonPackagesBroken || r.ran(dpkgConfigure) {
		t.Errorf("half installed: %q", got)
	}
	state("half-configured")
	r.prog.exit[dpkgConfigure] = 1
	// The question itself fails: nothing is done.
	r.prog.exit[dpkgAsk] = 1
	if got := do(); got != hostjob.ReasonCommand || r.ran(dpkgConfigure) {
		t.Errorf("unknown: %q", got)
	}
	delete(r.prog.exit, dpkgAsk)
	// Off at the console stays off; off from the dashboard does not stop a repair.
	r.write(checks.HostUpdatesOffMarker, "off\n")
	if got := do(); got != hostjob.ReasonUpdatesConsole || r.ran("dpkg") {
		t.Errorf("console: %q", got)
	}
	r.write(checks.HostUpdatesOffMarker, checks.HostUpdatesPanelOff+"\n")
	if got := do(); got != hostjob.ReasonPackagesBroken {
		t.Errorf("panel: %q", got)
	}
	r.write("/etc/os-release", "ID=alpine\n")
	if got := do(); got != hostjob.ReasonUnsupported {
		t.Errorf("another system: %q", got)
	}
}

func TestRootCheck(t *testing.T) {
	r := newRepairRig(t)
	r.unit("docker.service", "inactive", "enabled")
	r.prog.out[dpkgAsk] = []string{"installed", "unpacked"}
	r.env.Doctor = func(context.Context) *checks.Report {
		return &checks.Report{Results: []checks.Result{{ID: checks.IDMemory, State: checks.Ok, Title: "Memory"}}}
	}
	_ = os.Remove(r.p(instFloor))
	before := r.snapshot()
	var c hostpanel.RootCheck
	code, res, err := r.run(`{"id":"` + jobID + `","job":"check.run"}`)
	if code != 0 || err != nil || json.Unmarshal(res.Data, &c) != nil {
		t.Fatalf("%d %+v %v", code, res, err)
	}
	if !c.Compared || !slices.Equal(c.Differs, []string{hostjob.PartFloor}) || c.Packages != hostjob.PackagesInterrupted || !c.DockerStopped || len(c.Results) != 1 {
		t.Errorf("%+v", c)
	}
	if after := r.snapshot(); after != before {
		t.Errorf("a check changed the server:\n%s\n---\n%s", before, after)
	}
	if r.record() != nil {
		t.Error("a check is in the record of jobs")
	}
	// The real one leaves out what reads ServerDock's data.
	rep := checks.Run(context.Background(), checks.Env{Mode: checks.ModeDoctor, Omit: checks.OwnIDs()})
	for _, x := range rep.Results {
		if slices.Contains(checks.OwnIDs(), x.ID) {
			t.Errorf("%s ran as root", x.ID)
		}
	}
	var own []string
	for _, x := range ownChecks(r.p(instData))(context.Background()) {
		own = append(own, x.ID)
	}
	if !slices.Equal(own, []string{checks.IDDataModes, checks.IDAgentToken}) {
		t.Errorf("the service's own: %v", own)
	}
}

// rewriteTo sends every request to the test's release server: a repair knows no other place
// than the release page, and that is asserted here.
func rewriteTo(t *testing.T, base string, next http.RoundTripper) http.RoundTripper {
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	return roundTrip(func(req *http.Request) (*http.Response, error) {
		const page = "/Docker-Hunterpedia/serverdock"
		if req.URL.Host != "github.com" || req.URL.Scheme != "https" || !strings.HasPrefix(req.URL.Path, page+"/releases/") {
			t.Errorf("a repair asked %s", req.URL)
		}
		c := req.Clone(req.Context())
		c.URL.Host, c.Host, c.URL.Path = u.Host, u.Host, strings.TrimPrefix(req.URL.Path, page)
		return next.RoundTrip(c)
	})
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
