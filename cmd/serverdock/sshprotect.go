package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// SSH protection as root changes it (plan 0060 D3): one file for sshd, and a way back that
// runs no ServerDock program. The order is always the same: the old file is on disk, the
// timer is armed, then the new file is written, checked and loaded. A person locked out of
// their server is the worst case, so every doubt goes back or changes nothing.

const (
	// limitSSHProg bounds one program.
	limitSSHProg = 40 * time.Second
	// sshLockWait is how long an operation waits for the SSH lock.
	sshLockWait = 30 * time.Second
	// sshOverdue is how long past its deadline a change is left to its timer.
	sshOverdue = time.Minute
	// bannerFor is how long SSH is given to answer.
	bannerFor = 5 * time.Second
)

// sshGuard is the server's SSH protection. h is nil at the console and in uninstall, where
// sshd's settings and the accounts are not judged.
type sshGuard struct {
	e   *installEnv
	h   *hostJobEnv
	gid int
}

func (e *installEnv) sshGuard() sshGuard {
	g := sshGuard{e: e}
	if u, ok, err := e.LookupUser(serviceUser); err == nil && ok {
		g.gid = u.GID
	}
	return g
}

func (h *hostJobEnv) sshGuard() sshGuard {
	g := h.Install.sshGuard()
	g.h = h
	return g
}

// run runs one program with fixed arguments, never a shell. The output is returned also
// when the program failed.
func (g sshGuard) run(ctx context.Context, argv ...string) ([]string, error) {
	if g.h != nil {
		return g.h.lines(ctx, hostProgEnv, argv...)
	}
	out, err := g.e.run(ctx, limitSSHProg, argv[0], argv[1:]...)
	return strings.Split(strings.TrimRight(string(out), "\n"), "\n"), err
}

func (g sshGuard) say(format string, a ...any) { g.e.logf(format, a...) }

func (g sshGuard) fsys() checks.FS { return checks.OSFS{Root: g.e.Root} }

func (g sshGuard) mono() int64 {
	if g.e.Mono != nil {
		return g.e.Mono()
	}
	return hostjob.Monotonic()
}

func (g sshGuard) bootID() string { return hostjob.ReadBootID(g.fsys()) }

