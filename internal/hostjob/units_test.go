package hostjob

import (
	"encoding/json"
	"strings"
	"testing"
)

// D5: what may be done to which unit, under every name it has.
func TestJudge(t *testing.T) {
	unit := func(id string, names ...string) Unit {
		return Unit{ID: id, Names: append([]string{id}, names...), Load: "loaded", Active: "active", FileState: "enabled",
			Fragment: "/lib/systemd/system/" + id}
	}
	idle := func(u Unit, state string) Unit { u.Active, u.FileState = "inactive", state; return u }
	for _, c := range []struct {
		name string
		u    Unit
		ask  string
		op   string
		want string
	}{
		{"a normal unit", unit("nginx.service"), "", OpStop, ""},
		{"a timer", unit("logrotate.timer"), "", OpRestart, ""},
		{"an option", unit("nginx.service"), "-H", OpStop, ReasonNoUnit},
		{"a path", unit("nginx.service"), "../x.service", OpStop, ReasonNoUnit},
		{"not there", Unit{ID: "x.service", Load: "not-found"}, "x.service", OpStart, ReasonNoUnit},
		{"masked", Unit{ID: "x.service", Load: "masked", Fragment: "/dev/null"}, "x.service", OpStart, ReasonNoUnit},
		{"not from a file", Unit{ID: "x.service", Load: "loaded", Active: "active"}, "x.service", OpRestart, ReasonNoUnit},
		{"nothing known", Unit{}, "x.service", OpStop, ReasonNoUnit},
		{"debug-shell, static", idle(unit("debug-shell.service"), "static"), "", OpStart, ReasonProtected},
		{"debug-shell, enabled", unit("debug-shell.service"), "", OpStart, ReasonProtected},
		{"rescue", unit("rescue.service"), "", OpStart, ReasonProtected},
		{"the power", unit("systemd-poweroff.service"), "", OpStart, ReasonProtected},
		{"a static unit at rest", idle(unit("x.service"), "static"), "", OpStart, ReasonNotStartable},
		{"a disabled unit at rest", idle(unit("x.service"), "disabled"), "", OpRestart, ReasonNotStartable},
		{"a generated unit at rest", idle(unit("x.service"), "generated"), "", OpStart, ReasonNotStartable},
		{"an indirect unit at rest", idle(unit("x.service"), "indirect"), "", OpStart, ReasonNotStartable},
		{"enabled at rest", idle(unit("x.service"), "enabled"), "", OpStart, ""},
		{"disabled but running", func() Unit { u := unit("x.service"); u.FileState = "disabled"; return u }(), "", OpRestart, ""},
		{"disabled but failed", func() Unit { u := idle(unit("x.service"), "disabled"); u.Active = "failed"; return u }(), "", OpStart, ""},
		{"on the short list", idle(unit("cron.service"), "disabled"), "", OpStart, ""},
		{"the firewall", unit("ufw.service"), "", OpRestart, ReasonProtected},
		{"the firewall's alias", unit("netfilter-persistent.service", "iptables.service"), "iptables.service", OpStop, ReasonProtected},
		{"an alias of the firewall", unit("harmless.service", "nftables.service"), "harmless.service", OpStart, ReasonProtected},
		{"the bus", unit("dbus.service"), "", OpRestart, ReasonProtected},
		{"the network", unit("systemd-networkd.service"), "", OpRestart, ReasonProtected},
		{"a person's session", unit("user@1000.service"), "", OpStop, ReasonProtected},
		{"our helper", unit("serverdock-host-job@1.service"), "", OpStop, ReasonProtected},
		{"stopping ServerDock", unit("serverdock.service"), "", OpStop, ReasonProtected},
		{"starting ServerDock", unit("serverdock.service"), "", OpStart, ReasonProtected},
		{"restarting ServerDock", unit("serverdock.service"), "", OpRestart, ""},
		{"stopping Docker", unit("docker.service"), "", OpStop, ReasonProtected},
		{"restarting Docker", unit("docker.service"), "", OpRestart, ""},
		{"stopping SSH", unit("ssh.service", "sshd.service"), "sshd.service", OpStop, ReasonProtected},
		{"stopping SSH by another name", unit("x.service", "sshd.service"), "x.service", OpStop, ReasonProtected},
		{"restarting SSH", unit("ssh.service"), "", OpRestart, ""},
		{"stopping one SSH connection", unit("ssh@1.service"), "", OpStop, ReasonProtected},
		{"stopping a VPN", unit("wg-quick@wg0.service"), "", OpStop, ReasonProtected},
		{"stopping another VPN", unit("openvpn-server@a.service"), "", OpStop, ReasonProtected},
		{"stopping the console", unit("getty@tty1.service"), "", OpStop, ReasonProtected},
		{"stopping journald", unit("systemd-journald.service"), "", OpStop, ReasonProtected},
		{"restarting journald", unit("systemd-journald.service"), "", OpRestart, ""},
		{"stopping the clock", unit("systemd-timesyncd.service"), "", OpStop, ""},
		{"what SSH needs", func() Unit { u := unit("x.service"); u.Holds = []string{"ssh.service"}; return u }(), "", OpStop, ReasonProtected},
		{"another verb", unit("x.service"), "", "kill", ReasonProtected},
		{"what ServerDock needs", func() Unit { u := unit("x.service"); u.Holds = []string{"serverdock.service"}; return u }(), "", OpStop, ReasonProtected},
		{"what the firewall needs", func() Unit { u := unit("x.service"); u.Holds = []string{"a.target", "ufw.service"}; return u }(), "", OpStop, ReasonProtected},
		{"restarting what Docker needs", func() Unit { u := unit("x.service"); u.Holds = []string{"docker.service"}; return u }(), "", OpRestart, ""},
	} {
		ask := c.ask
		if ask == "" {
			ask = c.u.ID
		}
		if got := Judge(c.u, ask, c.op); got != c.want {
			t.Errorf("%s: %s %s gave %q, want %q", c.name, c.op, ask, got, c.want)
		}
	}
}

