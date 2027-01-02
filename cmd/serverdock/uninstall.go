package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostfw"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/tunnel"
)

// `serverdock uninstall [--purge] [--dry-run] [--yes]` (plan 0009 step 8, D16). It takes the
// install lock, shows the jobs, prints exactly what it will remove and what it keeps, and
// asks. Every step is idempotent, so a re-run finishes an interrupted uninstall.

type uninstallOpts struct {
	Purge  bool
	DryRun bool
	Yes    bool
}

func uninstallMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o uninstallOpts
	fs.BoolVar(&o.Purge, "purge", false, "also remove DATA, /etc/serverdock and the service user (asks for the host name)")
	fs.BoolVar(&o.DryRun, "dry-run", false, "only print what would be removed; change nothing")
	fs.BoolVar(&o.Yes, "yes", false, "do not ask whether to go on (a purge still asks for the host name)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "serverdock uninstall: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	env, err := realInstallEnv(stdout, installOpts{})
	if err != nil {
		fmt.Fprintln(stderr, "serverdock uninstall:", err)
		return 1
	}
	env.Life = realLifeHooks()
	defer holdSIGPIPE()() // a closed `| tee` must not end the steps half way
	// No signal handler yet: Ctrl-C at a prompt (or while the host is read) aborts, and
	// nothing has changed by then. The handler comes after the questions (uninstallSteps).
	// The steps run on a context a signal cannot cancel, as an install does.
	return runUninstall(context.Background(), env, o)
}

var installIDRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[0-9a-f]{32}$`)
})

// readInstallID is meta.install_id, the id the app containers, networks and volumes carry
// as their serverdock.instance label. "" when it cannot be read (no database yet).
func readInstallID(dir string) string {
	ro, err := store.OpenReadOnly(dir, readOnlyOptions(dir))
	if err != nil {
		return ""
	}
	defer ro.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var id sql.NullString
	if err := ro.DB.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'install_id'`).Scan(&id); err != nil || !installIDRe().MatchString(id.String) {
		return ""
	}
	return id.String
}

func listAppContainers(ctx context.Context, instance string) ([]string, error) {
	c := dockerapi.New(dockerapi.DefaultSocket)
	defer c.Close()
	labels := []string{"serverdock.managed=1"}
	if instance != "" {
		labels = append(labels, "serverdock.instance="+instance)
	}
	list, err := c.ContainerList(ctx, dockerapi.ListOptions{All: true, Labels: labels})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, s := range list {
		name := s.ID[:12]
		if len(s.Names) > 0 {
			name = s.Names[0]
		}
		out = append(out, name+" ("+s.State+")")
	}
	return out, nil
}

// shQuote quotes one word for a POSIX shell.
func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// uninstallPlan is what exists now and will be removed.
type uninstallPlan struct {
	Unit      bool     // our unit file
	HostUnits bool     // our server update units or the opt-out marker (plan 0030 D6)
	HostShell bool     // the server shell's permission file or units (plan 0047 B)
	HostJobs  bool     // the server buttons' units, user and markers, and the next three
	AutoFiles bool     // the settings of the automatic updates (plan 0049)
	Swap      bool     // our swap file or its unit
	Folders   bool     // the list and the drop-in of the backup folders
	Firewall  bool     // the firewall's table, units, files or marker (plan 0050 D8)
	SSH       bool     // SSH protection's file, units or marker (plan 0060 D7)
	DropIns   bool     // left alone, only named
	Bin       []string // names in DATA/bin to remove
	Wrapper   bool
	AppArmor  bool // the BuildKit AppArmor profile (ours: it starts with our header)
	Cache     bool
	KeyFiles  []string // names in /etc/serverdock/keys to remove
	Data      bool     // purge
	Etc       bool     // purge
	User      bool     // purge
	Tunnel    []string // the Cloudflare tunnel's containers (plan 0041)
}

func (p uninstallPlan) empty() bool {
	return !p.Unit && !p.HostUnits && !p.HostShell && !p.HostJobs && !p.Firewall && !p.SSH && len(p.Bin) == 0 && !p.Wrapper && !p.AppArmor && !p.Cache && len(p.KeyFiles) == 0 && !p.Data && !p.Etc && !p.User && len(p.Tunnel) == 0
}

var (
	binRemovableRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^(serverdock|serverdock-release-.+\.txt|serverdock-release-.+\.txt\.sig)$`)
	})
	keyFileRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[0-9a-f]{16}\.pem$`)
	})
)

func (e *installEnv) listNames(abs string) []string {
	ents, err := os.ReadDir(e.p(abs))
	if err != nil {
		return nil
	}
	var out []string
	for _, en := range ents {
		out = append(out, en.Name())
	}
	return out
}

