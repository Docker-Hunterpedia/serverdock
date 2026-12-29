package hostpanel

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	. "github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// "Check everything" (plan 0049 D12): root's checks and the service's own, in one list, each
// with the one action that repairs it or one sentence about what to do. A check that did not
// run is unknown, never ok. The answer is read when it is asked for and kept nowhere.

// The actions of check and repair.
const (
	ActionCheck          = "host.check"
	ActionRepair         = "host.repair_serverdock"
	ActionRepairPackages = "host.repair_packages"

	// Actions of other parts of ServerDock that a Fix may name.
	fixUpdatesCheck   = "host.updates_check"
	fixUpdatesInstall = "host.updates_upgrade"
	fixReboot         = "host.reboot"
)

// The states of a line.
const (
	LineOK      = "ok"
	LineWarning = "warning"
	LineProblem = "problem"
	LineUnknown = "unknown"
)

// The groups of the lines.
const (
	GroupServerDock = "serverdock"
	GroupDocker     = "docker"
	GroupNetwork    = "network"
	GroupSecurity   = "security"
	GroupDisk       = "disk"
	GroupServer     = "server"
)

// maxFailed bounds the lines about failed services.
const maxFailed = 20

// CheckFix is the one action that repairs a line.
type CheckFix struct {
	Action string            `json:"action" doc:"the action to run; it asks for what it always asks for"`
	Input  map[string]string `json:"input,omitempty" doc:"its input"`
	Does   string            `json:"does" doc:"what it will do"`
	Code   bool              `json:"code" doc:"the action asks for a two-factor code"`
}

// CheckLine is one thing that was looked at.
type CheckLine struct {
	ID      string    `json:"id"`
	Group   string    `json:"group" doc:"serverdock, docker, network, security, disk or server"`
	Title   string    `json:"title"`
	State   string    `json:"state" doc:"ok, warning, problem or unknown (the check did not run)"`
	Detail  string    `json:"detail"`
	Advice  string    `json:"advice,omitempty" doc:"what to do, mostly when there is no fix"`
	Command string    `json:"command,omitempty" doc:"the command to run on the server, where only the console helps"`
	Fix     *CheckFix `json:"fix,omitempty"`
}

// RepairInfo is what host.repair_serverdock would do.
type RepairInfo struct {
	Known   bool   `json:"known" doc:"the installed files were compared with the signed release"`
	Differs []Part `json:"differs" doc:"what a repair puts back; empty with known: there is nothing to repair"`
	Foreign []Part `json:"foreign" doc:"files ServerDock did not write: a repair does not touch them"`
	Blocked bool   `json:"blocked" doc:"a foreign file stops the whole repair"`
}

// CheckOut is the output of host.check.
type CheckOut struct {
	At     string      `json:"at" doc:"RFC 3339"`
	Lines  []CheckLine `json:"lines"`
	Repair RepairInfo  `json:"repair"`
	// Packages: interrupted is what host.repair_packages finishes.
	Packages string `json:"packages" doc:"ok, interrupted, broken, busy or unknown"`
}

var groupOf = map[string]string{
	checks.IDDockerSocket: GroupDocker, checks.IDDockerGroup: GroupDocker, checks.IDDocker: GroupDocker, checks.IDBuildKitProfile: GroupDocker,
	checks.IDPorts: GroupNetwork, checks.IDRoute: GroupNetwork, checks.IDClock: GroupNetwork,
	checks.IDFirewall: GroupSecurity, checks.IDHostFirewall: GroupSecurity, checks.IDSSHPassword: GroupSecurity,
	checks.IDDiskData: GroupDisk, checks.IDDiskDocker: GroupDisk,
	checks.IDLinux: GroupServer, checks.IDArch: GroupServer, checks.IDOS: GroupServer, checks.IDKernel: GroupServer,
	checks.IDCgroup: GroupServer, checks.IDMemory: GroupServer, checks.IDSwap: GroupServer,
}

func lineState(s checks.State) string {
	switch s {
	case checks.Ok:
		return LineOK
	case checks.Warn:
		return LineWarning
	case checks.Refuse:
		return LineProblem
	}
	return LineUnknown
}

