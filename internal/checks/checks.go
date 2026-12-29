// Package checks is ServerDock's host checks: the pre-flight of `serverdock install
// --check` and the report of `serverdock doctor` (plan 0009 D11 and D15). One table of
// thresholds serves install, doctor and the Overview. Every input (files, programs,
// Docker, the database) comes in through Env, so a test runs on a fake root.
//
// It has no state and no background work, and nothing here runs at load. A check that
// could not run says "unknown", never "ok". Text from the host (a distribution name, a
// process name, a container name) is cleaned before it is shown; the value of
// DOCKER_HOST is never shown, because it can hold a password.
package checks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// State is the outcome of one check.
type State string

// The states. Refuse stops an install unless the check is skipped on request; Warn never
// stops anything; Unknown means the check could not run (it never stops anything either,
// and it is never shown as ok); Skipped means it was not run, on request or because it
// does not apply here.
const (
	Ok      State = "ok"
	Warn    State = "warn"
	Refuse  State = "refuse"
	Unknown State = "unknown"
	Skipped State = "skipped"
)

// Mode is what a run is for.
type Mode string

// The modes.
const (
	ModeInstall Mode = "install-check"
	ModeDoctor  Mode = "doctor"
)

// Word is the word a state is shown with. A person reads the word; the symbol only
// helps the eye. In `doctor` a refusal is called a problem, since nothing is being
// refused.
func (s State) Word(m Mode) string {
	switch s {
	case Ok:
		return "ok"
	case Warn:
		return "warning"
	case Refuse:
		if m == ModeDoctor {
			return "problem"
		}
		return "refused"
	case Skipped:
		return "skipped"
	}
	return "unknown"
}

func (s State) symbol() string {
	switch s {
	case Ok:
		return "+"
	case Warn:
		return "!"
	case Refuse:
		return "x"
	case Skipped:
		return "-"
	}
	return "?"
}

// Exit codes of `install --check`.
const (
	// ExitDocker is "Docker is missing or too old" (D11): the installer offers to install it.
	ExitDocker  = 10
	ExitRefused = 1
	// ExitBeside is "containers hold ports 80 and 443, and nothing else is refused": the
	// installer can ask to install beside them (plan 0056 D1).
	ExitBeside = 11
)

// Check ids. A name given to --skip-check is one of the install ids.
const (
	IDLinux        = "linux"
	IDArch         = "arch"
	IDOS           = "os"
	IDKernel       = "kernel"
	IDCgroup       = "cgroup"
	IDMemory       = "memory"
	IDSwap         = "swap"
	IDDiskData     = "disk-data"
	IDDiskDocker   = "disk-docker"
	IDDockerSocket = "docker-socket"
	IDDockerGroup  = "docker-group"
	IDDocker       = "docker"
	IDPorts        = "ports"
	IDPanelPort    = "panel-port" // the guest's 8443
	IDNeighbours   = "neighbours" // doctor, a guest: old containers on other ports
	IDFirewall     = "firewall"
	IDClock        = "clock"
	IDRoute        = "ipv4-route"
	IDUnit         = "unit-overrides"
	IDService      = "service"
	IDWrapper      = "wrapper"
	IDBinaryHash   = "binary-hash"
	IDRunning      = "running-program"
	IDDataModes    = "data-modes"
	IDBindRoot     = "bind-root"
	IDBindGroup    = "bind-group"
	IDDatabase     = "database"
	IDAgentToken   = "agent-token"
	IDHostShell    = "host-shell"
	IDHostJobs     = "host-jobs"
)

// SkippableNames are the names --skip-check accepts, in report order. The two Docker
// socket checks (D1) are not on it: they decide which group gets root-equivalent access,
// and the way past them is --docker-group NAME, which is checked too.
func SkippableNames() []string {
	return []string{IDLinux, IDArch, IDOS, IDKernel, IDCgroup, IDMemory, IDSwap, IDDiskData, IDDiskDocker,
		IDDocker, IDPorts, IDFirewall, IDClock, IDRoute, IDUnit}
}

// ValidateSkip refuses a --skip-check name that is not one of SkippableNames.
func ValidateSkip(names []string) error {
	ok := map[string]bool{}
	for _, n := range SkippableNames() {
		ok[n] = true
	}
	for _, n := range names {
		if !ok[n] {
			return fmt.Errorf("--skip-check %q is not a check that can be skipped (these can: %s)", clean(n, 40), strings.Join(SkippableNames(), ", "))
		}
	}
	return nil
}

// Result is one line of a report.
type Result struct {
	ID     string `json:"id"`
	State  State  `json:"state"`
	Title  string `json:"title"`
	Detail string `json:"detail,omitempty"`
	Fix    string `json:"fix,omitempty"`

	dockerExit bool // a refusal that means "Docker is missing or too old" (exit 10)
	besideExit bool // a refusal that installing beside the holder would clear (exit 11)
}