// ourWrapper says whether /usr/local/bin/serverdock is the file this installer writes
// (a regular file that starts with the wrapper's first two lines). Anything else is left.
func (e *installEnv) ourWrapper() bool {
	k, _, _ := lstatKind(e.p(instWrapper))
	if k != "file" {
		return false
	}
	b, err := readCapped(e.p(instWrapper), 64<<10)
	if err != nil {
		return false
	}
	want := strings.SplitN(wrapperScript, "\n", 3)
	got := strings.SplitN(string(b), "\n", 3)
	return len(got) >= 2 && got[0] == want[0] && got[1] == want[1]
}

// ourAppArmorProfile reports whether the BuildKit profile file is ours (a plain file
// that starts with the embedded profile's first line).
func (e *installEnv) ourAppArmorProfile() bool {
	if k, _, _ := lstatKind(e.p(build.AppArmorProfilePath)); k != "file" {
		return false
	}
	b, err := readCapped(e.p(build.AppArmorProfilePath), 64<<10)
	first, _, _ := strings.Cut(build.AppArmorProfileText, "\n")
	return err == nil && strings.HasPrefix(string(b), first+"\n")
}

func (e *installEnv) planUninstall(st hostState, o uninstallOpts) uninstallPlan {
	var p uninstallPlan
	p.Unit = st.UnitKind == "file" && st.UnitOurs
	k, _, _ := lstatKind(e.p(instDropIns))
	// Ours (the backup folders') is removed; only somebody else's is named as left.
	_, ours := e.foldersDropInOurs()
	p.DropIns = k != "" && !(ours && len(e.listNames(instDropIns)) == 1)
	if st.DataKind == "dir" {
		if st.BinKind == "dir" {
			for _, n := range e.listNames(instData + "/bin") {
				if binRemovableRe().MatchString(n) || strings.HasPrefix(n, instTempPrefix) {
					p.Bin = append(p.Bin, n)
				}
			}
		}
	}
	for abs := range hostUnitFiles() {
		if exists, ours := e.ourUnitFile(abs); exists && ours {
			p.HostUnits = true
		}
	}
	if e.hostMarker() {
		p.HostUnits = true
	}
	conf, _, _ := lstatKind(e.p(hostShellConf))
	p.HostShell = conf != "" || e.ourShellUnits()
	if !p.HostShell {
		// The files can be gone while systemd still holds the socket or a shell.
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		p.HostShell = e.shellLeft(ctx)
	}
	p.HostJobs = e.hostJobsLeft()
	p.AutoFiles, p.Swap, p.Folders = e.autoLeft(), e.swapLeft(), e.foldersLeft()
	if ours, _ := e.firewall().Units(); ours {
		p.Firewall = true
	}
	for _, abs := range []string{hostfw.Dir, hostfw.OffMarker} {
		if k, _, _ := lstatKind(e.p(abs)); k != "" {
			p.Firewall = true
		}
	}
	p.SSH = e.sshLeft()
	p.Wrapper = e.ourWrapper()
	p.AppArmor = e.ourAppArmorProfile()
	ck, _, _ := lstatKind(e.p(instCLI))
	p.Cache = ck != ""
	for _, n := range e.listNames(instKeys) {
		if keyFileRe().MatchString(n) || strings.HasPrefix(n, instTempPrefix) {
			p.KeyFiles = append(p.KeyFiles, n)
		}
	}
	if o.Purge {
		p.Data = st.DataExists
		ek, _, _ := lstatKind(e.p(instEtc))
		p.Etc = ek != ""
		p.User = st.UserExists
	}
	return p
}

