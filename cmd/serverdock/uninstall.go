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
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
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
	ctx, stop := signalContext()
	defer stop()
	return runUninstall(ctx, env, o)
}

// readInstallID is meta.install_id, the id the app containers, networks and volumes carry
// as their serverdock.instance label. "" when it cannot be read (no database yet).
var installIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

func readInstallID(dir string) string {
	ro, err := store.OpenReadOnly(dir, readOnlyOptions(dir))
	if err != nil {
		return ""
	}
	defer ro.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var id sql.NullString
	if err := ro.DB.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'install_id'`).Scan(&id); err != nil || !installIDRe.MatchString(id.String) {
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
	Unit     bool     // our unit file
	DropIns  bool     // left alone, only named
	Bin      []string // names in DATA/bin to remove
	Wrapper  bool
	Cache    bool
	KeyFiles []string // names in /etc/serverdock/keys to remove
	Data     bool     // purge
	Etc      bool     // purge
	User     bool     // purge
}

func (p uninstallPlan) empty() bool {
	return !p.Unit && len(p.Bin) == 0 && !p.Wrapper && !p.Cache && len(p.KeyFiles) == 0 && !p.Data && !p.Etc && !p.User
}

var (
	binRemovableRe = regexp.MustCompile(`^(serverdock|serverdock-release-.+\.txt|serverdock-release-.+\.txt\.sig)$`)
	keyFileRe      = regexp.MustCompile(`^[0-9a-f]{16}\.pem$`)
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

func (e *installEnv) planUninstall(st hostState, o uninstallOpts) uninstallPlan {
	var p uninstallPlan
	p.Unit = st.UnitKind == "file" && st.UnitOurs
	k, _, _ := lstatKind(e.p(instDropIns))
	p.DropIns = k != ""
	if st.DataKind == "dir" {
		if st.BinKind == "dir" {
			for _, n := range e.listNames(instData + "/bin") {
				if binRemovableRe.MatchString(n) || strings.HasPrefix(n, instTempPrefix) {
					p.Bin = append(p.Bin, n)
				}
			}
		}
	}
	p.Wrapper = e.ourWrapper()
	ck, _, _ := lstatKind(e.p(instCLI))
	p.Cache = ck != ""
	for _, n := range e.listNames(instKeys) {
		if keyFileRe.MatchString(n) || strings.HasPrefix(n, instTempPrefix) {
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
	if len(p.Bin) > 0 && !p.Data {
		e.say("  - the program and its signed manifests in %s/bin (%s)", instData, strings.Join(p.Bin, ", "))
	}
	if p.Wrapper {
		e.say("  - the root wrapper %s", instWrapper)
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
	if p.DropIns {
		e.say("  - the drop-ins in %s (they are never touched)", instDropIns)
	}
	e.say("  - the apps' containers, networks and volumes in Docker. They keep running but nothing manages them, and their domains do not answer.")
	e.say("")
}

func (e *installEnv) printAppResources(ctx context.Context) {
	instance := ""
	if e.Life.InstallID != nil {
		instance = e.Life.InstallID(e.p(instData))
	}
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
	if !o.DryRun { // a dry run reads only
		unlock, ref := e.acquireLock()
		if ref != nil {
			e.say("%s", ref.Msg)
			return ref.Exit
		}
		defer unlock()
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
	if pl.empty() {
		e.say("ServerDock is not installed here: no service unit, program, wrapper, cache or release keys were found. Nothing to do.")
		return 0
	}

	// The jobs first (D9), then the plan, then the questions.
	jobs := e.readJobs(ctx, st)
	e.say("")
	e.say("%s", jobs.text())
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
			if code, bad := e.purgeSafe(); bad {
				return code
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

// purgeSafe refuses a purge when something inside DATA is on another file system (a mount
// point: removal would reach into it). Links are never followed (os.Root).
func (e *installEnv) purgeSafe() (int, bool) {
	r, err := e.dataRoot()
	if err != nil {
		e.say("DATA could not be opened (%v). Nothing was changed.", err)
		return 1, true
	}
	defer r.Close()
	top, err := r.Lstat(".")
	if err != nil {
		e.say("DATA could not be looked at (%v). Nothing was changed.", err)
		return 1, true
	}
	topDev := statDev(top)
	var bad string
	_ = fs.WalkDir(r.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || bad != "" {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil && statDev(info) != topDev && d.IsDir() {
			bad = p
			return fs.SkipAll
		}
		return nil
	})
	if bad != "" {
		e.say("%s/%s is on another file system (a mount point). A purge would reach into it. Unmount it first. Nothing was changed.", instData, safeWord(bad))
		return 1, true
	}
	return 0, false
}

func statDev(fi os.FileInfo) uint64 {
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(sys.Dev) //nolint:unconvert // field types differ per OS
	}
	return 0
}

// uninstallSteps does the work. A signal before the stop ends the run with nothing done;
// from the stop on the steps finish (a re-run is safe in any case).
func (e *installEnv) uninstallSteps(ctx context.Context, st hostState, p uninstallPlan, o uninstallOpts) int {
	sig, stopSig := e.notify(ctx)
	defer stopSig()
	stopped := false
	type step struct {
		name string
		fn   func() error
	}
	var steps []step
	if p.Unit {
		steps = append(steps,
			step{"stop", func() error {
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
					return fmt.Errorf("systemctl stop serverdock failed (%v %s)", err, strings.TrimSpace(string(out)))
				}
				stopped = true
				return nil
			}},
			step{"disable", func() error {
				e.logf("systemctl disable serverdock")
				if out, err := e.run(ctx, limitProgram, "systemctl", "disable", "serverdock"); err != nil {
					return fmt.Errorf("systemctl disable serverdock failed (%v %s)", err, strings.TrimSpace(string(out)))
				}
				return nil
			}},
			step{"unit", func() error { return removeIfExists(e.p(instUnit)) }},
		)
	}
	steps = append(steps, step{"daemon-reload", func() error {
		e.logf("systemctl daemon-reload")
		if out, err := e.run(ctx, limitProgram, "systemctl", "daemon-reload"); err != nil {
			return fmt.Errorf("systemctl daemon-reload failed (%v %s)", err, strings.TrimSpace(string(out)))
		}
		return nil
	}})
	// The files the root wrapper needs go last, together (program, keys, cache, wrapper): a
	// re-run goes through the wrapper, so they stay in place as long as possible.
	if o.Purge {
		if p.Data {
			steps = append(steps, step{"purge-data", e.purgeData})
		}
		if p.Etc {
			steps = append(steps, step{"purge-etc", func() error { return e.removeTree(instEtc) }})
		}
	} else {
		if len(p.Bin) > 0 {
			steps = append(steps, step{"bin", e.removeBinFiles})
		}
		if len(p.KeyFiles) > 0 {
			steps = append(steps, step{"keys", e.removeKeyFiles})
		}
	}
	if p.Cache {
		steps = append(steps, step{"cache", func() error { return e.removeTree(instCLI) }})
	}
	if p.Wrapper {
		steps = append(steps, step{"wrapper", func() error { return removeIfExists(e.p(instWrapper)) }})
	}
	if o.Purge && p.User {
		steps = append(steps, step{"user", func() error {
			e.logf("userdel")
			if out, err := e.run(ctx, limitProgram, "userdel", serviceUser); err != nil {
				return fmt.Errorf("userdel failed (%v %s)", err, strings.TrimSpace(string(out)))
			}
			return nil
		}})
	}
	for _, s := range steps {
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
		default:
			e.say("serverdock uninstall: step %s failed: %v", s.name, err)
			if stopped {
				e.say("The service is stopped.")
			}
			e.say("Re-run the same command to finish; every step can be repeated. If the serverdock command no longer works because its files are gone, remove what the plan above listed by hand.")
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
		if binRemovableRe.MatchString(n) || strings.HasPrefix(n, instTempPrefix) {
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
		if keyFileRe.MatchString(n) || strings.HasPrefix(n, instTempPrefix) {
			e.logf("remove key %s", n)
			if err := removeIfExists(e.p(filepath.Join(instKeys, n))); err != nil {
				return err
			}
		}
	}
	return nil
}

// purgeData removes everything inside DATA through os.Root (nothing outside DATA can be
// reached, links are removed and never followed), then DATA itself.
func (e *installEnv) purgeData() error {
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
	r, err := e.dataRoot()
	if err != nil {
		return err
	}
	d, err := openDirIn(r, ".")
	if err != nil {
		r.Close()
		return err
	}
	names, err := d.Readdirnames(-1)
	d.Close()
	if err != nil {
		r.Close()
		return err
	}
	for _, n := range names {
		e.logf("purge %s", n)
		if err := r.RemoveAll(n); err != nil {
			r.Close()
			return err
		}
	}
	r.Close()
	return os.Remove(e.p(instData))
}