// ReportFormat is the "format" of the JSON report. A reader that finds a higher number
// reads what it knows.
const ReportFormat = 1

// Report is what a run found.
type Report struct {
	Format  int      `json:"format"`
	Mode    Mode     `json:"mode"`
	Exit    int      `json:"exit"`
	Results []Result `json:"results"`
	// Skipped lists the names given to --skip-check, sorted. The installer records them
	// in the lifecycle event.
	Skipped []string `json:"skipped"`
	// DockerGroup is the group the Docker socket belongs to once the group check
	// accepted it ("" otherwise): the installer's SupplementaryGroups=.
	DockerGroup string   `json:"docker_group,omitempty"`
	Notes       []string `json:"notes,omitempty"`
	// Beside says who holds ports 80 and 443 when containers, and only containers, do.
	Beside *Beside `json:"beside,omitempty"`

	// What the doctor's host security checks found, for the host status file (never in
	// the JSON report itself: the results already say it in words).
	hostSSH Tri
	hostFW  string
}

// ExitCode is the process exit code of the report. For `install --check`: 0 when nothing
// is refused; 10 when the only refusal is Docker missing or too old (the installer offers
// to install it); 1 for any other refusal, also when a Docker refusal comes with another
// one, since installing Docker would not clear it. For `doctor`: 0, or 1 when anything is
// a problem.
func (r *Report) ExitCode() int {
	var docker, beside, other bool
	for _, x := range r.Results {
		switch {
		case x.State != Refuse:
		case x.dockerExit:
			docker = true
		case x.besideExit:
			beside = true
		default:
			other = true
		}
	}
	switch {
	case !docker && !beside && !other:
		return 0
	case other || docker && beside || r.Mode == ModeDoctor:
		return ExitRefused
	case beside:
		return ExitBeside
	}
	return ExitDocker
}

// Count returns how many results have a state.
func (r *Report) Count(s State) int {
	n := 0
	for _, x := range r.Results {
		if x.State == s {
			n++
		}
	}
	return n
}

// Result returns the first result with an id.
func (r *Report) Result(id string) (Result, bool) {
	for _, x := range r.Results {
		if x.ID == id {
			return x, true
		}
	}
	return Result{}, false
}

// WriteJSON writes the report as one indented JSON document.
func (r *Report) WriteJSON(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

// WriteText writes the report as plain text: a symbol and a word for every state, no
// colour and no cursor movement.
func (r *Report) WriteText(w io.Writer) {
	title := "ServerDock install check"
	if r.Mode == ModeDoctor {
		title = "ServerDock doctor"
	}
	fmt.Fprintln(w, title)
	fmt.Fprintln(w)
	for _, x := range r.Results {
		fmt.Fprintf(w, "%s %-8s %s\n", x.State.symbol(), x.State.Word(r.Mode), x.Title)
		if x.Detail != "" {
			fmt.Fprintf(w, "           %s\n", x.Detail)
		}
		if x.Fix != "" && x.State != Ok {
			fmt.Fprintf(w, "           What to do: %s\n", x.Fix)
		}
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "%d ok, %d warning, %d %s, %d unknown, %d skipped.\n",
		r.Count(Ok), r.Count(Warn), r.Count(Refuse), Refuse.Word(r.Mode), r.Count(Unknown), r.Count(Skipped))
	if len(r.Skipped) > 0 {
		fmt.Fprintf(w, "Skipped on request (this is recorded): %s.\n", strings.Join(r.Skipped, ", "))
	}
	if n := r.Count(Unknown); n > 0 {
		fmt.Fprintln(w, "\"unknown\" means the check could not run here, not that it passed.")
	}
	for _, n := range r.Notes {
		fmt.Fprintln(w, n)
	}
	switch r.Exit {
	case 0:
	case ExitDocker:
		fmt.Fprintf(w, "Exit status %d: Docker is missing or older than version 25.\n", r.Exit)
	default:
		if r.Mode == ModeDoctor {
			fmt.Fprintf(w, "Exit status %d: at least one problem.\n", r.Exit)
		} else {
			fmt.Fprintf(w, "Exit status %d: at least one check refused. Nothing was changed.\n", r.Exit)
		}
	}
}

// Disk thresholds (plan 0009 D11): the one table behind `install --check`, `doctor`
// and the Overview's low-disk line (system.checks, step 12, calls DataDiskState).
// DataRefuseBytes is the same number image pulls need on Docker's data root
// (policy.MinFreeBytes), so there is one "1 GiB" in the code.
const (
	DataRefuseBytes     uint64 = policy.MinFreeBytes
	DataWarnBytes       uint64 = 3 << 30
	DockerRootWarnBytes uint64 = 5 << 30
)

// DataDiskState is the state of the file system that holds DATA with this much free
// space: refused below 1 GiB, a warning below 3 GiB.
func DataDiskState(free uint64) State {
	switch {
	case free < DataRefuseBytes:
		return Refuse
	case free < DataWarnBytes:
		return Warn
	}
	return Ok
}

// DockerRootDiskState is the state of Docker's data root with this much free space: a
// warning below 5 GiB, never a refusal.
func DockerRootDiskState(free uint64) State {
	if free < DockerRootWarnBytes {
		return Warn
	}
	return Ok
}

// MiB and GiB show a size the way the messages do.
func gib(n uint64) string { return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30)) }
func mib(n uint64) string { return fmt.Sprintf("%d MiB", n>>20) }

