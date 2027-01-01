package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostssh"
)

// SSH keys (plan 0049 D8). Root reads sshd's settings and the account files, checks the key
// and composes its line; what touches a home directory is done by a child that has become
// the account (hostkeys.go). Nothing here logs a key's text or name.

const (
	sshdMainConfig = "/etc/ssh/sshd_config"
	sshdDefaults   = "/etc/default/ssh"

	maxKeysTask   = 64 << 10
	maxKeysAnswer = 1 << 20
	// The bounds of what is looked at.
	maxSSHAccounts = 100
	maxSSHDFiles   = 100
	maxKeysListed  = 200
)

// cappedBuffer takes at most max bytes of a child's output; more is an error.
// The buffer is a field and not embedded: io.Copy would use its ReadFrom and pass the limit.
type cappedBuffer struct {
	b   bytes.Buffer
	max int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.b.Len()+len(p) > c.max {
		return 0, errors.New("too much output")
	}
	return c.b.Write(p)
}

func (c *cappedBuffer) Bytes() []byte { return c.b.Bytes() }

// childReasons are what a child may give as the reason of a failure.
var childReasons = []string{"", hostjob.ReasonBadValue, hostjob.ReasonKeyFile, hostjob.ReasonKeyModes, hostjob.ReasonKeyThere,
	hostjob.ReasonNoKey, hostjob.ReasonKeyTwice, hostjob.ReasonNotAsAsked}

// decodeKeysAnswer reads what a child said, and believes none of it that has another shape.
func decodeKeysAnswer(b []byte) (keysAnswer, error) {
	var a keysAnswer
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return keysAnswer{}, err
	}
	bad := errors.New("the child's answer is not one")
	if !slices.Contains(childReasons, a.Reason) || len(a.Files) > 2 {
		return keysAnswer{}, bad
	}
	for i := range a.Files {
		f := &a.Files[i]
		if f.Name != hostjob.KeyFile && f.Name != hostjob.KeyFile2 || f.Other < 0 || len(f.ID) > 48 {
			return keysAnswer{}, bad
		}
		for j := range f.Keys {
			k := &f.Keys[j]
			if !hostjob.ValidFingerprint(k.Fingerprint) {
				return keysAnswer{}, bad
			}
			k.Type, k.Name = hostjob.Clean(k.Type, 64), hostssh.KeyName(k.Name)
		}
	}
	return a, nil
}

// An account can stop its own child, or keep it waiting on a file system of its own: each
// child has a short time of its own. A change takes longer, for the disk.
const (
	keysReadLimit   = 2 * time.Second
	keysChangeLimit = 30 * time.Second
)

func (h *hostJobEnv) asAccount(ctx context.Context, t keysTask) (keysAnswer, error) {
	limit := keysChangeLimit
	if t.Op == keysRead {
		limit = keysReadLimit
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	if h.AsUser != nil {
		return h.AsUser(ctx, t)
	}
	return execKeysChild(ctx, t)
}

// sshState is sshd as it is set up.
type sshState struct {
	conf   hostjob.SSHDConfig
	unsure []string
	// files are the key files below a home that sshd reads.
	files      []string
	changeable bool
}

// sshdState asks sshd for its settings and reads what `sshd -T` does not say.
func (h *hostJobEnv) sshdState(ctx context.Context) sshState {
	e := h.Install
	// sshd started by its socket may not have made this yet, and then refuses its test.
	_ = os.MkdirAll(e.p("/run/sshd"), 0o755)
	_ = os.Chmod(e.p("/run/sshd"), 0o755)
	lines, err := h.lines(ctx, hostProgEnv, "sshd", "-T")
	s := sshState{conf: hostjob.ParseSSHD(lines)}
	if err != nil {
		s.conf.OK = false
	}
	add := func(why string) {
		if !slices.Contains(s.unsure, why) {
			s.unsure = append(s.unsure, why)
		}
	}
	if !s.conf.OK {
		add(hostjob.UnsureUnreadable)
	}
	match, ok := e.sshdHasMatch()
	switch {
	case !ok:
		add(hostjob.UnsureUnreadable)
	case match:
		add(hostjob.UnsureMatch)
	}
	if s.conf.AllowDeny {
		add(hostjob.UnsureAllowDeny)
	}
	if s.conf.ForceCommand || s.conf.ChrootedSessions {
		add(hostjob.UnsureForced)
	}
	if s.conf.RevokedKeys {
		add(hostjob.UnsureRevoked)
	}
	switch b, err := readCapped(e.p(sshdDefaults), 16<<10); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		add(hostjob.UnsureUnreadable)
	default:
		// The daemon's own arguments may set anything: `sshd -T` above did not get them.
		if hasSSHDOptions(b) {
			add(hostjob.UnsureOptions)
		}
	}
	if e.sshUnitOptions() || h.sshRunOptions(ctx) {
		add(hostjob.UnsureOptions)
	}
	var standard bool
	s.files, standard = s.conf.OwnKeyFiles()
	s.changeable = s.conf.OK && standard && s.conf.KeysCommand == ""
	if !s.conf.OK {
		s.files = []string{hostjob.KeyFile}
	}
	return s
}

