package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// The shell on the server (plan 0047, track B). It exists only after root has turned it on
// at the console: nothing in the panel, the API or the network CLI can. PID 1 holds the
// socket, so nothing of ServerDock runs for it while no shell is open. The permission is in
// root's file hostShellConf, never in the database.

const (
	hostShellConf        = instEtc + "/host-shell.conf"
	hostShellSocketName  = "serverdock-host-shell.socket"
	hostShellServiceName = "serverdock-host-shell@.service"
	hostShellInstances   = "serverdock-host-shell@*.service"
	hostShellSocketPath  = "/run/serverdock-host-shell.sock"
	hostShellSocketUnit  = "/etc/systemd/system/" + hostShellSocketName
	hostShellServiceUnit = "/etc/systemd/system/" + hostShellServiceName
	// hostShellSession is the argument of the unit's ExecStart.
	hostShellSession = "host-shell-session"
)

// The unit texts are constant: the account and the permission are not in them, so an upgrade
// can replace them. Interactive shells ignore SIGTERM, so a stop also sends SIGHUP and
// kills after 5 seconds.
func hostShellUnits() map[string]string {
	return map[string]string{
		hostShellSocketUnit: unitHeader + `
[Unit]
Description=ServerDock: the shell on the server (turned on at the console)

[Socket]
ListenStream=` + hostShellSocketPath + `
SocketUser=root
SocketGroup=` + serviceUser + `
SocketMode=0660
RemoveOnStop=yes
Accept=yes
MaxConnections=1

[Install]
WantedBy=sockets.target
`,
		hostShellServiceUnit: unitHeader + `
[Unit]
Description=ServerDock: one shell on the server
CollectMode=inactive-or-failed

[Service]
ExecStart=` + instWrapper + ` ` + hostShellSession + `
# For ServerDock's own process only, which would else warn that it has no home directory;
# the shell gets its account's own.
Environment=HOME=/nonexistent
StandardInput=socket
StandardOutput=journal
StandardError=journal
RuntimeMaxSec=31min
KillMode=control-group
SendSIGHUP=yes
TimeoutStopSec=5s
TasksMax=512
`,
	}
}

// ---- the permission file ----

type hostShellConfig struct {
	User      string
	AllowRoot bool
	// CanRoot: at enable time the account could become root without a password. The panel
	// cannot find this out itself, so it is written down for it.
	CanRoot bool
}

func (c hostShellConfig) text() string {
	return "# Written by `serverdock host-shell enable`. Remove it with: sudo serverdock host-shell disable\n" +
		"user=" + c.User + "\n" +
		"allow_root=" + yesNo(c.AllowRoot) + "\n" +
		"can_become_root=" + yesNo(c.CanRoot) + "\n"
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// validAccountName is a name as useradd makes it; it goes into root's file and sudo's argv.
func validAccountName(s string) bool { return hostjob.ValidAccount(s) }

var errShellOff = errors.New("the shell on the server is off")

// readHostShellConfig reads the permission. Only a plain file of root that nobody else can
// write counts; anything else means off.
func (e *installEnv) readHostShellConfig() (hostShellConfig, error) {
	var c hostShellConfig
	kind, st, err := lstatKind(e.p(hostShellConf))
	switch {
	case err != nil:
		return c, err
	case kind == "":
		return c, errShellOff
	case kind != "file" || statUID(st) != e.RootUID || st.Mode().Perm()&0o022 != 0:
		return c, fmt.Errorf("%s is not a plain file that only root can write", hostShellConf)
	}
	b, err := readCapped(e.p(hostShellConf), 4<<10)
	if err != nil {
		return c, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, _ := strings.Cut(line, "=")
		yn := v == "yes" || v == "no"
		switch {
		case k == "user" && validAccountName(v):
			c.User = v
		case k == "allow_root" && yn:
			c.AllowRoot = v == "yes"
		case k == "can_become_root" && yn:
			c.CanRoot = v == "yes"
		default:
			return hostShellConfig{}, fmt.Errorf("%s has a line that is not understood", hostShellConf)
		}
	}
	if c.User == "" {
		return hostShellConfig{}, fmt.Errorf("%s names no account", hostShellConf)
	}
	return c, nil
}

// ---- the account ----

type shellAccount struct {
	Name, Home, Shell string
	UID, GID          int
	// Groups are what the shell gets: the primary group and the memberships in /etc/group.
	Groups []int
}

type groupEntry struct {
	gid     int
	members []string
}

func (e *installEnv) readColonFile(abs string, fields int, each func(f []string)) error {
	b, err := readCapped(e.p(abs), 4<<20)
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Split(line, ":"); len(f) == fields && !strings.HasPrefix(line, "#") {
			each(f)
		}
	}
	return nil
}