func (e *installEnv) printUninstallPlan(p uninstallPlan, o uninstallOpts) {
	e.say("")
	e.say("This will remove:")
	if p.Unit {
		e.say("  - the service: it is stopped and disabled, and %s is removed", instUnit)
	}
	if len(p.Tunnel) > 0 {
		var names []string
		for _, n := range p.Tunnel {
			names = append(names, safeWord(n))
		}
		e.say("  - the Cloudflare tunnel's container (%s): it is stopped and removed, with its network. The tunnel stays listed in your Cloudflare account.", strings.Join(names, ", "))
	}
	if p.HostUnits {
		e.say("  - the server update units (serverdock-host-update-*): their path units are stopped and disabled, the six unit files and %s are removed", checks.HostUpdatesOffMarker)
	}
	if p.HostShell {
		e.say("  - the shell on the server: it is turned off, open shells end, and its two units are removed")
	}
	if p.Firewall {
		e.say("  - the server's firewall: its rules are removed, with its units and files. The server is then open again")
		if e.firewall().UFWOff(context.Background()) {
			e.say("    " + textUFWOffToo)
		}
	}
	if p.SSH {
		e.say("  - ServerDock's SSH settings: password and root sign-in follow the server's own settings again")
	}
	if p.HostJobs {
		e.say("  - the server buttons (serverdock-host-read and serverdock-host-job): their sockets are stopped, the four unit files, the user %s and the \"turned off\" markers in %s are removed", checks.JournalUser, instEtc)
	}
	if p.AutoFiles {
		e.say("  - the settings for automatic updates from the dashboard: from then on this server's own apt settings count, and they may install no security updates")
	}
	if p.Swap {
		e.say("  - the swap file %s: it is turned off first, and stays when that is not safe", swapFile)
	}
	if p.Folders {
		e.say("  - the permission to write to the backup folders you allowed (the folders and the backups in them stay)")
	}
	if len(p.Bin) > 0 && !p.Data {
		e.say("  - the program and its signed manifests in %s/bin (%s)", instData, strings.Join(p.Bin, ", "))
	}
	if p.Wrapper {
		e.say("  - the root wrapper %s", instWrapper)
	}
	if p.AppArmor {
		e.say("  - the BuildKit AppArmor profile %s (unloaded first)", build.AppArmorProfilePath)
	}
	if p.Cache {
		e.say("  - the root-only cache %s", instCLI)
	}
	if len(p.KeyFiles) > 0 && !p.Etc {
		e.say("  - the release key files in %s (the retired-keys list and the floor file stay, so a later install cannot go below them)", instKeys)
	}
	if o.Purge {
		if p.Data {
			e.say("  - ALL OF DATA, %s: the database, keys/master.key, pki/, caddy/, agent.token, backups, deploy logs. This cannot be undone.", instData)
		}
		if p.Etc {
			e.say("  - ALL OF %s, including server.env, the security floor and the retired-keys list (a later install could then go below that floor)", instEtc)
		}
		if p.User {
			e.say("  - the user and group %s", serviceUser)
		}
	}
	e.say("This will keep:")
	if !o.Purge {
		e.say("  - DATA (%s), %s and the user %s", instData, instServerEnv, serviceUser)
		e.say("  - the security floor %s and the retired-keys list", instFloor)
	}
	if k, _, _ := lstatKind(e.p(checks.HostUpdatesDir)); k != "" {
		e.say("  - the server update status and output in %s (root's own files, outside what uninstall removes). Remove them with: sudo rm -rf -- %s", checks.HostUpdatesDir, shQuote(checks.HostUpdatesDir))
	}
	if k, _, _ := lstatKind(e.p(checks.HostJobsDir)); k != "" {
		e.say("  - the record of the server's jobs in %s (root's own files, outside what uninstall removes). Remove them with: sudo rm -rf -- %s", checks.HostJobsDir, shQuote(checks.HostJobsDir))
	}
	if p.DropIns {
		e.say("  - the drop-ins in %s (they are never touched)", instDropIns)
	}
	e.say("  - the SSH keys of this server's accounts, also those added in the dashboard: they still let people in")
	e.say("  - the apps' containers, networks and volumes in Docker. They keep running but nothing manages them, and their domains do not answer.")
	e.say("")
}

// installID is this install's id, or "" when it cannot be read.
func (e *installEnv) installID() string {
	if e.Life.InstallID == nil {
		return ""
	}
	return e.Life.InstallID(e.p(instData))
}

// listTunnelContainers names the containers of this install's tunnel.
func listTunnelContainers(ctx context.Context, instance string) ([]string, error) {
	c := dockerapi.New(dockerapi.DefaultSocket)
	defer c.Close()
	list, err := c.ContainerList(ctx, dockerapi.ListOptions{All: true, Labels: []string{tunnel.Label + "=" + instance}})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, s := range list {
		name := s.ID[:12]
		if len(s.Names) > 0 {
			name = s.Names[0]
		}
		out = append(out, name)
	}
	return out, nil
}

// removeTunnel stops and removes them, with their network, image and the credentials' files.
func removeTunnel(ctx context.Context, data, instance string) error {
	c := dockerapi.New(dockerapi.DefaultSocket)
	defer c.Close()
	run := tunnel.New(c, instance, data, nil)
	if run == nil {
		return errors.New("no instance id")
	}
	return run.Ensure(ctx, nil)
}