func TestImportant(t *testing.T) {
	for _, n := range []string{"docker.service", "containerd.service", "serverdock.service", "ssh.service", "sshd.service", "ssh@1.service",
		"tailscaled.service", "wg-quick@wg0.service", "openvpn.service", "zerotier-one.service", "fail2ban.service", "unattended-upgrades.service",
		"apt-daily.service", "apt-daily.timer", "apt-daily-upgrade.service", "apt-daily-upgrade.timer",
		"cloudflared.service", "cloudflared@x.service", "netbird.service", "strongswan.service", "strongswan-starter.service", "rsyslog.service"} {
		if !Important(n) || !Important("alias.service", n) {
			t.Errorf("%s is not important", n)
		}
	}
	if Important("nginx.service") || Important("sshguard.service") {
		t.Error("another service is important")
	}
}

func TestJobValues(t *testing.T) {
	check := func(job, values string) bool {
		var v map[string]json.RawMessage
		if err := json.Unmarshal([]byte(values), &v); err != nil {
			t.Fatal(err)
		}
		_, _, err := CheckJob(Request{Job: job, Values: v})
		return err == nil
	}
	on := func(day, hour, reboot string) string {
		return `{"state":"on","day":"` + day + `","hour":"` + hour + `","reboot":"` + reboot + `","take_over":"no"}`
	}
	for _, c := range []struct {
		job, values string
		ok          bool
	}{
		{JobTimeZone, `{"zone":"Europe/Berlin"}`, true},
		{JobTimeZone, `{"zone":"America/Argentina/Buenos_Aires"}`, true},
		{JobTimeZone, `{"zone":"Etc/GMT+1"}`, true},
		{JobTimeZone, `{"zone":"../etc/passwd"}`, false},
		{JobTimeZone, `{"zone":"-x"}`, false},
		{JobTimeZone, `{"zone":"Europe/Berlin\nx"}`, false},
		{JobDiskClean, `{"what":"logs"}`, true},
		{JobDiskClean, `{"what":"/var"}`, false},
		{JobSwapMake, `{"size":"4"}`, true},
		{JobSwapMake, `{"size":"3"}`, false},
		{JobSwapMake, `{"size":4}`, false},
		{JobSwapMake, `{"size":"4","path":"/x"}`, false},
		{JobSwapRemove, `{}`, true},
		{JobSwapRemove, `{"path":"/swapfile"}`, false},
		{JobAutoUpdates, on("daily", "00", "no"), true},
		{JobAutoUpdates, on("sun", "23", "yes"), true},
		{JobAutoUpdates, on("sun", "24", "yes"), false},
		{JobAutoUpdates, on("sun", "4", "yes"), false},
		{JobAutoUpdates, on("Sun *-*-* 1", "04", "yes"), false},
		{JobAutoUpdates, on("sun", "04", "now"), false},
		{JobAutoUpdates, `{"state":"off","take_over":"no"}`, true},
		{JobAutoUpdates, `{"state":"off","take_over":"no","hour":"04"}`, false},
		{JobAutoUpdates, `{"state":"off"}`, false},
		{JobUnitStop, `{"unit":"x.service","allow":"important"}`, true},
		{JobUnitStop, `{"unit":"x.socket"}`, false},
		{JobUnitStop, `{"unit":"` + strings.Repeat("a", 193) + `.service"}`, false},
	} {
		if check(c.job, c.values) != c.ok {
			t.Errorf("%s %s: %v", c.job, c.values, !c.ok)
		}
	}
}

func TestNeedsFollowsTheHolders(t *testing.T) {
	u := Unit{ID: "x.service", Holds: []string{"y.service", "docker.service"}}
	if !Needs(OpRestart, u) || !Needs(OpStop, u) || Needs(OpStart, u) || !RestartCutsOff(u) {
		t.Error("a unit that Docker needs")
	}
	u.Holds = []string{"ssh.service"}
	if !Needs(OpRestart, u) || RestartCutsOff(u) {
		t.Error("a unit that SSH needs")
	}
	if Needs(OpRestart, Unit{ID: "x.service"}, "x.service") || !Needs(OpStart, Unit{ID: "x.service"}, "sshd.service") {
		t.Error("the unit's own names")
	}
}