func (e *installEnv) groups() (map[string]groupEntry, error) {
	m := map[string]groupEntry{}
	err := e.readColonFile("/etc/group", 4, func(f []string) {
		if gid, err := strconv.Atoi(f[2]); err == nil {
			m[f[0]] = groupEntry{gid: gid, members: strings.Split(f[3], ",")}
		}
	})
	return m, err
}

// shellAccountFor finds the account in /etc/passwd and refuses one that may not have a shell:
// the message says why.
func (e *installEnv) shellAccountFor(name string) (shellAccount, error) {
	a := shellAccount{Name: name}
	if !validAccountName(name) {
		return a, errors.New("that is not an account name")
	}
	if name == serviceUser {
		return a, errors.New("ServerDock's own account cannot have the shell")
	}
	found := false
	err := e.readColonFile("/etc/passwd", 7, func(f []string) {
		uid, uerr := strconv.Atoi(f[2])
		gid, gerr := strconv.Atoi(f[3])
		if !found && f[0] == name && uerr == nil && gerr == nil && uid >= 0 && gid >= 0 {
			found, a.UID, a.GID, a.Home, a.Shell = true, uid, gid, f[5], f[6]
		}
	})
	if err != nil {
		return a, fmt.Errorf("/etc/passwd cannot be read: %w", err)
	}
	if !found {
		return a, fmt.Errorf("there is no account %s in /etc/passwd", name)
	}
	if u, ok, err := e.LookupUser(serviceUser); err != nil {
		return a, err
	} else if ok && u.UID == a.UID {
		return a, errors.New("that account has ServerDock's own user id")
	}
	if a.Shell == "" {
		a.Shell = "/bin/sh"
	}
	switch path.Base(a.Shell) {
	case "nologin", "false", "true", "sync", "halt", "shutdown":
		return a, fmt.Errorf("the account %s has no login shell (%s)", name, a.Shell)
	}
	if !path.IsAbs(a.Shell) {
		return a, fmt.Errorf("the account %s has no login shell", name)
	}
	if st, err := os.Stat(e.p(a.Shell)); err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0o111 == 0 {
		return a, fmt.Errorf("the login shell %s of %s is not a program", a.Shell, name)
	}
	if why, err := e.shadowRefusal(name); err != nil {
		return a, fmt.Errorf("/etc/shadow cannot be read: %w", err)
	} else if why != "" {
		return a, fmt.Errorf("the account %s is %s", name, why)
	}
	groups, err := e.groups()
	if err != nil {
		return a, fmt.Errorf("/etc/group cannot be read: %w", err)
	}
	a.Groups = []int{a.GID}
	for _, g := range groups {
		if slices.Contains(g.members, name) && !slices.Contains(a.Groups, g.gid) {
			a.Groups = append(a.Groups, g.gid)
		}
	}
	slices.Sort(a.Groups[1:])
	return a, nil
}

