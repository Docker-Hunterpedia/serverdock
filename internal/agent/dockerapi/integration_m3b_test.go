//go:build integration

package dockerapi

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// M3b step 2 against a real daemon: volumes, project networks and two-network
// create, an authenticated pull, and the facts the plan asks to record. The
// tests with "Record" in their name assert what the daemon does today and log
// it; a different answer on another Docker version fails the test on purpose,
// because plan 0005 builds on these answers.
//
//	go test -tags integration -count=1 -v ./internal/agent/dockerapi
//
// with SD_TEST_APP_IMAGE set as for the other integration tests, and busybox:1
// present locally. SD_TEST_REGISTRY_IMAGE overrides the registry image, which
// defaults to the digest below.

const defaultRegistryImage = "registry@sha256:a3d8aaa63ed8681a604f1dea0aa03f100d5895b6a58ace528858a7b332415373"

func busyboxRef(t *testing.T) string {
	t.Helper()
	if out, err := exec.Command("docker", "image", "inspect", "-f", "{{.Id}}", "busybox:1").CombinedOutput(); err != nil {
		t.Skipf("busybox:1 is not present locally: %s", out)
	}
	return "busybox:1"
}

func dockerTry(args ...string) (string, error) {
	out, err := exec.Command("docker", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// pickSubnet25 returns a /25 in 10.250.0.0/16 that overlaps no Docker network (the
// shared pickSubnet compares /24 strings only, so it can pick a /25 that an
// earlier network of the same test already holds).
func pickSubnet25(t *testing.T) string {
	t.Helper()
	var used []netip.Prefix
	if ids := docker(t, "network", "ls", "-q"); ids != "" {
		out := docker(t, append([]string{"network", "inspect", "-f", "{{range .IPAM.Config}}{{.Subnet}} {{end}}"}, strings.Fields(ids)...)...)
		for _, f := range strings.Fields(out) {
			if p, err := netip.ParsePrefix(f); err == nil {
				used = append(used, p)
			}
		}
	}
	for i := 0; i < 200; i++ {
		b := make([]byte, 2)
		_, _ = rand.Read(b)
		cand := netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 250, 100 + b[0]%100, (b[1] % 2) * 128}), 25)
		free := true
		for _, u := range used {
			free = free && !u.Overlaps(cand)
		}
		if free {
			return cand.String()
		}
	}
	t.Skip("no free test subnet")
	return ""
}