// sshUnitOptions says a unit file of sshd's, or a drop-in of one, starts it with arguments
// that set options (-o) or name another configuration (-f), as cloud images do. `sshd -T`
// does not see them.
func (e *installEnv) sshUnitOptions() bool {
	for _, dir := range []string{"/etc/systemd/system", "/run/systemd/system"} {
		for _, unit := range []string{"ssh.service", "sshd.service", "ssh@.service", "sshd@.service"} {
			found, err := filepath.Glob(e.p(dir + "/" + unit + ".d/*.conf"))
			if err != nil {
				return true
			}
			// A whole unit file replaces the packaged one.
			for _, f := range append(found, e.unitFileToRead(dir+"/"+unit)) {
				if f == "" {
					continue
				}
				b, err := readCapped(f, 64<<10)
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				if err != nil {
					return true // what cannot be read cannot be ruled out
				}
				for l := range strings.Lines(strings.ReplaceAll(string(b), "\\\n", " ")) {
					if v, ok := strings.CutPrefix(strings.TrimSpace(l), "ExecStart="); ok && setsOptions(v) {
						return true
					}
				}
			}
		}
	}
	return false
}

// unitFileToRead is the path to read for a unit file. A link to the packaged unit is an
// alias (Debian's sshd.service) and a link to /dev/null a mask: neither sets anything, so
// there is nothing to read (""). Another link is followed.
func (e *installEnv) unitFileToRead(abs string) string {
	target, err := os.Readlink(e.p(abs))
	if err != nil {
		return e.p(abs) // not a link
	}
	if !path.IsAbs(target) {
		target = path.Join(path.Dir(abs), target)
	}
	switch path.Dir(target) {
	case "/usr/lib/systemd/system", "/lib/systemd/system":
		return ""
	}
	if target == "/dev/null" {
		return ""
	}
	return e.p(target)
}

// setsOptions says a command line of sshd has -o or -f, alone or grouped with other flags,
// as in "-Df file".
func setsOptions(command string) bool {
	args := strings.Fields(command)
	return len(args) > 1 && slices.ContainsFunc(args[1:], func(a string) bool {
		flags, ok := strings.CutPrefix(a, "-")
		if !ok || strings.HasPrefix(flags, "-") {
			return false
		}
		for _, f := range flags {
			switch {
			case f == 'f' || f == 'o':
				return true
			case strings.ContainsRune("bCcEghkpu", f):
				return false // the rest is its value
			}
		}
		return false
	})
}