// shadowRefusal is why /etc/shadow keeps the account out: "" when it does not. "Locked" is a
// password that somebody locked (passwd -l, usermod -L: "!" before a hash). A bare "!" or
// "*" only says that there is no password, as on the accounts of cloud images, which sign in
// with a key; expiring the account (usermod --expiredate 1) is what shuts such an account.
func (e *installEnv) shadowRefusal(name string) (string, error) {
	why, found := "", false
	today := e.now().Unix() / 86400
	err := e.readColonFile("/etc/shadow", 9, func(f []string) {
		if found || f[0] != name {
			return
		}
		found = true
		num := func(s string) (int64, bool) {
			n, err := strconv.ParseInt(s, 10, 64)
			return n, err == nil && n >= 0
		}
		if rest := strings.TrimLeft(f[1], "!"); rest != f[1] && rest != "" && rest != "*" {
			why = "locked"
			return
		}
		if exp, ok := num(f[7]); ok && exp <= today {
			why = "expired"
			return
		}
		changed, ok1 := num(f[2])
		max, ok2 := num(f[4])
		hasPassword := len(f[1]) > 1 && f[1][0] == '$'
		if hasPassword && ok1 && (changed == 0 || ok2 && max < 99999 && changed+max < today) {
			why = "expired (its password has to be changed first)"
		}
	})
	if err == nil && !found {
		why = "not in /etc/shadow"
	}
	return why, err
}

// ---- the root rule ----

// rootGroups are groups whose members are root in practice.
var rootGroups = []string{"docker", "lxd", "incus-admin", "incus", "libvirt", "microk8s", "disk"}

const dockerSocketPath = "/var/run/docker.sock"

func statGID(st os.FileInfo) (int, bool) {
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(sys.Gid), true
}

// canBecomeRoot says why the account is root in practice; empty when it is not. An answer
// that cannot be had counts as yes.
func (e *installEnv) canBecomeRoot(ctx context.Context, a shellAccount) []string {
	return e.canBecomeRootWith(a, func() ([]byte, error) { return e.sudoList(ctx, a.Name) })
}

// sudoList is what `sudo -l` says of the account.
func (e *installEnv) sudoList(ctx context.Context, name string) ([]byte, error) {
	return e.run(ctx, limitProgram, "sudo", "-n", "-l", "-U", name)
}

// canBecomeRootWith is canBecomeRoot for a caller that has asked sudo already, or asks once.
func (e *installEnv) canBecomeRootWith(a shellAccount, sudoList func() ([]byte, error)) []string {
	var why []string
	if a.UID == 0 {
		why = append(why, "it has user id 0")
	}
	groups, err := e.groups()
	if err != nil {
		return append(why, "its groups cannot be read")
	}
	for _, name := range rootGroups {
		if g, ok := groups[name]; ok && slices.Contains(a.Groups, g.gid) {
			why = append(why, "it is in the group "+name)
		}
	}
	// The group of the Docker socket may have another name (install --docker-group).
	if st, err := os.Stat(e.p(dockerSocketPath)); err == nil && st.Mode().Perm()&0o060 != 0 {
		if gid, ok := statGID(st); ok && slices.Contains(a.Groups, gid) {
			why = append(why, "its group may use the Docker socket")
		}
	}
	if empty, err := e.emptyPassword(a.Name); err != nil {
		why = append(why, "its password cannot be read")
	} else if empty {
		why = append(why, "it has an empty password")
	}
	if s := sudoWithoutPassword(a, groups, sudoList); s != "" {
		why = append(why, s)
	}
	return why
}

// emptyPassword: the account needs no password at all, so what sudo asks a password for it
// has for free.
func (e *installEnv) emptyPassword(name string) (empty bool, err error) {
	err = e.readColonFile("/etc/shadow", 9, func(f []string) {
		if f[0] == name && f[1] == "" {
			empty = true
		}
	})
	return empty, err
}