// clean makes text from the host safe to print.
func clean(s string, max int) string { return agent.CleanText(s, max) }

// Paths the checks read, as they are on a real host.
const (
	osReleasePath   = "/etc/os-release"
	unitPath        = "/etc/systemd/system/serverdock.service"
	dropInDir       = "/etc/systemd/system/serverdock.service.d"
	keysDir         = "/etc/serverdock/keys"
	floorPath       = "/etc/serverdock/floor"
	serverEnvPath   = "/etc/serverdock/server.env"
	wrapperPath     = "/usr/local/bin/serverdock"
	cliCachePath    = "/var/lib/serverdock-cli"
	dockerSocket    = "/var/run/docker.sock"
	dockerSocketURL = "unix:///var/run/docker.sock"
)

type step struct {
	ids []string
	run func() []Result
}

// Run runs the checks of env.Mode. It never changes anything.
func Run(ctx context.Context, env Env) *Report {
	if env.Mode == "" {
		env.Mode = ModeInstall
	}
	r := &runner{ctx: ctx, env: env}
	rep := &Report{Format: ReportFormat, Mode: env.Mode, Skipped: []string{}}
	// Only the names SkippableNames lists can be skipped, whoever calls: the Docker socket
	// checks (D1) and the doctor's own checks are never skipped, so a caller that did not
	// go through ValidateSkip cannot switch them off.
	canSkip := map[string]bool{}
	for _, n := range SkippableNames() {
		canSkip[n] = true
	}
	skip := map[string]bool{}
	for _, n := range env.Skip {
		if canSkip[n] {
			skip[n] = true
		}
	}
	r.skip = skip
	for n := range skip {
		rep.Skipped = append(rep.Skipped, n)
	}
	sort.Strings(rep.Skipped)

	steps := []step{
		{[]string{IDLinux}, r.checkLinux},
		{[]string{IDArch}, r.checkArch},
		{[]string{IDOS}, r.checkOS},
		{[]string{IDKernel}, r.checkKernel},
		{[]string{IDCgroup}, r.checkCgroup},
		{[]string{IDMemory}, r.checkMemory},
		{[]string{IDSwap}, r.checkSwap},
		{[]string{IDDiskData, IDDiskDocker}, r.checkDisks},
		{[]string{IDDockerSocket, IDDockerGroup}, r.checkDockerSocket},
		{[]string{IDDocker}, r.checkDocker},
		{[]string{IDPorts}, r.checkPorts},
		{[]string{IDPanelPort}, r.checkPanelPort},
		{[]string{IDFirewall}, r.checkFirewall},
		{[]string{IDClock}, r.checkClock},
		{[]string{IDRoute}, r.checkRoute},
	}
	if env.Mode == ModeDoctor {
		steps = append(steps,
			step{[]string{IDService}, r.checkService},
			step{[]string{IDUnit}, r.checkUnitOverrides},
			step{[]string{IDWrapper}, r.checkWrapper},
			step{[]string{IDBinaryHash}, r.checkBinaryHash},
			step{[]string{IDRunning}, r.checkRunningProgram},
			step{[]string{IDDataModes}, r.checkDataModes},
			step{[]string{IDBindRoot, IDBindGroup}, r.checkBindRoots},
			step{[]string{IDDatabase}, r.checkDatabase},
			step{[]string{IDAgentToken}, r.checkLegacyAgentToken},
			step{[]string{IDHostShell}, r.checkHostShell},
			step{[]string{IDHostJobs}, r.checkHostJobs},
			step{[]string{IDSSHPassword}, r.checkSSHPassword},
			step{[]string{IDHostFirewall}, r.checkHostFirewall},
			step{[]string{IDBuildKitProfile}, r.checkBuildKitProfile},
			step{[]string{IDNeighbours}, r.checkNeighbours},
		)
		rep.Notes = []string{
			"This report reads files, the database (read-only) and Docker. It never contacts the running server, so counters that live only in its memory are not in it.",
			"Not checked yet by this version: the panel certificate's expiry, the app subnet against the host's routes, and the system's CA roots.",
		}
	} else if st, err := env.fs().Lstat(unitPath); err == nil && st.IsRegular() {
		// A non-fresh install: a drop-in that overrides the unit matters before the next install too.
		steps = append(steps, step{[]string{IDUnit}, r.checkUnitOverrides})
	}

	omit := func(s step) bool { return slices.Contains(env.Omit, s.ids[0]) }
	steps = slices.DeleteFunc(steps, omit)
	for _, s := range steps {
		allSkipped := true
		for _, id := range s.ids {
			if !skip[id] {
				allSkipped = false
			}
		}
		if allSkipped {
			for _, id := range s.ids {
				rep.Results = append(rep.Results, skipped(id))
			}
			continue
		}
		for _, x := range s.run() {
			if skip[x.ID] {
				x = skipped(x.ID)
			}
			rep.Results = append(rep.Results, x)
		}
	}
	rep.DockerGroup = r.dockerGroup
	rep.Beside = r.beside
	if (r.guest() || r.beside != nil) && env.Mode == ModeInstall {
		if m, ok := r.memory(); ok && m.HasMemTotal && m.MemTotal < besideSmall {
			rep.Notes = append(rep.Notes, "This server is small. Testing copies beside the old panel will mostly be refused here. Think of a new server.")
		}
	}
	rep.hostSSH, rep.hostFW = r.hostSSH, r.hostFW
	rep.Exit = rep.ExitCode()
	return rep
}