func (e *installEnv) printAppResources(ctx context.Context) {
	instance := e.installID()
	filter := "label=serverdock.managed=1"
	if instance != "" {
		filter = "label=serverdock.instance=" + instance
	}
	e.say("The apps ServerDock made stay in Docker. To see them (these commands only list):")
	e.say("  docker ps -a --filter %s", shQuote(filter))
	e.say("  docker network ls --filter %s", shQuote(filter))
	e.say("  docker volume ls --filter %s", shQuote(filter))
	if instance == "" {
		e.say("(The install id could not be read, so these match every ServerDock install on this Docker host.)")
	}
	if e.Life.Containers != nil {
		cctx, cancel := context.WithTimeout(ctx, limitBinary)
		names, err := e.Life.Containers(cctx, instance)
		cancel()
		switch {
		case err != nil:
			e.say("Docker did not answer, so the containers are not listed here.")
		case len(names) == 0:
			e.say("Docker lists no app container of this install.")
		default:
			e.say("Containers of this install, still running but offline (%d):", len(names))
			for i, n := range names {
				if i == 20 {
					e.say("  ... and %d more", len(names)-20)
					break
				}
				e.say("  %s", safeWord(n))
			}
		}
	}
	e.say("To remove them yourself (this deletes the apps and the data in their volumes; nothing here runs it):")
	e.say("  docker rm -f $(docker ps -aq --filter %s)", shQuote(filter))
	e.say("  docker network rm $(docker network ls -q --filter %s)", shQuote(filter))
	e.say("  docker volume rm $(docker volume ls -q --filter %s)", shQuote(filter))
	e.say("")
}

// safeWord keeps printable ASCII only (a container name comes from Docker).
func safeWord(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return '?'
		}
		return r
	}, s)
}

// runUninstall returns the exit status.
func runUninstall(ctx context.Context, e *installEnv, o uninstallOpts) int {
	if e.EUID != e.RootUID {
		e.say("serverdock uninstall: it must run as root. Run: sudo serverdock uninstall. Nothing was changed.")
		return 1
	}
	if !o.DryRun && refusedInHostShell(e.Out, e.p("/proc"), "uninstall") {
		return 1
	}
	if !o.DryRun { // a dry run reads only
		unlock, ref := e.acquireLock()
		if ref != nil {
			e.say("%s", ref.Msg)
			return ref.Exit
		}
		defer unlock()
	}
	waits := ""
	if !o.DryRun {
		_, waits = e.waitingChange(ctx, e.sshGuard())
	}
	if waits != "" {
		e.say("serverdock uninstall: %s", waits)
		return 1
	}
	st, err := e.gather(ctx, installOpts{})
	if err != nil {
		e.say("serverdock uninstall: could not look at this host: %v. Nothing was changed.", err)
		return 1
	}
	switch {
	case st.UnitExists && st.UnitKind != "file":
		e.say("%s is not a plain file (a link or another kind of entry), so it is not touched. Move it away, then run this again. Nothing was changed.", instUnit)
		return 1
	case st.UnitExists && !st.UnitOurs:
		e.say("%s was not written by ServerDock (it does not start with our header line), so it is not removed. Nothing was changed.", instUnit)
		return 1
	case st.DataExists && st.DataKind != "dir":
		e.say("%s is %s, not a directory that ServerDock owns. Nothing is followed through a link. Nothing was changed.", instData, kindWord(st.DataKind))
		return 1
	}
	pl := e.planUninstall(st, o)
	instance := e.installID()
	if instance != "" && e.Life.Tunnel != nil {
		cctx, cancel := context.WithTimeout(ctx, limitBinary)
		pl.Tunnel, err = e.Life.Tunnel(cctx, instance)
		cancel()
		if err != nil {
			e.say("Docker did not answer, so it is not known whether a Cloudflare tunnel runs here. After the uninstall, check: docker ps -a --filter %s", shQuote("label="+tunnel.Label+"="+instance))
		}
	}
	if pl.empty() {
		e.say("ServerDock is not installed here: no service unit, program, wrapper, cache or release keys were found. Nothing to do.")
		return 0
	}

	// The jobs first (D9), then the plan, then the questions.
	// A dry run does not ask the installed program (that runs the wrapper, which writes its cache).
	var jobs jobsView
	e.say("")
	if o.DryRun {
		e.say("Jobs right now: not checked in a dry run. The running jobs are checked on the real run, before anything is stopped.")
	} else {
		jobs = e.readJobs(ctx, st)
		e.say("%s", jobs.text())
	}
	if !o.DryRun && !o.Yes && jobs.needsAnswer() {
		if !e.askYes("Stop the service now anyway, interrupting these jobs? [y/N]") {
			return 1
		}
	}
	e.printUninstallPlan(pl, o)
	e.printAppResources(ctx)
	if o.DryRun {
		e.say("Dry run: nothing was changed.")
		return 0
	}
	if o.Purge {
		host, herr := "", errors.New("no host name function")
		if e.Life.Hostname != nil {
			host, herr = e.Life.Hostname()
		}
		if herr != nil || host == "" {
			e.say("The host name of this server could not be read, so a purge cannot be confirmed. Nothing was changed.")
			return 1
		}
		if pl.Data {
			mnt, code, bad := e.purgeSafe(false)
			if bad {
				return code
			}
			if mnt {
				e.say("Note: %s is a mount point. Its contents are removed, and %s stays as an empty mount point.", instData, instData)
			}
		}
		// --yes never answers this one: it is the guard on deleting DATA for good.
		a, ok := "", false
		if e.Ask != nil {
			a, ok = e.Ask(fmt.Sprintf("To remove all of DATA for good, type this server's host name (%s):", safeWord(host)))
		}
		if !ok {
			e.say("No terminal to ask on, and a purge needs the host name typed. Nothing was changed.")
			return 1
		}
		if strings.TrimSpace(a) != host {
			e.say("That is not this server's host name. Nothing was changed.")
			return 1
		}
	}
	if !o.Yes && !o.Purge {
		if !e.askYes("Remove ServerDock as listed above? [y/N]") {
			return 1
		}
	}
	if !o.Yes && o.Purge {
		if !e.askYes("Remove ServerDock and everything listed above for good? [y/N]") {
			return 1
		}
	}
	return e.uninstallSteps(ctx, st, pl, o)
}

