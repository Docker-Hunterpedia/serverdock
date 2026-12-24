// Package tunnel runs cloudflared on the server it belongs to (plan 0041, track 41-E).
//
// Ensure is the one way the container comes, changes and goes. It starts no goroutine and no
// timer: it runs when somebody asks, and waits at most ReadyWait for a new container.
package tunnel

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/datadir"
)

// The image of cloudflared. It is a constant of the program, so that neither the hub nor a user
// can name another one. Cloudflare supports a release for one year: move it at least every six
// months (release checklist). The digest is the multi-arch index (linux/amd64 and arm64).
const (
	Version = "2026.12.2"
	Image   = "cloudflare/cloudflared@sha256:1984c699f48667554b8249e4f4953bf3d217ec20a9f6974a3770fb79712087e4"
)

// The labels of the container and its network. They carry neither serverdock.managed nor
// serverdock.instance: the reconciler and the app code leave them alone.
const (
	Label        = "serverdock.tunnel" // the install's id
	labelHash    = "serverdock.tunnel.config"
	labelVersion = "serverdock.tunnel.version"
)

const (
	// namePrefix starts the names of the container and the network.
	namePrefix = "serverdock-tunnel"
	target     = "/etc/serverdock-tunnel"
	configFile = "config.yml"
	credsFile  = "credentials.json"
	// dirIDFile holds a random value written once per directory. It is part of the hash: a
	// directory that was removed and made again (a restored DATA) is a new one, and a running
	// container still has the old, dead one mounted.
	dirIDFile = "dir.id"
	// metrics is inside the container only; cloudflared would else listen on every address.
	metrics = "127.0.0.1:20241"

	// ReadyWait is how long a new container gets to report ready.
	ReadyWait = 60 * time.Second
	// stopGrace is a little over cloudflared's own grace period of 30 seconds.
	stopGrace = 35
	// startingFor is how long a running container that is not ready counts as starting.
	startingFor = 60 * time.Second
)

// Dir is the one directory the container sees, under DATA. It is never deleted or made again
// while a container exists, which would keep the old one.
func Dir(data string) string { return filepath.Dir(datadir.TunnelSocket(data)) }

// Manager runs this server's tunnel. It is an agentops.TunnelRunner.
type Manager struct {
	docker   *dockerapi.Client
	instance string
	dir      string
	log      *slog.Logger

	// Tests change these; New sets what the program uses.
	image, prefix string
	cmd           []string
	uid, gid      int
	grace         int // seconds a container gets to stop
	wait, every   time.Duration
	ready         func(ctx context.Context, id string) (bool, error)
	at            func(point string) error // a test's crash at a step of Ensure

	mu sync.Mutex // one Ensure at a time
}

var _ agentops.TunnelRunner = (*Manager)(nil)