// projectNet ensures a project network (a /25 that no network uses) for the rig.
func (r *rig) projectNet(t *testing.T, ctx context.Context, project string) (ProjectNetworkSpec, NetworkInfo) {
	t.Helper()
	if _, err := r.c.NetworkEnsure(ctx, r.spec); err != nil {
		t.Fatal(err)
	}
	sub := pickSubnet25(t)
	spec := ProjectNetworkSpec{
		Name:   r.net + "-p" + project,
		Subnet: sub,
		Labels: map[string]string{"serverdock.managed": "1", "serverdock.instance": r.inst, "serverdock.project": project},
	}
	info, err := r.c.ProjectNetworkEnsure(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	return spec, info
}

func (r *rig) twoNetSpec(img, ip string, proj ProjectNetworkSpec, alias, service string) CreateSpec {
	s := r.spec1(ip, img)
	s.Labels["serverdock.service"] = service
	s.NetworkingConfig.EndpointsConfig[proj.Name] = EndpointConfig{Aliases: []string{alias}}
	return s
}

func TestIntegrationVolumes(t *testing.T) {
	r := newRigWith(t, busyboxRef(t))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	c := r.c
	name := "sd-" + r.inst[:6] + "-s7-data"
	labels := map[string]string{"serverdock.managed": "1", "serverdock.instance": r.inst, "serverdock.service": "7"}

	v, err := c.VolumeCreate(ctx, name, labels)
	if err != nil {
		t.Fatal(err)
	}
	if v.Driver != "local" || v.HasOptions || v.LabelsDropped || v.Labels["serverdock.service"] != "7" || v.Labels["serverdock.instance"] != r.inst {
		t.Fatalf("%+v", v)
	}
	// Idempotent: the same create is a 201 with the same volume.
	v2, err := c.VolumeCreate(ctx, name, labels)
	if err != nil || v2.Name != name || v2.Driver != "local" {
		t.Fatalf("second create: %+v %v", v2, err)
	}
	got, err := c.VolumeInspect(ctx, name)
	if err != nil || got.Labels["serverdock.service"] != "7" {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := c.VolumeInspect(ctx, name+"-nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing volume: %v", err)
	}
	// A volume somebody else made is visible as not ours (no labels).
	foreign := "sd-itx-" + r.inst[:6]
	docker(t, "volume", "create", foreign)
	t.Cleanup(func() { _ = exec.Command("docker", "volume", "rm", "-f", foreign).Run() })
	fv, err := c.VolumeInspect(ctx, foreign)
	if err != nil || len(fv.Labels) != 0 || fv.Driver != "local" {
		t.Fatalf("%+v %v", fv, err)
	}

	// A container that mounts it, created with every M3b field through the client.
	imgInfo, err := c.ImageInspect(ctx, "busybox:1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.NetworkEnsure(ctx, r.spec); err != nil {
		t.Fatal(err)
	}
	spec := r.spec1(r.hostIP(2), imgInfo.ID)
	spec.Labels["serverdock.service"] = "7"
	spec.Env = []string{"SD_ENV=production", "APP_TOKEN=tok-" + r.inst}
	spec.HostConfig.Mounts = []Mount{{Type: "volume", Source: name, Target: "/data"}}
	spec.HostConfig.Memory = 64 << 20
	spec.HostConfig.MemorySwap = 64 << 20
	spec.HostConfig.NanoCpus = 500_000_000
	spec.HostConfig.SecurityOpt = []string{"no-new-privileges:true"}
	cid, err := c.ContainerCreate(ctx, "sd-it-vol-"+r.inst[:6], spec, okVerify)
	if err != nil {
		t.Fatal(err)
	}
	insp := docker(t, "inspect", "-f", "{{.HostConfig.Memory}} {{.HostConfig.MemorySwap}} {{.HostConfig.NanoCpus}} {{.HostConfig.SecurityOpt}} {{(index .Mounts 0).Name}} {{(index .Mounts 0).Destination}} {{(index .Mounts 0).Driver}}", cid)
	if want := "67108864 67108864 500000000 [no-new-privileges:true] " + name + " /data local"; insp != want {
		t.Errorf("daemon says %q, want %q", insp, want)
	}
	if env := docker(t, "inspect", "-f", "{{range .Config.Env}}{{println .}}{{end}}", cid); !strings.Contains(env, "APP_TOKEN=tok-"+r.inst) || !strings.Contains(env, "SD_ENV=production") {
		t.Errorf("env: %q", env)
	}

	// In use (by a created container, then a started one, which exits at once because
	// the image's command is a shell with no input and the restart policy brings it back; a
	// stopped container still uses the volume too):
	// a conflict, never forced.
	if err := c.VolumeRemove(ctx, name); !errors.Is(err, ErrConflict) {
		t.Fatalf("remove while a created container mounts it: %v", err)
	}
	if err := c.ContainerStart(ctx, cid); err != nil {
		t.Fatal(err)
	}
	err = c.VolumeRemove(ctx, name)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("remove while in use: %v", err)
	}
	t.Logf("remove of a volume in use: %v", err)
	if _, err := c.VolumeInspect(ctx, name); err != nil {
		t.Fatalf("the volume in use is gone: %v", err)
	}
	if err := c.Stop(ctx, cid, 1); err != nil { // the spec's restart policy keeps it coming back until it is stopped
		t.Fatal(err)
	}
	if err := c.ContainerRemove(ctx, cid); err != nil {
		t.Fatal(err)
	}
	if err := c.VolumeRemove(ctx, name); err != nil {
		t.Fatalf("remove when free: %v", err)
	}
	if err := c.VolumeRemove(ctx, name); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second remove: %v", err)
	}
}

