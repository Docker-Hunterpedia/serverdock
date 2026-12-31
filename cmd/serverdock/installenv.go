package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostfw"
	"github.com/Docker-Hunterpedia/serverdock/internal/installsteps"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// `serverdock install`, part 1 (plan 0009 step 6a): guards, write order and placement.
// Every effect on the machine goes through installEnv: a root prefix for file paths,
// a program runner for systemctl and useradd, a user lookup and a few hooks. A test
// gives it a temporary directory and fakes, so nothing needs root.

// Paths on a real host (the root prefix is added in front of each in a test).
const (
	instData        = "/var/lib/serverdock"
	instUnit        = "/etc/systemd/system/serverdock.service"
	instDropIns     = "/etc/systemd/system/serverdock.service.d"
	instEtc         = "/etc/serverdock"
	instKeys        = "/etc/serverdock/keys"
	instRetired     = "/etc/serverdock/keys/retired"
	instFloor       = "/etc/serverdock/floor"
	instServerEnv   = "/etc/serverdock/server.env"
	instWrapper     = "/usr/local/bin/serverdock"
	instCLI         = "/var/lib/serverdock-cli"
	instLock        = "/run/serverdock-install.lock"
	instStagePrefix = ".serverdock-install."
	instVarLib      = "/var/lib"
	serviceUser     = "serverdock"
	instTempPrefix  = ".serverdock.new."
)

// installOpts are the command line of `serverdock install` (without --check).
type installOpts struct {
	Stage           string
	Manifest        string
	Sig             string
	Yes             bool // used by step 6b's prompts
	Reinstall       bool
	DowngradeTo     string
	AllowBelowFloor bool
	Skip            []string
	DockerGroup     string
	Data            string
	NoHostUpdates   bool // --no-host-updates: write the opt-out marker (plan 0030 D6)
	NoHostJobs      bool // --no-host-jobs: write the opt-out marker (plan 0049 D13)
	Beside          bool // --beside: install beside whoever holds ports 80 and 443 (plan 0056)
}

type userInfo struct {
	UID, GID int
	Home     string
}

// installEnv is everything the installer touches.
type installEnv struct {
	// Set by preflight (plan 0056): what the checks are told, what this server becomes,
	// and who holds ports 80 and 443, in words.
	beside, guest bool
	holder        string

	// Firewall is the server's firewall (nil: the real one; a test gives its own).
	Firewall *hostfw.Host
	Root     string // "" on a real host; a temporary directory in a test
	EUID     int
	RootUID  int // the uid root-owned files must have (0)

	Run checks.Runner // systemctl, useradd: fixed PATH, no shell, no stdin
	// Detached runs a program in a new session with no controlling terminal and kills its
	// process group at the limit. The version probe as the service user uses it: it runs a
	// file the service user can replace, and must not reach root's terminal (SEC C4).
	Detached checks.Runner
	Exec     func(ctx context.Context, path string, args ...string) ([]byte, error)
	// LookupUser answers for the service user.
	LookupUser func(name string) (userInfo, bool, error)
	Checks     func(ctx context.Context) *checks.Report
	Compat     func(dir string) error // store.CheckCompatible
	Schema     func(dir string) int   // the database's schema number, 0 when unknown
	Keys       *release.KeySet        // the keys this binary trusts
	Version    string                 // this binary's version
	SelfPath   string                 // this binary's file (the staged copy)
	GOOS       string
	GOARCH     string
	Now        func() time.Time
	// started is when this install run began; the fresh-install printout says how long it took.
	started time.Time
	// ProbeTimeout bounds the installed binary's `version --json` (0: 10 seconds).
	ProbeTimeout time.Duration
	// StopLimit bounds the blocking `systemctl stop` (0: 150 seconds; the unit has TimeoutStopSec=60s).
	StopLimit time.Duration
	Out       io.Writer
	// Life holds what upgrade and uninstall need beyond the installer (step 8).
	Life lifeHooks

	// Step 6b. Ask puts one question to the person at the terminal (/dev/tty) and returns
	// the answer; ok is false when there is no terminal. Sleep and Now drive the wait for
	// the start (nil: the real clock). NotifyCtx returns a context that ends when SIGINT,
	// SIGTERM or SIGHUP arrives (nil: signal.NotifyContext). LocalAddrs lists this
	// server's own interface addresses: no outside service is ever asked for an address.
	Ask        func(question string) (answer string, ok bool)
	Sleep      func(ctx context.Context, d time.Duration) error
	NotifyCtx  func(parent context.Context) (context.Context, context.CancelFunc)
	LocalAddrs func() ([]netip.Addr, error)
	// Mounts lists the mount points of the host (nil: /proc/self/mountinfo). A test fakes it.
	Mounts func() ([]string, error)

	// Test hooks. Hook runs after each step; an error stops the run there ("killed").
	// AfterCopy runs between the copy of the binary and its hash. Log records effects in order.
	Hook      func(step string) error
	AfterCopy func(tmpPath string)
	Log       func(string)
}

func (e *installEnv) p(abs string) string { return filepath.Join(e.Root, abs) }

func (e *installEnv) logf(format string, a ...any) {
	if e.Log != nil {
		e.Log(fmt.Sprintf(format, a...))
	}
}

func (e *installEnv) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// say prints one line. A write error (a closed pipe, a full disk) is ignored on purpose: the
// work goes on, and a lost line must never end a run between the stop and the restart.
func (e *installEnv) say(format string, a ...any) { _, _ = fmt.Fprintf(e.Out, format+"\n", a...) }

// The steps of the write order (D5a), in order. A step's name is passed to Hook after it ran. The list lives in
// internal/installsteps so the install end-to-end scenarios cut the run at the product's own step names.
var installSteps = installsteps.Place

