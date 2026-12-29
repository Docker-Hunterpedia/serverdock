package hostjob

import (
	"context"
	"encoding/json"
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// answers makes both helpers give fixed data.
func (r *rig) answers(root RootCheck, services ServicesData) {
	r.t.Helper()
	r.helper(func(req Request, conn net.Conn) {
		var v any = services
		if req.Job == RootReadCheck {
			v = root
		}
		b, _ := json.Marshal(v)
		NewAnswer(conn).Result(Result{State: StateSucceeded, Data: b})
	})
	r.d.ReadSocket = r.d.Socket
}

func line(t *testing.T, c CheckOut, id string) CheckLine {
	t.Helper()
	for _, l := range c.Lines {
		if l.ID == id {
			return l
		}
	}
	t.Fatalf("no line %s in %+v", id, c.Lines)
	return CheckLine{}
}

func fixOf(l CheckLine) string {
	if l.Fix == nil {
		return ""
	}
	return l.Fix.Action
}

func TestCheckJoinsAndFixes(t *testing.T) {
	r := newRig(t)
	r.d.Own = func(context.Context) []checks.Result {
		return []checks.Result{{ID: checks.IDDataModes, State: checks.Ok, Title: "Data"}, {ID: checks.IDAgentToken, State: checks.Skipped}}
	}
	r.answers(RootCheck{
		Compared: true, Differs: []string{PartWrapper, "no-such-part"}, Packages: PackagesInterrupted, DockerStopped: true,
		Results: []checks.Result{
			{ID: checks.IDWrapper, State: checks.Refuse, Title: "Wrapper", Detail: "changed", Fix: "do it"},
			{ID: checks.IDUnit, State: checks.Warn, Title: "Unit"},
			{ID: checks.IDDocker, State: checks.Refuse, Title: "Docker"},
			{ID: checks.IDRunning, State: checks.Warn, Title: "Running"},
			{ID: checks.IDMemory, State: checks.Unknown, Title: "Memory"},
			{ID: checks.IDSwap, State: checks.Ok, Title: "Swap", Fix: "not shown when all is well"},
			{ID: checks.IDClock, State: checks.Skipped, Title: "Clock"},
		},
	}, ServicesData{Services: []ServiceInfo{
		{Name: "good.service", Active: "active", CanRestart: true},
		{Name: "bad.service", Active: "failed", CanRestart: true},
		{Name: "docker.service", Active: "failed", CanRestart: true},
		{Name: "nftables.service", Active: "failed", CanRestart: true},
		{Name: "static.service", Active: "failed"},
		{Name: "-evil", Active: "failed", CanRestart: true},
	}})
	c := r.d.check(context.Background())
	if !c.Repair.Known || c.Repair.Blocked || len(c.Repair.Differs) != 1 || c.Repair.Differs[0].ID != PartWrapper || c.Packages != PackagesInterrupted {
		t.Errorf("%+v", c.Repair)
	}
	for id, want := range map[string]struct{ state, group, fix string }{
		"files":                           {LineProblem, GroupServerDock, ActionRepair},
		checks.IDWrapper:                  {LineProblem, GroupServerDock, ActionRepair},
		checks.IDUnit:                     {LineWarning, GroupServerDock, ""}, // the unit itself is as signed: a drop-in is a person's
		checks.IDDocker:                   {LineProblem, GroupDocker, ActionServiceImportant},
		checks.IDRunning:                  {LineWarning, GroupServerDock, ActionServiceImportant},
		checks.IDMemory:                   {LineUnknown, GroupServer, ""},
		checks.IDSwap:                     {LineOK, GroupServer, ""},
		checks.IDDataModes:                {LineOK, GroupServerDock, ""},
		"packages":                        {LineProblem, GroupServer, ActionRepairPackages},
		"failed-service:bad.service":      {LineProblem, GroupDisk, ActionService},
		"failed-service:docker.service":   {LineProblem, GroupDisk, ActionServiceImportant},
		"failed-service:nftables.service": {LineProblem, GroupDisk, ""},
		"failed-service:static.service":   {LineProblem, GroupDisk, ""},
	} {
		l := line(t, c, id)
		if l.State != want.state || l.Group != want.group || fixOf(l) != want.fix {
			t.Errorf("%s: %+v fix %q", id, l, fixOf(l))
		}
		if l.Fix != nil && l.Fix.Code != (l.Fix.Action != ActionService) {
			t.Errorf("%s says the wrong thing about the code: %+v", id, l.Fix)
		}
	}
	if line(t, c, checks.IDSwap).Advice != "" {
		t.Error("advice where all is well")
	}
	for _, l := range c.Lines {
		if strings.Contains(l.ID, "evil") || l.ID == checks.IDClock || l.ID == checks.IDAgentToken || l.State == "" || l.Title == "" {
			t.Errorf("%+v", l)
		}
	}
}

// Every fix the check names is an action, takes its input, and asks for a code as it says.
func TestEveryFixIsAnAction(t *testing.T) {
	r := newRig(t)
	reg := registry(t, r.d)
	code := map[string]bool{fixUpdatesCheck: false, fixUpdatesInstall: true, fixReboot: true} // hostupdate's
	for _, a := range reg.List() {
		code[a.Name] = a.RecentCode
	}
	fixes := []*CheckFix{&repairFix, restartFix("nginx.service", OpRestart, "x"), restartFix("docker.service", OpStart, "x"),
		{Action: ActionRepairPackages, Code: true}, {Action: fixReboot, Code: true}, {Action: fixUpdatesInstall, Code: true}, {Action: fixUpdatesCheck}}
	for _, f := range fixes {
		want, ok := code[f.Action]
		if !ok || want != f.Code {
			t.Errorf("%s: there %v, code %v, says %v", f.Action, ok, want, f.Code)
		}
	}
}

func TestFilesLine(t *testing.T) {
	for name, c := range map[string]struct {
		in         RootCheck
		state, fix string
	}{
		"not compared":         {RootCheck{Differs: []string{PartProgram}}, LineUnknown, ""},
		"the same":             {RootCheck{Compared: true}, LineOK, ""},
		"differs":              {RootCheck{Compared: true, Differs: []string{PartFloor}}, LineProblem, ActionRepair},
		"blocked":              {RootCheck{Compared: true, Differs: []string{PartFloor}, Foreign: []string{PartUnit}}, LineProblem, ""},
		"a foreign extra":      {RootCheck{Compared: true, Foreign: []string{PartShellUnits}}, LineWarning, ""},
		"differs with a guest": {RootCheck{Compared: true, Differs: []string{PartKeys}, Foreign: []string{PartUpdateUnits}}, LineProblem, ActionRepair},
	} {
		if l := filesLine(repairInfo(c.in)); l.State != c.state || fixOf(l) != c.fix || l.Detail == "" {
			t.Errorf("%s: %+v", name, l)
		}
	}
	for _, p := range parts {
		if PartText(p.ID) == "" || !ValidPart(p.ID) {
			t.Error(p)
		}
	}
}

// What did not run is unknown, never ok.
func TestCheckWithoutTheHelper(t *testing.T) {
	r := newRig(t)
	r.d.ReadSocket = "/nonexistent/read"
	c := r.d.check(context.Background())
	if c.Repair.Known || c.Packages != PackagesUnknown {
		t.Errorf("%+v", c)
	}
	for _, id := range []string{"server-checks", "failed-services", "security-updates", "reboot"} {
		l := line(t, c, id)
		if id != "reboot" && l.State != LineUnknown || l.State == LineProblem {
			t.Errorf("%+v", l)
		}
	}
	for _, s := range []string{PackagesBusy, PackagesUnknown, "", "x"} {
		if l := r.d.packagesLine(s); l.State != LineUnknown || l.Fix != nil {
			t.Errorf("%q: %+v", s, l)
		}
	}
	r.answers(RootCheck{}, ServicesData{More: true})
	if l := line(t, r.d.check(context.Background()), "failed-services"); l.State != LineUnknown {
		t.Errorf("a list that was cut: %+v", l)
	}
}

func TestRepairIsRefused(t *testing.T) {
	r := newRig(t)
	reg := registry(t, r.d)
	r.jobs.others = []jobs.RunningJob{{}}
	for _, a := range []string{ActionRepair, ActionRepairPackages} {
		if _, err := invoke(t, r, reg, a, `{}`); err == nil || !strings.Contains(err.Error(), TextOtherJobs) {
			t.Errorf("%s beside another job: %v", a, err)
		}
	}
	r.jobs.others = nil
	r.file(checks.HostUpdatesOffMarker, "off\n")
	if _, err := invoke(t, r, reg, ActionRepairPackages, `{}`); err == nil || !strings.Contains(err.Error(), TextUpdatesConsole) {
		t.Errorf("against the console: %v", err)
	}
	if l := r.d.packagesLine(PackagesInterrupted); l.Fix != nil || l.Command == "" {
		t.Errorf("%+v", l)
	}
	if len(r.q.payloads) != 0 {
		t.Error("queued")
	}
}

func TestRecordOfARepair(t *testing.T) {
	w := writer(t)
	e := entry(1)
	e.State = StateRunning
	if err := w.Begin(e); err != nil {
		t.Fatal(err)
	}
	if err := w.Found(id(1), []string{PartFloor, PartUnit}); err != nil {
		t.Fatal(err)
	}
	if err := w.Found(id(2), nil); err == nil {
		t.Error("a job that is not there")
	}
	rec, err := load(w)
	if err != nil || !slices.Equal(rec.Jobs[0].Found, []string{PartFloor, PartUnit}) || rec.Jobs[0].State != StateRunning {
		t.Fatalf("%+v %v", rec, err)
	}
	rec.Jobs[0].Found = []string{"<b>"}
	if rec.valid() == nil {
		t.Error("a part nobody knows")
	}
	for _, reason := range []string{ReasonDownload, ReasonUnfinished, ReasonStillDiffers, ReasonNoCompare, ReasonPackagesBroken} {
		if s := reasonText(JobRepair, reason); s == "" || s == reasonText(JobRepair, "no such reason") {
			t.Errorf("%s: %q", reason, s)
		}
	}
	if s := failureText(JobRepair, ReasonForeignFile, PartWrapper); !strings.Contains(s, "/usr/local/bin/serverdock") {
		t.Error(s)
	}
}
