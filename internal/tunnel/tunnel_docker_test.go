//go:build integration

package tunnel

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/datadir"
)

// Needs a running Docker, the busybox image and, for the two tests of the real image, the
// pinned cloudflared: go test -tags integration ./internal/tunnel
//
// A connected tunnel is not possible without a Cloudflare account; here readiness is what each
// test says it is, except where the real image answers itself.

const testUID = 65532

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

type rig struct {
	m     *Manager
	data  string
	ready func(id string) bool
}

func newRig(t *testing.T) *rig {
	t.Helper()
	if err := exec.Command("docker", "image", "inspect", "busybox:1").Run(); err != nil {
		t.Skip("no Docker or no busybox:1:", err)
	}
	keepImage(t, "busybox:1")
	data, err := os.MkdirTemp("", "sdtun") // short: the socket's path has a limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(data) })
	var b [8]byte
	_, _ = rand.Read(b[:])
	c := dockerapi.New(dockerapi.DefaultSocket)
	t.Cleanup(c.Close)
	m := New(c, hex.EncodeToString(b[:]), data, nil).(*Manager)
	r := &rig{m: m, data: data, ready: func(string) bool { return true }}
	m.prefix, m.image, m.cmd = "sdtest-tunnel", "busybox:1", []string{"sleep", "600"}
	m.wait, m.every, m.grace = 3*time.Second, 100*time.Millisecond, 1
	if m.uid == 0 {
		m.uid, m.gid = testUID, testUID
	}
	m.ready = func(_ context.Context, id string) (bool, error) { return r.ready(id), nil }
	t.Cleanup(func() {
		for _, id := range r.ids(t) {
			_ = exec.Command("docker", "rm", "-f", id).Run()
		}
		_ = exec.Command("docker", "network", "rm", m.network()).Run()
	})
	return r
}

// keepImage gives an image a second name while the test runs: the manager removes a tunnel's image
// that nothing else uses, and the next test needs it.
func keepImage(t *testing.T, image string) {
	t.Helper()
	var b [8]byte
	_, _ = rand.Read(b[:])
	name := "sdtest-tunnel-keep:" + hex.EncodeToString(b[:])
	docker(t, "tag", image, name)
	t.Cleanup(func() { _ = exec.Command("docker", "image", "rm", name).Run() })
}

func (r *rig) ids(t *testing.T) []string {
	t.Helper()
	return strings.Fields(docker(t, "ps", "-aq", "--no-trunc", "--filter", "label="+Label+"="+r.m.instance))
}

func (r *rig) one(t *testing.T) string {
	t.Helper()
	ids := r.ids(t)
	if len(ids) != 1 {
		t.Fatalf("containers: %v", ids)
	}
	if got := docker(t, "inspect", "-f", "{{.State.Running}}", ids[0]); got != "true" {
		t.Fatalf("not running: %s", got)
	}
	return ids[0]
}

func (r *rig) ensure(t *testing.T, w *agentops.TunnelWanted) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := r.m.Ensure(ctx, w); err != nil {
		t.Fatal(err)
	}
}

func wanted(c byte) *agentops.TunnelWanted {
	return &agentops.TunnelWanted{TunnelID: "6ff42ae2-765d-4adf-8112-31c55c1551ef", Account: "0123456789abcdef0123456789abcdef",
		Secret: base64.StdEncoding.EncodeToString([]byte(strings.Repeat(string(c), 32)))}
}