func TestIntegrationInternalNetworkAndTwoNetworkCreate(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	c := r.c
	if err := c.ImagePull(ctx, r.img, nil); err != nil {
		t.Fatal(err)
	}
	img, err := c.ImageInspect(ctx, r.img)
	if err != nil {
		t.Fatal(err)
	}
	proj, info := r.projectNet(t, ctx, "3")
	if !info.Internal || info.Driver != "bridge" || info.Subnet != proj.Subnet || info.Labels["serverdock.project"] != "3" {
		t.Fatalf("%+v", info)
	}
	if raw := docker(t, "network", "inspect", "-f", "{{.Internal}}|{{.Driver}}|{{index .Labels \"serverdock.project\"}}", proj.Name); raw != "true|bridge|3" {
		t.Errorf("daemon says %q", raw)
	}
	again, err := c.ProjectNetworkEnsure(ctx, proj)
	if err != nil || again.ID != info.ID {
		t.Fatalf("not idempotent: %v %v", again.ID, err)
	}
	other := proj
	other.Subnet = strings.Replace(proj.Subnet, "/25", "/26", 1)
	if _, err := c.ProjectNetworkEnsure(ctx, other); !errors.Is(err, ErrSubnetMismatch) {
		t.Errorf("another subnet: %v", err)
	}
	wrong := proj
	wrong.Labels = map[string]string{"serverdock.instance": "someone-else"}
	if _, err := c.ProjectNetworkEnsure(ctx, wrong); !errors.Is(err, ErrForeignNetwork) {
		t.Errorf("another install: %v", err)
	}
	// An existing network that is not internal is refused.
	plain := r.net + "-plain"
	docker(t, "network", "create", "--label", "serverdock.instance="+r.inst, "--subnet", pickSubnet25(t), plain)
	pp := ProjectNetworkSpec{Name: plain, Subnet: docker(t, "network", "inspect", "-f", "{{(index .IPAM.Config 0).Subnet}}", plain), Labels: map[string]string{"serverdock.instance": r.inst}}
	if _, err := c.ProjectNetworkEnsure(ctx, pp); !errors.Is(err, ErrNetworkSettings) {
		t.Errorf("not internal: %v", err)
	}
	// The list shows our network with its labels.
	nets, err := c.NetworkSubnets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, n := range nets {
		if n.Name == proj.Name {
			found = true
			if n.Labels["serverdock.instance"] != r.inst || n.Labels["serverdock.project"] != "3" || n.LabelsDropped {
				t.Errorf("labels in the list: %+v", n)
			}
		}
	}
	if !found {
		t.Fatalf("%s is not in the network list", proj.Name)
	}

	// Two endpoints at create: the app network with its address, the project
	// network with an alias. A second container resolves the alias.
	cid, err := c.ContainerCreate(ctx, "sd-it-peer-"+r.inst[:6], r.twoNetSpec(img.ID, r.hostIP(2), proj, "peer", "7"), okVerify)
	if err != nil {
		t.Fatalf("two-network create: %v", err)
	}
	if err := c.ContainerStart(ctx, cid); err != nil {
		t.Fatal(err)
	}
	ci, err := c.ContainerInspect(ctx, cid)
	if err != nil || ci.Networks[r.net].IPAddress != r.hostIP(2) || ci.Networks[proj.Name].IPAddress == "" {
		t.Fatalf("%+v %v", ci, err)
	}
	peerIP := ci.Networks[proj.Name].IPAddress
	if a := docker(t, "inspect", "-f", "{{range (index .NetworkSettings.Networks \""+proj.Name+"\").Aliases}}{{.}} {{end}}", cid); !strings.Contains(a, "peer") {
		t.Errorf("aliases on the project network: %q", a)
	}
	// --dns-search . : on an internal network Docker's resolver has no upstream, so a
	// search-qualified name (peer.<host search domain>) is SERVFAIL, and busybox
	// nslookup gives up on it. See TestIntegrationRecordInternalNetworkDNSSearchDomain.
	// The client here is internal-only. The step 9 real-path test (TestServicesResolveEachOtherByName)
	// must NOT use --dns-search .: it uses a client on both networks, on a host with a search domain.
	lookup := docker(t, "run", "--rm", "--dns-search", ".", "--network", proj.Name, "--label", "serverdock.instance="+r.inst, "busybox:1", "nslookup", "peer")
	if !strings.Contains(lookup, peerIP) {
		t.Fatalf("a container on the project network does not resolve the alias to %s:\n%s", peerIP, lookup)
	}
	if body := docker(t, "run", "--rm", "--dns-search", ".", "--network", proj.Name, "--label", "serverdock.instance="+r.inst, "busybox:1", "wget", "-qO-", "-T", "5", "http://peer:8080/"); body != "ok" {
		t.Errorf("GET http://peer:8080/ gave %q", body)
	}
	// A container on the app network only does not see the alias.
	if out, err := dockerTry("run", "--rm", "--dns-search", ".", "--network", r.net, "--label", "serverdock.instance="+r.inst, "busybox:1", "nslookup", "peer"); err == nil && strings.Contains(out, peerIP) {
		t.Errorf("the alias leaked to the app network: %s", out)
	}

	// Removal: a network with an endpoint is not removed (not forced); free, it is.
	if err := rmNet(ctx, c, proj.Name); !errors.Is(err, ErrConflict) {
		t.Fatalf("a network with a running container on it: want ErrConflict, got %v", err)
	} else {
		t.Logf("remove of a network in use: %v", err)
	}
	if _, err := c.NetworkInspect(ctx, proj.Name); err != nil {
		t.Fatalf("the network is gone: %v", err)
	}
	if err := c.Stop(ctx, cid, 1); err != nil {
		t.Fatal(err)
	}
	if err := c.ContainerRemove(ctx, cid); err != nil {
		t.Fatal(err)
	}
	if err := rmNet(ctx, c, proj.Name); err != nil {
		t.Fatalf("remove when free: %v", err)
	}
	if err := rmNet(ctx, c, proj.Name); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second remove: %v", err)
	}
}