// resultLine is a line of `doctor`; false for a check that does not apply here.
func resultLine(r checks.Result) (CheckLine, bool) {
	if r.State == checks.Skipped {
		return CheckLine{}, false
	}
	g := groupOf[r.ID]
	if g == "" {
		g = GroupServerDock
	}
	l := CheckLine{ID: r.ID, Group: g, Title: r.Title, State: lineState(r.State), Detail: r.Detail}
	if l.State != LineOK {
		l.Advice = r.Fix
	}
	return l, true
}

var repairFix = CheckFix{Action: ActionRepair, Code: true,
	Does: "Downloads the signed release of the installed version, puts back what differs and restarts ServerDock."}

func restartFix(unit, op, does string) *CheckFix {
	a := ActionService
	if Important(unit) {
		a = ActionServiceImportant
	}
	return &CheckFix{Action: a, Input: map[string]string{"unit": unit, "op": op}, Does: does, Code: Important(unit)}
}

// RootCheck is the answer of the read "check.run": `doctor` as root without the parts that
// read ServerDock's data, and what a repair would act on.
type RootCheck struct {
	Results []checks.Result `json:"results"`
	// Compared: the installed files could be held against the signed release.
	Compared bool     `json:"compared"`
	Differs  []string `json:"differs"`
	Foreign  []string `json:"foreign"`
	Packages string   `json:"packages"`
	// DockerStopped: docker.service is there and not running.
	DockerStopped bool `json:"docker_stopped"`
}

func repairInfo(c RootCheck) RepairInfo {
	info := RepairInfo{Known: c.Compared, Differs: namedParts(c.Differs), Foreign: namedParts(c.Foreign)}
	info.Blocked = slices.ContainsFunc(c.Foreign, Blocking)
	return info
}

// filesLine says what comparing the installed files found.
func filesLine(info RepairInfo) CheckLine {
	l := CheckLine{ID: "files", Group: GroupServerDock, Title: "ServerDock's own files"}
	names := func(p []Part) string {
		var s []string
		for _, x := range p {
			s = append(s, x.Text)
		}
		return strings.Join(s, "; ")
	}
	switch {
	case !info.Known:
		l.State, l.Detail = LineUnknown, "They were not compared with the signed release."
		l.Command = "sudo serverdock doctor"
	case info.Blocked:
		l.State, l.Detail = LineProblem, "Not written by ServerDock, or a link: "+names(info.Foreign)+"."
		l.Advice = "A repair changes nothing while it is there. Move it away on the server, then check again."
	case len(info.Differs) > 0:
		l.State, l.Detail = LineProblem, "Differs from the signed release: "+names(info.Differs)+"."
		if !slices.ContainsFunc(info.Differs, func(p Part) bool { return !afterUpdate(p.ID) }) {
			l.State = LineWarning
			l.Detail += " This is normal after an update from the dashboard, which cannot write these files."
		}
		f := repairFix
		l.Fix = &f
	case len(info.Foreign) > 0:
		l.State, l.Detail = LineWarning, "Not written by ServerDock, so it is left alone: "+names(info.Foreign)+"."
		l.Advice = "If you did not put it there, move it away on the server and repair."
	default:
		l.State, l.Detail = LineOK, "They match the signed release."
	}
	return l
}

// rootLines are the lines of root's answer.
func (d *Deps) rootLines(c RootCheck) []CheckLine {
	info := repairInfo(c)
	repairable := info.Known && !info.Blocked && len(info.Differs) > 0
	out := []CheckLine{filesLine(info)}
	for _, r := range c.Results {
		l, ok := resultLine(r)
		if !ok {
			continue
		}
		if l.State != LineOK && l.State != LineUnknown {
			switch r.ID {
			case checks.IDWrapper, checks.IDBinaryHash, checks.IDUnit, checks.IDHostJobs, checks.IDBuildKitProfile:
				part := map[string]string{checks.IDWrapper: PartWrapper, checks.IDBinaryHash: PartProgram,
					checks.IDUnit: PartUnit, checks.IDHostJobs: PartButtonUnits, checks.IDBuildKitProfile: PartBuildProfile}[r.ID]
				if repairable && slices.Contains(c.Differs, part) {
					f := repairFix
					l.Fix = &f
				}
			case checks.IDRunning:
				l.Fix = restartFix(UnitServerDock, OpRestart, "Restarts ServerDock, so that the installed program runs.")
			case checks.IDDocker:
				if c.DockerStopped {
					l.Fix = restartFix("docker.service", OpStart, "Starts Docker.")
				}
			}
		}
		out = append(out, l)
	}
	return append(out, d.packagesLine(c.Packages))
}