// lock takes the flock that the restore unit takes too: 0600 and root's, so that the
// service cannot open it and hold the way back up.
//
// The restore unit waits for it, and systemd holds SSH's units back while that unit runs. So
// once a way back may run, nobody asks systemd for anything of SSH's while holding it: apply
// is the one exception, and its job ends before the timer fires.
func (g sshGuard) lock(ctx context.Context) (release func(), err error) {
	p := g.e.p(hostjob.SSHLockPath)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(p, os.O_RDONLY|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return nil, err
	}
	deadline := time.Now().Add(sshLockWait)
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return sync1(func() { _ = f.Close() }), nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(deadline) || ctx.Err() != nil {
			_ = f.Close()
			return nil, err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// sync1 is f, run once.
func sync1(f func()) func() {
	done := false
	return func() {
		if !done {
			done = true
			f()
		}
	}
}

// ---- files ----

func syncPath(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// writeSSHFile replaces the file at abs atomically: a name sshd does not read, fsync, rename,
// fsync of the folder.
func (g sshGuard) writeSSHFile(abs string, b []byte, mode os.FileMode, gid int) error {
	to := g.e.p(abs)
	tmp := filepath.Join(filepath.Dir(to), "."+filepath.Base(to)+".tmp")
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	if gid >= 0 {
		err = f.Chown(g.e.RootUID, gid)
	}
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, to); err != nil {
		return err
	}
	return syncPath(filepath.Dir(to))
}

// stateDirs makes the state folders: root's, readable by the service's group only.
func (g sshGuard) stateDirs() error {
	if err := os.MkdirAll(g.e.p(checks.HostStateDir), 0o755); err != nil {
		return err
	}
	for _, abs := range []string{hostjob.SSHStateDir, hostjob.SSHPendingDir} {
		d := g.e.p(abs)
		if err := os.Mkdir(d, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		st, err := os.Lstat(d)
		if err != nil {
			return err
		}
		if !st.IsDir() || statUID(st) != g.e.RootUID {
			return fmt.Errorf("%s is not a folder of root's", abs)
		}
		if err := os.Lchown(d, g.e.RootUID, g.gid); err != nil {
			return err
		}
		if err := os.Chmod(d, 0o750); err != nil {
			return err
		}
	}
	return nil
}

func (g sshGuard) writeState(abs string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return g.writeSSHFile(abs, append(b, '\n'), 0o640, g.gid)
}

// file reads ServerDock's file (or the old one) as it is. exists is false without it; ours
// is false for a link, another owner or other text.
func (g sshGuard) file(abs string) (b []byte, s hostjob.SSHSettings, exists, ours bool) {
	s = hostjob.SSHSettings{Password: hostjob.SSHOwn, Root: hostjob.SSHOwn}
	st, err := os.Lstat(g.e.p(abs))
	if errors.Is(err, fs.ErrNotExist) {
		return s.Render(), s, false, true
	}
	if err != nil || !st.Mode().IsRegular() || statUID(st) != g.e.RootUID {
		return nil, s, true, false
	}
	if b, err = readCapped(g.e.p(abs), 4<<10); err != nil {
		return nil, s, true, false
	}
	got, ok := hostjob.ParseSSHFile(b)
	if !ok {
		return nil, s, true, false
	}
	return b, got, true, true
}

func (g sshGuard) removePending() {
	_ = os.RemoveAll(g.e.p(hostjob.SSHPendingDir))
	_ = syncPath(g.e.p(hostjob.SSHStateDir))
}

func (g sshGuard) removeFile(abs string) error {
	if err := removeIfExists(g.e.p(abs)); err != nil {
		return err
	}
	_ = syncPath(filepath.Dir(g.e.p(abs)))
	return nil
}

func (g sshGuard) marker() bool {
	_, err := os.Lstat(g.e.p(hostjob.SSHOffMarker))
	return err == nil
}

// ---- SSH as it runs ----

// active are the units of SSH that run.
func (g sshGuard) active(ctx context.Context) []string {
	out := []string{}
	for _, u := range hostjob.SSHUnits {
		lines, _ := g.run(ctx, "systemctl", "is-active", u)
		if len(lines) > 0 {
			switch strings.TrimSpace(lines[0]) {
			case "active", "reloading", "activating":
				out = append(out, u)
			}
		}
	}
	return out
}

// place is an address and a port as they are compared: every "all addresses" is "*".
func place(addressPort string) (string, bool) {
	host, port, err := net.SplitHostPort(addressPort)
	if err != nil {
		return "", false
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return "", false
	}
	host, _, _ = strings.Cut(host, "%")
	if ip := net.ParseIP(host); ip != nil {
		host = ip.String()
		if ip.IsUnspecified() {
			host = "*"
		}
	}
	if host == "" {
		host = "*"
	}
	return net.JoinHostPort(host, port), true
}

func places(list []string) []string {
	out := []string{}
	for _, l := range list {
		if p, ok := place(l); ok && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// listens is where SSH listens now: what ssh.socket says when it is active, otherwise the
// sockets of sshd's main process. Nil: it cannot be told.
func (g sshGuard) listens(ctx context.Context, active []string) []string {
	var found []string
	if slices.Contains(active, "ssh.socket") {
		lines, err := g.run(ctx, "systemctl", "show", "-p", "Listen", "ssh.socket")
		if err != nil {
			return nil
		}
		for _, l := range lines {
			v, ok := strings.CutSuffix(strings.TrimPrefix(strings.TrimSpace(l), "Listen="), " (Stream)")
			if !ok {
				continue
			}
			if n, err := strconv.Atoi(v); err == nil {
				v = ":" + strconv.Itoa(n)
			}
			found = append(found, v)
		}
		return places(found)
	}
	lines, err := g.run(ctx, "systemctl", "show", "-p", "MainPID", "ssh.service")
	if err != nil || len(lines) == 0 {
		return nil
	}
	pid, err := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(lines[0]), "MainPID="))
	if err != nil || pid < 2 {
		return nil
	}
	return g.listeningOf(pid)
}

// listeningOf are the places where the process pid listens in the server's own network.
func (g sshGuard) listeningOf(pid int) []string {
	var found []string
	dir := g.e.p("/proc/" + strconv.Itoa(pid) + "/fd")
	mine := map[string]bool{}
	for _, name := range g.e.listNames("/proc/" + strconv.Itoa(pid) + "/fd") {
		if target, err := os.Readlink(filepath.Join(dir, name)); err == nil {
			if inode, ok := strings.CutPrefix(target, "socket:["); ok {
				mine[strings.TrimSuffix(inode, "]")] = true
			}
		}
	}
	for _, table := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		b, err := readCapped(g.e.p(table), 4<<20)
		if err != nil {
			continue
		}
		for line := range strings.Lines(string(b)) {
			f := strings.Fields(line)
			if len(f) < 10 || f[3] != "0A" || !mine[f[9]] {
				continue
			}
			ah, ph, ok := strings.Cut(f[1], ":")
			port, err := strconv.ParseUint(ph, 16, 16)
			a, good := checks.ParseProcNetAddr(ah)
			if ok && err == nil && good {
				found = append(found, net.JoinHostPort(a.String(), strconv.FormatUint(port, 10)))
			}
		}
	}
	return places(found)
}

// sameListen says sshd's files and the running sockets agree.
func sameListen(configured, listening []string) bool {
	return len(listening) > 0 && slices.Equal(places(configured), listening)
}

func sshBanner(ctx context.Context, address string) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	c, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		return false
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	b := make([]byte, 4)
	_, err = io.ReadFull(c, b)
	return err == nil && string(b) == "SSH-"
}

// answers says an SSH banner comes from every port of the places, over loopback for "all
// addresses". It tries for a few seconds.
func (g sshGuard) answers(ctx context.Context, listening []string) bool {
	banner := g.e.SSHBanner
	if banner == nil {
		banner = sshBanner
	}
	ports := map[string][]string{}
	for _, l := range listening {
		host, port, err := net.SplitHostPort(l)
		if err != nil {
			continue
		}
		if host == "*" {
			ports[port] = append(ports[port], "127.0.0.1", "::1")
		} else {
			ports[port] = append(ports[port], host)
		}
	}
	if len(ports) == 0 {
		return false
	}
	deadline := time.Now().Add(bannerFor)
	for {
		ok := true
		for port, hosts := range ports {
			ok = ok && slices.ContainsFunc(hosts, func(h string) bool { return banner(ctx, net.JoinHostPort(h, port)) })
		}
		if ok || time.Now().After(deadline) || ctx.Err() != nil {
			return ok
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// load has the running SSH read its files again. With ssh.socket active the service is
// restarted, not reloaded: sshd of Debian 12 and 13 exits on a reload there, because it
// tries to open the port that the socket holds. Open sessions stay (KillMode=process).
// A restart with a broken file would stop SSH, so the files are tested first.
func (g sshGuard) load(ctx context.Context) error {
	active := g.active(ctx)
	if !slices.Contains(active, "ssh.socket") {
		_, err := g.run(ctx, "systemctl", "try-reload-or-restart", "ssh.service")
		return err
	}
	if !slices.Contains(active, "ssh.service") {
		return nil // the next connection starts it, with the new files
	}
	if _, err := g.run(ctx, "sshd", "-t"); err != nil {
		return err
	}
	_, err := g.run(ctx, "systemctl", "restart", "ssh.service")
	return err
}

// restartKeepsSessions says the restart that socket mode needs leaves open sessions: the
// unit kills only the daemon itself.
func (g sshGuard) restartKeepsSessions(ctx context.Context, active []string) bool {
	if !slices.Contains(active, "ssh.socket") {
		return true
	}
	lines, err := g.run(ctx, "systemctl", "show", "-p", "KillMode", "ssh.service")
	return err == nil && len(lines) > 0 && strings.TrimSpace(lines[0]) == "KillMode=process"
}

// healthy says what ran before still does, and SSH answers. A socket starts the service on a
// connection, so with one the service need not be running yet.
func (g sshGuard) healthy(ctx context.Context, before, listening []string) bool {
	if slices.Contains(before, "ssh.socket") {
		before = []string{"ssh.socket"}
	}
	deadline := time.Now().Add(bannerFor)
	for {
		now := g.active(ctx)
		up := !slices.ContainsFunc(before, func(u string) bool { return !slices.Contains(now, u) })
		if up && g.answers(ctx, listening) {
			return true
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return false
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// sshdProcesses are the processes of sshd that run now: a sign-in of one of them began before
// the reload, so it says nothing about the new settings (D4).
func (g sshGuard) sshdProcesses() []int {
	out := []int{}
	for _, name := range g.e.listNames("/proc") {
		pid, err := strconv.Atoi(name)
		if err != nil {
			continue
		}
		b, err := readCapped(g.e.p("/proc/"+name+"/comm"), 64)
		if err != nil {
			continue
		}
		switch strings.TrimSpace(string(b)) {
		case "sshd", "sshd-session", "sshd-auth":
			if len(out) < 1000 {
				out = append(out, pid)
			}
		}
	}
	return out
}

func (g sshGuard) stopTimer(ctx context.Context) {
	// A unit that is not there is not an error worth saying.
	_, _ = g.run(ctx, "systemctl", "stop", hostjob.SSHTimer+".timer")
}

// arm makes the timer that runs the way back and starts what ran before.
func (g sshGuard) arm(ctx context.Context, active []string) error {
	timer, service := hostjob.SSHTimer+".timer", hostjob.SSHTimer+".service"
	_, _ = g.run(ctx, "systemctl", "stop", timer, service)
	_, _ = g.run(ctx, "systemctl", "reset-failed", timer, service)
	// Without AccuracySec systemd may add half a minute and more.
	argv := []string{"systemd-run", "--collect", "--quiet", "--unit=" + hostjob.SSHTimer,
		"--on-active=" + strconv.Itoa(hostjob.SSHWaitSeconds) + "s", "--timer-property=AccuracySec=100ms",
		"systemctl", "start", hostjob.SSHUndoUnit}
	_, err := g.run(ctx, append(argv, active...)...)
	return err
}

// settled says nothing is left to go back to: the files of the way back are gone.
func (g sshGuard) settled() bool {
	_, old := os.Lstat(g.e.p(hostjob.SSHOldFile))
	_, pending := os.Lstat(g.e.p(hostjob.SSHPendingDir))
	return errors.Is(old, fs.ErrNotExist) && errors.Is(pending, fs.ErrNotExist)
}

// goBack runs the way back now and starts what ran before. A reason when the files or SSH are
// not as they should be afterwards; the timer then stays. The caller does not hold the lock:
// the restore unit takes it.
func (g sshGuard) goBack(ctx context.Context, active, listening []string) string {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	_, err := g.run(ctx, append([]string{"systemctl", "start", hostjob.SSHUndoUnit}, active...)...)
	if len(listening) == 0 {
		listening = places(g.sshdListen(ctx))
	}
	up := g.healthy(ctx, active, listening)
	if !up {
		// A plain start, with no reload, of what ran before.
		_, _ = g.run(ctx, append([]string{"systemctl", "reset-failed"}, active...)...)
		_, _ = g.run(ctx, append([]string{"systemctl", "start"}, active...)...)
		up = g.healthy(ctx, active, listening)
	}
	settled := g.settled()
	if settled && up && err == nil {
		g.stopTimer(ctx)
		return ""
	}
	g.say("the way back did not finish: files %v, SSH answers %v, %v", settled, up, err)
	if settled && !up {
		return hostjob.ReasonSSHBackFailed
	}
	return hostjob.ReasonSSHNotRestored
}

// sshdListen asks sshd where its files say it listens.
func (g sshGuard) sshdListen(ctx context.Context) []string {
	lines, err := g.run(ctx, "sshd", "-T")
	if err != nil {
		return nil
	}
	return hostjob.ParseSSHD(lines).Listen
}

// overdue runs the way back for a change that is past its time: a helper was killed before
// it armed the timer. So does it for a record that cannot be read: it is root's own, and
// nothing else would ever end it.
func (g sshGuard) overdue(ctx context.Context) {
	c, waiting, err := hostjob.ReadSSHChange(g.fsys(), g.bootID())
	switch {
	case err != nil:
		c.Active = hostjob.ReadSSHLast(g.fsys()).Active
	case !waiting || g.mono() <= c.Deadline+int64(sshOverdue):
		return
	}
	unlock, err := g.lock(ctx)
	if err != nil {
		return
	}
	unlock()
	g.say("a change of SSH's settings is past its time: going back")
	g.goBack(ctx, c.Active, nil)
}

// ---- judging ----

const (
	rankNo = iota
	rankForced
	rankKeys
	rankYes
)

// rootRank is how much sshd lets root do. "without-password" is what `sshd -T` of most
// versions prints for "prohibit-password": one value.
func rootRank(v string) int {
	switch v {
	case "yes":
		return rankYes
	case "prohibit-password", "without-password":
		return rankKeys
	case "forced-commands-only":
		return rankForced
	}
	return rankNo
}

func rootWord(c hostjob.SSHDConfig) string {
	if !c.OK {
		return "unknown"
	}
	return []string{"no", "forced", "keys", "yes"}[rootRank(c.PermitRootLogin)]
}

// wanted is sshd's settings as they will be with the choice, as far as it can be said before
// the file is written: a line that is taken away leaves what is there, which is never more
// than it is now believed to allow.
func wanted(c hostjob.SSHDConfig, s hostjob.SSHSettings) hostjob.SSHDConfig {
	if s.Password == hostjob.SSHOff {
		c.PasswordAuth, c.KbdInteractive = false, "no"
	}
	switch s.Root {
	case hostjob.SSHKeys:
		c.PermitRootLogin = "prohibit-password"
	case hostjob.SSHOff:
		c.PermitRootLogin = "no"
	}
	return c
}

// shows says `sshd -T` has exactly the values of the choice.
func shows(c hostjob.SSHDConfig, s hostjob.SSHSettings) bool {
	switch {
	case !c.OK:
		return false
	case s.Password == hostjob.SSHOff && (c.PasswordAuth || c.KbdInteractive != "no"):
		return false
	case s.Root == hostjob.SSHKeys && rootRank(c.PermitRootLogin) != rankKeys:
		return false
	case s.Root == hostjob.SSHOff && rootRank(c.PermitRootLogin) != rankNo:
		return false
	}
	return true
}

// stricter says some value of after lets fewer in than before.
func stricter(before, after hostjob.SSHDConfig) bool {
	return before.PasswordAuth && !after.PasswordAuth ||
		before.KbdInteractive != "no" && after.KbdInteractive == "no" ||
		rootRank(after.PermitRootLogin) < rootRank(before.PermitRootLogin)
}

// mixed says the request removes one limit while it sets the other.
func mixed(old, next hostjob.SSHSettings) bool {
	removed := func(o, n string) bool { return o != hostjob.SSHOwn && n == hostjob.SSHOwn }
	set := func(o, n string) bool { return n != hostjob.SSHOwn && n != o }
	return removed(old.Password, next.Password) && set(old.Root, next.Root) || removed(old.Root, next.Root) && set(old.Password, next.Password)
}

// provers are the accounts that can act as root with a key when sshd is as c, and their keys.
func provers(s sshState, c hostjob.SSHDConfig, accounts []sshAccount, keys map[string][]keysFile) []hostjob.SSHProver {
	s.conf = c
	out := []hostjob.SSHProver{}
	for _, a := range accounts {
		if fps := usableFingerprints(s, a, keys[a.Name], ""); len(fps) > 0 {
			out = append(out, hostjob.SSHProver{Account: a.Name, Fingerprints: fps})
		}
	}
	return out
}

// maxProverKeys bounds the keys of the record: a record that cannot be read again (32 KB)
// could never be kept. A key past it does not count as a proof; the tick remains.
const maxProverKeys = 250

func capProvers(in []hostjob.SSHProver) []hostjob.SSHProver {
	out, left := []hostjob.SSHProver{}, maxProverKeys
	for _, p := range in {
		if left == 0 {
			break
		}
		p.Fingerprints = p.Fingerprints[:min(len(p.Fingerprints), left)]
		left -= len(p.Fingerprints)
		out = append(out, p)
	}
	return out
}

// adminKeys reads the keys of the accounts that count.
func (g sshGuard) adminKeys(ctx context.Context, s sshState, accounts []sshAccount) map[string][]keysFile {
	out := map[string][]keysFile{}
	for _, a := range accounts {
		if a.admin() {
			out[a.Name] = g.h.readKeys(ctx, s, a)
		}
	}
	return out
}

// sshRefusal is why a choice is refused with sshd as it is (D2), "" when it is not.
func sshRefusal(s sshState, accounts []sshAccount, keys map[string][]keysFile, old, next hostjob.SSHSettings) string {
	c := s.conf
	if !c.OK || len(s.unsure) > 0 {
		return hostjob.ReasonSSHUnsure
	}
	// "keys" never loosens. Only where our own setting is "keys" already may sshd be below it:
	// by our "off" we cannot see the server's own, so the way from there is "own" first.
	if next.Root == hostjob.SSHKeys && old.Root != hostjob.SSHKeys && rootRank(c.PermitRootLogin) < rankKeys {
		return hostjob.ReasonSSHLoosens
	}
	passwordOff := next.Password == hostjob.SSHOff && old.Password != hostjob.SSHOff
	rootLimit := next.Root != hostjob.SSHOwn && next.Root != old.Root
	if passwordOff && (!c.PubkeyAuth || !c.Alone("publickey")) {
		return hostjob.ReasonSSHMethods
	}
	if !passwordOff && !rootLimit {
		return ""
	}
	after := wanted(c, next)
	if len(provers(s, after, accounts, keys)) > 0 {
		return ""
	}
	if next.Root == hostjob.SSHOff && len(provers(s, c, accounts, keys)) > 0 {
		return hostjob.ReasonSSHRootOnly
	}
	return hostjob.ReasonSSHNoKey
}

// seenDigest is what a change sends back: our file and what sshd does with these settings.
func seenDigest(file []byte, c hostjob.SSHDConfig) string {
	h := sha256.Sum256(fmt.Appendf(nil, "%s\x00%v %s %d %v %v %v", file, c.PasswordAuth, c.KbdInteractive,
		rootRank(c.PermitRootLogin), c.PubkeyAuth, c.AuthMethods, places(c.Listen)))
	return hex.EncodeToString(h[:16])
}

// ---- change, keep, back ----

// apply is D3. It returns a reason of a refusal or a failure, "" when the change is made: it
// then waits for Keep, or, when nothing became stricter, is done.
func (g sshGuard) apply(ctx context.Context, id, session, seen string, next hostjob.SSHSettings, step func(string)) string {
	unlock, err := g.lock(ctx)
	if err != nil {
		return hostjob.ReasonBusy
	}
	defer unlock()
	// Under the lock: a `ssh reset` that was running has written its marker.
	if g.marker() {
		return hostjob.ReasonSSHConsole
	}
	if checks.HostChangeArmed(g.fsys()) {
		return hostjob.ReasonChangeWaiting
	}
	oldFile, old, _, ours := g.file(hostjob.SSHDropIn)
	_, _, _, oldOurs := g.file(hostjob.SSHOldFile)
	if !ours || !oldOurs {
		return hostjob.ReasonForeignFile
	}
	s := g.h.sshdState(ctx)
	if !s.conf.OK || len(s.unsure) > 0 {
		return hostjob.ReasonSSHUnsure
	}
	if _, err := g.run(ctx, "sshd", "-t"); err != nil {
		return hostjob.ReasonSSHConfig
	}
	active := g.active(ctx)
	if len(active) == 0 {
		return hostjob.ReasonSSHNoAnswer
	}
	if !g.restartKeepsSessions(ctx, active) {
		return hostjob.ReasonSSHUnsure
	}
	listening := g.listens(ctx, active)
	if len(listening) > 0 && !sameListen(s.conf.Listen, listening) {
		return hostjob.ReasonSSHUnloaded
	}
	if !g.answers(ctx, listening) {
		return hostjob.ReasonSSHNoAnswer
	}
	if seen != seenDigest(oldFile, s.conf) {
		return hostjob.ReasonSSHChanged
	}
	accounts, err := g.h.signInAccounts(ctx, s)
	if err != nil {
		return hostjob.ReasonCommand
	}
	keys := g.adminKeys(ctx, s, accounts)
	if reason := sshRefusal(s, accounts, keys, old, next); reason != "" {
		return reason
	}
	if ctx.Err() != nil {
		return hostjob.ReasonStopped
	}
	if foreign := g.foreignUnit(); foreign != "" {
		return hostjob.ReasonForeignFile
	}
	if err := g.writeUnits(ctx); err != nil {
		g.say("the units could not be written: %v", err)
		return hostjob.ReasonCommand
	}

	step(hostjob.StepSaving)
	change := hostjob.SSHChange{Format: hostjob.SSHFormat, ID: id, BootID: g.bootID(), Session: session,
		Deadline: g.mono() + int64(hostjob.SSHWaitSeconds*time.Second), New: next, Old: old, Active: active,
		Before: []int{}, Provers: []hostjob.SSHProver{}}
	// The deadline first: a kill from here on is put right by the next job or page view.
	g.removePending()
	err = g.stateDirs()
	if err == nil {
		err = g.writeState(hostjob.SSHChangeFile, change)
	}
	if err == nil {
		err = os.MkdirAll(filepath.Dir(g.e.p(hostjob.SSHDropIn)), 0o755)
	}
	if err == nil {
		err = g.writeSSHFile(hostjob.SSHOldFile, oldFile, 0o644, -1)
	}
	cleanup := func() {
		_ = g.removeFile(hostjob.SSHOldFile)
		g.removePending()
	}
	if err != nil {
		g.say("the old settings could not be saved: %v", err)
		cleanup()
		return hostjob.ReasonCommand
	}
	// Written once, before the way back is armed: a change that dies from here on is known.
	if err := g.writeState(hostjob.SSHLastFile, hostjob.SSHLast{Format: hostjob.SSHFormat, ID: id, New: next, Active: active}); err != nil {
		g.say("the change could not be noted: %v", err)
		cleanup()
		return hostjob.ReasonCommand
	}
	if g.hook("saved") != nil {
		return hostjob.ReasonCommand
	}
	// The way back first. Without it nothing is changed.
	step(hostjob.StepApplying)
	if err := g.arm(ctx, active); err != nil {
		g.say("the timer could not be armed: %v", err)
		cleanup()
		return hostjob.ReasonCommand
	}
	if g.hook("armed") != nil {
		return hostjob.ReasonCommand
	}
	// undo takes the file back before SSH was reloaded.
	undo := func(reason string) string {
		if err := os.Rename(g.e.p(hostjob.SSHOldFile), g.e.p(hostjob.SSHDropIn)); err != nil {
			return reason // the timer is still armed
		}
		_ = syncPath(filepath.Dir(g.e.p(hostjob.SSHDropIn)))
		g.stopTimer(ctx)
		g.removePending()
		return reason
	}
	if err := g.writeSSHFile(hostjob.SSHDropIn, next.Render(), 0o644, -1); err != nil {
		g.say("the new settings could not be written: %v", err)
		return undo(hostjob.ReasonCommand)
	}
	step(hostjob.StepVerifying)
	if _, err := g.run(ctx, "sshd", "-t"); err != nil {
		return undo(hostjob.ReasonSSHConfig)
	}
	after := g.h.sshdState(ctx)
	if !shows(after.conf, next) {
		return undo(hostjob.ReasonSSHNoInclude)
	}
	if reason := sshRefusal(after, accounts, keys, old, next); reason != "" {
		return undo(reason)
	}
	if ctx.Err() != nil {
		return undo(hostjob.ReasonStopped)
	}
	if g.hook("written") != nil {
		return hostjob.ReasonCommand
	}
	// SSH is never stopped: a reload keeps open sessions, and does nothing to a unit that is
	// not running.
	err = g.load(ctx)
	// A reload returns before sshd has read its files again: the old listener would answer.
	g.h.pause(ctx, time.Second)
	if err != nil || !g.healthy(ctx, active, listening) {
		g.say("SSH did not come back from the reload: going back")
		unlock() // the restore unit takes the lock
		if reason := g.goBack(ctx, active, listening); reason != "" {
			return reason
		}
		return hostjob.ReasonSSHDied
	}
	if g.hook("loaded") != nil {
		return hostjob.ReasonCommand
	}
	change.LoadNS, change.Before = g.mono(), g.sshdProcesses()
	change.Provers = capProvers(provers(after, after.conf, accounts, keys))
	if !stricter(s.conf, after.conf) && !mixed(old, next) {
		// Nothing lets fewer in than before: kept at once.
		if err := g.commit(); err != nil {
			g.say("the change could not be kept: %v", err)
			return hostjob.ReasonCommand // it goes back by itself
		}
		g.stopTimer(ctx)
		g.clearNotice(ctx)
		return ""
	}
	if err := g.writeState(hostjob.SSHChangeFile, change); err != nil {
		unlock() // the restore unit takes the lock
		if reason := g.goBack(ctx, active, listening); reason != "" {
			return reason
		}
		return hostjob.ReasonCommand
	}
	g.clearNotice(ctx)
	return ""
}

func (g sshGuard) hook(step string) error {
	if g.h == nil {
		return nil
	}
	return g.h.hook("ssh-" + step)
}

// commit keeps a change: the old settings go (from here on it is kept), then pending/. It
// writes nothing, so a full disk does not stop it.
func (g sshGuard) commit() error {
	if err := g.removeFile(hostjob.SSHOldFile); err != nil {
		return err
	}
	g.removePending()
	return nil
}

func (g sshGuard) kept(id string) bool {
	return hostjob.SSHKept(g.fsys(), hostjob.ReadSSHLast(g.fsys()), id)
}

// keep confirms the change id of the session that applied it.
func (g sshGuard) keep(ctx context.Context, id, session string) string {
	unlock, err := g.lock(ctx)
	if err != nil {
		return hostjob.ReasonBusy
	}
	defer unlock()
	c, waiting, err := hostjob.ReadSSHChange(g.fsys(), g.bootID())
	if err != nil {
		return hostjob.ReasonCommand
	}
	if !waiting {
		if g.kept(id) {
			return ""
		}
		return hostjob.ReasonSSHGone
	}
	switch {
	case c.ID != id || c.LoadNS <= 0:
		return hostjob.ReasonSSHGone
	case c.Session != session:
		return hostjob.ReasonSSHSession
	}
	if _, err := os.Lstat(g.e.p(hostjob.SSHOldFile)); errors.Is(err, fs.ErrNotExist) {
		if !g.kept(id) {
			return hostjob.ReasonSSHGone // it went back
		}
		g.removePending() // a Keep that was cut short
		g.stopTimer(ctx)
		return ""
	}
	if _, got, exists, ours := g.file(hostjob.SSHDropIn); !exists || !ours || got != c.New {
		return hostjob.ReasonSSHGone
	}
	if err := g.commit(); err != nil {
		g.say("the change could not be kept: %v", err)
		return hostjob.ReasonCommand
	}
	unlock()
	g.stopTimer(ctx)
	return ""
}

// back takes the change id back now.
func (g sshGuard) back(ctx context.Context, id string) string {
	unlock, err := g.lock(ctx)
	if err != nil {
		return hostjob.ReasonBusy
	}
	c, waiting, err := hostjob.ReadSSHChange(g.fsys(), g.bootID())
	unlock()
	if err != nil || !waiting || c.ID != id {
		return hostjob.ReasonSSHGone
	}
	// The restore unit takes the lock itself. A Keep may get in first: the files say who won.
	reason := g.goBack(ctx, c.Active, nil)
	if g.kept(id) {
		return hostjob.ReasonSSHWasKept
	}
	return reason
}

// ---- what the page reads ----

var sshWayUnits = []string{hostjob.SSHRestoreUnit, hostjob.SSHUndoUnit, hostjob.SSHOpenUnit}

// notice is what went wrong with the way back.
func (g sshGuard) notice(ctx context.Context) string {
	failed := func(u string) bool {
		lines, _ := g.run(ctx, "systemctl", "is-failed", u)
		return len(lines) > 0 && strings.TrimSpace(lines[0]) == "failed"
	}
	switch {
	case failed(hostjob.SSHRestoreUnit) || failed(hostjob.SSHOpenUnit):
		return hostjob.SSHNoticeRestore
	case failed(hostjob.SSHUndoUnit):
		return hostjob.SSHNoticeNotLoaded
	}
	return ""
}

// clearNotice: the next good change ends the failure that was shown.
func (g sshGuard) clearNotice(ctx context.Context) {
	for _, u := range sshWayUnits {
		_, _ = g.run(ctx, "systemctl", "reset-failed", u)
	}
}

// hidden is the file system without ServerDock's file, to see the server's own setting.
type hidden struct{ checks.FS }

func (h hidden) ReadFile(path string, max int) ([]byte, error) {
	if path == hostjob.SSHDropIn {
		return nil, fs.ErrNotExist
	}
	return h.FS.ReadFile(path, max)
}

// protection is what the root read says (D6).
func (g sshGuard) protection(ctx context.Context, s sshState, accounts []sshAccount) hostjob.SSHProtection {
	file, cur, _, ours := g.file(hostjob.SSHDropIn)
	p := hostjob.SSHProtection{State: hostjob.SSHReady, Password: cur.Password, Root: cur.Root, RootNow: rootWord(s.conf),
		OwnPassword: string(checks.SSHPasswordFromConfig(hidden{g.fsys()}).State), Listens: []string{}, Configured: places(s.conf.Listen)}
	c, waiting, err := hostjob.ReadSSHChange(g.fsys(), g.bootID())
	switch {
	case err != nil:
		p.State = hostjob.SSHUnknown
	case waiting:
		p.State = hostjob.SSHWaiting
		p.Change = &hostjob.SSHWait{ID: c.ID, SecondsLeft: int(max(0, c.Deadline-g.mono()) / int64(time.Second)),
			Password: c.New.Password, Root: c.New.Root, Unfinished: c.LoadNS <= 0}
	case g.marker():
		p.State = hostjob.SSHConsoleOff
	case !ours:
		p.State = hostjob.SSHForeign
	}
	p.Seen = seenDigest(file, s.conf)
	p.Notice = g.notice(ctx)
	active := g.active(ctx)
	p.Listens = places(g.listens(ctx, active))
	if last := hostjob.ReadSSHLast(g.fsys()); p.Notice == "" && !waiting && last.ID != "" && !g.kept(last.ID) && !g.answers(ctx, p.Listens) {
		p.Notice = hostjob.SSHNoticeNoAnswer
	}
	keys := g.adminKeys(ctx, s, accounts)
	why := func(next hostjob.SSHSettings) string {
		if len(p.Listens) == 0 {
			return hostjob.ReasonSSHNoAnswer
		}
		if !g.restartKeepsSessions(ctx, active) {
			return hostjob.ReasonSSHUnsure
		}
		if !sameListen(s.conf.Listen, p.Listens) {
			return hostjob.ReasonSSHUnloaded
		}
		return sshRefusal(s, accounts, keys, cur, next)
	}
	p.Refusals = hostjob.SSHRefusals{
		PasswordOff: why(hostjob.SSHSettings{Password: hostjob.SSHOff, Root: cur.Root}),
		RootKeys:    why(hostjob.SSHSettings{Password: cur.Password, Root: hostjob.SSHKeys}),
		RootOff:     why(hostjob.SSHSettings{Password: cur.Password, Root: hostjob.SSHOff}),
	}
	passed := func(next hostjob.SSHSettings) []hostjob.SSHProver {
		return provers(s, wanted(s.conf, next), accounts, keys)
	}
	p.Provers = hostjob.SSHChoiceProvers{
		PasswordOff: passed(hostjob.SSHSettings{Password: hostjob.SSHOff, Root: cur.Root}),
		RootKeys:    passed(hostjob.SSHSettings{Password: cur.Password, Root: hostjob.SSHKeys}),
		RootOff:     passed(hostjob.SSHSettings{Password: cur.Password, Root: hostjob.SSHOff}),
	}
	return p
}

// ---- the jobs ----

func runSSHSet(ctx context.Context, h *hostJobEnv, v map[string]string, step func(string), _ *hostjob.Output) string {
	return h.sshGuard().apply(ctx, h.requestID, v["session"], v["seen"], hostjob.SSHSettings{Password: v["password"], Root: v["root"]}, step)
}

// quickRuns are the quick changes: under the SSH lock only, so that Keep is not held up.
var quickRuns = map[string]func(context.Context, *hostJobEnv, map[string]string) string{
	hostjob.QuickSSHKeep: func(ctx context.Context, h *hostJobEnv, v map[string]string) string {
		return h.sshGuard().keep(ctx, v["id"], v["session"])
	},
	hostjob.QuickSSHBack: func(ctx context.Context, h *hostJobEnv, v map[string]string) string {
		return h.sshGuard().back(ctx, v["id"])
	},
}
