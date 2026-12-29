package agentcmd

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentupgrade"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// The agent installer (plan 0032 D3, step 4): `serverdock-agent install` for a worker and
// `serverdock agent install --proxy` for an edge server. It runs as root, handed over to by
// install.sh --agent after that script has verified this binary against the signed manifest.
// It makes the user and the directories, places this binary and the manifest pair, writes
// agent.env and the unit, enrolls with the one-time token, starts the unit and waits for the
// agent's "connected to hub" line. It takes no secret on a command line and deletes the token
// whatever the result. It uses no shell: every external command is an argument list.

// Exit codes of `install --check` (the same number the hub's installer uses for Docker).
const (
	ExitDockerMissing = 10
)

// InstallOptions is the parsed command line of `install`.
type InstallOptions struct {
	Server        string
	CAFingerprint string
	TokenFile     string // the one-time token, 0600 and owned by root (install.sh's root-owned copy); optional on a re-run
	BaseURL       string // where the agent fetches signed releases; kept from the last install when empty
	CleanupDir    string // install.sh's root-owned staging directory: its token and installer are removed, then the directory
	Stage         string // install.sh's /var/lib/.serverdock-install.XXXXXX download directory (holds this binary): removed at the end
	DockerGroup   string // the Docker socket's group by name; default: the socket's own group
	Proxy         bool
	// DockerPage is --docker-page (plan 0046 C); empty: kept from the last install, else own.
	DockerPage string
	Force      bool
	Check      bool
}

// Host is everything the installer asks of the machine. The real one is NewHost; a test supplies
// a root directory, recorded commands and a fake clock.
type Host struct {
	Root string // prefix of every path (empty on a real host)
	Euid int
	// Self is the file to install: this binary.
	Self string
	// Exec runs a program with an argument list (never a shell) and returns its output.
	Exec func(ctx context.Context, name string, args ...string) ([]byte, error)
	// LookupUser returns the uid and gid of a user, or an error that satisfies errors.Is(os.ErrNotExist).
	LookupUser func(name string) (uid, gid int, err error)
	// DockerSocketGroup returns the gid of the Docker socket (the --docker-group name wins).
	DockerSocketGroup func(group string) (int, error)
	// Chown changes the owner of a path (no-op in tests that run unprivileged).
	Chown func(path string, uid, gid int) error
	// Fchown changes the owner of an open file (nil: Chown by its name).
	Fchown func(f *os.File, uid, gid int) error
	// EnrollAs runs bin with args as the agent user.
	EnrollAs func(ctx context.Context, uid, gid int, bin string, args []string) ([]byte, error)
	// DockerOK reports whether Docker answers and is at least version 25 (missing: ErrNoDocker).
	DockerOK func(ctx context.Context) error
	// PortHolder returns "" when the TCP port is free, else a description of what holds it.
	PortHolder func(port int) string
	// PortIsOurs reports whether the holder of the port runs in this agent's own unit (its cgroup).
	PortIsOurs func(port int) bool
	// Keys are the release keys this binary trusts; ensureKeys writes them to KeysDir.
	Keys  func() (*release.KeySet, error)
	Now   func() time.Time
	Sleep func(time.Duration)
	Out   io.Writer
}

// ErrNoDocker means Docker is missing or older than 25 (install.sh offers --install-docker).
var ErrNoDocker = errors.New("Docker is missing or older than 25")