func (d *Deps) packagesLine(state string) CheckLine {
	l := CheckLine{ID: "packages", Group: GroupServer, Title: "The server's packages"}
	switch state {
	case PackagesFine:
		l.State, l.Detail = LineOK, "No package is half installed."
	case PackagesInterrupted:
		l.State, l.Detail = LineProblem, "An installation of packages stopped part way, so updates cannot be installed."
		if d.updatesState() == updatesOffConsole {
			l.Advice, l.Command = "Server updates were turned off at the console, so finish it there.", "sudo dpkg --configure -a"
		} else {
			l.Fix = &CheckFix{Action: ActionRepairPackages, Code: true, Does: "Finishes the packages that are half installed (dpkg --configure -a). Services of those packages may restart."}
		}
	case PackagesBroken:
		l.State, l.Detail = LineProblem, "A package is half installed and has to be installed again. ServerDock does not choose that for you."
		l.Command = "sudo dpkg --audit"
	case PackagesBusy:
		l.State, l.Detail = LineUnknown, "Packages are being installed right now."
		l.Advice = "Check again when that has finished."
	default:
		l.State, l.Detail = LineUnknown, "Could not tell whether a package is half installed."
		l.Command = "sudo dpkg --audit"
	}
	return l
}

// updateLines are what the last check for updates and the files of the server say.
func (d *Deps) updateLines() []CheckLine {
	state := checks.HostUpdatesAvailability(d.FS)
	if state == checks.HostUpdatesUnavailable {
		return nil
	}
	on := state == checks.HostUpdatesOn
	l := CheckLine{ID: "security-updates", Group: GroupSecurity, Title: "Security updates"}
	h, err := checks.ReadHostUpdatesAs(d.FS, d.updatesDir(), d.UID, d.GID)
	switch {
	case err != nil || h.LastCheck == nil:
		l.State, l.Detail = LineUnknown, "The server has not said yet which updates are waiting."
		if on {
			l.Fix = &CheckFix{Action: fixUpdatesCheck, Does: "Asks the server which updates are waiting."}
		}
	case h.LastCheck.Security > 0:
		c := h.LastCheck
		l.State, l.Detail = LineWarning, strconv.Itoa(c.Security)+" security updates were waiting at the last check ("+c.At.UTC().Format("2006-01-02")+")."
		if on {
			l.Fix = &CheckFix{Action: fixUpdatesInstall, Input: map[string]string{"list_sha256": c.ListSHA256}, Code: true,
				Does: "Installs the " + strconv.Itoa(c.Pending) + " updates of that check."}
		}
	default:
		l.State, l.Detail = LineOK, "No security update was waiting at the last check ("+h.LastCheck.At.UTC().Format("2006-01-02")+")."
	}
	if !on && l.State != LineOK {
		l.Advice, l.Command = "Server updates from the panel are off.", "sudo apt-get update && sudo apt-get upgrade"
	}
	out := []CheckLine{l}
	r := CheckLine{ID: "reboot", Group: GroupServer, Title: "Restart needed"}
	switch checks.RebootRequiredAt(d.FS, checks.RunningInContainer(d.FS), d.now()).State {
	case checks.TriOn:
		r.State, r.Detail = LineWarning, "The server needs a restart to use what was installed."
		if on {
			r.Fix = &CheckFix{Action: fixReboot, Code: true, Does: "Restarts the server. Every app stops for a minute or two."}
		} else {
			r.Command = "sudo reboot"
		}
	case checks.TriOff:
		r.State, r.Detail = LineOK, "No restart is needed."
	default:
		r.State, r.Detail = LineUnknown, "Could not tell whether a restart is needed."
	}
	return append(out, r)
}