type killedError struct{ step string }

func (k killedError) Error() string { return "the run ended after step " + k.step }

func (e *installEnv) done(step string) error {
	e.logf("step %s", step)
	if e.Hook != nil {
		return e.Hook(step)
	}
	return nil
}

// realInstallEnv is the real host.
func realInstallEnv(out io.Writer, o installOpts) (*installEnv, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	keys, err := release.ProductionKeys()
	if err != nil {
		return nil, err
	}
	// The runner's own timeout is only a backstop above the longest limit a caller gives
	// (the stop's 150 seconds); every call site sets its own limit through installEnv.run.
	run := checks.ExecRunner{Timeout: 160 * time.Second, OwnGroup: true}
	var e *installEnv
	e = &installEnv{
		EUID: os.Geteuid(), RootUID: 0, Run: run, Exec: execFile,
		Detached: checks.ExecRunner{Timeout: limitBinary, NewSession: true},
		Ask:      askTTY, LocalAddrs: interfaceAddrs,
		LookupUser: lookupOSUser,
		Checks: func(ctx context.Context) *checks.Report {
			// An install over an earlier one keeps the group that was chosen then; the check
			// still holds it against the socket.
			if o.DockerGroup == "" {
				o.DockerGroup = e.unitDockerGroup()
			}
			env, closeDocker := systemEnv(checks.ModeInstall, instData, o.DockerGroup, o.Skip)
			defer closeDocker()
			env.Beside = e.beside
			return checks.Run(ctx, env)
		},
		Compat: store.CheckCompatible, Schema: readSchemaNumber,
		Keys: keys, Version: version, SelfPath: self, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH,
		Now: time.Now, Out: out,
	}
	return e, nil
}

func lookupOSUser(name string) (userInfo, bool, error) {
	u, err := user.Lookup(name)
	if err != nil {
		var nu user.UnknownUserError
		if errors.As(err, &nu) {
			return userInfo{}, false, nil
		}
		return userInfo{}, false, err
	}
	uid, e1 := strconv.Atoi(u.Uid)
	gid, e2 := strconv.Atoi(u.Gid)
	if e1 != nil || e2 != nil {
		return userInfo{}, false, errors.New("the user's ids are not numbers")
	}
	return userInfo{UID: uid, GID: gid, Home: u.HomeDir}, true, nil
}

// readSchemaNumber is the schema number of DATA's database ("v6" is 6), 0 when unknown.
func readSchemaNumber(dir string) int {
	st, err := readDatabaseReadOnly(dir)
	if err != nil || len(st.Schema) < 2 || st.Schema[0] != 'v' {
		return 0
	}
	n := 0
	for _, c := range st.Schema[1:] {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// execFile runs one file by its absolute path with a fixed PATH, no stdin (/dev/null)
// and a capped output. It is the only way the installer starts an installed program
// (SEC C4): callers pass the root wrapper, never DATA/bin/serverdock.
func execFile(ctx context.Context, path string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	var buf bytes.Buffer
	cmd.Stdout = &capWriter{b: &buf, max: 64 << 10}
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	return buf.Bytes(), err
}

type capWriter struct {
	b   *bytes.Buffer
	max int
}

func (c *capWriter) Write(p []byte) (int, error) {
	if room := c.max - c.b.Len(); room > 0 {
		c.b.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// keyPEM is the PEM text written to /etc/serverdock/keys/<id>.pem.
func keyPEM(pub *ecdsa.PublicKey) ([]byte, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), nil
}

// Time limits of the installer's external calls (plan 0009 D7a): the installed binary and
// the version probe 10 s, `systemctl show` 5 s, every other program 30 s.
const (
	limitBinary  = 10 * time.Second
	limitShow    = 5 * time.Second
	limitProgram = 30 * time.Second
	// limitTunnel is for removing the tunnel's container: cloudflared gets 35 seconds to stop.
	limitTunnel = 90 * time.Second
	// limitStop is the blocking `systemctl stop`: the unit's TimeoutStopSec=60s, the kill
	// that follows, and a margin (the same 150 seconds as `serverdock stop`).
	limitStop = 150 * time.Second
)

// run starts one program through the runner within d. It is the only way the installer
// calls Run, so no call can wait for ever (TestEveryExternalCallHasATimeout).
func (e *installEnv) run(ctx context.Context, d time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	out, err := e.Run.Run(ctx, name, args...)
	return out, limitError(ctx, err)
}

// runDetached is run for a program that must have no controlling terminal (see Detached).
func (e *installEnv) runDetached(ctx context.Context, d time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	if e.Detached == nil {
		return nil, errors.New("no detached runner")
	}
	out, err := e.Detached.Run(ctx, name, args...)
	return out, limitError(ctx, err)
}

// limitError marks an error that came with the call's own time limit running out, so a
// caller can say "not known" and not "failed".
func limitError(ctx context.Context, err error) error {
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) && !errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %v", context.DeadlineExceeded, err)
	}
	return err
}

// askTTY asks on the controlling terminal, never on stdin (install.sh may pipe it).
func askTTY(question string) (string, bool) {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return "", false
	}
	defer f.Close()
	fmt.Fprint(f, question+" ")
	line, err := bufio.NewReader(io.LimitReader(f, 4096)).ReadString('\n')
	if err != nil && line == "" {
		return "", false
	}
	return strings.TrimSpace(line), true
}

// interfaceAddrs is the address of every interface of this server, read from the kernel.
func interfaceAddrs() ([]netip.Addr, error) {
	as, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	for _, a := range as {
		if ipn, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(ipn.IP); ok {
				out = append(out, ip.Unmap())
			}
		}
	}
	return out, nil
}