// sshRunOptions asks systemd what it really runs: the command, its environment and the
// files of it. SSHD_OPTS that is not empty, or a variable of another name, may set anything.
func (h *hostJobEnv) sshRunOptions(ctx context.Context) bool {
	e := h.Install
	for _, unit := range []string{"ssh.service", "sshd.service"} {
		lines, err := h.lines(ctx, hostProgEnv, "systemctl", "show", "-p", "ExecStart", "-p", "Environment", "-p", "EnvironmentFiles", "--", unit)
		if err != nil {
			return true
		}
		for _, l := range lines {
			key, v, _ := strings.Cut(l, "=")
			switch key {
			case "ExecStart":
				_, argv, ok := strings.Cut(v, "argv[]=")
				if !ok {
					continue
				}
				argv, _, _ = strings.Cut(argv, " ; ")
				if setsOptions(argv) || strings.Contains(strings.NewReplacer("$SSHD_OPTS", "", "${SSHD_OPTS}", "").Replace(argv), "$") {
					return true
				}
			case "Environment":
				for _, f := range strings.Fields(v) {
					if opts, ok := strings.CutPrefix(strings.Trim(f, `"`), "SSHD_OPTS="); ok && opts != "" {
						return true
					}
				}
			case "EnvironmentFiles":
				file, _, _ := strings.Cut(v, " ")
				b, err := readCapped(e.p(file), 16<<10)
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				if err != nil || hasSSHDOptions(b) {
					return true
				}
			}
		}
	}
	return false
}

// hasSSHDOptions says an environment file gives the daemon arguments.
func hasSSHDOptions(b []byte) bool {
	for l := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "SSHD_OPTS="); ok && strings.Trim(v, `"' `) != "" {
			return true
		}
	}
	return false
}

// sshdHasMatch looks through sshd's configuration for a Match block, which `sshd -T` does
// not apply. ok is false when a file of it could not be read.
func (e *installEnv) sshdHasMatch() (match, ok bool) {
	queue := []string{sshdMainConfig}
	for i := 0; i < len(queue); i++ {
		if i >= maxSSHDFiles {
			return match, false
		}
		b, err := readCapped(e.p(queue[i]), 256<<10)
		if err != nil {
			return match, false
		}
		m, includes := hostjob.SSHDFile(b)
		match = match || m
		for _, inc := range includes {
			if !path.IsAbs(inc) {
				inc = path.Join(path.Dir(sshdMainConfig), inc)
			}
			found, err := filepath.Glob(e.p(inc))
			if err != nil {
				return match, false
			}
			for _, f := range found {
				queue = append(queue, "/"+strings.TrimPrefix(strings.TrimPrefix(f, e.Root), "/"))
			}
		}
	}
	return match, true
}

// sshAccount is an account that may sign in, with what decides about it.
type sshAccount struct {
	shellAccount
	root, sudo, password bool
	// bang: the password field starts with "!", which shuts the account without PAM.
	bang bool
	// sudoUnknown: what sudo allows it could not be read. sudoOut and sudoErr are its one
	// answer.
	sudoUnknown bool
	sudoOut     []byte
	sudoErr     error
}

// admin says the account counts as a way to act as root (D8).
func (a sshAccount) admin() bool { return a.root || a.sudo }

// signInAccounts are the accounts with a login shell that are not locked, without
// ServerDock's own, and without root when sshd does not let it in.
func (h *hostJobEnv) signInAccounts(ctx context.Context, s sshState) ([]sshAccount, error) {
	e := h.Install
	var names []string
	if err := e.readColonFile("/etc/passwd", 7, func(f []string) {
		if hostjob.ValidAccount(f[0]) && f[0] != serviceUser && f[0] != checks.JournalUser && !slices.Contains(names, f[0]) {
			names = append(names, f[0])
		}
	}); err != nil {
		return nil, err
	}
	var out []sshAccount
	for _, name := range names {
		a, err := e.shellAccountFor(name)
		if err != nil {
			continue
		}
		ac := sshAccount{shellAccount: a, root: a.UID == 0, password: e.hasPassword(name)}
		if ac.root && s.conf.OK && s.conf.PermitRootLogin == "no" {
			continue
		}
		ac.bang = e.bangPassword(name)
		if !ac.root {
			// Asked once: canBecomeRoot reads the same answer.
			ac.sudoOut, ac.sudoErr = e.sudoList(ctx, name)
			ac.sudoUnknown = ac.sudoErr != nil && !errors.Is(ac.sudoErr, checks.ErrNotFound)
			ac.sudo = ac.sudoErr == nil && fullSudo(ac.sudoOut, ac.password)
		}
		if len(out) == maxSSHAccounts {
			break
		}
		out = append(out, ac)
	}
	return out, nil
}