// sudoWithoutPassword reads `sudo -n -l -U NAME`. sudo-rs prints the NOPASSWD tags and no
// defaults (it has neither !authenticate nor exempt_group).
func sudoWithoutPassword(a shellAccount, groups map[string]groupEntry, sudoList func() ([]byte, error)) string {
	if a.UID == 0 {
		return ""
	}
	out, err := sudoList()
	if errors.Is(err, checks.ErrNotFound) {
		return "" // no sudo, so no sudo rules
	}
	const unreadable = "what sudo allows it cannot be read"
	if err != nil {
		return unreadable
	}
	s := string(out)
	if strings.Contains(s, "NOPASSWD:") || strings.Contains(s, "!authenticate") {
		return "sudo lets it through without a password"
	}
	// Then a password given in any terminal, over SSH for one, counts in this shell too.
	if strings.Contains(s, "timestamp_type=global") {
		return "sudo remembers a password for all its terminals (timestamp_type=global)"
	}
	for rest := s; ; {
		_, after, found := strings.Cut(rest, "exempt_group=")
		if !found {
			break
		}
		rest = after
		word, _, _ := strings.Cut(strings.TrimLeft(after, `"'`), ",")
		word = strings.Trim(strings.TrimSpace(word), `"'`)
		word, _, _ = strings.Cut(word, "\n")
		if g, ok := groups[word]; ok && slices.Contains(a.Groups, g.gid) {
			return "it is in sudo's exempt_group " + word
		}
	}
	if strings.Contains(s, "is not allowed to run sudo") || strings.Contains(s, "may run the following commands") {
		return ""
	}
	return unreadable
}

// ---- systemd ----

func (e *installEnv) ourShellUnits() bool {
	for abs := range hostShellUnits() {
		if exists, ours := e.ourUnitFile(abs); exists && ours {
			return true
		}
	}
	return false
}

func (e *installEnv) systemctl(ctx context.Context, args ...string) ([]byte, error) {
	e.logf("systemctl %s", strings.Join(args, " "))
	return e.run(ctx, limitProgram, "systemctl", args...)
}

// runningShells lists the instances systemd has that are not over.
func (e *installEnv) runningShells(ctx context.Context) ([]string, error) {
	out, err := e.systemctl(ctx, "list-units", "--all", "--plain", "--no-legend", hostShellInstances)
	if err != nil {
		return nil, err
	}
	var live []string
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) >= 3 && strings.HasPrefix(f[0], "serverdock-host-shell@") && f[2] != "inactive" && f[2] != "failed" {
			live = append(live, safeWord(f[0]))
		}
	}
	return live, nil
}

// shellLeft: systemd holds the shell's socket or a shell, whatever became of the files. An
// answer that cannot be had says nothing.
func (e *installEnv) shellLeft(ctx context.Context) bool {
	out, _ := e.systemctl(ctx, "is-active", hostShellSocketName)
	if strings.TrimSpace(string(out)) == "active" {
		return true
	}
	live, err := e.runningShells(ctx)
	return err == nil && len(live) > 0
}