func (e *installEnv) askYes(q string) bool {
	var a string
	ok := false
	if e.Ask != nil {
		a, ok = e.Ask(q)
	}
	if !ok {
		e.say("No terminal to ask on. Nothing was changed. Run this from a terminal, or add --yes.")
		return false
	}
	if !isYes(a) {
		e.say("Not confirmed. Nothing was changed.")
		return false
	}
	return true
}

// purgeSafe refuses a purge when DATA could reach into another file system. It reads
// /proc/self/mountinfo: a mount point inside DATA (a bind mount on the same file system
// too) refuses. The st_dev walk stays as a backstop. Any entry that cannot be looked at
// refuses as well: what was not checked is not assumed safe. DATA itself being a mount
// point is allowed (dataIsMount): its entries are removed and the directory stays.
// final is true for the second run, right before the deleting.
func (e *installEnv) purgeSafe(final bool) (dataIsMount bool, code int, bad bool) {
	tail := "Nothing was changed."
	if final {
		tail = "Nothing in DATA was removed."
	}
	r, err := e.dataRoot()
	if err != nil {
		e.say("DATA could not be opened (%v). %s", err, tail)
		return false, 1, true
	}
	defer r.Close()
	top, err := r.Lstat(".")
	if err != nil {
		e.say("DATA could not be looked at (%v). %s", err, tail)
		return false, 1, true
	}
	topDev := statDev(top)

	mounts := e.Mounts
	if mounts == nil {
		mounts = mountPoints
	}
	mps, err := mounts()
	if err != nil {
		e.say("The mount points of this host could not be read (%v), so DATA could not be checked for them. %s", err, tail)
		return false, 1, true
	}
	dataReal, err := filepath.EvalSymlinks(e.p(instData))
	if err != nil {
		e.say("DATA could not be resolved (%v). %s", err, tail)
		return false, 1, true
	}
	for _, mp := range mps {
		mp = filepath.Clean(mp)
		switch {
		case mp == dataReal:
			dataIsMount = true
		case strings.HasPrefix(mp, dataReal+"/"):
			e.say("%s/%s is a mount point. A purge would reach into it. Unmount it first. %s", instData, safeWord(strings.TrimPrefix(mp, dataReal+"/")), tail)
			return false, 1, true
		}
	}

	other, unchecked := checkTree(r.FS(), topDev)
	if unchecked != "" {
		e.say("%s/%s could not be checked for mount points, so a purge would not be safe. %s", instData, safeWord(unchecked), tail)
		return false, 1, true
	}
	if other != "" {
		e.say("%s/%s is on another file system (a mount point). A purge would reach into it. Unmount it first. %s", instData, safeWord(other), tail)
		return false, 1, true
	}
	return dataIsMount, 0, false
}

// checkTree walks DATA (never through a link) and returns the first directory on another
// device (other) or the first entry that could not be looked at (unchecked).
func checkTree(fsys fs.FS, topDev uint64) (other, unchecked string) {
	_ = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			unchecked = p
			return fs.SkipAll
		}
		info, ierr := d.Info()
		if ierr != nil {
			unchecked = p
			return fs.SkipAll
		}
		if d.IsDir() && statDev(info) != topDev {
			other = p
			return fs.SkipAll
		}
		return nil
	})
	return other, unchecked
}

func statDev(fi os.FileInfo) uint64 {
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(sys.Dev) //nolint:unconvert // field types differ per OS
	}
	return 0
}

// errStopSignal is a signal that arrived while the stop was under way.
var errStopSignal = errors.New("a signal arrived during the stop")