var (
	stageRE   = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^/var/lib/\.serverdock-install\.[A-Za-z0-9]{6}$`) })
	cleanupRE = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^/tmp/serverdock-root\.[A-Za-z0-9]{10}$`) })
	groupRE   = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`) })
	tokenFile = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^/[A-Za-z0-9._/-]{1,200}$`) })
	fpRE      = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^sha256:[0-9a-f]{64}$`) })
)

func (h *Host) path(p string) string { return filepath.Join(h.Root, p) }
func (h *Host) say(f string, a ...any) {
	if h.Out != nil {
		fmt.Fprintf(h.Out, f+"\n", a...)
	}
}

// Validate checks every value before anything is written. The messages never echo a secret.
func (o *InstallOptions) Validate(shape Shape) error {
	if err := (&agent.ClientConfig{URL: o.Server, CAFingerprint: o.CAFingerprint}).Validate(); err != nil {
		return fmt.Errorf("--server: %w", err)
	}
	if strings.ContainsAny(o.Server, " \t\r\n\"'\\$%") {
		return errors.New("--server holds a character that cannot go in the unit's environment file")
	}
	if o.CAFingerprint != "" && !fpRE().MatchString(o.CAFingerprint) {
		return errors.New("--ca-fingerprint must be sha256: and 64 lower-case hex digits")
	}
	if o.TokenFile != "" && !tokenFile().MatchString(o.TokenFile) {
		return errors.New("--enroll-token-file must be an absolute path of plain characters")
	}
	if o.CleanupDir != "" && !cleanupRE().MatchString(o.CleanupDir) {
		return errors.New("--cleanup must be install.sh's /tmp/serverdock-root.XXXXXXXXXX directory")
	}
	if o.Stage != "" && !stageRE().MatchString(o.Stage) {
		return errors.New("--stage must be install.sh's /var/lib/.serverdock-install.XXXXXX directory")
	}
	if o.DockerGroup != "" && !groupRE().MatchString(o.DockerGroup) {
		return errors.New("--docker-group takes a group name")
	}
	if o.BaseURL != "" {
		if _, err := release.ValidateBaseURL(o.BaseURL, ""); err != nil {
			return errors.New("--release-base-url: " + strings.TrimPrefix(err.Error(), "--base-url "))
		}
		if strings.ContainsAny(o.BaseURL, " \t\r\n\"'\\$%") {
			return errors.New("--release-base-url holds a character that cannot go in the unit's environment file")
		}
	}
	switch o.DockerPage {
	case "", agentops.DockerPageOwn, agentops.DockerPageView, agentops.DockerPageClean:
	default:
		return errors.New("--docker-page is own, view or clean")
	}
	if o.Proxy != shape.Edge {
		return errors.New("internal: shape and --proxy disagree")
	}
	return nil
}

// dropOtherPanelsLevel removes what root here allowed another panel's root helper to do
// (plan 0062 D4). serverdock-host refuses it anyway; removed, it does not come back into
// force when this server returns to that panel.
func (h *Host) dropOtherPanelsLevel(fingerprint string) error {
	b, err := os.ReadFile(h.path(HostLevelFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if f := strings.Fields(string(b)); err == nil && len(f) == 2 && f[1] == fingerprint {
		return nil
	}
	if err := os.Remove(h.path(HostLevelFile)); err != nil {
		return err
	}
	h.say("The root helper was turned off: it was allowed for a panel with another certificate authority.")
	return nil
}

// flagOf is the value of one flag among an agent.env's flags, in either form; the last wins, as
// the agent reads them.
func flagOf(flags, flag string) string {
	f, out := strings.Fields(flags), ""
	for i, w := range f {
		name, val, ok := strings.Cut(strings.TrimLeft(w, "-"), "=")
		switch {
		case !strings.HasPrefix(w, "-") || name != flag:
		case ok:
			out = val
		case i+1 < len(f):
			out = f[i+1]
		}
	}
	return out
}

// RunInstall installs or repairs the agent. It returns an exit code and prints what it saw:
// "connected" only after the agent's own log line, never before.
func RunInstall(ctx context.Context, h *Host, shape Shape, o InstallOptions) (code int) {
	if err := o.Validate(shape); err != nil {
		h.say("serverdock-agent install: %v", err)
		return 2
	}
	if h.Euid != 0 {
		h.say("serverdock-agent install: this must run as root (install.sh --agent runs it)")
		return 1
	}
	// A check only looks: it keeps the token and the staging directory for the install that follows.
	if o.Check {
		return h.check(ctx, shape)
	}
	// Whatever happens next, the token and the staging directory go.
	orig := o
	defer h.cleanup(orig)
	if rc := h.check(ctx, shape); rc != 0 {
		return rc
	}
	have, err := h.fileExists(DataDir + "/" + agent.IdentityDir)
	if err != nil {
		h.say("serverdock-agent install: %v", err)
		return 1
	}
	haveIdentity := have && agent.HasIdentity(h.path(DataDir))
	if !haveIdentity && o.TokenFile == "" {
		h.say("serverdock-agent install: this server has no identity yet and no --enroll-token-file was given")
		return 2
	}
	if haveIdentity && o.TokenFile != "" && !o.Force {
		h.say("serverdock-agent install: this server is already enrolled; the token is not used (add --force to enroll it again). Repairing the install.")
		o.TokenFile = ""
	}

	// The user, its Docker group and the directories.
	uid, gid, err := h.ensureUser(ctx)
	if err != nil {
		h.say("serverdock-agent install: %v", err)
		return 1
	}
	dgid, err := h.DockerSocketGroup(o.DockerGroup)
	if err != nil {
		h.say("serverdock-agent install: %v", err)
		return 1
	}
	if err := h.dirs(uid, gid); err != nil {
		h.say("serverdock-agent install: %v", err)
		return 1
	}

	// The base URL: given, else the one recorded at the last install, else the official releases.
	oldFlags, oldBase := "", ""
	if b, err := os.ReadFile(h.path(EnvFile)); err == nil {
		oldFlags, oldBase = ParseEnv(string(b))
	}
	// What root here chose stays over a re-run that does not name it (plan 0046 C), but only for
	// the same hub: another certificate authority is another panel, which nobody here allowed.
	page, why := o.DockerPage, "as asked"
	if was := flagOf(oldFlags, "docker-page"); page == "" && (was == agentops.DockerPageView || was == agentops.DockerPageClean) {
		if flagOf(oldFlags, "ca-fingerprint") == o.CAFingerprint {
			page, why = was, "kept from the last install"
		} else {
			h.say("Docker page: own. The last install allowed %s for a hub with another certificate authority; to allow it for this one, run the install again with --docker-page=%s.", was, was)
		}
	}
	if err := h.dropOtherPanelsLevel(o.CAFingerprint); err != nil {
		h.say("serverdock-agent install: the level of the root helper, given to another panel, could not be removed: %v", err)
		return 1
	}
	base := o.BaseURL
	if base == "" {
		base = oldBase
	}
	if base == "" {
		base = release.DefaultBaseURL
	}
	base, err = release.ValidateBaseURL(base, release.DefaultBaseURL)
	if err != nil {
		h.say("serverdock-agent install: the recorded release address is not valid: %v", err)
		return 1
	}

	// The binary, owned by the agent user (it upgrades itself), and what an upgrade that was on
	// trial or cut off left behind: a re-run starts from a clean slate (plan 0032 D5, Q2).
	// The upgrade lock is held until the agent is restarted: no upgrade starts in between.
	unlock, err := h.lockUpgrade(shape, uid, gid)
	if err != nil {
		h.say("serverdock-agent install: %v", err)
		return 1
	}
	defer unlock()
	if err := h.placeAndSettle(shape, uid, gid); err != nil {
		h.say("serverdock-agent install: %v", err)
		return 1
	}
	// The key set the agent's own upgrades are checked against: root's, never the agent user's.
	if err := h.ensureKeys(); err != nil {
		h.say("serverdock-agent install: %v", err)
		return 1
	}
	flags := "--server " + o.Server + " --ca-fingerprint " + o.CAFingerprint
	if shape.Edge {
		flags += " --proxy"
	}
	if page == agentops.DockerPageView || page == agentops.DockerPageClean {
		flags += " --docker-page=" + page
		h.say("Docker page: %s (%s): the panel %s.", page, why, map[string]string{agentops.DockerPageView: "sees everything Docker holds here and can remove nothing of others",
			agentops.DockerPageClean: "sees everything Docker holds here and can remove others' unused objects"}[page])
	}
	if err := h.writeFile(EtcDir, 0o755, EnvFile, EnvText(flags, base), 0o600, 0, 0); err != nil {
		h.say("serverdock-agent install: %v", err)
		return 1
	}
	if err := h.writeFile(filepath.Dir(UnitFile), 0o755, UnitFile, UnitText(shape, dgid), 0o644, 0, 0); err != nil {
		h.say("serverdock-agent install: %v", err)
		return 1
	}
	if _, err := h.Exec(ctx, "systemctl", "daemon-reload"); err != nil {
		h.say("serverdock-agent install: systemctl daemon-reload failed: %v", err)
		return 1
	}
	// The unit now names this shape's binary; only now can the other one go.
	if err := h.removeOtherShape(shape); err != nil {
		h.say("serverdock-agent install: %v", err)
		return 1
	}

	// Enroll as the agent user, with the token in a file only that user can read.
	if o.TokenFile != "" {
		if rc := h.enroll(ctx, shape, uid, gid, o); rc != 0 {
			return rc
		}
	}

	// Start (or restart: a re-run replaced the binary) and wait for the agent's own word.
	started := h.Now()
	// A unit that hit its start limit (an upgrade that failed to start, and then the old program too)
	// refuses a start until it is reset; a restart by hand or by this run must not be refused.
	_, _ = h.Exec(ctx, "systemctl", "reset-failed", UnitName)
	for _, a := range [][]string{{"enable", UnitName}, {"restart", UnitName}} {
		if _, err := h.Exec(ctx, "systemctl", a...); err != nil {
			h.say("serverdock-agent install: systemctl %s failed: %v", a[0], err)
			return 1
		}
	}
	// The agent is restarted on the settled state: a start that skips on the lock skips nothing live.
	unlock()
	if h.waitConnected(ctx, started) {
		h.say("connected: %s is installed as a %s and the agent connected to the hub.", UnitName, shapeWord(shape))
		return 0
	}
	h.say("started but not connected yet (see: journalctl -u %s). The agent keeps trying; the install itself is in place.", UnitName)
	return 3
}

func shapeWord(s Shape) string {
	if s.Edge {
		return "edge server (with the proxy)"
	}
	return "worker"
}

// check is the pre-flight: Docker usable, and with --proxy ports 80 and 443 free (unless our own
// unit holds them, as on a re-run).
func (h *Host) check(ctx context.Context, shape Shape) int {
	if h.DockerOK != nil {
		if err := h.DockerOK(ctx); err != nil {
			if errors.Is(err, ErrNoDocker) {
				h.say("serverdock-agent install: %v", err)
				return ExitDockerMissing
			}
			h.say("serverdock-agent install: Docker is installed but does not answer: %v", err)
			return 1
		}
	}
	if shape.Edge && h.PortHolder != nil && !(h.unitActive(ctx) && h.unitIsEdge()) {
		for _, p := range []int{80, 443} {
			// A holder inside our own unit (it may be restarting, so "active" is not a safe test) is ours.
			if who := h.PortHolder(p); who != "" && !(h.PortIsOurs != nil && h.PortIsOurs(p)) {
				h.say("serverdock-agent install: port %d is already in use by %s; an edge server needs 80 and 443 for its sites. Stop that program or install without --proxy.", p, who)
				return 1
			}
		}
	}
	return 0
}

// unitIsEdge reports whether the installed unit already runs the edge shape: only then is a busy
// port 80 or 443 the agent's own. A worker being turned into an edge server has to find them free.
func (h *Host) unitIsEdge() bool {
	b, err := os.ReadFile(h.path(UnitFile))
	return err == nil && strings.Contains(string(b), "ExecStart="+BinDir+"/"+Shape{Edge: true}.BinaryName()+" ")
}

func (h *Host) unitActive(ctx context.Context) bool {
	_, err := h.Exec(ctx, "systemctl", "is-active", "--quiet", UnitName)
	return err == nil
}

func (h *Host) fileExists(p string) (bool, error) {
	_, err := os.Lstat(h.path(p))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

// ensureUser makes the system user (no shell, no home files of its own beyond DataDir) when it
// is missing, and returns its ids.
func (h *Host) ensureUser(ctx context.Context) (uid, gid int, err error) {
	uid, gid, err = h.LookupUser(InstallUser)
	if err == nil {
		return uid, gid, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return 0, 0, fmt.Errorf("looking up %s: %w", InstallUser, err)
	}
	if _, err := h.Exec(ctx, "useradd", "--system", "--user-group", "--no-create-home", "--home-dir", DataDir,
		"--shell", "/usr/sbin/nologin", InstallUser); err != nil {
		return 0, 0, fmt.Errorf("creating the %s user failed: %w", InstallUser, err)
	}
	h.say("Created the system user %s.", InstallUser)
	uid, gid, err = h.LookupUser(InstallUser)
	if err != nil {
		return 0, 0, fmt.Errorf("the %s user is not there after creating it: %w", InstallUser, err)
	}
	return uid, gid, nil
}

func (h *Host) dirs(uid, gid int) error {
	for _, d := range []struct {
		p    string
		mode os.FileMode
	}{{DataDir, 0o700}, {BinDir, 0o755}} {
		if err := os.MkdirAll(h.path(d.p), d.mode); err != nil {
			return err
		}
		// A real directory, never a link someone else put there (the install runs as root).
		if st, err := os.Lstat(h.path(d.p)); err != nil || !st.IsDir() {
			return fmt.Errorf("%s is not a real directory", d.p)
		}
		if err := os.Chmod(h.path(d.p), d.mode); err != nil {
			return err
		}
		if err := h.Chown(h.path(d.p), uid, gid); err != nil {
			return err
		}
	}
	return nil
}

// writeFile writes a file atomically (a temp file, fsync, rename) with the mode and owner given.
func (h *Host) writeFile(dir string, dmode os.FileMode, p, content string, mode os.FileMode, uid, gid int) error {
	if err := os.MkdirAll(h.path(dir), dmode); err != nil {
		return err
	}
	return h.writeBytes(p, []byte(content), mode, uid, gid)
}

func (h *Host) fchown(f *os.File, uid, gid int) error {
	if h.Fchown != nil {
		return h.Fchown(f, uid, gid)
	}
	return f.Chown(uid, gid) // never by path: the directory is writable by the agent
}

func (h *Host) writeBytes(p string, content []byte, mode os.FileMode, uid, gid int) error {
	full := h.path(p)
	if st, err := os.Lstat(full); err == nil && !st.Mode().IsRegular() {
		return fmt.Errorf("%s exists and is not a regular file", p)
	}
	tmp, err := os.CreateTemp(filepath.Dir(full), "."+filepath.Base(full)+".tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	// Owner before the name appears, on the open file (not by path: the name sits in a directory the
	// agent user owns): the file is never visible under its final name as root's.
	if err := h.fchown(tmp, uid, gid); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, full)
}

// placeBinary copies this binary into bin/ (a temp name, then a rename over the old one, so a
// running agent keeps its file).
func (h *Host) placeBinary(shape Shape, uid, gid int) error {
	b, err := os.ReadFile(h.Self)
	if err != nil {
		return fmt.Errorf("reading this program: %w", err)
	}
	if err := h.writeBytes(BinDir+"/"+shape.BinaryName(), b, 0o755, uid, gid); err != nil {
		return err
	}
	return nil
}

// enroll puts the token where only the agent user can read it, runs `enroll` as that user, and
// deletes the file again whatever the result. The token is never an argument or an environment
// variable, and the command's output (which holds none) is shown only on failure.
func (h *Host) enroll(ctx context.Context, shape Shape, uid, gid int, o InstallOptions) int {
	// The same reader as every other token file: a real file of ours, mode 600, the token's shape.
	t, err := ReadTokenFile("--enroll-token-file", h.path(o.TokenFile), os.Geteuid(), ValidEnrollToken)
	if err != nil {
		h.say("serverdock-agent install: %v", err)
		return 2
	}
	tok := []byte(t)
	tmp := DataDir + "/.enroll-token"
	if err := h.writeBytes(tmp, append(tok, '\n'), 0o600, uid, gid); err != nil {
		h.say("serverdock-agent install: %v", err)
		return 1
	}
	defer os.Remove(h.path(tmp))
	var args []string
	if shape.Edge {
		args = append(args, "agent")
	}
	args = append(args, "enroll", "--server", o.Server, "--ca-fingerprint", o.CAFingerprint, "--data", DataDir, "--enroll-token-file", tmp)
	if o.Force {
		args = append(args, "--force")
	}
	out, err := h.EnrollAs(ctx, uid, gid, BinDir+"/"+shape.BinaryName(), args)
	if err != nil {
		h.say("serverdock-agent install: enrolling failed: %v", err)
		if len(out) > 0 {
			h.say("%s", strings.TrimSpace(string(out)))
		}
		h.say("The token may still be unused. Nothing is running yet; fix the cause and run the install again with a token.")
		return 1
	}
	h.say("Enrolled this server.")
	return 0
}

// ValidEnroll is the token shape check for the installer (no import of the control plane).
func ValidEnroll(s string) bool { return ValidEnrollToken(s) == nil }

// waitConnected polls the unit's journal for the agent's "connected to hub" line for up to 60 s.
func (h *Host) waitConnected(ctx context.Context, since time.Time) bool {
	deadline := h.Now().Add(60 * time.Second)
	for {
		out, err := h.Exec(ctx, "journalctl", "--no-pager", "-o", "cat", "-u", UnitName, "--since", fmt.Sprintf("@%d", since.Unix()))
		if err == nil && bytes.Contains(out, []byte(agent.LogConnected)) {
			return true
		}
		if h.Now().After(deadline) || ctx.Err() != nil {
			return false
		}
		h.Sleep(2 * time.Second)
	}
}

// cleanup removes the original token file and install.sh's staging directory (its two named
// files, then the directory itself: never a recursive delete).
func (h *Host) cleanup(o InstallOptions) {
	if o.TokenFile != "" && tokenFile().MatchString(o.TokenFile) {
		// Only a file that is a token is deleted: a wrong path given by mistake is left alone.
		if _, err := ReadTokenFile("--enroll-token-file", h.path(o.TokenFile), os.Geteuid(), ValidEnrollToken); err == nil {
			_ = os.Remove(h.path(o.TokenFile))
		}
	}
	if o.Stage != "" && stageRE().MatchString(o.Stage) {
		// A real directory made by root (install.sh's mktemp, mode 0700): never a link, never another user's.
		d := h.path(o.Stage)
		if st, err := os.Lstat(d); err == nil && st.IsDir() && st.Mode().Perm() == 0o700 && h.ownedByRoot(st) {
			_ = os.RemoveAll(d)
		}
	}
	if o.CleanupDir != "" && cleanupRE().MatchString(o.CleanupDir) {
		d := h.path(o.CleanupDir)
		_ = os.Remove(filepath.Join(d, "token"))
		_ = os.Remove(filepath.Join(d, "install.sh"))
		_ = os.Remove(d)
	}
}

// ownedByRoot reports whether the file is root's (a test host runs as another user and passes
// its own uid instead).
func (h *Host) ownedByRoot(st os.FileInfo) bool {
	if h.Root != "" {
		return true // a test root: not a real host
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		return sys.Uid == 0
	}
	return false
}

// lockUpgrade takes the upgrade lock (DATA/upgrade.lock): an upgrade that is running at this
// moment holds it, and the install refuses rather than settle files that are its. The file is
// given to the agent user through the open descriptor (the installer is root, the agent is not).
// The returned release is safe to call more than once.
func (h *Host) lockUpgrade(shape Shape, uid, gid int) (func(), error) {
	l := agentupgrade.Layout{Binary: h.path(BinDir + "/" + shape.BinaryName()), Data: h.path(DataDir)}
	unlock, err := l.LockAs(func(f *os.File) error { return h.fchown(f, uid, gid) })
	if err != nil {
		var ref *agentupgrade.Refusal
		if errors.As(err, &ref) {
			return nil, fmt.Errorf("an upgrade of the agent is running on this server (%s is held); try again when it has finished, or stop the agent (systemctl stop %s) and run this again", filepath.Join(DataDir, agentupgrade.LockFile), UnitName)
		}
		return nil, fmt.Errorf("taking the upgrade lock: %w", err)
	}
	var once sync.Once
	return func() { once.Do(unlock) }, nil
}

// placeAndSettle settles what an agent upgrade left behind and then places this binary. The caller
// holds the upgrade lock. Settling comes first, so a failure of it leaves the program that was
// there untouched.
func (h *Host) placeAndSettle(shape Shape, uid, gid int) error {
	if err := h.settleUpgrade(shape); err != nil {
		return err
	}
	return h.placeBinary(shape, uid, gid)
}

// removeOtherShape removes the binary of the other shape (a worker made an edge server or the
// reverse) and its upgrade leftovers. It runs after daemon-reload succeeded: until then the unit
// on disk may still name that binary.
func (h *Host) removeOtherShape(shape Shape) error {
	base := h.path(BinDir + "/" + Shape{Edge: !shape.Edge}.BinaryName())
	for _, p := range []string{base, base + ".prev", base + ".prev.tmp", base + ".new"} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("removing %s: %w", p, err)
		}
	}
	return nil
}

// settleUpgrade removes what an agent upgrade leaves behind, before the install places the program
// it is about to start: the kept old program and the new one under this shape's name, the
// proxy-state copy, and an upgrade.json that still says trial (or cannot be read). Nothing of it
// describes this install. The caller holds the upgrade lock.
func (h *Host) settleUpgrade(shape Shape) error {
	base := h.path(BinDir + "/" + shape.BinaryName())
	for _, p := range []string{base + ".prev", base + ".prev.tmp", base + ".new"} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("removing %s: %w", p, err)
		}
	}
	for _, f := range []string{agentupgrade.ProxyStatePrev, agentupgrade.ProxyStatePrev + ".tmp", agentupgrade.StateFile + ".tmp"} {
		if err := os.Remove(h.path(DataDir + "/" + f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	l := agentupgrade.Layout{Binary: h.path(BinDir + "/" + shape.BinaryName()), Data: h.path(DataDir)}
	st, ok, err := agentupgrade.ReadState(l)
	if err == nil && (!ok || !agentupgrade.IsLive(st.Phase)) {
		return nil // nothing there, or an upgrade that ended: its record stays
	}
	if err := os.Remove(h.path(DataDir + "/" + agentupgrade.StateFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// ensureKeys writes this binary's release keys to KeysDir (root's, 0755, files 0644), the set the
// agent's own upgrades check a signing key against. A key id on keys/retired is never added and its
// file is removed: a re-run by an older binary that still embeds a retired key does not bring it back.
func (h *Host) ensureKeys() error {
	// Both directories are 0755 whatever root's umask is: MkdirAll's mode is narrowed by the umask, and
	// with 027 or 077 (hardened hosts) the agent user could not reach keys/ and every upgrade it ran
	// would fail on "permission denied" (found by the release preflight). A re-run repairs an old install.
	for _, d := range []string{EtcDir, KeysDir} {
		if err := os.MkdirAll(h.path(d), 0o755); err != nil {
			return err
		}
		st, err := os.Lstat(h.path(d))
		if err != nil || !st.IsDir() {
			return fmt.Errorf("%s is not a real directory", d)
		}
		if st.Mode().Perm() != 0o755 {
			if err := os.Chmod(h.path(d), 0o755); err != nil {
				return fmt.Errorf("%s could not be made readable for the agent: %w", d, err)
			}
		}
	}
	retired, err := agentupgrade.ReadRetired(h.path(KeysDir + "/" + agentupgrade.RetiredName))
	if err != nil {
		return fmt.Errorf("the list of retired release keys could not be read: %w", err)
	}
	for id := range retired {
		if !agentupgrade.ValidKeyID(id) {
			continue
		}
		if err := os.Remove(h.path(KeysDir + "/" + id + ".pem")); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if h.Keys == nil {
		return nil
	}
	ks, err := h.Keys()
	if err != nil || !ks.Usable() {
		h.say("Note: this program has no usable release keys, so the agent cannot upgrade itself.")
		return nil
	}
	for _, k := range ks.Keys {
		if retired[k.ID] {
			h.say("Note: release key %s is retired and is not added.", k.ID)
			continue
		}
		b, err := keyPEM(k.Pub)
		if err != nil {
			return err
		}
		path := KeysDir + "/" + k.ID + ".pem"
		if old, rerr := os.ReadFile(h.path(path)); rerr == nil && string(old) == string(b) {
			continue
		}
		if err := h.writeBytes(path, b, 0o644, 0, 0); err != nil {
			return err
		}
	}
	return nil
}

func keyPEM(pub *ecdsa.PublicKey) ([]byte, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), nil
}
