package agentcmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// `builder on` and `builder off` (plan 0045): an enrolled server becomes a builder only on
// its own console, by root. The hub cannot turn it on, and cannot set its limits.

const builderUsage = "usage: builder on [--memory MB] [--cpus THOUSANDTHS] [--cache MB] [--data DIR] | builder off [--data DIR] [--docker-socket PATH]"

// builderOff bounds the removal of the build caches.
const builderOffBound = 15 * time.Minute

// newBuilder is this agent's own BuildKit. It starts nothing.
func newBuilder(docker *dockerapi.Client, instance, data string, log *slog.Logger) *build.Builder {
	return build.New(build.Config{Docker: docker, Instance: instance, Log: log, Policy: builderPolicy(docker),
		Settings: func(context.Context) (build.Settings, error) {
			l, on, err := agentops.ReadBuilder(data)
			if err != nil || !on {
				return build.Settings{}, &build.Failure{Code: build.CodeBuilder, Msg: "this server is not a builder any more"}
			}
			return l.Settings(), nil
		}})
}

// sweepBuilder is the builder's clean-up when the agent starts.
func sweepBuilder(ctx context.Context, data string, b interface {
	Sweep(context.Context)
	Remove(context.Context) error
}, log *slog.Logger) {
	// What cannot be read counts as on: nothing is removed that may be wanted.
	if _, on, err := agentops.ReadBuilder(data); on || err != nil {
		b.Sweep(ctx)
		return
	}
	if err := b.Remove(ctx); err != nil {
		log.Warn("what a builder left could not be removed", "err", agent.CleanText(err.Error(), 200))
	}
}

// builderPolicy is rule 10 on the builder, where the fetch happens: this server's addresses
// and every network on it. What cannot be read refuses the build.
func builderPolicy(docker *dockerapi.Client) func(context.Context) (netpolicy.Policy, bool, error) {
	return func(ctx context.Context) (netpolicy.Policy, bool, error) {
		own, err := policy.HostInterfaceAddrs()
		if err != nil {
			return netpolicy.Policy{}, false, err
		}
		p := netpolicy.Policy{Own: own}
		onLink, err := policy.HostInterfacePrefixes()
		if err != nil {
			return p, false, nil
		}
		p.Nets = append(p.Nets, onLink...)
		nets, err := docker.NetworkSubnetsAllFamilies(ctx)
		if err != nil {
			return p, false, nil
		}
		for _, n := range nets {
			p.Nets = append(append(p.Nets, n.Subnets...), n.Subnets6...)
		}
		return p, true, nil
	}
}

// defaultLimits are half of this machine's memory and processors and a 5 GB cache.
func defaultLimits() agentops.BuilderLimits {
	d := build.Defaults()
	l := agentops.BuilderLimits{MemoryMB: d.MemoryMB, CPUsMilli: min(max(runtime.NumCPU()*500, 250), 16000), CacheMB: d.CacheMB}
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return l
	}
	for line := range strings.Lines(string(raw)) {
		if f := strings.Fields(line); len(f) >= 2 && f[0] == "MemTotal:" {
			if kb, err := strconv.Atoi(f[1]); err == nil {
				l.MemoryMB = min(max(kb/1024/2, 256), 16384)
			}
		}
	}
	return l
}

func (a Agent) builderMain(args []string, stdout, stderr io.Writer, euid int) int {
	fail := func(code int, format string, v ...any) int {
		_, _ = fmt.Fprintf(stderr, a.Prog+" builder: "+format+"\n", v...)
		return code
	}
	if len(args) == 0 || args[0] != "on" && args[0] != "off" {
		return fail(2, "%s", builderUsage)
	}
	on := args[0] == "on"
	fs := flag.NewFlagSet(a.Prog+" builder "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	data := fs.String("data", DataDirDefault, "the agent's data directory")
	socket := fs.String("docker-socket", dockerapi.DefaultSocket, "Docker socket path")
	l := defaultLimits()
	if on {
		fs.IntVar(&l.MemoryMB, "memory", l.MemoryMB, "memory of the builder in MB (256 to 16384; default half of this server's)")
		fs.IntVar(&l.CPUsMilli, "cpus", l.CPUsMilli, "processor of the builder in thousandths (250 to 16000; default half of this server's)")
		fs.IntVar(&l.CacheMB, "cache", l.CacheMB, "build cache in MB (512 to 102400)")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		return fail(2, "unexpected arguments")
	}
	if euid != 0 {
		return fail(1, "run it as root on this server")
	}
	st, err := os.Lstat(*data)
	if err == nil && !st.IsDir() {
		err = errors.New("not a directory")
	}
	if err == nil {
		_, err = os.Lstat(*data + "/" + agent.InstanceFile)
	}
	if err != nil {
		return fail(1, "%s is not the data directory of an agent that has run; give --data", *data)
	}
	if on {
		if err := agentops.WriteBuilder(*data, l); err != nil {
			return fail(1, "%v", err)
		}
		_, _ = fmt.Fprintf(stdout, "This server is a builder: %d MB of memory, %d thousandths of a processor, %d MB of cache.\nA folder you send is built on the panel's server, not here. How long a build may take is the panel's setting.\nA builder runs builds in a container without seccomp. Root here can read what a build is sent: the source, its Git credential (a stored one may cover more than one repository) and ALL variables of the apps built here.\nIts caches keep source code until `builder off`, also after this server was removed from the panel.\nThe panel sees it at the agent's next connection: systemctl restart %s\n",
			l.MemoryMB, l.CPUsMilli, l.CacheMB, UnitName)
		return 0
	}
	// The setting goes first, so that no new build starts while the rest is removed.
	if err := agentops.DropBuilder(*data); err != nil {
		return fail(1, "%v", err)
	}
	owner := euid
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		owner = int(sys.Uid)
	}
	instance, err := agent.LoadOrCreateInstance(*data, owner)
	if err != nil {
		return fail(1, "%v", err)
	}
	docker := dockerapi.New(*socket)
	defer docker.Close()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, builderOffBound)
	defer cancel()
	if err := newBuilder(docker, instance, *data, slog.New(slog.NewTextHandler(stderr, nil))).Remove(ctx); err != nil {
		return fail(1, "this server builds no more, but what the builder left could not be removed (run `builder off` again): %v", err)
	}
	_, _ = fmt.Fprintf(stdout, "This server is no builder any more; its build container, network and caches are removed.\n")
	return 0
}