// uninstallSteps does the work. The signal handler is installed here, after the questions
// (so Ctrl-C at a prompt still aborts). A signal before the stop ends the run with nothing
// done; it is looked at only there. From the stop on the steps run to the end on a context
// a signal cannot cancel (a re-run is safe in any case).
//
// The order keeps a cut-off purge re-runnable: the root wrapper (the only way root runs
// the installed program) needs DATA/bin, /etc/serverdock/keys, the cache and itself, so
// those go last, together (the "late" steps); everything else goes before them. A run cut
// off inside the late group cannot be re-run through the wrapper on a real host, so a
// failure there prints what is left and the commands that remove it.
func (e *installEnv) uninstallSteps(ctx context.Context, st hostState, p uninstallPlan, o uninstallOpts) int {
	sig, stopSig := e.notify(ctx)
	defer stopSig()
	// The steps run on a context a signal cannot cancel, whatever the caller passed.
	ctx = context.WithoutCancel(ctx)
	stopped := false
	type step struct {
		name string
		fn   func() error
		late bool   // part of the group the wrapper needs, or after it
		hand string // the command that does this step by hand (late steps)
	}
	var steps []step
	if p.Unit || o.Purge {
		// A purge always stops the service first, even when the unit file is gone (it may
		// still be loaded and running).
		steps = append(steps, step{name: "stop", fn: func() error {
			if sig.Err() != nil {
				return errPreStopSignal
			}
			e.say("Stopping ServerDock (this can take up to about 2 minutes).")
			e.logf("systemctl stop serverdock")
			out, err := e.run(ctx, e.stopLimit(), "systemctl", "stop", "serverdock")
			if err != nil {
				if errors.Is(err, context.DeadlineExceeded) {
					return errStopUnknown
				}
				if sig.Err() != nil {
					return errStopSignal
				}
				if !p.Unit && !e.serviceActive(ctx) {
					return nil // no unit of ours, and nothing is running: nothing to stop
				}
				return fmt.Errorf("systemctl stop serverdock failed (%v %s)", err, strings.TrimSpace(string(out)))
			}
			stopped = true
			return nil
		}})
	}
	if p.Unit {
		steps = append(steps,
			step{name: "disable", fn: func() error {
				e.logf("systemctl disable serverdock")
				if out, err := e.run(ctx, limitProgram, "systemctl", "disable", "serverdock"); err != nil {
					return fmt.Errorf("systemctl disable serverdock failed (%v %s)", err, strings.TrimSpace(string(out)))
				}
				return nil
			}},
			step{name: "unit", fn: func() error { return removeIfExists(e.p(instUnit)) }},
		)
	}
	if p.HostShell {
		// Before the wrapper goes: an open shell ends with it.
		steps = append(steps, step{name: "host-shell", fn: func() error { return e.hostShellOff(ctx) }})
	}
	if p.HostUnits {
		steps = append(steps, step{name: "host-units", fn: func() error {
			if err := e.hostUnitsOff(ctx); err != nil {
				return err
			}
			return removeIfExists(e.p(checks.HostUpdatesOffMarker))
		}})
	}
	if p.Firewall {
		steps = append(steps, step{name: "firewall", fn: func() error { return e.firewall().Remove(ctx) }})
	}
	if p.SSH {
		steps = append(steps, step{name: "ssh-protection", fn: func() error { return e.removeSSH(ctx) }})
	}
	if p.HostJobs {
		steps = append(steps, step{name: "host-jobs", fn: func() error { return e.removeHostJobs(ctx) }})
	}
	if p.AppArmor {
		steps = append(steps, step{name: "apparmor", fn: func() error {
			// Unloading can fail when nothing loaded it (AppArmor off since): the file still goes.
			e.logf("apparmor_parser -R %s", build.AppArmorProfilePath)
			_, _ = e.run(ctx, limitProgram, "apparmor_parser", "-R", e.p(build.AppArmorProfilePath))
			return removeIfExists(e.p(build.AppArmorProfilePath))
		}})
	}
	steps = append(steps, step{name: "daemon-reload", fn: func() error {
		e.logf("systemctl daemon-reload")
		if out, err := e.run(ctx, limitProgram, "systemctl", "daemon-reload"); err != nil {
			return fmt.Errorf("systemctl daemon-reload failed (%v %s)", err, strings.TrimSpace(string(out)))
		}
		return nil
	}})
	// After the stop, so that nothing starts it again.
	if len(p.Tunnel) > 0 && e.Life.RemoveTunnel != nil {
		steps = append(steps, step{name: "tunnel", fn: func() error {
			instance := e.installID()
			e.logf("remove the tunnel's container")
			cctx, cancel := context.WithTimeout(ctx, limitTunnel)
			defer cancel()
			if err := e.Life.RemoveTunnel(cctx, e.p(instData), instance); err != nil {
				// The rest of the uninstall does not depend on it.
				e.say("The Cloudflare tunnel's container could not be removed. Remove it with: docker rm -f $(docker ps -aq --filter %s)", shQuote("label="+tunnel.Label+"="+instance))
			}
			return nil
		}})
	}
	if o.Purge {
		if p.Data {
			steps = append(steps, step{name: "purge-data", fn: e.purgeDataEntries})
		}
		if p.Etc {
			steps = append(steps, step{name: "purge-etc", fn: func() error { return e.removeEntriesExcept(instEtc, "keys") }})
		}
		if p.User {
			steps = append(steps, step{name: "user", fn: func() error {
				e.logf("userdel")
				if out, err := e.run(ctx, limitProgram, "userdel", serviceUser); err != nil {
					return fmt.Errorf("userdel failed (%v %s)", err, strings.TrimSpace(string(out)))
				}
				return nil
			}})
		}
	}
	// The wrapper group: program and manifests, keys, cache, wrapper.
	switch {
	case o.Purge && p.Data:
		steps = append(steps, step{name: "bin", fn: e.removeDataBin, late: true, hand: "sudo rm -rf -- " + shQuote(instData+"/bin")})
	case !o.Purge && len(p.Bin) > 0:
		var words []string
		for _, n := range p.Bin {
			words = append(words, shQuote(instData+"/bin/"+safeWord(n)))
		}
		steps = append(steps, step{name: "bin", fn: e.removeBinFiles, late: true, hand: "sudo rm -f -- " + strings.Join(words, " ")})
	}
	switch {
	case o.Purge && p.Etc:
		steps = append(steps, step{name: "keys", fn: func() error { return e.removeTree(instKeys) }, late: true, hand: "sudo rm -rf -- " + shQuote(instKeys)})
	case !o.Purge && len(p.KeyFiles) > 0:
		var words []string
		for _, n := range p.KeyFiles {
			words = append(words, shQuote(instKeys+"/"+safeWord(n)))
		}
		steps = append(steps, step{name: "keys", fn: e.removeKeyFiles, late: true, hand: "sudo rm -f -- " + strings.Join(words, " ")})
	}
	if p.Cache {
		steps = append(steps, step{name: "cache", fn: func() error { return e.removeTree(instCLI) }, late: true, hand: "sudo rm -rf -- " + shQuote(instCLI)})
	}
	if p.Wrapper {
		steps = append(steps, step{name: "wrapper", fn: func() error { return removeIfExists(e.p(instWrapper)) }, late: true, hand: "sudo rm -f -- " + shQuote(instWrapper)})
	}
	if o.Purge && p.Data {
		steps = append(steps, step{name: "rmdir-data", fn: e.rmdirData, late: true, hand: "sudo rmdir -- " + shQuote(instData)})
	}
	if o.Purge && p.Etc {
		steps = append(steps, step{name: "rmdir-etc", fn: func() error { return removeDirIfExists(e.p(instEtc)) }, late: true, hand: "sudo rmdir -- " + shQuote(instEtc)})
	}
	for i, s := range steps {
		err := s.fn()
		if err == nil {
			err = e.done(s.name)
		}
		if err == nil {
			continue
		}
		var k killedError
		switch {
		case errors.Is(err, errPreStopSignal):
			e.say("Nothing was stopped or removed. Re-run to finish.")
		case errors.As(err, &k):
			e.say("%v.", err)
		case errors.Is(err, errStopUnknown):
			e.say("serverdock uninstall: the stop did not finish within %s. It is not known whether the service stopped. Check: sudo serverdock status, then re-run the same command.", e.stopLimit().Round(time.Second))
		case errors.Is(err, errStopSignal):
			e.say("serverdock uninstall: a signal arrived during the stop, so it is not known whether the service stopped. Check: sudo serverdock status, then re-run the same command.")
		default:
			e.say("serverdock uninstall: step %s failed: %v", s.name, err)
			if stopped {
				e.say("The service is stopped.")
			}
			if !s.late {
				e.say("Re-run the same command to finish; every step can be repeated.")
				break
			}
			e.say("The files the serverdock command needs are being removed, so a re-run may not work. These are what is left; remove them by hand if it does not:")
			for _, r := range steps[i:] {
				if r.late {
					e.say("  %s", r.hand)
				}
			}
		}
		return 1
	}
	e.say("")
	if o.Purge {
		e.say("ServerDock is removed, and so are its data, its configuration and its user.")
	} else {
		e.say("ServerDock is uninstalled. DATA (%s), %s and the user %s are kept; install again with install.sh to use them.", instData, instServerEnv, serviceUser)
	}
	e.say("The apps' containers, networks and volumes are still in Docker (see the commands above).")
	return 0
}