func TestRealDockerEnsure(t *testing.T) {
	r := newRig(t)
	secret := wanted('a').Secret
	r.ensure(t, wanted('a'))
	id := r.one(t)

	// The container: its rights, limits, one mount, its own network, and no secret anywhere.
	raw := docker(t, "inspect", id)
	if strings.Contains(raw, secret) {
		t.Fatal("docker inspect shows the secret")
	}
	var ins []struct {
		Config struct {
			User string
			Env  []string
		}
		HostConfig struct {
			Memory, MemorySwap, NanoCpus, PidsLimit int64
			CapDrop, CapAdd, SecurityOpt            []string
			ReadonlyRootfs, Privileged              bool
			RestartPolicy                           struct{ Name string }
			LogConfig                               struct {
				Type   string
				Config map[string]string
			}
			PortBindings map[string]any
			NetworkMode  string
		}
		Mounts []struct {
			Source, Destination string
			RW                  bool
		}
		NetworkSettings struct{ Networks map[string]any }
	}
	if err := json.Unmarshal([]byte(raw), &ins); err != nil {
		t.Fatal(err)
	}
	c := ins[0]
	h := c.HostConfig
	if c.Config.User != "65532:65532" && r.m.uid == testUID {
		t.Errorf("user %q", c.Config.User)
	}
	if h.Memory != 128<<20 || h.MemorySwap != 128<<20 || h.NanoCpus != 500_000_000 || h.PidsLimit != 64 {
		t.Errorf("limits: %+v", h)
	}
	if strings.Join(h.CapDrop, ",") != "ALL" || len(h.CapAdd) != 0 || h.Privileged || !h.ReadonlyRootfs ||
		strings.Join(h.SecurityOpt, ",") != "no-new-privileges" || h.RestartPolicy.Name != "unless-stopped" {
		t.Errorf("rights: %+v", h)
	}
	if h.LogConfig.Type != "local" || h.LogConfig.Config["max-size"] != "10m" || h.LogConfig.Config["max-file"] != "3" {
		t.Errorf("log: %+v", h.LogConfig)
	}
	if len(c.Mounts) != 1 || c.Mounts[0].Source != Dir(r.data) || c.Mounts[0].Destination != target || c.Mounts[0].RW {
		t.Errorf("mounts: %+v", c.Mounts)
	}
	if len(h.PortBindings) != 0 || h.NetworkMode != r.m.network() || len(c.NetworkSettings.Networks) != 1 {
		t.Errorf("network: %q %v %v", h.NetworkMode, h.PortBindings, c.NetworkSettings.Networks)
	}
	if got := docker(t, "network", "inspect", "-f", `{{index .Options "com.docker.network.bridge.enable_icc"}}`, r.m.network()); got != "false" {
		t.Errorf("icc: %q", got)
	}
	for _, f := range []string{configFile, credsFile} {
		st, err := os.Stat(filepath.Join(Dir(r.data), f))
		if err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", f, st, err)
		}
	}

	// Kept while ready and as wanted; replaced for a new secret.
	r.ensure(t, wanted('a'))
	if got := r.one(t); got != id {
		t.Error("a ready container with the right hash was replaced")
	}
	r.ensure(t, wanted('b'))
	second := r.one(t)
	if second == id {
		t.Error("the wrong hash was kept")
	}

	// A new one that does not get ready is removed, the old one stays, and it is said.
	r.ready = func(id string) bool { return id == second }
	err := r.m.Ensure(context.Background(), wanted('c'))
	if err == nil || !strings.Contains(err.Error(), "7844") || strings.Contains(err.Error(), wanted('c').Secret) {
		t.Fatalf("not ready: %v", err)
	}
	if got := r.one(t); got != second {
		t.Error("the old container did not stay")
	}
	r.ready = func(string) bool { return true }

	// Two containers, a removed one, a stopped one.
	docker(t, "run", "-d", "--label", Label+"="+r.m.instance, "busybox:1", "sleep", "600")
	if len(r.ids(t)) != 2 {
		t.Fatal("no second container")
	}
	r.ensure(t, wanted('b'))
	if got := r.one(t); got != second {
		t.Error("the right one of two was not kept")
	}
	docker(t, "rm", "-f", second)
	r.ensure(t, wanted('b'))
	third := r.one(t)
	docker(t, "stop", "-t", "1", third)
	r.ensure(t, wanted('b'))
	if got := r.one(t); got != third {
		t.Error("a stopped container was not started again")
	}

	// None: the containers, the network and the two files go; the mounted directory and the
	// proxy's socket stay.
	if err := os.WriteFile(datadir.TunnelSocket(r.data), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.ensure(t, nil)
	if ids := r.ids(t); len(ids) != 0 {
		t.Errorf("containers left: %v", ids)
	}
	if exec.Command("docker", "network", "inspect", r.m.network()).Run() == nil {
		t.Error("the network stays")
	}
	ents, err := os.ReadDir(Dir(r.data))
	if err != nil || len(ents) != 1 || ents[0].Name() != "origin.sock" {
		t.Errorf("directory: %v %v", ents, err)
	}
	r.ensure(t, nil) // twice is fine
}