// hasPassword: /etc/shadow holds a password's hash (not "*", "!" or nothing).
func (e *installEnv) hasPassword(name string) bool {
	has := false
	_ = e.readColonFile("/etc/shadow", 9, func(f []string) {
		if f[0] == name && len(f[1]) > 2 && f[1][0] == '$' {
			has = true
		}
	})
	return has
}

// bangPassword: the password field starts with "!".
func (e *installEnv) bangPassword(name string) bool {
	bang := false
	_ = e.readColonFile("/etc/shadow", 9, func(f []string) {
		if f[0] == name && strings.HasPrefix(f[1], "!") {
			bang = true
		}
	})
	return bang
}

// fullSudo says the account may run anything as root through sudo, and can: with its
// password, or with a rule that asks for none. out is what `sudo -l` said.
func fullSudo(out []byte, password bool) bool {
	for l := range strings.Lines(string(out)) {
		l = strings.TrimSpace(l)
		runas, rest, ok := strings.Cut(strings.TrimPrefix(l, "("), ")")
		if !ok || !strings.HasPrefix(l, "(") {
			continue
		}
		users, _, _ := strings.Cut(runas, ":")
		if users = strings.TrimSpace(users); users != "ALL" && users != "root" {
			continue
		}
		f := strings.Fields(rest)
		noPassword := slices.Contains(f, "NOPASSWD:")
		for len(f) > 0 && strings.HasSuffix(f[0], ":") {
			f = f[1:] // tags
		}
		if len(f) == 1 && f[0] == "ALL" && (noPassword || password) {
			return true
		}
	}
	return false
}

func (h *hostJobEnv) keysTaskFor(op string, a sshAccount) keysTask {
	e := h.Install
	return keysTask{Op: op, Root: e.Root, Home: a.Home, UID: a.UID, GID: a.GID, Groups: a.Groups, RootUID: e.RootUID}
}

func (h *hostJobEnv) readKeys(ctx context.Context, s sshState, a sshAccount) []keysFile {
	t := h.keysTaskFor(keysRead, a)
	t.Files = s.files
	ans, err := h.asAccount(ctx, t)
	if err != nil || ans.Reason != "" {
		h.Install.say("host-job: the keys of %s could not be read: %v", a.Name, err)
		return []keysFile{{Name: hostjob.KeyFile, Unreadable: true}}
	}
	return ans.Files
}

// passwordLogin says whether somebody who can act as root can sign in with a password:
// with PasswordAuthentication, or with keyboard-interactive, where PAM asks for it. "off"
// only when neither works.
func passwordLogin(s sshState, accounts []sshAccount) string {
	c := s.conf
	if !c.OK || len(s.unsure) > 0 {
		return hostjob.PasswordUnknown
	}
	plain := c.PasswordAuth && c.Alone("password")
	asked := c.KbdInteractive == "yes" && c.Alone("keyboard-interactive")
	if !plain {
		switch {
		case c.KbdInteractive == "no" || c.KbdInteractive == "yes" && !asked:
			return hostjob.PasswordOff
		case c.KbdInteractive != "yes" || !c.UsePAM:
			// Not reported, or a way of asking that ServerDock does not know.
			return hostjob.PasswordUnknown
		}
	}
	for _, a := range accounts {
		if a.password && (a.root && c.PermitRootLogin == "yes" || a.sudo) {
			return hostjob.PasswordOn
		}
	}
	return hostjob.PasswordOff
}

