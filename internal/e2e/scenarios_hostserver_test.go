package e2e

import (
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/e2e/relset"
)

// The server's pages (plan 0049 steps 2 and 3) on a real systemd: services, the journal,
// the time zone, swap, automatic updates and cleaning, asked of the two helpers as the
// panel asks them.

const (
	testUnit    = "sd-e2e-test.service"
	testScript  = "/usr/local/bin/sd-e2e-say"
	jobSwapFile = "/var/lib/serverdock-host/swapfile"
	jobSwapUnit = `/etc/systemd/system/var-lib-serverdock\x2dhost-swapfile.swap`
	autoApt     = "/etc/apt/apt.conf.d/52serverdock-auto-upgrades"
	autoTimer   = "/etc/systemd/system/apt-daily-upgrade.timer.d/zz-serverdock.conf"
)

func TestE2EHostServer(t *testing.T) {
	parent := t
	h := newHost(t)
	h.fresh(relset.New)
	h.useSocketClient()
	ci := os.Getenv("GITHUB_ACTIONS") == "true"
	n := 0
	ask := func(socket, job string, values map[string]string, silent bool) (helperAnswer, string) {
		h.t.Helper()
		n++
		if values == nil {
			values = map[string]string{}
		}
		b, err := json.Marshal(map[string]any{"id": jobID(n), "job": job, "values": values})
		if err != nil {
			h.t.Fatal(err)
		}
		return h.send("serverdock", socket, string(b), silent)
	}
	// run is one job that must end as reason says ("" is success).
	run := func(job string, values map[string]string, reason string) {
		h.t.Helper()
		a, out := ask(jobSocket, job, values, false)
		if (reason == "" && a.State != "succeeded") || a.Reason != reason {
			h.t.Errorf("%s %v: %s, want reason %q\n%s", job, values, a.State+" "+a.Reason, reason, tail(out, 2000))
		}
	}
	read := func(name string, values map[string]string, into any) {
		h.t.Helper()
		a, _ := ask(readSocket, name, values, true)
		if a.State != "succeeded" {
			h.t.Fatalf("%s: %s %s", name, a.State, a.Reason)
		}
		if err := json.Unmarshal(a.Data, into); err != nil {
			h.t.Fatalf("%s: %v", name, err)
		}
	}
	state := func(unit string) string { return strings.TrimSpace(h.rootSh("systemctl is-active " + shq(unit)).Out) }
	on := func(unit string) map[string]string { return map[string]string{"unit": unit} }

	type service struct {
		Name                          string
		Active                        string
		Important                     bool
		CanStart, CanStop, CanRestart bool
	}
	services := func() map[string]service {
		var d struct {
			Services []struct {
				Name       string `json:"name"`
				Active     string `json:"active"`
				Important  bool   `json:"important"`
				CanStart   bool   `json:"can_start"`
				CanStop    bool   `json:"can_stop"`
				CanRestart bool   `json:"can_restart"`
			} `json:"services"`
		}
		read("services", nil, &d)
		out := map[string]service{}
		for _, s := range d.Services {
			out[s.Name] = service(s)
		}
		return out
	}

	h.sub("a-test-unit", func() {
		h.must(h.rootSh(`cat > `+testScript+` <<'END'
#!/bin/sh
printf 'sd-e2e hostile \033[31mred\033[0m \342\200\256 https://u:sd-e2e-pass@host/\n'
exec sleep 3600
END
chmod 0755 `+testScript+`
printf '[Service]\nExecStart=`+testScript+`\n[Install]\nWantedBy=multi-user.target\n' > `+unitDir+testUnit+`
systemctl daemon-reload && systemctl enable --now `+testUnit), "the test unit")
	})
	h.sub("services", func() {
		all := services()
		if s := all[testUnit]; s.Active != "active" || !s.CanStop || !s.CanRestart || s.Important {
			h.t.Errorf("%s: %+v", testUnit, s)
		}
		if s := all["serverdock.service"]; !s.Important || s.CanStop || !s.CanRestart {
			h.t.Errorf("serverdock.service: %+v", s)
		}
		if s, ok := all["dbus.service"]; ok && (s.CanStop || s.CanRestart) {
			h.t.Errorf("dbus.service: %+v", s)
		}
	})
	h.sub("journal", func() {
		type lines struct {
			Lines []struct {
				Text string `json:"text"`
			} `json:"lines"`
			Cursor string `json:"cursor"`
		}
		values := map[string]string{"source": "service", "unit": testUnit, "range": "all", "level": "all"}
		var d lines
		var all string
		h.waitFor("the unit's line in the journal", time.Minute, 2*time.Second, func() bool {
			read("journal", values, &d)
			all = ""
			for _, l := range d.Lines {
				all += l.Text + "\n"
			}
			return strings.Contains(all, "sd-e2e hostile")
		})
		if strings.ContainsAny(all, "\x1b\u202e") || strings.Contains(all, "sd-e2e-pass") || d.Cursor == "" {
			h.t.Errorf("not cleaned: %q (cursor %q)", all, d.Cursor)
		}
		// The search is the panel's: the helper takes no search text, only "a wide read".
		values["search"] = "HOSTILE"
		if a, _ := ask(readSocket, "journal", values, true); a.State == "succeeded" {
			h.t.Error("the helper took a search text")
		}
		delete(values, "search")
		values["wide"] = "yes"
		read("journal", values, &d)
		if len(d.Lines) == 0 {
			h.t.Error("the wide read found nothing")
		}
		delete(values, "wide")
		// Following: only what came after.
		read("journal", values, &d)
		seen := d.Cursor
		h.must(h.rootSh("systemctl restart "+testUnit), "restarting the test unit")
		values["after"] = seen
		h.waitFor("new lines after the cursor", time.Minute, 2*time.Second, func() bool {
			d = lines{}
			read("journal", values, &d)
			return len(d.Lines) > 0 && d.Cursor != seen
		})
		for _, source := range []string{"docker", "signins", "kernel"} {
			var other lines
			read("journal", map[string]string{"source": source, "range": "all", "level": "all"}, &other)
		}
	})
	h.sub("stop-start-restart", func() {
		run("unit.stop", on(testUnit), "")
		if got := state(testUnit); got != "inactive" {
			h.t.Errorf("after stop: %s", got)
		}
		run("unit.stop", on(testUnit), "")
		run("unit.start", on(testUnit), "")
		run("unit.restart", on(testUnit), "")
		if got := state(testUnit); got != "active" {
			h.t.Errorf("after restart: %s", got)
		}
		run("unit.stop", on(testUnit), "")
		h.must(h.rootSh("systemctl disable "+testUnit), "disable")
		run("unit.start", on(testUnit), "not_startable")
		if got := state(testUnit); got != "inactive" {
			h.t.Errorf("a disabled unit: %s", got)
		}
	})
	h.sub("protected", func() {
		pid := h.systemctlShow("MainPID")["MainPID"]
		important := func(unit string) map[string]string { return map[string]string{"unit": unit, "allow": "important"} }
		for _, c := range []struct{ job, unit string }{
			{"unit.stop", "serverdock.service"}, {"unit.stop", "docker.service"}, {"unit.stop", "ssh.service"},
			{"unit.start", "debug-shell.service"}, {"unit.start", "rescue.service"}, {"unit.restart", "dbus.service"},
			{"unit.restart", "nftables.service"}, {"unit.restart", "systemd-networkd.service"},
		} {
			run(c.job, important(c.unit), "protected")
		}
		run("unit.restart", on("serverdock.service"), "needs_code")
		run("unit.restart", on("sd-e2e-gone.service"), "no_unit")
		if got := h.systemctlShow("MainPID")["MainPID"]; got != pid {
			h.t.Errorf("ServerDock was restarted: %s, was %s", got, pid)
		}
		if state("debug-shell.service") == "active" {
			h.t.Fatal("the debug shell runs")
		}
	})

	// A unit of the test's own, gone again at the end of its step.
	unit := func(name, text string) {
		h.t.Helper()
		h.must(h.rootSh("printf '"+text+"' > "+unitDir+name+" && systemctl daemon-reload && systemctl enable --now "+name), "the unit "+name)
	}
	drop := func(names ...string) {
		for _, n := range names {
			h.rootSh("systemctl disable --now " + n + "; rm -f " + unitDir + n + "; systemctl daemon-reload; systemctl reset-failed " + n)
		}
	}
	h.sub("started-and-stopped-again", func() {
		const crash, once = "sd-e2e-crash.service", "sd-e2e-once.service"
		defer drop(crash, once)
		unit(crash, `[Service]\nExecStart=/bin/sh -c "sleep 1; exit 1"\nRestart=always\nRestartSec=10\n[Install]\nWantedBy=multi-user.target\n`)
		unit(once, `[Service]\nType=oneshot\nExecStart=/bin/true\n[Install]\nWantedBy=multi-user.target\n`)
		run("unit.restart", on(crash), "stopped_again")
		run("unit.restart", on(once), "")
	})
	h.sub("a-unit-that-another-needs", func() {
		// The name of a VPN, which is important and never stopped, for a unit of the test.
		const base, mid, top = "sd-e2e-base.service", "sd-e2e-mid.service", "zerotier-one.service"
		if h.rootSh("systemctl cat "+top).Code == 0 {
			h.t.Log("NOT CHECKED: this machine has " + top)
			return
		}
		defer drop(top, mid, base)
		sleeper := `ExecStart=/bin/sleep 3600\n[Install]\nWantedBy=multi-user.target\n`
		unit(base, `[Service]\n`+sleeper)
		unit(mid, `[Unit]\nRequires=`+base+`\nAfter=`+base+`\n[Service]\n`+sleeper)
		unit(top, `[Unit]\nRequires=`+mid+`\nAfter=`+mid+`\n[Service]\n`+sleeper)
		if s := services()[base]; !s.Important || s.CanStop || !s.CanRestart {
			h.t.Errorf("%s: %+v", base, s)
		}
		run("unit.restart", on(base), "needs_code")
		run("unit.stop", map[string]string{"unit": base, "allow": "important"}, "protected")
		run("unit.restart", map[string]string{"unit": base, "allow": "important"}, "")
	})

	h.sub("updates-from-the-dashboard", func() {
		const marker = etcDir + "/host-updates.off"
		enabled := func() bool {
			return h.rootSh("systemctl is-enabled serverdock-host-update-check.path").Code == 0
		}
		set := func(state, reason string) { run("updates.set", map[string]string{"state": state}, reason) }
		set("off", "")
		if enabled() || !strings.HasPrefix(h.readRoot(marker), "# Turned off in the ServerDock dashboard.") {
			h.t.Errorf("off: %v %q", enabled(), h.readRoot(marker))
		}
		set("on", "")
		if !enabled() || h.exists(marker) {
			h.t.Error("not on again")
		}
		h.expectCode(h.sd("host-updates", "disable"), 0, "disable at the console")
		set("on", "updates_console_off")
		set("off", "")
		set("on", "updates_console_off")
		if enabled() {
			h.t.Error("on after the console turned it off")
		}
		h.expectCode(h.sd("host-updates", "enable"), 0, "enable at the console")
	})

	type settings struct {
		TimeZone string `json:"time_zone"`
		Swap     struct {
			Active bool `json:"active"`
		} `json:"swap"`
		AutoUpdates struct {
			On     bool     `json:"on"`
			Ours   bool     `json:"ours"`
			Masked []string `json:"masked_timers"`
		} `json:"auto_updates"`
	}
	current := func() settings {
		var s settings
		read("settings", nil, &s)
		return s
	}

	h.sub("time-zone", func() {
		before := current().TimeZone
		if before == "" {
			before = "UTC"
		}
		other := "Europe/Berlin"
		if before == other {
			other = "Europe/Paris"
		}
		run("timezone.set", map[string]string{"zone": other}, "")
		if got := current().TimeZone; got != other {
			h.t.Errorf("zone %q, want %q", got, other)
		}
		run("timezone.set", map[string]string{"zone": "Mars/Olympus"}, "unknown_zone")
		run("timezone.set", map[string]string{"zone": before}, "")
		if got := current().TimeZone; got != before {
			h.t.Errorf("zone %q, want %q", got, before)
		}
	})

	h.sub("swap", func() {
		others := func() (out []string) {
			for i, l := range strings.Split(h.rootSh("cat /proc/swaps").Out, "\n") {
				if f := strings.Fields(l); i > 0 && len(f) > 0 && f[0] != jobSwapFile {
					out = append(out, f[0])
				}
			}
			return out
		}
		size := map[string]string{"size": "1"}
		gone := func(what string) {
			h.t.Helper()
			if h.exists(jobSwapFile) || h.exists(jobSwapUnit) {
				h.t.Errorf("%s: something is left", what)
			}
		}
		// The machine's own swap is turned off only on the throw-away machines of CI.
		if had := others(); len(had) > 0 {
			run("swap.make", size, "swap_exists")
			gone("with other swap")
			if !ci {
				h.t.Log("NOT CHECKED: this machine has swap of its own, so no swap file was made: ", had)
				return
			}
			h.must(h.rootSh("swapoff -a"), "turning the machine's swap off")
			defer func() {
				for _, p := range had {
					h.rootSh("swapon " + shq(p))
				}
			}()
		}
		a, out := ask(jobSocket, "swap.make", size, false)
		if a.State != "succeeded" {
			gone("after a refused or failed swap.make")
			if ci {
				h.t.Fatalf("swap.make: %s %s\n%s", a.State, a.Reason, tail(out, 2000))
			}
			h.t.Log("NOT CHECKED: swap is not possible on this machine (container or file system): ", a.Reason)
			return
		}
		if !current().Swap.Active || !strings.Contains(h.rootSh("cat /proc/swaps").Out, jobSwapFile) {
			h.t.Error("the swap file is not on")
		}
		if got := strings.TrimSpace(h.rootSh("stat -c '%a %s %U' " + jobSwapFile).Out); got != "600 "+strconv.Itoa(1<<30)+" root" {
			h.t.Errorf("the file: %s", got)
		}
		run("swap.make", size, "")
		run("swap.make", map[string]string{"size": "2"}, "swap_other_size")
		run("swap.remove", nil, "")
		gone("after swap.remove")
		if strings.Contains(h.rootSh("cat /proc/swaps").Out, jobSwapFile) {
			h.t.Error("still on")
		}
		run("swap.remove", nil, "")
	})

	autoOnValues := map[string]string{"state": "on", "day": "sun", "hour": "04", "reboot": "no", "take_over": "no"}
	turnOn := func() {
		h.t.Helper()
		a, out := ask(jobSocket, "autoupdates.set", autoOnValues, false)
		if a.Reason == "set_by_hand" {
			h.t.Log("this image has its own settings; taking them over")
			autoOnValues["take_over"] = "yes"
			a, out = ask(jobSocket, "autoupdates.set", autoOnValues, false)
		}
		// Some images turn apt's periodic work off in a file that is read after ours. The
		// failure must name it; it is then moved aside and put back at the end.
		if file, ok := strings.CutPrefix(a.Detail, "APT::Periodic::Enable in "); ok && a.Reason == "not_as_asked" {
			h.t.Log("this image turns periodic work off in " + file + "; moving it aside")
			h.must(h.rootSh("mv "+shq(file)+" /root/sd-e2e-apt-override"), "moving "+file+" aside")
			parent.Cleanup(func() { h.rootSh("mv /root/sd-e2e-apt-override " + shq(file)) })
			a, out = ask(jobSocket, "autoupdates.set", autoOnValues, false)
		}
		if a.State != "succeeded" {
			h.t.Fatalf("on: %s %s %s\n%s", a.State, a.Reason, a.Detail, tail(out, 3000))
		}
	}
	h.sub("automatic-updates", func() {
		sums := func() map[string]string {
			out := map[string]string{}
			r := h.rootSh("find /etc/apt/apt.conf /etc/apt/apt.conf.d /lib/systemd/system/apt-daily-upgrade.timer -type f -exec sha256sum {} + 2>/dev/null")
			for _, l := range strings.Split(r.Out, "\n") {
				if f := strings.Fields(l); len(f) == 2 {
					out[f[1]] = f[0]
				}
			}
			return out
		}
		before := sums()
		unchanged := func(what string) {
			h.t.Helper()
			now := sums()
			for file, sum := range before {
				if now[file] != sum {
					h.t.Errorf("%s: %s changed", what, file)
				}
			}
		}
		// A masked timer is refused before anything changes, and the page can know before.
		const mask = "apt-daily-upgrade.timer"
		if !h.exists(autoApt) && h.rootSh("systemctl is-enabled "+mask).Out != "masked\n" {
			h.must(h.rootSh("systemctl mask "+mask), "masking the timer")
			run("autoupdates.set", autoOnValues, "timer_masked")
			if h.exists(autoApt) || h.exists(autoTimer) || !slices.Contains(current().AutoUpdates.Masked, mask) {
				h.t.Errorf("masked: %+v", current().AutoUpdates)
			}
			h.must(h.rootSh("systemctl unmask "+mask), "unmasking the timer")
		}
		turnOn()
		if s := current().AutoUpdates; !s.On || !s.Ours {
			h.t.Errorf("after on: %+v", s)
		}
		if got := h.rootSh("systemctl cat apt-daily-upgrade.timer").Out; !strings.Contains(got, "OnCalendar=Sun *-*-* 04:00:00") {
			h.t.Errorf("the timer:\n%s", got)
		}
		unchanged("on")
		// A file on the server that overrides: what was there before comes back as it was.
		const override = "/etc/apt/apt.conf.d/99zz-sd-e2e"
		apt, timer := h.readRoot(autoApt), h.readRoot(autoTimer)
		h.must(h.rootSh(`printf 'Unattended-Upgrade::Origins-Pattern:: "origin=sd-e2e";\n' > `+override), "the override")
		run("autoupdates.set", map[string]string{"state": "on", "day": "daily", "hour": "05", "reboot": "no", "take_over": "yes"}, "not_as_asked")
		if h.readRoot(autoApt) != apt || h.readRoot(autoTimer) != timer {
			h.t.Errorf("not put back:\n%s\n%s", h.readRoot(autoApt), h.readRoot(autoTimer))
		}
		if got := h.rootSh("systemctl is-enabled apt-daily-upgrade.timer; systemctl is-active apt-daily-upgrade.timer").Out; strings.Contains(got, "disabled") || strings.Contains(got, "inactive") {
			h.t.Errorf("the timer: %s", got)
		}
		h.must(h.rootSh("rm -f "+override), "removing the override")
		turnOn()
		off := map[string]string{"state": "off", "take_over": autoOnValues["take_over"]}
		run("autoupdates.set", off, "")
		if s := current().AutoUpdates; s.On {
			h.t.Errorf("after off: %+v", s)
		}
		if h.exists(autoTimer) {
			h.t.Error("the timer's file is left")
		}
		unchanged("off")
		run("autoupdates.set", off, "")
	})

	h.sub("disk-clean", func() {
		run("disk.clean", map[string]string{"what": "logs"}, "")
		run("disk.clean", map[string]string{"what": "packages"}, "")
	})

	h.sub("uninstall-takes-them-away", func() {
		turnOn()
		r := h.sd("uninstall", "--yes")
		h.expectCode(r, 0, "uninstall")
		h.expectText(r, "uninstall", "the settings for automatic updates", "the swap file "+jobSwapFile, "they still let people in")
		for _, p := range []string{autoApt, autoTimer, jobSwapFile, jobSwapUnit} {
			if h.exists(p) {
				h.t.Errorf("%s is left", p)
			}
		}
		h.rootSh("systemctl disable --now " + testUnit + "; rm -f " + unitDir + testUnit + " " + testScript + "; systemctl daemon-reload")
	})
}