// New returns what runs this server's tunnel, or nil without Docker or an instance id: such a
// server serves no tunnel op and lists no tunnel/1. It does nothing until it is asked.
func New(docker *dockerapi.Client, instance, data string, log *slog.Logger) agentops.TunnelRunner {
	if docker == nil || instance == "" || data == "" {
		return nil
	}
	if abs, err := filepath.Abs(data); err == nil {
		data = abs
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	m := &Manager{docker: docker, instance: instance, dir: Dir(data), log: log,
		image: Image, prefix: namePrefix, uid: os.Getuid(), gid: os.Getgid(),
		grace: stopGrace, wait: ReadyWait, every: time.Second,
		cmd: []string{"tunnel", "--no-autoupdate", "--metrics", metrics,
			// Without this the account can read profiles of the process, its memory included,
			// over Cloudflare's management service.
			"--management-diagnostics=false",
			"--config", target + "/" + configFile, "run"}}
	m.ready = m.cloudflaredReady
	return m
}

// cloudflaredReady asks cloudflared itself whether it has a connection to Cloudflare.
func (m *Manager) cloudflaredReady(ctx context.Context, id string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	exec, err := m.docker.ExecCreate(ctx, id, []string{"cloudflared", "tunnel", "--metrics", metrics, "ready"}, nil)
	if err != nil {
		return false, err
	}
	code, err := m.docker.ExecStart(ctx, exec, io.Discard, io.Discard)
	return err == nil && code == 0, err
}

func (m *Manager) list(ctx context.Context) ([]dockerapi.ContainerSummary, error) {
	return m.docker.ContainerList(ctx, dockerapi.ListOptions{All: true, Labels: []string{Label + "=" + m.instance}})
}

func (m *Manager) network() string { return m.prefix + "-" + m.instance[:min(8, len(m.instance))] }

func (m *Manager) step(point string) error {
	if m.at == nil {
		return nil
	}
	return m.at(point)
}

// refuse is an error whose words reach the page: ServerDock's own, never a secret.
func refuse(format string, args ...any) error {
	return &agent.OpError{Code: agent.CodeConflict, Msg: fmt.Sprintf(format, args...)}
}

// Ensure makes the containers match wanted; nil means none.
//
// It keeps a ready container of the wanted configuration; else it starts a new one on the same
// tunnel, waits until that one is ready, and only then removes the others. One that does not get
// ready is removed and the old one stays. A crash anywhere leaves something the next call
// repairs.
func (m *Manager) Ensure(ctx context.Context, wanted *agentops.TunnelWanted) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if wanted == nil {
		return m.remove(ctx)
	}
	if err := wanted.Validate(); err != nil {
		return refuse("%v", err)
	}
	if m.uid <= 0 {
		return refuse("ServerDock runs as root here, and the tunnel's container never does: run ServerDock as its own user")
	}
	if len(datadir.TunnelSocket(filepath.Dir(filepath.Dir(m.dir)))) > datadir.MaxSocketPath {
		return refuse("the data directory's path is too long for the tunnel's socket (%d bytes at most)", datadir.MaxSocketPath)
	}
	hash, err := m.writeFiles(wanted)
	if err != nil {
		return refuse("the tunnel's files could not be written in ServerDock's data directory")
	}
	all, err := m.list(ctx)
	if err != nil {
		return err
	}
	keep, same, sameState := "", "", ""
	for _, c := range all {
		if c.Labels[labelHash] != hash {
			continue
		}
		if c.State == "running" {
			if ok, err := m.ready(ctx, c.ID); ok && err == nil {
				keep = c.ID
				break
			}
		}
		if same == "" || c.State == "running" {
			same, sameState = c.ID, c.State
		}
	}
	// The container that is wanted exists but is not ready (a reboot, an outage, a slow start):
	// it is waited for, never doubled, and never removed for that.
	if keep == "" && same != "" {
		started := true
		if sameState != "running" && sameState != "restarting" {
			if err := m.docker.ContainerStart(ctx, same); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				started = false // it cannot run at all (its network is gone, say): make another
				if err := m.stopAndRemove(ctx, same); err != nil {
					return err
				}
			}
		}
		if started {
			if err := m.waitReady(ctx, same); err != nil {
				return err
			}
			keep = same
		}
	}
	if keep == "" {
		if keep, err = m.startNew(ctx, hash); err != nil {
			return err
		}
	}
	if all, err = m.list(ctx); err != nil {
		return err
	}
	if err := m.step("ready"); err != nil {
		return err
	}
	return m.drop(ctx, all, keep)
}