// acceptsPasswords says whether sshd takes a password from anyone: it asks no account,
// for one that ServerDock does not count may be root all the same. "off" only when neither
// way of asking works.
func acceptsPasswords(s sshState) string {
	c := s.conf
	if !c.OK || len(s.unsure) > 0 {
		return hostjob.PasswordUnknown
	}
	// Named: a list of AuthenticationMethods has the method, or there is none.
	named := func(method string) bool {
		return len(c.AuthMethods) == 0 || slices.ContainsFunc(c.AuthMethods, func(list string) bool {
			return list == "any" || slices.ContainsFunc(strings.Split(list, ","), func(m string) bool {
				m, _, _ = strings.Cut(m, ":")
				return m == method
			})
		})
	}
	asked := named("keyboard-interactive") && c.KbdInteractive != "no"
	switch {
	case c.PasswordAuth && named("password"), asked && c.KbdInteractive == "yes" && c.UsePAM:
		return hostjob.PasswordOn
	case asked:
		return hostjob.PasswordUnknown
	}
	return hostjob.PasswordOff
}

// otherSSHServer says an sshd that is not SSH's own listens on the server: ServerDock does
// not change that one. A session's forwarded ports (its parent is sshd) and an sshd in a
// container's own network are not one.
func (g sshGuard) otherSSHServer(ctx context.Context) bool {
	legit := g.listens(ctx, g.active(ctx))
	main := 0
	if lines, err := g.run(ctx, "systemctl", "show", "-p", "MainPID", "ssh.service"); err == nil && len(lines) > 0 {
		main, _ = strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(lines[0]), "MainPID="))
	}
	procs := g.sshdProcesses()
	for _, pid := range procs {
		if pid == main || slices.Contains(procs, g.parent(pid)) {
			continue
		}
		if slices.ContainsFunc(g.listeningOf(pid), func(p string) bool { return !slices.Contains(legit, p) }) {
			return true
		}
	}
	return false
}

func (g sshGuard) parent(pid int) int {
	b, err := readCapped(g.e.p("/proc/"+strconv.Itoa(pid)+"/stat"), 1<<10)
	if err != nil {
		return 0
	}
	// The name is in brackets and may hold blanks: the fields are counted after it.
	f := strings.Fields(string(b[bytes.LastIndexByte(b, ')')+1:]))
	if len(f) < 2 {
		return 0
	}
	n, _ := strconv.Atoi(f[1])
	return n
}

// usableKeys counts the keys that are sure to let somebody in who can act as root.
func usableKeys(s sshState, a sshAccount, files []keysFile, without string) int {
	return len(usableFingerprints(s, a, files, without))
}

// usableFingerprints are those keys: no options, in a file sshd reads and would not ignore,
// of an account that sshd lets in and that is root or may use sudo. What cannot be said for
// sure counts as none.
func usableFingerprints(s sshState, a sshAccount, files []keysFile, without string) (out []string) {
	c := s.conf
	if !c.OK || len(s.unsure) > 0 || !c.PubkeyAuth || !c.Alone("publickey") || !a.admin() || a.bang && !c.UsePAM {
		return nil
	}
	if a.root && rootRank(c.PermitRootLogin) < rankKeys {
		return nil
	}
	for _, f := range files {
		if f.Unreadable || f.Unsafe && c.StrictModes {
			continue
		}
		for _, k := range f.Keys {
			if !k.Restricted && k.Fingerprint != without && c.Accepts(k.Type) && (k.Type != "ssh-rsa" || k.Bits >= 1024) {
				out = append(out, k.Fingerprint)
			}
		}
	}
	return out
}