func TestRealDockerCrashAtEachPoint(t *testing.T) {
	r := newRig(t)
	r.ensure(t, wanted('a'))
	crash := errors.New("crash")
	secret := byte('b')
	for _, point := range []string{"network", "created", "started", "ready", "removed one"} {
		r.m.at = func(p string) error {
			if p == point {
				return crash
			}
			return nil
		}
		if err := r.m.Ensure(context.Background(), wanted(secret)); !errors.Is(err, crash) {
			t.Fatalf("%s: %v", point, err)
		}
		r.m.at = nil
		r.ensure(t, wanted(secret))
		r.one(t)
		secret++
	}
}

func TestRealDockerNewPinRemovesTheOldImage(t *testing.T) {
	r := newRig(t)
	build := func(tag string) string {
		cmd := exec.Command("docker", "build", "-q", "-t", tag, "-")
		cmd.Stdin = strings.NewReader("FROM busybox:1\nLABEL sdtest.pin=" + tag + "\n")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("docker build: %v: %s", err, out)
		}
		t.Cleanup(func() { _ = exec.Command("docker", "image", "rm", "-f", tag).Run() })
		return tag
	}
	oldPin, newPin := build("sdtest-tunnel-pin:"+r.m.instance+"a"), build("sdtest-tunnel-pin:"+r.m.instance+"b")
	r.m.image = oldPin
	r.ensure(t, wanted('a'))
	first := r.one(t)
	r.m.image = newPin
	r.ensure(t, wanted('a'))
	if r.one(t) == first {
		t.Fatal("the old pin was kept")
	}
	if exec.Command("docker", "image", "inspect", oldPin).Run() == nil {
		t.Error("the old image stays")
	}
	r.ensure(t, nil)
	if exec.Command("docker", "image", "inspect", newPin).Run() == nil {
		t.Error("the image stays after the tunnel is gone")
	}
}

