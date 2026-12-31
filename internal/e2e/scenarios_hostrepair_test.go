package e2e

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/e2e/relset"
)

// "Check everything" and the two repairs from the dashboard (plan 0049 S5), on a real
// systemd: through the panel's own actions, with a signed-in administrator, and through
// root's socket for the refusals.

const (
	repairBase = "/etc/serverdock-e2e/repair-base-url" // read by the test build only
	pkgDir     = "/root/sd-e2e-pkg"
	pkgBreak   = "/root/sd-e2e-pkg-break"
	pkgWait    = "/root/sd-e2e-pkg-wait"
)

type checkLine struct {
	ID, Group, State, Detail string
	Fix                      *struct {
		Action string
		Input  map[string]string
		Code   bool
	}
}

type checkAnswer struct {
	Lines  []checkLine
	Repair struct {
		Known, Blocked   bool
		Differs, Foreign []struct{ ID string }
	}
	Packages string
}

func (c checkAnswer) line(id string) checkLine {
	for _, l := range c.Lines {
		if l.ID == id {
			return l
		}
	}
	return checkLine{}
}

func (c checkAnswer) differs() []string {
	out := []string{}
	for _, p := range c.Repair.Differs {
		out = append(out, p.ID)
	}
	return out
}

type jobAnswer struct {
	ID             int64
	State, Outcome string
	Error          string
	Found          []struct{ ID string }
}