// NetworkEnsure refuses an app network whose gateway mode was changed, with
// the recovery steps; it does not touch the network.
func TestIntegrationNetworkEnsureRefusesNatUnprotected(t *testing.T) {
	r := newRigWith(t, "busybox:1")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// Made by hand the way an operator would have: our labels and settings, with the mode changed.
	gw, rng, err := networkAddrs(r.subnet)
	if err != nil {
		t.Fatal(err)
	}
	docker(t, "network", "create", "--subnet", r.subnet, "--gateway", gw.String(), "--ip-range", rng.String(),
		"-o", "com.docker.network.bridge.enable_icc=false", "-o", "com.docker.network.bridge.gateway_mode_ipv4=nat-unprotected",
		"--label", "serverdock.instance="+r.inst, r.net)
	_, err = r.c.NetworkEnsure(ctx, r.spec)
	if !errors.Is(err, ErrGatewayMode) || !errors.Is(err, ErrNetworkSettings) || !strings.Contains(err.Error(), "nat-unprotected") || !strings.HasSuffix(err.Error(), GatewayModeDocs) {
		t.Fatalf("%v", err)
	}
	// And the project variant.
	psub := pickSubnet25(t)
	pn := r.net + "-p9"
	docker(t, "network", "create", "--internal", "--subnet", psub, "-o", "com.docker.network.bridge.gateway_mode_ipv4=nat-unprotected", "--label", "serverdock.instance="+r.inst, pn)
	if _, err := r.c.ProjectNetworkEnsure(ctx, ProjectNetworkSpec{Name: pn, Subnet: psub, Labels: map[string]string{"serverdock.instance": r.inst}}); !errors.Is(err, ErrGatewayMode) {
		t.Fatalf("project network: %v", err)
	}
}

// A registry:2 with htpasswd auth on loopback: a pull with the wrong password
// fails, without credentials fails, and with the right one works; the password
// is in no error text.
func TestIntegrationAuthenticatedPull(t *testing.T) {
	busybox := busyboxRef(t)
	regImage := os.Getenv("SD_TEST_REGISTRY_IMAGE")
	if regImage == "" {
		regImage = defaultRegistryImage
	}
	if out, err := dockerTry("image", "inspect", "-f", "{{.Id}}", regImage); err != nil {
		t.Skipf("registry image %s is not present locally: %s", regImage, out)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	c := New(testSock())
	t.Cleanup(c.Close)

	const user, pass = "sdtest", "right-pass-93f1"
	hash, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "htpasswd"), []byte(user+":"+string(hash)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	inst := randHex(8)
	reg := "sd-itest-reg-" + inst[:6]
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", reg).Run() })
	docker(t, "run", "-d", "--name", reg, "--label", "serverdock.instance="+inst, "-p", "127.0.0.1::5000",
		"-v", dir+":/auth:ro",
		"-e", "REGISTRY_AUTH=htpasswd", "-e", "REGISTRY_AUTH_HTPASSWD_REALM=sd-test", "-e", "REGISTRY_AUTH_HTPASSWD_PATH=/auth/htpasswd",
		regImage)
	hostPort := strings.TrimSpace(docker(t, "port", reg, "5000/tcp"))
	hostPort = hostPort[strings.LastIndex(hostPort, ":")+1:]
	addr := "127.0.0.1:" + hostPort
	// Wait for it to answer (an unauthenticated /v2/ is a 401 once it is up).
	deadline := time.Now().Add(20 * time.Second)
	for {
		cn, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			cn.Close()
			if out, err := dockerTry("run", "--rm", "--network", "host", busybox, "wget", "-qSO-", "-T", "2", "http://"+addr+"/v2/"); strings.Contains(out, "401") || err == nil {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the registry did not come up")
		}
		time.Sleep(300 * time.Millisecond)
	}

	// Push an image with the CLI's own login (a throwaway config dir, so the user's is untouched).
	cfg := t.TempDir()
	tag := addr + "/sd-authtest:" + inst[:6]
	login := exec.Command("docker", "--config", cfg, "login", "-u", user, "--password-stdin", addr)
	login.Stdin = strings.NewReader(pass)
	if out, err := login.CombinedOutput(); err != nil {
		t.Fatalf("login: %v: %s", err, out)
	}
	docker(t, "tag", busybox, tag)
	t.Cleanup(func() { _ = exec.Command("docker", "rmi", tag).Run() })
	docker(t, "--config", cfg, "push", tag)
	docker(t, "rmi", tag) // so the pull has to ask the registry

	authFor := func(u, p string) string {
		b, _ := json.Marshal(map[string]string{"username": u, "password": p, "serveraddress": addr})
		return base64.URLEncoding.EncodeToString(b)
	}
	const wrong = "wrong-pass-77aa"
	for name, auth := range map[string]string{"no credentials": "", "wrong password": authFor(user, wrong)} {
		err := c.ImagePullAuth(ctx, tag, auth, nil)
		if err == nil {
			t.Fatalf("%s: the pull worked", name)
		}
		for _, secret := range []string{wrong, pass, auth} {
			if secret != "" && strings.Contains(err.Error(), secret) {
				t.Errorf("%s: the error contains a secret: %v", name, err)
			}
		}
		t.Logf("%s: %v", name, err)
		if _, err := c.ImageInspect(ctx, tag); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: the image is there: %v", name, err)
		}
	}
	var progress int
	if err := c.ImagePullAuth(ctx, tag, authFor(user, pass), func(PullProgress) { progress++ }); err != nil {
		t.Fatalf("the right password: %v", err)
	}
	if _, err := c.ImageInspect(ctx, tag); err != nil {
		t.Fatalf("pulled, but not there: %v", err)
	}
	// The credential was not left on the host: the daemon has no login for this registry,
	// and a pull without it fails again.
	docker(t, "rmi", tag)
	if err := c.ImagePull(ctx, tag, nil); err == nil {
		t.Error("a pull with no credentials worked after one with credentials: something was stored on the host")
	}
}