// hostShellOff takes the permission away, stops the socket and every running shell, and
// removes our two units. systemd is always asked and told to stop, also when the files are
// gone or changed: whose they are only decides which of them are removed. It returns an
// error unless systemd lists no shell afterwards.
func (e *installEnv) hostShellOff(ctx context.Context) error {
	// The permission first: from here on no new session opens, whatever fails below.
	if err := removeIfExists(e.p(hostShellConf)); err != nil {
		return err
	}
	ours := e.ourShellUnits()
	steps := [][]string{{"stop", hostShellSocketName}, {"stop", hostShellInstances}}
	if exists, mine := e.ourUnitFile(hostShellSocketUnit); exists && mine {
		steps = append([][]string{{"disable", "--now", hostShellSocketName}}, steps...)
	}
	for _, step := range steps {
		// With nothing of ours, stopping a unit systemd does not know fails: nothing to say.
		if out, err := e.systemctl(ctx, step...); err != nil && ours {
			e.say("Note: systemctl %s did not succeed (%v %s).", step[0], err, strings.TrimSpace(string(out)))
		}
	}
	live, err := e.runningShells(ctx)
	if err != nil {
		return fmt.Errorf("systemd could not be asked whether a shell still runs: %w", err)
	}
	if len(live) > 0 {
		return fmt.Errorf("a shell is still running (%s). Stop it with: sudo systemctl kill %s", strings.Join(live, ", "), strings.Join(live, " "))
	}
	// is-active says "inactive" or "failed" and a non-zero status for a stopped socket.
	if out, _ := e.systemctl(ctx, "is-active", hostShellSocketName); strings.TrimSpace(string(out)) == "active" {
		return errors.New("the socket is still open")
	}
	if !ours {
		return nil
	}
	for abs := range hostShellUnits() {
		if exists, mine := e.ourUnitFile(abs); exists && mine {
			if err := removeIfExists(e.p(abs)); err != nil {
				return err
			}
		}
	}
	if out, err := e.systemctl(ctx, "daemon-reload"); err != nil {
		return fmt.Errorf("systemctl daemon-reload failed (%v %s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// refreshHostShellUnits is install's and upgrade's part: the two units are written again
// only if they exist and are ours. It never turns the shell on.
func (e *installEnv) refreshHostShellUnits() error {
	for abs, text := range hostShellUnits() {
		if exists, ours := e.ourUnitFile(abs); exists && ours {
			if err := e.writeSystemFile(abs, []byte(text), 0o644); err != nil {
				return err
			}
		}
	}
	return nil
}

// ---- inside the shell ----

// inHostShell: this process runs in the server shell. Two signs, and one is enough: its
// control group is a shell's unit, or a parent is the session process (sudo -i and su -
// move the shell to a scope of its own). procDir is /proc.
func inHostShell(procDir string, pid int) bool {
	read := func(name string) string {
		b, _ := readCapped(name, 64<<10)
		return string(b)
	}
	if strings.Contains(read(procDir+"/self/cgroup"), "serverdock-host-shell@") {
		return true
	}
	for i := 0; pid > 1 && i < 64; i++ {
		dir := procDir + "/" + strconv.Itoa(pid)
		if args := strings.Split(read(dir+"/cmdline"), "\x00"); len(args) > 1 && args[1] == hostShellSession {
			return true
		}
		// "pid (comm) state ppid ...": the name may hold spaces and brackets.
		stat := read(dir + "/stat")
		f := strings.Fields(stat[strings.LastIndexByte(stat, ')')+1:])
		if len(f) < 2 {
			break
		}
		pid, _ = strconv.Atoi(f[1])
	}
	return false
}

// ownProc is this machine's /proc; a test puts its own in its place.
var ownProc = "/proc"

// refusedInHostShell says so and returns true when command would cut off the shell it runs
// in: it stops the panel, and would be killed halfway.
func refusedInHostShell(out io.Writer, procDir, command string) bool {
	if !inHostShell(procDir, os.Getpid()) {
		return false
	}
	fmt.Fprintf(out, "serverdock %s: not in the shell from the panel. It stops the panel, which would end this shell and this command halfway. Run it over SSH or on the server's console. Nothing was changed.\n", command)
	return true
}

// ---- serverdock host-shell enable | disable | status ----

const hostShellWarning = `Turning on the shell on the server:
  - An admin of the panel who enters the server's name and a one-time code gets a shell as %s.
  - The code protects against a stolen browser session. It does not protect against a panel
    that has been taken over: such a panel can use the shell's socket without any code. It can
    already become root through Docker, so this adds no new kind of power.
  - Everything typed here passes through the panel: a taken-over panel, or a script in its
    page, can read it. Do not type passwords here that you would not give to the panel.
  - The journal holds each start and end. A taken-over panel can delete that too.
`

const hostShellLeft = "Not found this way: work that somebody handed to cron, systemd-run or another login, and a shell started with sudo -i or su -."

type hostShellOpts struct {
	User      string
	AllowRoot bool
}

// runHostShellCmd is `serverdock host-shell enable|disable|status`.
func runHostShellCmd(ctx context.Context, e *installEnv, action string, o hostShellOpts) int {
	fail := func(format string, a ...any) int {
		e.say("serverdock host-shell "+action+": "+format, a...)
		return 1
	}
	if refusedInHostShell(e.Out, e.p("/proc"), "host-shell") {
		return 1
	}
	if action == "status" {
		return e.hostShellStatus(ctx)
	}
	if e.EUID != e.RootUID {
		return fail("it must run as root (sudo). Nothing was changed.")
	}
	unlock, ref := e.acquireLock()
	if ref != nil {
		e.say("%s", ref.Msg)
		return ref.Exit
	}
	defer unlock()
	ctx = context.WithoutCancel(ctx)

	if action == "disable" {
		// The marker first: what the console turns off, only the console turns on (plan 0049 D13).
		marked := e.writeMarker(checks.HostShellOffMarker, hostShellOffText)
		if err := e.hostShellOff(ctx); err != nil {
			return fail("the shell on the server is NOT fully off: %v", err)
		}
		if marked != nil {
			return fail("the shell on the server is off, but the marker %s could not be written (%v), so this is not recorded. Run this again.", checks.HostShellOffMarker, marked)
		}
		e.say("The shell on the server is off. %s", hostShellLeft)
		return 0
	}

	// enable
	fsys := checks.OSFS{Root: e.Root}
	if checks.RunningInContainer(fsys) {
		return fail("this is a container, not a server with its own systemd. Nothing was changed.")
	}
	if st, err := os.Stat(e.p("/run/systemd/system")); err != nil || !st.IsDir() {
		return fail("this system does not run systemd, which holds the shell's socket. Nothing was changed.")
	}
	if _, ok, err := e.LookupUser(serviceUser); err != nil || !ok || !e.ourWrapper() {
		return fail("ServerDock is not installed here. Nothing was changed.")
	}
	for abs := range hostShellUnits() {
		if exists, ours := e.ourUnitFile(abs); exists && !ours {
			return fail("%s is not written by ServerDock. Move it away first. Nothing was changed.", abs)
		}
	}
	acct, err := e.shellAccountFor(o.User)
	if err != nil {
		return fail("%v. Nothing was changed.", err)
	}
	why := e.canBecomeRoot(ctx, acct)
	if len(why) > 0 && !o.AllowRoot {
		return fail("%s can become root without a password: %s. To give the panel such a shell, add --allow-root. Nothing was changed.", acct.Name, strings.Join(why, "; "))
	}
	e.say(hostShellWarning, acct.Name)
	if len(why) > 0 {
		e.say("%s can become root without a password: %s.", acct.Name, strings.Join(why, "; "))
	}
	answer, ok := "", false
	if e.Ask != nil {
		answer, ok = e.Ask("Turn it on? Type yes:")
	}
	if !ok || strings.TrimSpace(answer) != "yes" {
		return fail("not confirmed. Nothing was changed.")
	}
	// A shell that is open for another account, or with more rights, ends now.
	if old, err := e.readHostShellConfig(); e.ourShellUnits() && (err != nil || old.User != acct.Name || old.AllowRoot && !o.AllowRoot) {
		if err := e.hostShellOff(ctx); err != nil {
			return fail("the shell that was on could not be turned off: %v", err)
		}
	}
	undo := func(format string, a ...any) int {
		if err := e.hostShellOff(ctx); err != nil {
			e.say("Note: the shell could not be turned off again: %v", err)
		}
		return fail(format, a...)
	}
	for abs, text := range hostShellUnits() {
		if err := e.writeSystemFile(abs, []byte(text), 0o644); err != nil {
			return undo("%v", err)
		}
	}
	cfg := hostShellConfig{User: acct.Name, AllowRoot: o.AllowRoot, CanRoot: len(why) > 0}
	// 0755 whatever the umask: the panel's account has to read the file in it.
	if err := e.mkdirRoot(instEtc, 0o755); err != nil {
		return undo("%v", err)
	}
	// 0644: the panel reads it for the server's page. It holds no secret.
	if err := e.writeSystemFile(hostShellConf, []byte(cfg.text()), 0o644); err != nil {
		return undo("%v", err)
	}
	for _, step := range [][]string{{"daemon-reload"}, {"enable", "--now", hostShellSocketName}} {
		if out, err := e.systemctl(ctx, step...); err != nil {
			return undo("systemctl %s failed (%v %s). The shell is off.", step[0], err, strings.TrimSpace(string(out)))
		}
	}
	// Last, so that a failed enable leaves the console's "off" as it was.
	if err := removeIfExists(e.p(checks.HostShellOffMarker)); err != nil {
		return undo("the marker %s could not be removed: %v. The shell is off.", checks.HostShellOffMarker, err)
	}
	e.say("The shell on the server is on, as %s. Turn it off with: sudo serverdock host-shell disable", acct.Name)
	return 0
}

// hostShellStatus reads only.
func (e *installEnv) hostShellStatus(ctx context.Context) int {
	cfg, err := e.readHostShellConfig()
	switch {
	case errors.Is(err, errShellOff):
		sctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		if e.shellLeft(sctx) {
			e.say("No new shell opens, but systemd still holds the shell's socket or a shell. End it with: sudo serverdock host-shell disable")
			return 1
		}
		e.say("The shell on the server is off.")
		if e.ourShellUnits() {
			e.say("Its units are still there. Remove them with: sudo serverdock host-shell disable")
		}
		return 0
	case err != nil:
		e.say("serverdock host-shell status: %v. No shell opens. Run: sudo serverdock host-shell disable", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	out, _ := e.systemctl(ctx, "is-active", hostShellSocketName)
	if strings.TrimSpace(string(out)) != "active" {
		e.say("The shell on the server is set up for %s, but its socket is not open: no shell opens. Turn it on again, or disable it.", cfg.User)
		return 1
	}
	e.say("The shell on the server is on, as %s.", cfg.User)
	acct, err := e.shellAccountFor(cfg.User)
	switch {
	case err != nil:
		e.say("No shell opens: %v.", err)
	case e.EUID != e.RootUID:
		if cfg.CanRoot {
			e.say("%s could become root without a password when it was turned on.", cfg.User)
		}
		e.say("Run with sudo to check the account again.")
	default:
		if why := e.canBecomeRoot(ctx, acct); len(why) > 0 {
			e.say("%s can become root without a password: %s.", cfg.User, strings.Join(why, "; "))
			if !cfg.AllowRoot {
				e.say("No shell opens, because it was turned on without --allow-root.")
			}
		}
	}
	if live, err := e.runningShells(ctx); err == nil && len(live) > 0 {
		e.say("A shell is open now.")
	}
	return 0
}

// hostShellMain serves "host-shell" and "host-shell-session".
func hostShellMain(args []string, stdout, stderr io.Writer) int {
	if args[0] == hostShellSession {
		if len(args) != 1 {
			fmt.Fprintln(stderr, "usage: serverdock host-shell-session (only systemd runs it)")
			return 2
		}
		return hostShellSessionMain(stderr)
	}
	usage := func() int {
		fmt.Fprintln(stderr, "usage: serverdock host-shell enable --user NAME [--allow-root] | disable | status")
		return 2
	}
	if len(args) < 2 || args[1] != "enable" && args[1] != "disable" && args[1] != "status" {
		return usage()
	}
	var o hostShellOpts
	fl := flag.NewFlagSet("host-shell "+args[1], flag.ContinueOnError)
	fl.SetOutput(stderr)
	if args[1] == "enable" {
		fl.StringVar(&o.User, "user", "", "the account the shell runs as")
		fl.BoolVar(&o.AllowRoot, "allow-root", false, "accept an account that can become root without a password")
	}
	if err := fl.Parse(args[2:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fl.NArg() != 0 || args[1] == "enable" && o.User == "" {
		return usage()
	}
	env, err := realInstallEnv(stdout, installOpts{})
	if err != nil {
		fmt.Fprintln(stderr, "serverdock host-shell:", err)
		return 1
	}
	ctx, stop := signalContext()
	defer stop()
	return runHostShellCmd(ctx, env, args[1], o)
}