// startNew creates and starts a container and waits until it is ready.
func (m *Manager) startNew(ctx context.Context, hash string) (string, error) {
	if _, err := m.docker.ImageInspect(ctx, m.image); errors.Is(err, dockerapi.ErrNotFound) {
		if err := m.docker.ImagePull(ctx, m.image, nil); err != nil {
			m.log.Warn("the tunnel's image could not be pulled", "err", err.Error())
			return "", refuse("the cloudflared image could not be pulled: check that this server reaches Docker Hub")
		}
	} else if err != nil {
		return "", err
	}
	labels := map[string]string{Label: m.instance}
	if err := m.docker.TunnelNetworkEnsure(ctx, m.network(), labels); err != nil {
		return "", err
	}
	if err := m.step("network"); err != nil {
		return "", err
	}
	var b [4]byte
	_, _ = rand.Read(b[:])
	id, err := m.docker.TunnelCreate(ctx, dockerapi.TunnelContainer{
		Name: m.network() + "-" + hex.EncodeToString(b[:]), Image: m.image, Cmd: m.cmd,
		Env:    []string{"GOMEMLIMIT=100MiB"},
		Labels: map[string]string{Label: m.instance, labelHash: hash, labelVersion: Version},
		UID:    m.uid, GID: m.gid, Dir: m.dir, Target: target, Network: m.network(),
	})
	if err != nil {
		return "", err
	}
	if err := m.step("created"); err != nil {
		return "", err
	}
	fail := func(err error) (string, error) {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if rerr := m.stopAndRemove(cctx, id); rerr != nil {
			m.log.Warn("a tunnel container that did not get ready was not removed", "err", rerr.Error())
		}
		return "", err
	}
	if err := m.docker.ContainerStart(ctx, id); err != nil {
		if ctx.Err() != nil {
			return "", err
		}
		return fail(err)
	}
	if err := m.step("started"); err != nil {
		return "", err
	}
	if err := m.waitReady(ctx, id); err != nil {
		// A caller who gave up, or the only container there is, cleans nothing up: the next
		// call waits for it.
		if ctx.Err() == nil {
			if all, lerr := m.list(ctx); lerr == nil && len(all) > 1 {
				return fail(err)
			}
		}
		return "", err
	}
	return id, nil
}

// waitReady waits at most m.wait for a container to report ready.
func (m *Manager) waitReady(ctx context.Context, id string) error {
	wctx, cancel := context.WithTimeout(ctx, m.wait)
	defer cancel()
	t := time.NewTicker(m.every)
	defer t.Stop()
	for {
		if ok, err := m.ready(wctx, id); ok && err == nil {
			return nil
		}
		select {
		case <-t.C:
		case <-wctx.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return refuse("the tunnel did not connect to Cloudflare within %d seconds: check that outgoing port 7844 (UDP, or TCP) is open, and that the tunnel still exists in your Cloudflare account", int(m.wait/time.Second))
		}
	}
}

func (m *Manager) stopAndRemove(ctx context.Context, id string) error {
	if err := m.docker.Stop(ctx, id, m.grace); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
		return err
	}
	if err := m.docker.ContainerRemove(ctx, id); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
		return err
	}
	return nil
}

// drop removes every container but keep, and then the images that only they used.
func (m *Manager) drop(ctx context.Context, all []dockerapi.ContainerSummary, keep string) error {
	var used string
	var old []string
	for _, c := range all {
		if c.ID == keep {
			used = c.ImageID
			continue
		}
		if err := m.stopAndRemove(ctx, c.ID); err != nil {
			return err
		}
		old = append(old, c.ImageID)
		if err := m.step("removed one"); err != nil {
			return err
		}
	}
	slices.Sort(old)
	for _, image := range slices.Compact(old) {
		if image == used {
			continue
		}
		// An image that something else uses stays; that is no failure of the tunnel.
		if err := m.docker.ImageRemove(ctx, image); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
			m.log.Info("an old tunnel image was kept", "err", err.Error())
		}
	}
	return nil
}

// remove is Ensure with no tunnel: the containers, the network and the two files go. The
// directory and the proxy's socket stay.
func (m *Manager) remove(ctx context.Context) error {
	all, err := m.list(ctx)
	if err != nil {
		return err
	}
	if err := m.drop(ctx, all, ""); err != nil {
		return err
	}
	err = m.docker.NetworkRemoveIf(ctx, m.network(), func(n dockerapi.NetworkInfo) error {
		if n.Labels[Label] != m.instance {
			return dockerapi.ErrForeignNetwork
		}
		return nil
	})
	if err != nil && !errors.Is(err, dockerapi.ErrNotFound) && !errors.Is(err, dockerapi.ErrForeignNetwork) {
		return err
	}
	for _, f := range []string{configFile, credsFile, dirIDFile} {
		if err := os.Remove(filepath.Join(m.dir, f)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return refuse("the tunnel's files could not be removed from ServerDock's data directory")
		}
	}
	return nil
}