// sshKeys is the root read "sshkeys.list".
func sshKeys(ctx context.Context, h *hostJobEnv) (any, string) {
	// A change that is past its time with no timer left goes back now (plan 0060 D3).
	h.sshGuard().overdue(ctx)
	s := h.sshdState(ctx)
	accounts, err := h.signInAccounts(ctx, s)
	if err != nil {
		return nil, hostjob.ReasonCommand
	}
	other := h.sshGuard().otherSSHServer(ctx)
	accepts := acceptsPasswords(s)
	if other {
		accepts = hostjob.PasswordUnknown
	}
	out := hostjob.SSHData{Accounts: []hostjob.SSHAccount{}, SSH: hostjob.SSHInfo{
		AcceptsPasswords: accepts, OtherServer: other,
		PasswordLogin: passwordLogin(s, accounts), Changeable: s.changeable, KeyCommand: s.conf.KeysCommand != "",
		PubkeyOff: s.conf.OK && !s.conf.PubkeyAuth, KeyFiles: []string{}, Unsure: append([]string{}, s.unsure...)}}
	for _, f := range s.conf.KeyFiles {
		out.SSH.KeyFiles = append(out.SSH.KeyFiles, hostjob.Clean(f, 200))
	}
	for _, a := range accounts {
		acc := hostjob.SSHAccount{Name: a.Name, Root: a.root, Sudo: a.sudo, Keys: []hostjob.SSHKey{},
			CanRoot: len(h.Install.canBecomeRootWith(a.shellAccount, func() ([]byte, error) { return a.sudoOut, a.sudoErr })) > 0}
		files := h.readKeys(ctx, s, a)
		count, fixed := map[string]int{}, map[string]bool{}
		for _, f := range files {
			for _, k := range f.Keys {
				count[k.Fingerprint]++
				if f.Name != hostjob.KeyFile {
					fixed[k.Fingerprint] = true
				}
			}
		}
		for _, f := range files {
			switch {
			case f.Unreadable:
				acc.Problem = hostjob.ProblemUnreadable
			case f.Unsafe && s.conf.StrictModes && acc.Problem == "":
				acc.Problem = hostjob.ProblemModes
			}
			acc.OtherLines += f.Other
			for _, k := range f.Keys {
				if len(acc.Keys) == maxKeysListed {
					break
				}
				acc.Keys = append(acc.Keys, hostjob.SSHKey{Type: k.Type, Fingerprint: k.Fingerprint, Name: k.Name, Restricted: k.Restricted,
					Removable: s.changeable && !fixed[k.Fingerprint] && count[k.Fingerprint] == 1})
			}
		}
		out.Accounts = append(out.Accounts, acc)
	}
	out.Protection = h.sshGuard().protection(ctx, s, accounts)
	// Out of time, what sudo and the children did not say reads as "no": nothing is shown.
	if ctx.Err() != nil {
		return nil, hostjob.ReasonStopped
	}
	return out, ""
}

// signInAccount finds one of signInAccounts.
func signInAccount(accounts []sshAccount, name string) (sshAccount, bool) {
	i := slices.IndexFunc(accounts, func(a sshAccount) bool { return a.Name == name })
	if i < 0 {
		return sshAccount{}, false
	}
	return accounts[i], true
}

// keyPrelude is what adding and removing need first.
func (h *hostJobEnv) keyPrelude(ctx context.Context, name string) (sshState, []sshAccount, sshAccount, string) {
	s := h.sshdState(ctx)
	switch {
	case !s.conf.OK:
		return s, nil, sshAccount{}, hostjob.ReasonSSHUnknown
	case !s.changeable:
		return s, nil, sshAccount{}, hostjob.ReasonKeysElsewhere
	}
	accounts, err := h.signInAccounts(ctx, s)
	if err != nil {
		return s, nil, sshAccount{}, hostjob.ReasonCommand
	}
	a, ok := signInAccount(accounts, name)
	if !ok {
		return s, nil, a, hostjob.ReasonAccount
	}
	return s, accounts, a, ""
}

// sameKeyFile says one file is among both: a shared home, a link or a mount.
func sameKeyFile(a, b []keysFile) bool {
	return slices.ContainsFunc(a, func(x keysFile) bool {
		return x.ID != "" && slices.ContainsFunc(b, func(y keysFile) bool { return x.ID == y.ID })
	})
}

// holdsOther says a key without options is left in the files once this one is gone.
func holdsOther(files []keysFile, fingerprint string) bool {
	return slices.ContainsFunc(files, func(f keysFile) bool {
		return !f.Unreadable && !f.Unsafe && slices.ContainsFunc(f.Keys, func(k hostssh.KeyLine) bool {
			return !k.Restricted && k.Fingerprint != fingerprint
		})
	})
}

// holds says the files hold the key on a line without options.
func holds(files []keysFile, fingerprint string) bool {
	for _, f := range files {
		if slices.ContainsFunc(f.Keys, func(k hostssh.KeyLine) bool { return k.Fingerprint == fingerprint && !k.Restricted }) {
			return true
		}
	}
	return false
}

