package agentcmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

const hostPATH = "PATH=/usr/sbin:/usr/bin:/sbin:/bin"

// NewHost is the real machine: real files under /, real commands (argument lists only), this
// binary as the file to install.
func NewHost(out io.Writer) (*Host, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("finding this program: %w", err)
	}
	return &Host{
		Euid: os.Geteuid(),
		Self: self,
		Exec: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			cmd := exec.CommandContext(ctx, name, args...)
			cmd.Env = []string{hostPATH, "LC_ALL=C"}
			cmd.Stdin = nil
			return cmd.CombinedOutput()
		},
		LookupUser: func(name string) (int, int, error) {
			u, err := user.Lookup(name)
			if err != nil {
				var unk user.UnknownUserError
				if errors.As(err, &unk) {
					return 0, 0, os.ErrNotExist
				}
				return 0, 0, err
			}
			uid, _ := strconv.Atoi(u.Uid)
			gid, _ := strconv.Atoi(u.Gid)
			return uid, gid, nil
		},
		DockerSocketGroup: dockerSocketGroup,
		Chown:             os.Lchown,
		EnrollAs: func(ctx context.Context, uid, gid int, bin string, args []string) ([]byte, error) {
			cmd := exec.CommandContext(ctx, bin, args...)
			cmd.Env = []string{hostPATH, "LC_ALL=C"} // no SD_ENROLL_TOKEN and nothing else from this process
			cmd.Dir = "/"
			cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}}
			return cmd.CombinedOutput()
		},
		DockerOK:   dockerOK,
		PortHolder: portHolder,
		Now:        time.Now,
		Sleep:      time.Sleep,
		Out:        out,
	}, nil
}

const dockerSocket = "/var/run/docker.sock"

// dockerSocketGroup returns the group the unit grants: the named group, or the Docker socket's own
// group. Root's group is refused: granting it would make the agent root.
func dockerSocketGroup(name string) (int, error) {
	if name != "" {
		g, err := user.LookupGroup(name)
		if err != nil {
			return 0, fmt.Errorf("the group %q does not exist", name)
		}
		gid, _ := strconv.Atoi(g.Gid)
		if gid == 0 {
			return 0, errors.New("--docker-group is root's group; the agent must not get it")
		}
		return gid, nil
	}
	st, err := os.Stat(dockerSocket)
	if err != nil {
		return 0, fmt.Errorf("the Docker socket %s is not there: %w", dockerSocket, errors.Unwrap(err))
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, errors.New("cannot read the Docker socket's group")
	}
	if sys.Gid == 0 {
		return 0, fmt.Errorf("the Docker socket %s belongs to root's group: pass --docker-group NAME for a group that may use it (and that is not root)", dockerSocket)
	}
	return int(sys.Gid), nil
}

// dockerOK is Docker answering with an engine of at least 25 (the same floor as the hub's).
func dockerOK(ctx context.Context) error {
	c := dockerapi.New(dockerSocket)
	defer c.Close()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	engine, _, err := c.Info(ctx)
	if err != nil {
		if _, serr := os.Stat(dockerSocket); serr != nil {
			return ErrNoDocker
		}
		return err
	}
	major, _, _ := strings.Cut(engine, ".")
	if n, err := strconv.Atoi(major); err != nil || n < 25 {
		return fmt.Errorf("%w (found %s)", ErrNoDocker, engine)
	}
	return nil
}

// portHolder says what holds a TCP port ("" when it is free), naming the program when `ss` can.
func portHolder(port int) string {
	l, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err == nil {
		l.Close()
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ss", "-Hltnp", fmt.Sprintf("sport = :%d", port))
	cmd.Env = []string{hostPATH}
	if out, e := cmd.Output(); e == nil {
		if i := strings.Index(string(out), `users:(("`); i >= 0 {
			rest := string(out)[i+len(`users:(("`):]
			if j := strings.IndexByte(rest, '"'); j > 0 && j < 40 {
				return "the program " + rest[:j]
			}
		}
	}
	return "another program"
}

// Install is the `install` subcommand of the agent command.
func (a Agent) Install(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet(a.Prog+" install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o InstallOptions
	fs.StringVar(&o.Server, "server", "", "hub URL, wss://host:7443/agent/connect")
	fs.StringVar(&o.CAFingerprint, "ca-fingerprint", "", "sha256:<hex> of the hub CA")
	fs.StringVar(&o.TokenFile, "enroll-token-file", "", "a root-owned file holding the one-time enrollment token (optional on a re-run); deleted afterwards")
	fs.StringVar(&o.BaseURL, "release-base-url", "", "where this agent fetches signed releases (https; kept from the last install when empty)")
	fs.StringVar(&o.CleanupDir, "cleanup", "", "install.sh's staging directory, removed afterwards")
	fs.StringVar(&o.Stage, "stage", "", "install.sh's download directory, removed afterwards")
	fs.StringVar(&o.DockerGroup, "docker-group", "", "the group that may use the Docker socket (default: the socket's own group)")
	fs.StringVar(&o.Manifest, "manifest", "", "the verified release manifest to keep for the agent's own upgrades")
	fs.StringVar(&o.Sig, "sig", "", "its signature")
	fs.BoolVar(&o.Force, "force", false, "enroll again even if this server already has an identity")
	fs.BoolVar(&o.Check, "check", false, "only check this host (exit 10 when Docker is missing or older than 25)")
	if a.StartEdge != nil {
		fs.BoolVar(&o.Proxy, "proxy", false, "install as an edge server: this server serves domains (ports 80 and 443)")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "%s install: unexpected arguments: %v (the token goes in --enroll-token-file, never on the command line)\n", a.Prog, fs.Args())
		return 2
	}
	if a.StartEdge != nil && !o.Proxy {
		fmt.Fprintf(stderr, "%s install: the full binary installs an edge server (add --proxy); a server without domains runs the worker agent, serverdock-agent\n", a.Prog)
		return 2
	}
	h, err := NewHost(stderr)
	if err != nil {
		fmt.Fprintln(stderr, a.Prog+" install:", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stop()
	return RunInstall(ctx, h, Shape{Edge: o.Proxy}, o)
}