// writeFiles replaces the configuration and the credentials and returns the hash of everything
// that makes the container what it is.
func (m *Manager) writeFiles(w *agentops.TunnelWanted) (string, error) {
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return "", err
	}
	// Only the identity and the secret are inside; the values passed Validate, so none can
	// add a line. There is one rule, a catch-all to the proxy's socket.
	config := "tunnel: " + w.TunnelID + "\n" +
		"credentials-file: " + target + "/" + credsFile + "\n" +
		"ingress:\n" +
		"  - service: unix:" + target + "/" + filepath.Base(datadir.TunnelSocket("")) + "\n"
	creds, err := json.Marshal(struct{ AccountTag, TunnelSecret, TunnelID string }{w.Account, w.Secret, w.TunnelID})
	if err != nil {
		return "", err
	}
	if err := datadir.WriteAtomic(filepath.Join(m.dir, configFile), []byte(config), 0o600); err != nil {
		return "", err
	}
	if err := datadir.WriteAtomic(filepath.Join(m.dir, credsFile), creds, 0o600); err != nil {
		return "", err
	}
	id, err := os.ReadFile(filepath.Join(m.dir, dirIDFile))
	if errors.Is(err, fs.ErrNotExist) || err == nil && len(id) == 0 {
		var b [16]byte
		_, _ = rand.Read(b[:])
		id = []byte(hex.EncodeToString(b[:]))
		err = datadir.WriteAtomic(filepath.Join(m.dir, dirIDFile), id, 0o600)
	}
	if err != nil {
		return "", err
	}
	h := sha256.New()
	fmt.Fprintf(h, "%s\n%s\n%s\n%s\n%s\n%d:%d %d %d %d\n", id, m.image, strings.Join(m.cmd, " "), config, creds,
		m.uid, m.gid, dockerapi.TunnelMemory, dockerapi.TunnelNanoCPUs, dockerapi.TunnelPids)
	return hex.EncodeToString(h.Sum(nil)[:16]), nil
}

// Status says how the tunnel is, only when asked.
func (m *Manager) Status(ctx context.Context) (agentops.TunnelStatusResult, error) {
	all, err := m.list(ctx)
	if err != nil {
		return agentops.TunnelStatusResult{}, err
	}
	res := agentops.TunnelStatusResult{State: agentops.TunnelNotConnected, Reason: "there is no tunnel container on this server"}
	for _, c := range all {
		version := agent.CleanText(c.Labels[labelVersion], 32)
		info, err := m.docker.ContainerInspect(ctx, c.ID)
		if errors.Is(err, dockerapi.ErrNotFound) {
			continue
		} else if err != nil {
			return agentops.TunnelStatusResult{}, err
		}
		res.Version = version
		switch {
		case info.State.OOMKilled:
			res.Reason = "cloudflared ran out of its memory limit and was stopped"
		case !info.State.Running || info.State.Restarting:
			res.Reason = fmt.Sprintf("cloudflared is not running (it stopped with code %d)", info.State.ExitCode)
		default:
			if ok, err := m.ready(ctx, c.ID); ok && err == nil {
				return agentops.TunnelStatusResult{State: agentops.TunnelConnected, Version: version}, nil
			}
			if time.Since(info.State.StartedAt) < startingFor {
				return agentops.TunnelStatusResult{State: agentops.TunnelStarting, Version: version}, nil
			}
			res.Reason = "cloudflared has no connection to Cloudflare: check that outgoing port 7844 (UDP, or TCP) is open, and that the tunnel still exists in your Cloudflare account"
		}
	}
	return res, nil
}