// Record: whether Docker clears State.OOMKilled when a container that was
// OOM-killed is restarted. Plan 0005 says it does, so an OOM is recorded from
// the event and never recovered from inspect.
func TestIntegrationRecordOOMKilledIsClearedOnRestart(t *testing.T) {
	r := newRigWith(t, busyboxRef(t))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c := r.c
	// First run: eat memory until the kernel kills the process. The marker file
	// lives in the container's own filesystem, so a restart finds it and idles.
	script := `if [ -f /tmp/ran ]; then exec sleep 300; fi; touch /tmp/ran; a=x; while :; do a="$a$a"; done`
	id := docker(t, "run", "-d", "--label", "serverdock.instance="+r.inst, "--memory", "16m", "--memory-swap", "16m", "--restart", "no",
		"busybox:1", "sh", "-c", script)
	var first ContainerInfo
	for i := 0; i < 100; i++ {
		ci, err := c.ContainerInspect(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if !ci.State.Running && ci.State.Status == "exited" {
			first = ci
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if first.ID == "" {
		t.Fatal("the container never exited")
	}
	if !first.State.OOMKilled {
		t.Skipf("the container exited (code %d) without OOMKilled: this host does not enforce the memory limit", first.State.ExitCode)
	}
	t.Logf("after the kill: OOMKilled=%v exit=%d", first.State.OOMKilled, first.State.ExitCode)
	if err := c.ContainerRestart(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	after, err := c.ContainerInspect(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("RECORDED: after ContainerRestart: running=%v OOMKilled=%v exit=%d", after.State.Running, after.State.OOMKilled, after.State.ExitCode)
	if !after.State.Running {
		t.Fatalf("the restarted container is not running: %+v", after.State)
	}
	if after.State.OOMKilled {
		t.Errorf("Docker did NOT clear OOMKilled on restart: plan 0005 (OOM from the event only, not from inspect) must be revised")
	}
}

// Record: whether a container on an internal network reaches the host through
// the network's gateway address.
func TestIntegrationRecordInternalGatewayAndHost(t *testing.T) {
	r := newRigWith(t, busyboxRef(t))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	proj, info := r.projectNet(t, ctx, "5")
	t.Logf("project network %s: subnet %s gateway %q", proj.Name, info.Subnet, info.Gateway)
	// A host listener on every address, so the answer depends on the network and not on the bind.
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			cn, err := ln.Accept()
			if err != nil {
				return
			}
			cn.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	gw := info.Gateway
	if gw == "" {
		gw = netip.MustParsePrefix(info.Subnet).Addr().Next().String()
		t.Logf("the daemon reports no gateway; trying the subnet's .1 (%s)", gw)
	}
	run := func(args ...string) (string, error) {
		return dockerTry(append([]string{"run", "--rm", "--network", proj.Name, "--label", "serverdock.instance=" + r.inst, "busybox:1"}, args...)...)
	}
	out, err := run("sh", "-c", fmt.Sprintf("nc -w 3 %s %d </dev/null; echo rc=$?", gw, port))
	t.Logf("RECORDED: nc to host gateway %s:%s from the internal network: err=%v out=%q", gw, strconv.Itoa(port), err, out)
	reached := strings.Contains(out, "rc=0")
	// And an outside address: an internal network has no route.
	out2, _ := run("sh", "-c", "nc -w 3 1.1.1.1 80 </dev/null; echo rc=$?")
	t.Logf("RECORDED: nc to 1.1.1.1:80 from the internal network: %q", out2)
	if strings.Contains(out2, "rc=0") {
		t.Errorf("an internal network reached an outside address")
	}
	// The plan's isolation claim rests on this answer, so it is asserted as observed:
	// a Docker version that changes it fails here.
	t.Logf("RECORDED: internal-network container reaches the host via the gateway: %v", reached)
	if !reached {
		t.Errorf("an internal-network container no longer reaches the host through the gateway: ADR 0012 addendum A and plan 0005 must be revised")
	}
	// Control: the outside is unreachable because there is no default route, and a
	// non-internal network does have one.
	routes, _ := run("ip", "route")
	t.Logf("RECORDED: routes on the internal network: %q", routes)
	if strings.Contains(routes, "default") || routes == "" {
		t.Errorf("routes on the internal network: %q (want a route for the subnet and no default)", routes)
	}
	ext, err := dockerTry("run", "--rm", "--network", "bridge", "--label", "serverdock.instance="+r.inst, "busybox:1", "ip", "route")
	if err != nil || !strings.Contains(ext, "default") {
		t.Errorf("control: routes on a non-internal network: %q %v", ext, err)
	}
}

// Record: whether a stopped container keeps its endpoints (and so its address
// and alias) on both networks, and has them again when started.
func TestIntegrationRecordStoppedContainerKeepsItsEndpoints(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	c := r.c
	if err := c.ImagePull(ctx, r.img, nil); err != nil {
		t.Fatal(err)
	}
	img, err := c.ImageInspect(ctx, r.img)
	if err != nil {
		t.Fatal(err)
	}
	proj, _ := r.projectNet(t, ctx, "6")
	cid, err := c.ContainerCreate(ctx, "sd-it-ep-"+r.inst[:6], r.twoNetSpec(img.ID, r.hostIP(2), proj, "svc", "8"), okVerify)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.ContainerStart(ctx, cid); err != nil {
		t.Fatal(err)
	}
	if err := c.Stop(ctx, cid, 1); err != nil {
		t.Fatal(err)
	}
	stopped, err := c.ContainerInspect(ctx, cid)
	if err != nil {
		t.Fatal(err)
	}
	_, hasApp := stopped.Networks[r.net]
	_, hasProj := stopped.Networks[proj.Name]
	aliases := docker(t, "inspect", "-f", "{{range (index .NetworkSettings.Networks \""+proj.Name+"\").Aliases}}{{.}} {{end}}", cid)
	t.Logf("RECORDED: stopped container: app endpoint kept=%v (configured %q), project endpoint kept=%v, project aliases %q",
		hasApp, stopped.Networks[r.net].ConfiguredIPv4, hasProj, aliases)
	if !hasApp || !hasProj || !strings.Contains(aliases, "svc") {
		t.Errorf("a stopped container did not keep both endpoints: %+v aliases %q", stopped.Networks, aliases)
	}
	// Started again: the same address and the alias resolve for a peer.
	if err := c.ContainerStart(ctx, cid); err != nil {
		t.Fatal(err)
	}
	again, err := c.ContainerInspect(ctx, cid)
	if err != nil || again.Networks[r.net].IPAddress != r.hostIP(2) || again.Networks[proj.Name].IPAddress == "" {
		t.Fatalf("%+v %v", again, err)
	}
	if out := docker(t, "run", "--rm", "--dns-search", ".", "--network", proj.Name, "--label", "serverdock.instance="+r.inst, "busybox:1", "nslookup", "svc"); !strings.Contains(out, again.Networks[proj.Name].IPAddress) {
		t.Errorf("the alias does not resolve after a restart:\n%s", out)
	}
}

// Record: the serveraddress for Docker Hub. The daemon's own name for it is
// IndexServerAddress; it is what `docker login` stores and what a client puts in
// X-Registry-Auth for Hub. Not verified against Hub with real credentials.
func TestIntegrationRecordDockerHubServerAddress(t *testing.T) {
	out, err := dockerTry("info", "-f", "{{.IndexServerAddress}}")
	if err != nil {
		t.Skipf("docker info: %s", out)
	}
	t.Logf("RECORDED: the daemon's IndexServerAddress (Docker Hub serveraddress) is %q (not tested with Hub credentials)", out)
	if out != "https://index.docker.io/v1/" {
		t.Errorf("IndexServerAddress is %q, not the https://index.docker.io/v1/ the plan records", out)
	}
}

// Record: what a search domain in the host's resolv.conf does to a bare name on
// an internal network. Docker's embedded DNS has no upstream there, so a name the
// resolver qualifies with a search domain gets SERVFAIL, and busybox nslookup stops.
// The outcome depends on the host, so this logs and asserts only the control
// (--dns-search . resolves), which the other tests rely on. This feeds the step 9
// decision on how a service reaches its peers by bare name.
func TestIntegrationRecordInternalNetworkDNSSearchDomain(t *testing.T) {
	r := newRigWith(t, busyboxRef(t))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	proj, _ := r.projectNet(t, ctx, "7")
	peer := docker(t, "run", "-d", "--network", proj.Name, "--network-alias", "peer", "--label", "serverdock.instance="+r.inst, "busybox:1", "sleep", "300")
	peerIP := docker(t, "inspect", "-f", "{{(index .NetworkSettings.Networks \""+proj.Name+"\").IPAddress}}", peer)
	look := func(extra ...string) (string, bool) {
		args := append([]string{"run", "--rm", "--network", proj.Name, "--label", "serverdock.instance=" + r.inst}, extra...)
		out, _ := dockerTry(append(args, "busybox:1", "nslookup", "peer")...)
		return strings.ReplaceAll(out, "\n", " | "), strings.Contains(out, peerIP)
	}
	conf, _ := dockerTry("run", "--rm", "--network", proj.Name, "--label", "serverdock.instance="+r.inst, "busybox:1", "cat", "/etc/resolv.conf")
	t.Logf("RECORDED: resolv.conf inside the container (daemon default DNS config): %q", strings.ReplaceAll(conf, "\n", " | "))
	out, ok := look()
	t.Logf("RECORDED: bare name, daemon default DNS config: resolves=%v out=%q", ok, out)
	out, ok = look("--dns-search", "example.invalid")
	t.Logf("RECORDED: bare name, search domain example.invalid: resolves=%v out=%q", ok, out)
	out, ok = look("--dns-search", "example.invalid", "--dns-option", "ndots:0")
	t.Logf("RECORDED: bare name, search domain example.invalid and ndots:0: resolves=%v out=%q", ok, out)
	if out, ok = look("--dns-search", "."); !ok {
		t.Errorf("control: with --dns-search . the bare name does not resolve: %q", out)
	}
	t.Logf("RECORDED: bare name, --dns-search . : resolves=%v", ok)
}

// Record: projects are isolated from each other. Project A's container cannot
// reach project B's container at its app-network address or its project-network
// address; a container on B's network can (the positive control).
func TestIntegrationRecordCrossProjectIsolation(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	c := r.c
	if err := c.ImagePull(ctx, r.img, nil); err != nil {
		t.Fatal(err)
	}
	img, err := c.ImageInspect(ctx, r.img)
	if err != nil {
		t.Fatal(err)
	}
	projA, _ := r.projectNet(t, ctx, "1")
	projB, _ := r.projectNet(t, ctx, "2")
	mk := func(name, ip string, p ProjectNetworkSpec, alias, svc string) (string, ContainerInfo) {
		cid, err := c.ContainerCreate(ctx, name+"-"+r.inst[:6], r.twoNetSpec(img.ID, ip, p, alias, svc), okVerify)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.ContainerStart(ctx, cid); err != nil {
			t.Fatal(err)
		}
		ci, err := c.ContainerInspect(ctx, cid)
		if err != nil {
			t.Fatal(err)
		}
		return cid, ci
	}
	aID, _ := mk("sd-it-a", r.hostIP(2), projA, "a", "1")
	_, bInfo := mk("sd-it-b", r.hostIP(3), projB, "b", "2")
	bApp, bProj := bInfo.Networks[r.net].IPAddress, bInfo.Networks[projB.Name].IPAddress
	if bApp == "" || bProj == "" {
		t.Fatalf("%+v", bInfo.Networks)
	}
	get := func(from func(url string) (string, error), addr string) bool {
		out, err := from("http://" + addr + ":8080/")
		return err == nil && strings.TrimSpace(out) == "ok"
	}
	fromA := func(url string) (string, error) { return dockerTry("exec", aID, "wget", "-qO-", "-T", "3", url) }
	fromB := func(url string) (string, error) {
		return dockerTry("run", "--rm", "--network", projB.Name, "--label", "serverdock.instance="+r.inst, "busybox:1", "wget", "-qO-", "-T", "3", url)
	}
	control := get(fromB, bProj)
	viaApp := get(fromA, bApp)
	viaProj := get(fromA, bProj)
	t.Logf("RECORDED: control (a peer on project B's network reaches B at %s): %v", bProj, control)
	t.Logf("RECORDED: project A's container reaches B at its app-network address %s: %v", bApp, viaApp)
	t.Logf("RECORDED: project A's container reaches B at its project-network address %s: %v", bProj, viaProj)
	if !control {
		t.Fatal("the positive control failed: B does not answer on its own network")
	}
	if viaApp || viaProj {
		t.Errorf("cross-project traffic got through (app address %v, project address %v)", viaApp, viaProj)
	}
}

// Record: what happens to a stopped container when its network is removed and
// created again under the same name, and the container is then started. (The
// removal is never forced; it succeeds when only stopped containers reference
// the network.) Logged, not asserted: step 9 decides what to do from it.
func TestIntegrationRecordStartAfterTheNetworkWasRecreated(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	c := r.c
	if err := c.ImagePull(ctx, r.img, nil); err != nil {
		t.Fatal(err)
	}
	img, err := c.ImageInspect(ctx, r.img)
	if err != nil {
		t.Fatal(err)
	}
	proj, first := r.projectNet(t, ctx, "8")
	cid, err := c.ContainerCreate(ctx, "sd-it-re-"+r.inst[:6], r.twoNetSpec(img.ID, r.hostIP(2), proj, "svc", "9"), okVerify)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.ContainerStart(ctx, cid); err != nil {
		t.Fatal(err)
	}
	if err := c.Stop(ctx, cid, 1); err != nil {
		t.Fatal(err)
	}
	rmErr := rmNet(ctx, c, proj.Name)
	t.Logf("RECORDED: removing the network while only a stopped container references it: err=%v", rmErr)
	if rmErr != nil {
		return
	}
	second, err := c.ProjectNetworkEnsure(ctx, proj)
	if err != nil {
		t.Fatalf("recreate: %v", err)
	}
	t.Logf("RECORDED: recreated under the same name: old id %.12s, new id %.12s", first.ID, second.ID)
	startErr := c.ContainerStart(ctx, cid)
	t.Logf("RECORDED: starting the container after the network was recreated: err=%v", startErr)
	if startErr == nil {
		ci, err := c.ContainerInspect(ctx, cid)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("RECORDED: after that start: running=%v project endpoint address %q", ci.State.Running, ci.Networks[proj.Name].IPAddress)
	}
}

// A network ServerDock creates asks for the nat gateway mode itself (API 1.48 and
// later), and the daemon reports it back, so a daemon-wide default-network-opts
// cannot give a fresh network another mode.
func TestIntegrationNewNetworksCarryTheNatMode(t *testing.T) {
	r := newRigWith(t, "busybox:1")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	proj, info := r.projectNet(t, ctx, "4")
	if v := r.c.NegotiatedAPI(); apiLess(v, "1.48") {
		t.Skipf("API %s predates the gateway mode option", v)
	}
	for _, name := range []string{r.net, proj.Name} {
		got := docker(t, "network", "inspect", "-f", `{{index .Options "com.docker.network.bridge.gateway_mode_ipv4"}}|{{index .Options "com.docker.network.bridge.gateway_mode_ipv6"}}`, name)
		if got != "nat|nat" {
			t.Errorf("%s: modes %q", name, got)
		}
	}
	if info.GatewayModeIPv4 != "nat" {
		t.Errorf("%+v", info)
	}
}

// A network option ServerDock does not set refuses the app network and a project
// network, and an MTU is accepted on both. It also pins that a real engine
// reports a network option in Options (the field a daemon-wide
// default-network-opts entry is expected to appear in; that entry itself needs a
// daemon restart and is not exercised here). The removal of a network created by
// the same call is covered by the fake-daemon test.
func TestIntegrationNetworkOptionsDefaultDenyAndMTU(t *testing.T) {
	r := newRigWith(t, "busybox:1")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	gw, rng, err := networkAddrs(r.subnet)
	if err != nil {
		t.Fatal(err)
	}
	// App network with an MTU: accepted. Docker reports it in Options.
	docker(t, "network", "create", "--subnet", r.subnet, "--gateway", gw.String(), "--ip-range", rng.String(),
		"-o", "com.docker.network.bridge.enable_icc=false", "-o", "com.docker.network.driver.mtu=1400",
		"--label", "serverdock.instance="+r.inst, r.net)
	if got := docker(t, "network", "inspect", "-f", `{{index .Options "com.docker.network.driver.mtu"}}`, r.net); got != "1400" {
		t.Fatalf("Docker does not report the MTU in Options: %q", got)
	}
	if _, err := r.c.NetworkEnsure(ctx, r.spec); err != nil {
		t.Fatalf("app network with an MTU: %v", err)
	}
	// Project network with an MTU: accepted; with another option: refused.
	psub := pickSubnet25(t)
	pn := r.net + "-p8"
	pl := map[string]string{"serverdock.instance": r.inst}
	docker(t, "network", "create", "--internal", "--subnet", psub, "-o", "com.docker.network.driver.mtu=1450", "--label", "serverdock.instance="+r.inst, pn)
	if _, err := r.c.ProjectNetworkEnsure(ctx, ProjectNetworkSpec{Name: pn, Subnet: psub, Labels: pl}); err != nil {
		t.Fatalf("project network with an MTU: %v", err)
	}
	psub2 := pickSubnet25(t)
	pn2 := r.net + "-p7"
	docker(t, "network", "create", "--internal", "--subnet", psub2, "-o", "com.docker.network.bridge.trusted_host_interfaces=lo", "--label", "serverdock.instance="+r.inst, pn2)
	_, err = r.c.ProjectNetworkEnsure(ctx, ProjectNetworkSpec{Name: pn2, Subnet: psub2, Labels: pl})
	if !errors.Is(err, ErrNetworkSettings) || !strings.HasSuffix(err.Error(), OptionsDocs) {
		t.Fatalf("project network with trusted_host_interfaces: %v", err)
	}
	// The app network of another rig with the same option.
	docker(t, "network", "rm", r.net)
	docker(t, "network", "create", "--subnet", r.subnet, "--gateway", gw.String(), "--ip-range", rng.String(),
		"-o", "com.docker.network.bridge.enable_icc=false", "-o", "com.docker.network.bridge.trusted_host_interfaces=lo",
		"--label", "serverdock.instance="+r.inst, r.net)
	if _, err := r.c.NetworkEnsure(ctx, r.spec); !errors.Is(err, ErrNetworkSettings) || !strings.HasSuffix(err.Error(), OptionsDocs) {
		t.Fatalf("app network with trusted_host_interfaces: %v", err)
	}
	docker(t, "network", "rm", pn, pn2)
}