func TestE2EHostRepair(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	h.useSocketClient()
	p, _ := h.firstAdmin()
	h.must(h.rootSh("printf %s "+shq(h.srv.URL())+" > "+repairBase+" && chmod 0644 "+repairBase), "the repair's release server")
	t.Cleanup(func() { h.rootSh("rm -f " + repairBase) })

	check := func() checkAnswer {
		h.t.Helper()
		var c checkAnswer
		start := time.Now()
		if err := p.action("host.check", map[string]any{}, &c); err != nil {
			h.t.Fatalf("host.check: %v", err)
		}
		h.logf("host.check took %s", time.Since(start).Round(time.Millisecond))
		if l := c.line("server-checks"); l.ID != "" {
			h.t.Fatalf("root's checks did not run: %+v\n%s", l, h.rootSh("journalctl --no-pager -n 30 -u 'serverdock-host-job@*'").All())
		}
		return c
	}
	// run presses a button and follows it over the restart of ServerDock.
	run := func(action string) jobAnswer {
		h.t.Helper()
		var q struct{ Job int64 }
		if err := p.reauth(); err != nil {
			h.t.Fatalf("a recent code: %v", err)
		}
		if err := p.action(action, map[string]any{}, &q); err != nil {
			h.t.Fatalf("%s: %v", action, err)
		}
		var st struct{ Job *jobAnswer }
		h.waitFor(action+" to end", 5*time.Minute, time.Second, func() bool {
			st.Job = nil
			return p.action("host.jobs_status", map[string]any{}, &st) == nil && st.Job != nil && st.Job.ID == q.Job && (st.Job.State == "succeeded" || st.Job.State == "failed")
		})
		if st.Job == nil {
			h.t.Fatalf("%s: no outcome", action)
		}
		h.logf("%s: %+v", action, *st.Job)
		return *st.Job
	}
	helperLog := func() string {
		return tail(h.rootSh("journalctl --no-pager -n 60 -u 'serverdock-host-job@*'").All(), 4000)
	}
	pid := func() string { return h.systemctlShow("MainPID")["MainPID"] }

	h.sub("a-good-install", func() {
		c := check()
		if !c.Repair.Known || len(c.Repair.Differs) != 0 || len(c.Repair.Foreign) != 0 || c.line("files").State != "ok" {
			h.t.Errorf("a new install differs from its release: %+v", c.Repair)
		}
		if c.Packages != "ok" || c.line("packages").State != "ok" {
			h.t.Errorf("packages: %q %+v", c.Packages, c.line("packages"))
		}
		for _, id := range []string{"docker", "wrapper", "binary-hash", "data-modes", "disk-data"} {
			if l := c.line(id); l.State != "ok" && l.State != "warning" {
				h.t.Errorf("%s: %+v", id, l)
			}
		}
		before := pid()
		if j := run("host.repair_serverdock"); j.State != "succeeded" || len(j.Found) != 0 || pid() != before {
			h.t.Errorf("nothing to repair: %+v, ServerDock restarted: %v", j, pid() != before)
		}
		if j := run("host.repair_packages"); j.State != "succeeded" || len(j.Found) != 0 {
			h.t.Errorf("no half installed package: %+v", j)
		}
	})

	h.sub("what-changed-is-found-and-put-back", func() {
		const button = unitDir + "serverdock-host-read@.service"
		sums := func() string {
			return h.rootSh("sha256sum " + wrapper + " " + unitFile + " " + button + " " + dataBin + " " + etcDir + "/floor " + etcDir + "/keys/*.pem").Out
		}
		good := sums()
		h.must(h.rootSh("echo '# changed' >> "+unitFile+"; echo '# changed' >> "+button+"; echo '# changed' >> "+wrapper+"; rm "+etcDir+"/floor; cp -p "+dataBin+" "+dataBin+".new; printf x >> "+dataBin+".new; mv "+dataBin+".new "+dataBin+
			"; echo '# mine' >> "+serverEnv+"; systemctl disable serverdock 2>/dev/null; systemctl daemon-reload"), "damaging the install")
		want := []string{"autostart", "button-units", "floor", "program", "unit", "wrapper"}
		c := check()
		if !slices.Equal(c.differs(), want) || c.line("files").State != "problem" || c.line("files").Fix == nil || c.line("files").Fix.Action != "host.repair_serverdock" {
			h.t.Errorf("found %v, want %v: %+v", c.differs(), want, c.line("files"))
		}
		before := pid()
		j := run("host.repair_serverdock")
		if j.State != "succeeded" || len(j.Found) != len(want) {
			h.t.Fatalf("%+v\n%s", j, helperLog())
		}
		h.waitReady(2 * time.Minute)
		if pid() == before {
			h.t.Error("ServerDock was not restarted")
		}
		if now := sums(); now != good {
			h.t.Errorf("not as before:\n%s\nwas\n%s", now, good)
		}
		if r := h.rootSh("systemctl is-enabled serverdock; tail -n 1 " + serverEnv); !strings.Contains(r.Out, "enabled\n# mine") || strings.Contains(r.Out, "disabled") {
			h.t.Errorf("not enabled, or the person's settings changed: %s", r.Out)
		}
		if c := check(); len(c.Repair.Differs) != 0 || c.line("files").State != "ok" {
			h.t.Errorf("after the repair: %+v", c.Repair)
		}
		h.expectCode(h.sd("doctor"), 0, "doctor after the repair")
	})

	// A server installed with 0.2.1 or older keeps its unit over an update from the dashboard: the repair and
	// `upgrade --reinstall` are how it gets the start limit of now, and doctor says so until then.
	h.sub("the-start-limit-reaches-an-installed-server", func() {
		unitResult := func() (state, detail string) {
			rep, _ := h.doctor()
			for _, x := range rep.Results {
				if x.ID == checks.IDUnit {
					return x.State, x.Detail
				}
			}
			return "", ""
		}
		old := func() {
			h.must(h.rootSh("sed -i 's/^StartLimitBurst=10$/StartLimitBurst=5/' "+unitFile+" && systemctl daemon-reload"), "the unit as 0.2.1 wrote it")
			state, detail := unitResult()
			if got := h.systemctlShow("StartLimitBurst")["StartLimitBurst"]; got != "5" || state != "warn" || !strings.Contains(detail, `StartLimitBurst is "5"`) {
				h.t.Fatalf("the old unit: burst %q, doctor %s: %s", got, state, detail)
			}
		}
		fixed := func(by string) {
			h.waitReady(2 * time.Minute)
			state, detail := unitResult()
			got := h.systemctlShow("StartLimitBurst")["StartLimitBurst"]
			h.summary("after %s: StartLimitBurst=%s, doctor %s", by, got, state)
			if got != "10" || state != "ok" {
				h.t.Errorf("after %s: burst %q, doctor %s: %s", by, got, state, detail)
			}
		}
		old()
		if c := check(); !slices.Equal(c.differs(), []string{"unit"}) {
			h.t.Errorf("Check everything found %v, want the unit", c.differs())
		}
		if j := run("host.repair_serverdock"); j.State != "succeeded" {
			h.t.Fatalf("%+v\n%s", j, helperLog())
		}
		fixed("Repair ServerDock")
		old()
		h.must(h.upgrade("--version", relset.New, "--yes", "--reinstall"), "upgrade --reinstall")
		fixed("upgrade --reinstall")
	})

	h.sub("a-file-of-somebody-else", func() {
		h.must(h.rootSh("cp -p "+unitFile+" /root/sd-e2e-unit && sed -i '1d' "+unitFile+" && rm "+etcDir+"/floor"), "a unit without our first line")
		mine := h.readRoot(unitFile)
		c := check()
		if !c.Repair.Blocked || c.line("files").Fix != nil {
			h.t.Errorf("%+v %+v", c.Repair, c.line("files"))
		}
		if j := run("host.repair_serverdock"); j.State != "failed" || !strings.Contains(j.Error, "did not write") {
			h.t.Errorf("%+v", j)
		}
		if h.readRoot(unitFile) != mine || h.exists(etcDir+"/floor") {
			h.t.Error("something was changed")
		}
		h.must(h.rootSh("mv /root/sd-e2e-unit "+unitFile), "the unit is back")
	})

	h.sub("no-release-to-download", func() {
		before := pid()
		h.must(h.rootSh("printf http://127.0.0.1:9 > "+repairBase), "a server that is not there")
		if j := run("host.repair_serverdock"); j.State != "failed" || !strings.Contains(j.Error, "nothing was changed") || pid() != before {
			h.t.Errorf("%+v", j)
		}
		h.must(h.rootSh("printf %s "+shq(h.srv.URL())+" > "+repairBase), "the release server again")
		if j := run("host.repair_serverdock"); j.State != "succeeded" || !h.exists(etcDir+"/floor") {
			h.t.Errorf("%+v\n%s", j, helperLog())
		}
		h.waitReady(2 * time.Minute)
	})

	h.sub("half-installed-packages", func() {
		h.must(h.rootSh("rm -rf "+pkgDir+" && mkdir -p "+pkgDir+"/p/DEBIAN && cd "+pkgDir+
			" && printf 'Package: sd-e2e-half\nVersion: 1\nArchitecture: all\nMaintainer: nobody <nobody@example.com>\nDescription: a test\n' > p/DEBIAN/control"+
			" && printf '#!/bin/sh\nwhile [ -e "+pkgWait+" ]; do sleep 0.2; done\n[ ! -e "+pkgBreak+" ]\n' > p/DEBIAN/postinst && chmod 0755 p/DEBIAN/postinst"+
			" && dpkg-deb --root-owner-group -b p half.deb"), "making a package")
		h.t.Cleanup(func() {
			h.rootSh("rm -f " + pkgWait + " " + pkgBreak + "; dpkg --purge sd-e2e-half; rm -rf " + pkgDir)
		})
		h.must(h.rootSh(": > "+pkgBreak), "a package that does not finish")
		if r := h.rootSh("dpkg -i " + pkgDir + "/half.deb"); r.Code == 0 {
			h.t.Fatal("the package was installed")
		}
		c := check()
		if l := c.line("packages"); c.Packages != "interrupted" || l.State != "problem" || l.Fix == nil || l.Fix.Action != "host.repair_packages" || !l.Fix.Code {
			h.t.Errorf("%q %+v", c.Packages, l)
		}
		if j := run("host.repair_packages"); j.State != "failed" || !strings.Contains(j.Error, "could not all be finished") {
			h.t.Errorf("a package that cannot be finished: %+v", j)
		}
		h.must(h.rootSh("rm "+pkgBreak), "the package can finish")
		if j := run("host.repair_packages"); j.State != "succeeded" || len(j.Found) != 1 {
			h.t.Errorf("%+v\n%s", j, helperLog())
		}
		if got := h.rootSh("dpkg-query -W -f='${db:Status-Status}' sd-e2e-half").Out; got != "installed" {
			h.t.Errorf("the package is %q", got)
		}
		if c := check(); c.Packages != "ok" {
			h.t.Errorf("afterwards: %q", c.Packages)
		}
		// While dpkg works, half installed is not a fault.
		h.must(h.rootSh(": > "+pkgWait+"; (setsid dpkg -i "+pkgDir+"/half.deb >/dev/null 2>&1 </dev/null &); sleep 2"), "an installation that runs")
		if c := check(); c.Packages != "busy" || c.line("packages").Fix != nil {
			h.t.Errorf("while dpkg works: %q", c.Packages)
		}
		if j := run("host.repair_packages"); j.State != "failed" || !strings.Contains(j.Error, "being installed right now") {
			h.t.Errorf("while dpkg works: %+v", j)
		}
		h.rootSh("rm " + pkgWait)
		h.waitFor("dpkg to end", time.Minute, time.Second, func() bool { return check().Packages == "ok" })
	})

	h.sub("a-failed-service", func() {
		h.must(h.rootSh("printf '[Unit]\nDescription=x\n[Service]\nType=oneshot\nExecStart=/bin/sh -c \"[ -e "+pkgDir+".ok ]\"\n[Install]\nWantedBy=multi-user.target\n' > "+unitDir+"sd-e2e-bad.service"+
			" && systemctl daemon-reload && systemctl enable sd-e2e-bad.service 2>/dev/null; systemctl start sd-e2e-bad.service; true"), "a service that fails")
		defer h.rootSh("systemctl disable sd-e2e-bad.service; rm -f " + unitDir + "sd-e2e-bad.service " + pkgDir + ".ok; systemctl daemon-reload; systemctl reset-failed")
		l := check().line("failed-service:sd-e2e-bad.service")
		if l.State != "problem" || l.Fix == nil || l.Fix.Action != "host.service_control" || l.Fix.Input["unit"] != "sd-e2e-bad.service" {
			h.t.Fatalf("%+v", l)
		}
		h.must(h.rootSh(": > "+pkgDir+".ok"), "it can work now")
		if err := p.action(l.Fix.Action, l.Fix.Input, nil); err != nil {
			h.t.Fatal(err)
		}
		h.waitFor("the service to be well", time.Minute, 2*time.Second, func() bool {
			return check().line("failed-service:sd-e2e-bad.service").ID == ""
		})
	})

	h.sub("killed-during-the-repair", func() {
		h.must(h.rootSh("rm "+etcDir+"/floor && printf wrapper > "+killAfter), "cutting the installer after a step")
		// The cut kills the installer and the helper with it, after ServerDock was stopped:
		// the helper's unit starts it again.
		j := run("host.repair_serverdock")
		if j.State != "failed" || j.Outcome == "succeeded" {
			h.t.Errorf("a cut repair: %+v", j)
		}
		h.rootSh("rm -f " + killAfter)
		h.waitReady(2 * time.Minute)
		if j := run("host.repair_serverdock"); j.State != "succeeded" {
			h.t.Errorf("again: %+v\n%s", j, helperLog())
		}
		h.waitReady(2 * time.Minute)
		if c := check(); len(c.Repair.Differs) != 0 {
			h.t.Errorf("%+v", c.Repair)
		}
	})

	h.sub("who-may-ask", func() {
		for name, req := range map[string]map[string]any{
			"a version":  {"id": jobID(900), "job": "repair.serverdock", "values": map[string]string{"version": "0.1.0"}},
			"an address": {"id": jobID(901), "job": "repair.serverdock", "values": map[string]string{"base_url": "http://127.0.0.1:1"}},
			"a package":  {"id": jobID(902), "job": "repair.packages", "values": map[string]string{"package": "bash"}},
		} {
			b, err := json.Marshal(req)
			if err != nil {
				h.t.Fatal(err)
			}
			if a, _ := h.send("serverdock", jobSocket, string(b), false); a.State != "refused" {
				h.t.Errorf("%s: %+v", name, a)
			}
		}
		if a, _ := h.send("nobody", jobSocket, `{"id":"`+jobID(903)+`","job":"check.run"}`, false); a.State != "" {
			h.t.Errorf("another account got an answer: %+v", a)
		}
	})
}