// serviceActive says whether systemd reports the service as active.
func (e *installEnv) serviceActive(ctx context.Context) bool {
	out, err := e.run(ctx, limitShow, "systemctl", "is-active", "serverdock")
	return err == nil && strings.HasPrefix(strings.TrimSpace(string(out)), "active")
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// removeTree removes a directory this installer owns (root's, not a link) and all below it.
func (e *installEnv) removeTree(abs string) error {
	k, st, err := lstatKind(e.p(abs))
	if err != nil {
		return err
	}
	switch k {
	case "":
		return nil
	case "dir":
		if statUID(st) != e.RootUID {
			return fmt.Errorf("%s is not owned by root, so it is not removed", abs)
		}
		return os.RemoveAll(e.p(abs))
	}
	return fmt.Errorf("%s is not a directory (a link or a file stands there); nothing is followed through it", abs)
}

func (e *installEnv) removeBinFiles() error {
	r, err := e.dataRoot()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer r.Close()
	d, err := openDirIn(r, "bin")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	names, err := d.Readdirnames(-1)
	d.Close()
	if err != nil {
		return err
	}
	for _, n := range names {
		if binRemovableRe().MatchString(n) || strings.HasPrefix(n, instTempPrefix) {
			e.logf("remove bin/%s", n)
			if err := r.Remove(filepath.Join("bin", n)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	_ = r.Remove("bin") // only when empty
	return nil
}

func (e *installEnv) removeKeyFiles() error {
	for _, n := range e.listNames(instKeys) {
		if keyFileRe().MatchString(n) || strings.HasPrefix(n, instTempPrefix) {
			e.logf("remove key %s", n)
			if err := removeIfExists(e.p(filepath.Join(instKeys, n))); err != nil {
				return err
			}
		}
	}
	return nil
}

// errPurgeUnsafe is a second safety check that refused (it has said why).
var errPurgeUnsafe = errors.New("DATA did not pass the safety check, so nothing in it was removed")

// purgeDataEntries removes everything inside DATA except bin/ (the wrapper needs it until
// the end) through os.Root: nothing outside DATA can be reached, links are removed and
// never followed. It runs the purge safety check again right before deleting.
func (e *installEnv) purgeDataEntries() error {
	k, _, err := lstatKind(e.p(instData))
	if err != nil {
		return err
	}
	if k == "" {
		return nil
	}
	if k != "dir" {
		return fmt.Errorf("%s is not a directory; nothing is followed through a link", instData)
	}
	if _, _, bad := e.purgeSafe(true); bad {
		return errPurgeUnsafe
	}
	r, err := e.dataRoot()
	if err != nil {
		return err
	}
	defer r.Close()
	d, err := openDirIn(r, ".")
	if err != nil {
		return err
	}
	names, err := d.Readdirnames(-1)
	d.Close()
	if err != nil {
		return err
	}
	for _, n := range names {
		if n == "bin" {
			continue
		}
		e.logf("purge %s", n)
		if err := r.RemoveAll(n); err != nil {
			return err
		}
	}
	return nil
}

// removeDataBin removes DATA/bin (the program and its signed manifests) in one go.
func (e *installEnv) removeDataBin() error {
	r, err := e.dataRoot()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer r.Close()
	e.logf("purge bin")
	return r.RemoveAll("bin")
}

// rmdirData removes the empty DATA. When DATA is a mount point it cannot go: it stays,
// empty, and the output says so.
func (e *installEnv) rmdirData() error {
	if mps, merr := e.mountList(); merr == nil {
		if real, rerr := filepath.EvalSymlinks(e.p(instData)); rerr == nil {
			for _, mp := range mps {
				if filepath.Clean(mp) == real {
					e.say("%s is a mount point, so its contents are removed and %s stays as an empty mount point. Unmount it if you do not want it.", instData, instData)
					return nil
				}
			}
		}
	}
	err := os.Remove(e.p(instData))
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (e *installEnv) mountList() ([]string, error) {
	if e.Mounts != nil {
		return e.Mounts()
	}
	return mountPoints()
}

func removeDirIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// removeEntriesExcept removes what is inside a directory this installer owns (root's, not a
// link) except one name, which stays.
func (e *installEnv) removeEntriesExcept(abs, keep string) error {
	k, st, err := lstatKind(e.p(abs))
	if err != nil {
		return err
	}
	switch k {
	case "":
		return nil
	case "dir":
		if statUID(st) != e.RootUID {
			return fmt.Errorf("%s is not owned by root, so it is not removed", abs)
		}
	default:
		return fmt.Errorf("%s is not a directory (a link or a file stands there); nothing is followed through it", abs)
	}
	ents, err := os.ReadDir(e.p(abs))
	if err != nil {
		return err
	}
	for _, en := range ents {
		if en.Name() == keep {
			continue
		}
		e.logf("purge %s/%s", abs, en.Name())
		if err := os.RemoveAll(e.p(filepath.Join(abs, en.Name()))); err != nil {
			return err
		}
	}
	return nil
}