// failedLines are the services that systemd says have failed.
func (d *Deps) failedLines(ctx context.Context) []CheckLine {
	head := CheckLine{ID: "failed-services", Group: GroupDisk, Title: "Failed services"}
	var list ServicesData
	if err := d.ask(ctx, ReadServices, nil, &list); err != nil {
		head.State, head.Detail = LineUnknown, "The server's services could not be read: "+err.Error()
		return []CheckLine{head}
	}
	var out []CheckLine
	for _, s := range list.Services {
		if s.Active != "failed" || !ValidUnit(s.Name) || len(out) == maxFailed {
			continue
		}
		l := CheckLine{ID: "failed-service:" + s.Name, Group: GroupDisk, Title: s.Name, State: LineProblem, Detail: s.Name + " has failed."}
		if s.CanRestart && Protected(OpRestart, s.Name) == "" {
			l.Fix = restartFix(s.Name, OpRestart, "Restarts "+s.Name+".")
		} else {
			l.Advice, l.Command = "ServerDock does not restart this one. Look at it on the server.", "sudo systemctl status "+s.Name
		}
		out = append(out, l)
	}
	if len(out) > 0 {
		return out
	}
	head.State, head.Detail = LineOK, "No service has failed."
	if list.More {
		head.State, head.Detail = LineUnknown, "There are more services than can be listed; none of those listed has failed."
	}
	return []CheckLine{head}
}

// check joins everything. What the server's helper cannot be asked is one unknown line.
func (d *Deps) check(ctx context.Context) CheckOut {
	out := CheckOut{At: d.now().UTC().Format(time.RFC3339), Lines: []CheckLine{}, Packages: PackagesUnknown,
		Repair: RepairInfo{Differs: []Part{}, Foreign: []Part{}}}
	var root RootCheck
	err := d.askRoot(ctx, RootReadCheck, &root)
	if err == nil {
		out.Repair, out.Packages = repairInfo(root), root.Packages
		out.Lines = append(out.Lines, d.rootLines(root)...)
	} else {
		l := CheckLine{ID: "server-checks", Group: GroupServerDock, Title: "The server's own checks", State: LineUnknown,
			Detail: "They did not run: " + err.Error(), Command: "sudo serverdock doctor"}
		if checks.HostJobsAvailability(d.FS) != checks.HostJobsOn {
			l.Advice = "They need the server buttons."
		} else {
			l.Advice = "If this stays, ServerDock's command on the server may be damaged. Then run the installer again with --reinstall (docs/install.md)."
		}
		out.Lines = append(out.Lines, l)
	}
	if d.Own != nil {
		for _, r := range d.Own(ctx) {
			if l, ok := resultLine(r); ok {
				out.Lines = append(out.Lines, l)
			}
		}
	}
	out.Lines = append(out.Lines, d.updateLines()...)
	out.Lines = append(out.Lines, d.failedLines(ctx)...)
	return out
}

func registerCheck(r *actions.Registry, d *Deps) {
	actions.Register(r, actions.Def[actions.None, CheckOut]{
		Name: ActionCheck, Summary: "Check everything on the server: ServerDock's files against the signed release, Docker, ports, firewall, SSH, disk, updates and failed services, each with the action that repairs it. Changes nothing. Session only.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (CheckOut, error) {
			// Each check is a process of root for some seconds: one at a time is enough, and
			// leaves the server's places to the jobs.
			if !d.checking.TryLock() {
				return CheckOut{}, actions.RateLimited(TextChecking)
			}
			defer d.checking.Unlock()
			return d.check(ctx), nil
		},
	})
	change(r, ActionRepair, "Repair ServerDock: compare its files with the signed release of the installed version and put back what differs, then restart ServerDock. Nothing changes when nothing differs. Refused while other jobs run.", true,
		func(actions.None) string { return "ServerDock's files" },
		func(ctx context.Context, c actions.Call, _ actions.None) (EnqueueOut, error) {
			return d.enqueue(ctx, c, JobRepair, nil)
		})
	change(r, ActionRepairPackages, "Finish packages that an interrupted installation left half installed (dpkg --configure -a). Refused while other jobs run, and when server updates were turned off at the console.", true,
		func(actions.None) string { return "unfinished packages" },
		func(ctx context.Context, c actions.Call, _ actions.None) (EnqueueOut, error) {
			if d.updatesState() == updatesOffConsole {
				return EnqueueOut{}, actions.Conflict("%s", TextUpdatesConsole)
			}
			return d.enqueue(ctx, c, JobPackages, nil)
		})
}
