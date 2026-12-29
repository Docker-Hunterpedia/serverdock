package hostroot

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentcmd"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

var (
	fpA = "sha256:" + strings.Repeat("a", 64)
	fpB = "sha256:" + strings.Repeat("b", 64)
)

// machine is a connected server below a temporary directory.
func machine(t *testing.T) (Gate, func(path, content string, mode os.FileMode)) {
	t.Helper()
	root := t.TempDir()
	put := func(path, content string, mode os.FileMode) {
		t.Helper()
		p := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(p)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	put(EnvFile, "SERVERDOCK_AGENT_FLAGS=--server wss://panel:7443 --ca-fingerprint "+fpA+"\n", 0o644)
	put(LevelFile, "care "+fpA+"\n", 0o644)
	return Gate{Root: root, RootUID: os.Geteuid()}, put
}

func reason(err error) string {
	if err == nil {
		return ""
	}
	if r, ok := err.(*hostjob.Refusal); ok {
		return r.Reason
	}
	return err.Error()
}

// A name that is not in the list is refused, whatever the level says.
func TestUnknownJobIsRefused(t *testing.T) {
	g, _ := machine(t)
	for _, name := range []string{"", "unit.kill", "shell", "PING", "updates.check "} {
		if got := reason(g.Check(name)); got != hostjob.ReasonUnknownJob {
			t.Errorf("%q: %q", name, got)
		}
	}
}

// What only the panel's own server has is not in the list: every job, root read and read of
// hostjob that is not named for a connected server is unknown here.
func TestJobsOfThePanelsServerAreRefused(t *testing.T) {
	g, _ := machine(t)
	for _, name := range []string{hostjob.JobKeyAdd, hostjob.JobKeyRemove, hostjob.JobTerminalSet, hostjob.JobFolderAdd,
		hostjob.JobFolderDrop, hostjob.JobRepair, hostjob.JobPackages, hostjob.JobUpdatesSet, hostjob.RootReadKeys,
		hostjob.RootReadCheck, hostjob.ReadKeyUses} {
		if got := reason(g.Check(name)); got != hostjob.ReasonUnknownJob {
			t.Errorf("%s: %q", name, got)
		}
	}
	for _, name := range slices.Concat(hostjob.Jobs(), hostjob.Reads(), hostjob.RootReads()) {
		if _, listed := lowest[name]; !listed && reason(g.Check(name)) != hostjob.ReasonUnknownJob {
			t.Errorf("%s passes without being in the list", name)
		}
	}
}

// The exact names of each level (a name is added only with a security review).
func TestListIsPinned(t *testing.T) {
	if got := Allowed(LevelUpdates); !slices.Equal(got, []string{"helper.update", "ping", "services"}) {
		t.Errorf("updates: %v", got)
	}
	if got := Allowed(LevelCare); !slices.Equal(got, []string{"autoupdates.set", "disk.clean", "helper.update", "journal", "ping", "services",
		"settings", "swap.make", "swap.remove", "timezone.set", "unit.restart", "unit.start", "unit.stop"}) {
		t.Errorf("care: %v", got)
	}
}

// Another panel than the one root agreed to gets nothing.
func TestAnotherPanelIsRefused(t *testing.T) {
	g, put := machine(t)
	put(EnvFile, "SERVERDOCK_AGENT_FLAGS=--server wss://other:7443 --ca-fingerprint="+fpB+"\n", 0o644)
	for _, name := range Allowed(LevelCare) {
		if got := reason(g.Check(name)); got != hostjob.ReasonLevel {
			t.Errorf("%s: %q", name, got)
		}
	}
	// The last flag wins, as the agent reads them.
	put(EnvFile, "SERVERDOCK_AGENT_FLAGS=--ca-fingerprint "+fpB+" --ca-fingerprint "+fpA+"\n", 0o644)
	if err := g.Check("ping"); err != nil {
		t.Error(err)
	}
}

func TestOffIsRefused(t *testing.T) {
	g, put := machine(t)
	put(OffMarker, "off\n", 0o644)
	for _, name := range Allowed(LevelCare) {
		if got := reason(g.Check(name)); got != hostjob.ReasonConsoleOff {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// A machine that is both a panel and a connected server belongs to its panel.
func TestPanelAndConnectedServerIsRefused(t *testing.T) {
	g, put := machine(t)
	put(PanelUnit, "[Service]\n", 0o644)
	if got := reason(g.Check("ping")); got != hostjob.ReasonOwnPanel {
		t.Errorf("%q", got)
	}
}

func TestLevelFile(t *testing.T) {
	for name, change := range map[string]func(g Gate, put func(string, string, os.FileMode)){
		"missing":            func(g Gate, _ func(string, string, os.FileMode)) { _ = os.Remove(g.p(LevelFile)) },
		"unknown word":       func(_ Gate, put func(string, string, os.FileMode)) { put(LevelFile, "all "+fpA+"\n", 0o644) },
		"no fingerprint":     func(_ Gate, put func(string, string, os.FileMode)) { put(LevelFile, "care\n", 0o644) },
		"a third word":       func(_ Gate, put func(string, string, os.FileMode)) { put(LevelFile, "care "+fpA+" x\n", 0o644) },
		"writable by others": func(_ Gate, put func(string, string, os.FileMode)) { put(LevelFile, "care "+fpA+"\n", 0o666) },
		"writable by group":  func(_ Gate, put func(string, string, os.FileMode)) { put(LevelFile, "care "+fpA+"\n", 0o664) },
		"a link": func(g Gate, put func(string, string, os.FileMode)) {
			put("/tmp/level", "care "+fpA+"\n", 0o644)
			_ = os.Remove(g.p(LevelFile))
			_ = os.Symlink(g.p("/tmp/level"), g.p(LevelFile))
		},
		"a folder others write": func(g Gate, _ func(string, string, os.FileMode)) { _ = os.Chmod(filepath.Dir(g.p(LevelFile)), 0o777) },
		"no agent.env":          func(g Gate, _ func(string, string, os.FileMode)) { _ = os.Remove(g.p(EnvFile)) },
		"agent.env others write": func(_ Gate, put func(string, string, os.FileMode)) {
			put(EnvFile, "SERVERDOCK_AGENT_FLAGS=--ca-fingerprint "+fpA+"\n", 0o666)
		},
	} {
		g, put := machine(t)
		change(g, put)
		if got := reason(g.Check("ping")); got != hostjob.ReasonLevel {
			t.Errorf("%s: %q", name, got)
		}
	}
	// A file that is not root's.
	g, _ := machine(t)
	g.RootUID++
	if got := reason(g.Check("ping")); got != hostjob.ReasonLevel {
		t.Errorf("not root's: %q", got)
	}
}

func TestLevels(t *testing.T) {
	g, put := machine(t)
	put(LevelFile, "updates "+fpA+"\n", 0o644)
	if err := g.Check("services"); err != nil {
		t.Error(err)
	}
	for _, name := range []string{"journal", "unit.stop", "disk.clean"} {
		if got := reason(g.Check(name)); got != hostjob.ReasonLevel {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// Stopping what protects the server is never done here: a code protects nothing on a
// connected server, since only the panel knows whether one was given.
func TestProtectionIsNotStopped(t *testing.T) {
	x := hostjob.Unit{ID: "x.service"}
	for _, unit := range []string{"fail2ban.service", "rsyslog.service", "auditd.service", "crowdsec.service",
		"crowdsec-firewall-bouncer.service", "unattended-upgrades.service", "apt-daily.timer", "apt-daily-upgrade.service"} {
		u := hostjob.Unit{ID: unit}
		if Refused(hostjob.OpStop, u, unit) != hostjob.ReasonProtected {
			t.Errorf("%s can be stopped", unit)
		}
		if Refused(hostjob.OpRestart, u, unit) != "" || Refused(hostjob.OpStart, u, unit) != "" {
			t.Errorf("%s cannot be started or restarted", unit)
		}
		// What needs it stops with it: the unit cannot be stopped either.
		if Refused(hostjob.OpStop, hostjob.Unit{ID: "x.service", Holds: []string{unit}}, "x.service") != hostjob.ReasonProtected {
			t.Errorf("%s hangs on x and x can be stopped", unit)
		}
	}
	// Also under another name of the unit, or the name it was asked by.
	if Refused(hostjob.OpStop, hostjob.Unit{ID: "x.service", Names: []string{"fail2ban.service"}}, "x.service") != hostjob.ReasonProtected ||
		Refused(hostjob.OpStop, x, "fail2ban.service") != hostjob.ReasonProtected {
		t.Error("an alias passes")
	}
}

// A file that is cut could name another panel than the agent reads (review, should 3).
func TestFileTooLargeIsRefused(t *testing.T) {
	g, put := machine(t)
	put(EnvFile, "SERVERDOCK_AGENT_FLAGS=--ca-fingerprint "+fpA+"\n"+strings.Repeat("#\n", 5000), 0o644)
	if reason(g.Check("ping")) != hostjob.ReasonLevel {
		t.Error("a cut file was read")
	}
}

// The agent's installer and serverdock-host name the same files.
func TestInstallerNamesTheSameFiles(t *testing.T) {
	if LevelFile != agentcmd.HostLevelFile || EnvFile != agentcmd.EnvFile {
		t.Error(agentcmd.HostLevelFile, agentcmd.EnvFile)
	}
}