func skipped(id string) Result {
	return Result{ID: id, State: Skipped, Title: titleOf(id), Detail: "Skipped because you asked for it with --skip-check. This is recorded."}
}

func titleOf(id string) string {
	switch id {
	case IDLinux:
		return "Linux with systemd"
	case IDArch:
		return "Processor type"
	case IDOS:
		return "Distribution"
	case IDKernel:
		return "Kernel"
	case IDCgroup:
		return "Control groups"
	case IDMemory:
		return "Memory"
	case IDSwap:
		return "Swap"
	case IDDiskData:
		return "Free disk space for ServerDock's data"
	case IDDiskDocker:
		return "Free disk space for Docker's data"
	case IDDockerSocket:
		return "Docker socket"
	case IDDockerGroup:
		return "Docker socket group"
	case IDDocker:
		return "Docker"
	case IDPorts:
		return "Ports 80 and 443"
	case IDPanelPort:
		return "Port 8443"
	case IDNeighbours:
		return "Other apps on this address"
	case IDFirewall:
		return "Firewall"
	case IDClock:
		return "Clock"
	case IDRoute:
		return "IPv4 route"
	case IDUnit:
		return "Service settings"
	case IDSSHPassword:
		return "SSH password sign-in"
	case IDHostFirewall:
		return "Host firewall"
	}
	return id
}

// runner holds what one run learns once and reuses.
type runner struct {
	ctx context.Context
	env Env

	dockerGroup string
	skip        map[string]bool // the names that may be and were skipped

	meminfo    *Meminfo
	meminfoErr error
	meminfoOK  bool

	dockerDone  bool
	dockerFacts DockerFacts
	dockerErr   error

	showDone bool
	show     map[string]string
	showErr  error

	installedVersion string // set by checkBinaryHash when the program matches a signed manifest

	front  *bool   // read once: DATA/front says guest
	beside *Beside // set by checkPorts

	hostSSH Tri    // set by checkSSHPassword from sshd -T only
	hostFW  string // set by checkHostFirewall
}

func (e Env) fs() FS {
	if e.FS == nil {
		return noFS{}
	}
	return e.FS
}

func (e Env) getenv(k string) string {
	if e.Getenv == nil {
		return ""
	}
	return e.Getenv(k)
}

// noFS is the file system of a run that was given none: every read fails.
type noFS struct{}

var errNoFS = errors.New("checks: no file system was provided")

func (noFS) ReadFile(string, int) ([]byte, error)         { return nil, errNoFS }
func (noFS) ReadFileNoFollow(string, int) ([]byte, error) { return nil, errNoFS }
func (noFS) ReadTailNoFollow(string, int) ([]byte, error) { return nil, errNoFS }
func (noFS) HashFile(string, int64) (string, error)       { return "", errNoFS }
func (noFS) Lstat(string) (FileInfo, error)               { return FileInfo{}, errNoFS }
func (noFS) ReadDir(string) ([]string, error)             { return nil, errNoFS }
func (noFS) Readlink(string) (string, error)              { return "", errNoFS }
func (noFS) EvalSymlinks(string) (string, error)          { return "", errNoFS }
func (noFS) FreeSpace(string) (uint64, uint64, error)     { return 0, 0, errNoFS }
func (noFS) DiskSize(string) (uint64, uint64, error)      { return 0, 0, errNoFS }