func TestRealDockerStatus(t *testing.T) {
	r := newRig(t)
	status := func() agentops.TunnelStatusResult {
		s, err := r.m.Status(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := status(); s.State != agentops.TunnelNotConnected {
		t.Errorf("none: %+v", s)
	}
	r.ensure(t, wanted('a'))
	if s := status(); s.State != agentops.TunnelConnected || s.Version != Version {
		t.Errorf("ready: %+v", s)
	}
	r.ready = func(string) bool { return false }
	if s := status(); s.State != agentops.TunnelStarting {
		t.Errorf("young and not ready: %+v", s)
	}
	docker(t, "stop", "-t", "1", r.one(t))
	if s := status(); s.State != agentops.TunnelNotConnected || !strings.Contains(s.Reason, "not running") {
		t.Errorf("stopped: %+v", s)
	}
}

func TestEnsureRefusesRootAndBadValues(t *testing.T) {
	r := newRig(t)
	r.m.uid = 0
	if err := r.m.Ensure(context.Background(), wanted('a')); err == nil || !strings.Contains(err.Error(), "root") {
		t.Errorf("root: %v", err)
	}
	r.m.uid = testUID
	bad := wanted('a')
	bad.TunnelID = "x\ningress:"
	if err := r.m.Ensure(context.Background(), bad); err == nil {
		t.Error("a bad id was accepted")
	}
	if len(r.ids(t)) != 0 {
		t.Error("a container was made")
	}
}

func chownTree(t *testing.T, data string) {
	t.Helper()
	if os.Getuid() != 0 {
		return
	}
	for _, p := range []string{Dir(data), filepath.Join(Dir(data), configFile), filepath.Join(Dir(data), credsFile)} {
		if err := os.Chown(p, testUID, testUID); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
}

// The pinned image itself takes these flags, this configuration and these rights, reads its
// credentials as the service's user, and answers "ready". The edge address is one that nothing
// answers, since Cloudflare is not reachable from a test.
func TestRealCloudflared(t *testing.T) {
	r := newRig(t)
	if err := exec.Command("docker", "image", "inspect", Image).Run(); err != nil {
		t.Skip("the pinned cloudflared is not here")
	}
	keepImage(t, Image)
	real := New(r.m.docker, r.m.instance, r.data, nil).(*Manager)
	r.m.image = Image
	r.m.cmd = append(append(real.cmd[:len(real.cmd)-1:len(real.cmd)-1], "--edge", "192.0.2.1:7844"), "run")
	r.m.at = func(p string) error {
		if p == "network" {
			chownTree(t, r.data)
		}
		return nil
	}
	var answered bool
	r.m.ready = func(ctx context.Context, id string) (bool, error) {
		time.Sleep(3 * time.Second) // it has read its files by now, or has ended
		ok, err := r.m.cloudflaredReady(ctx, id)
		if err == nil {
			answered = true
			if ok {
				t.Error("ready without a connection")
			}
			logs := docker(t, "logs", id)
			if strings.Contains(logs, wanted('a').Secret) || !strings.Contains(logs, "Starting tunnel tunnelID=6ff42ae2") {
				t.Errorf("logs: %s", logs)
			}
		}
		return ok, err
	}
	r.m.wait = 8 * time.Second
	if err := r.m.Ensure(context.Background(), wanted('a')); err == nil {
		t.Fatal("ready without a connection")
	}
	if !answered {
		t.Error("cloudflared never answered ready: it did not stay up")
	}
}

// A container with exactly these rights connects to the proxy's socket through the read-only
// mount; one without the mount has no path to it.
func TestRealDockerSocketThroughTheMount(t *testing.T) {
	r := newRig(t)
	if err := os.MkdirAll(Dir(r.data), 0o700); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "main.go")
	prog := `package main
import ("net";"os")
func main() { c, err := net.Dial("unix", os.Args[1]); if err != nil { println(err.Error()); os.Exit(1) }; c.Write([]byte("hi")); c.Close(); select{} }`
	if err := os.WriteFile(src, []byte(prog), 0o600); err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "build", "-o", filepath.Join(Dir(r.data), "dial"), src)
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	sock := datadir.TunnelSocket(r.data)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := os.Chmod(sock, 0o200); err != nil { // as the proxy makes it
		t.Fatal(err)
	}
	r.m.cmd = []string{target + "/dial", target + "/origin.sock"}
	r.m.at = func(p string) error {
		if p == "network" {
			chownTree(t, r.data)
			if os.Getuid() == 0 {
				for _, f := range []string{sock, filepath.Join(Dir(r.data), "dial")} {
					if err := os.Chown(f, testUID, testUID); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		return nil
	}
	got := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		b := make([]byte, 2)
		n, _ := c.Read(b)
		_ = c.Close()
		got <- string(b[:n])
	}()
	r.ensure(t, wanted('a'))
	select {
	case s := <-got:
		if s != "hi" {
			t.Errorf("%q", s)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("no connection through the mount: ", docker(t, "logs", r.one(t)))
	}
	if out, err := exec.Command("docker", "run", "--rm", "--network", "none", "busybox:1", "ls", target).CombinedOutput(); err == nil {
		t.Errorf("another container sees the directory: %s", out)
	}
}

// After a reboot without a network, or in an outage, the container that is wanted is not ready:
// it is waited for, never doubled and never removed, and a caller who gives up removes nothing.
func TestRealDockerNotReadyIsWaitedFor(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.ready = func(string) bool { cancel(); return false } // the caller leaves during the wait
	if err := r.m.Ensure(ctx, wanted('a')); err == nil {
		t.Fatal("ready without a connection")
	}
	first := r.one(t)
	r.ready = func(string) bool { return false }
	// The first and only one stays also when the whole wait passes.
	if err := r.m.Ensure(context.Background(), wanted('a')); err == nil {
		t.Fatal("ready without a connection")
	}
	docker(t, "stop", "-t", "1", first)
	if err := r.m.Ensure(context.Background(), wanted('a')); err == nil {
		t.Fatal("ready without a connection")
	}
	if got := r.one(t); got != first {
		t.Fatalf("another container: %s %s", got, first)
	}
	r.ready = func(string) bool { return true }
	r.ensure(t, wanted('a'))
	if r.one(t) != first {
		t.Fatal("replaced once it was ready")
	}
}

// A new container that does not get ready leaves the working one, and nothing beside it.
func TestRealDockerFailedReplacementKeepsTheOld(t *testing.T) {
	r := newRig(t)
	r.ensure(t, wanted('a'))
	first := r.one(t)
	r.ready = func(id string) bool { return id == first }
	if err := r.m.Ensure(context.Background(), wanted('b')); err == nil {
		t.Fatal("ready")
	}
	if r.one(t) != first {
		t.Fatal("the old one is gone")
	}
}

// A data directory that was removed and made again is mounted by a new container.
func TestRealDockerRemadeDirectory(t *testing.T) {
	r := newRig(t)
	r.ensure(t, wanted('a'))
	first := r.one(t)
	if err := os.RemoveAll(Dir(r.data)); err != nil {
		t.Fatal(err)
	}
	r.ensure(t, wanted('a'))
	if r.one(t) == first {
		t.Fatal("the container with the removed directory was kept")
	}
}