func runKeyAdd(ctx context.Context, h *hostJobEnv, v map[string]string, step func(string), _ *hostjob.Output) string {
	key, err := hostssh.ParseNewKey(v["key"])
	if err != nil {
		return hostjob.ReasonBadValue
	}
	s, _, a, reason := h.keyPrelude(ctx, v["account"])
	if reason != "" {
		return reason
	}
	if !s.conf.PubkeyAuth || !s.conf.Accepts(key.Type) {
		return hostjob.ReasonPubkeyOff
	}
	step(hostjob.StepWorking)
	t := h.keysTaskFor(keysAdd, a)
	t.Line = key.Line
	ans, err := h.asAccount(ctx, t)
	switch {
	case err != nil:
		return failedReason(ctx)
	case ans.Reason != "":
		return ans.Reason
	case !holds(h.readKeys(ctx, s, a), key.Fingerprint):
		return hostjob.ReasonNotAsAsked
	}
	h.Install.say("host-job: %s: the key %s is in authorized_keys", a.Name, key.Fingerprint)
	return ""
}

func runKeyRemove(ctx context.Context, h *hostJobEnv, v map[string]string, step func(string), _ *hostjob.Output) string {
	fp := v["fingerprint"]
	s, accounts, a, reason := h.keyPrelude(ctx, v["account"])
	if reason != "" {
		return reason
	}
	mine := h.readKeys(ctx, s, a)
	here, left := 0, usableKeys(s, a, mine, fp)
	// shared: another account that counts reads the same keys, or could not be looked at.
	shared := false
	for _, other := range accounts {
		// Only root and accounts with sudo can count: nobody else's child is started, so no
		// account can hold up the removal of another's key.
		if other.Name == a.Name || !other.admin() {
			continue
		}
		files := h.readKeys(ctx, s, other)
		without := ""
		if other.UID == a.UID || other.Home == a.Home || sameKeyFile(files, mine) {
			without, shared = fp, true
		}
		shared = shared || slices.ContainsFunc(files, func(f keysFile) bool { return f.Unreadable })
		left += usableKeys(s, other, files, without)
	}
	// Out of time, what was not read counts for nothing and sudo reads as "no".
	if ctx.Err() != nil {
		return hostjob.ReasonStopped
	}
	for _, f := range mine {
		if f.Unreadable {
			return hostjob.ReasonKeyFile
		}
		for _, k := range f.Keys {
			if k.Fingerprint != fp {
				continue
			}
			if f.Name != hostjob.KeyFile {
				return hostjob.ReasonKeyFixed
			}
			here++
		}
	}
	switch {
	case here == 0:
		return hostjob.ReasonNoKey
	case here > 1:
		return hostjob.ReasonKeyTwice
	}
	// The last way in stays (D8). A key of an account that is no way to act as root is none,
	// when that is sure. Its own last key stays all the same: the owner may sign in with it
	// and become root by su, which nothing here can see.
	noWayIn := !a.admin() && !a.sudoUnknown && !shared && len(s.unsure) == 0 && holdsOther(mine, fp)
	if !noWayIn && left == 0 && passwordLogin(s, accounts) != hostjob.PasswordOn {
		if len(s.unsure) > 0 {
			return hostjob.ReasonUnsureKey
		}
		return hostjob.ReasonLastKey
	}
	step(hostjob.StepWorking)
	t := h.keysTaskFor(keysRemove, a)
	t.Fingerprint = fp
	ans, err := h.asAccount(ctx, t)
	switch {
	case err != nil:
		return failedReason(ctx)
	case ans.Reason != "":
		return ans.Reason
	}
	for _, f := range h.readKeys(ctx, s, a) {
		if f.Unreadable || slices.ContainsFunc(f.Keys, func(k hostssh.KeyLine) bool { return k.Fingerprint == fp }) {
			return hostjob.ReasonNotAsAsked
		}
	}
	h.Install.say("host-job: %s: the key %s was taken out of authorized_keys", a.Name, fp)
	return ""
}
