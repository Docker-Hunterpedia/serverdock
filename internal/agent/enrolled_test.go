package agent

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
)

// TestEnrolledAllowlistPinned pins the exact EnrolledOK set (plan 0031 D2). Adding an op
// here needs a security review; plans 0032 and 0033 add theirs the same way. This is the
// D2 table, nothing more.
func TestEnrolledAllowlistPinned(t *testing.T) {
	want := map[string]bool{}
	for _, n := range []string{OpServerInfo, OpImagePull, OpImageInspect, OpNetworkEnsure, OpNetworkInspect, OpProjectNetworkEnsure, OpNetworkRemove,
		OpContainerCreate, OpContainerStart, OpContainerStop, OpContainerRestart, OpContainerRemove, OpContainerInspect, OpContainerList,
		OpHealthCheck, OpVolumeEnsure, OpVolumeRemove, OpProxyApply, OpCertStatus, OpAgentUpgrade, OpIdentityCSR, OpIdentityInstall,
		OpTaskStart, OpTaskWait, OpTaskEnd, OpTaskList, OpFilesPut, OpTaskCreate, OpTaskBegin,
		OpDNS01Next, OpTunnelApply, OpTunnelStatus,
		OpGuardPut, OpGuardRead, OpGuardUnban, OpRequestsRead, OpRequestsPrune, OpNetdataPut,
		// Plan 0042 B7: volume copies and restores of apps on enrolled servers. Both move tar
		// data and nothing else; the keys and the targets stay on the control plane, and the
		// agent refuses any volume that is not ServerDock's own.
		OpVolumeOut, OpVolumeIn,
		// Plan 0045: a build on a builder server and an image sent to the server that runs it.
		// The design of the last two goes to security before track 45-C serves them.
		OpBuildRun, OpImageIn, OpBuiltImagesRemove,
		// Plan 0046 C: the Docker page and the clean-up of an enrolled server. The agent limits
		// them by --docker-page, which only root on that server sets; until it does that, it
		// serves none of them.
		OpImageRemove, OpDiskUsage, OpDockerInventory, OpDockerVolumeSizes, OpDockerPrunePreview, OpDockerRemove,
		// Plan 0046 D: a key made on the server and the chain signed for it; no key moves.
		OpSiteCertRequest, OpSiteCertInstall,
		// Plan 0062 D5: the root helper of a connected server. The names that pass are a
		// fixed list, root there chooses a level, and the panel's answers are decoded.
		OpHostJob, OpHostRead, OpHostRecord} {
		want[n] = true
	}
	got := map[string]bool{}
	for _, s := range Specs() {
		if s.EnrolledOK {
			got[s.Name] = true
			if s.RemoteOK {
				t.Errorf("%s is both RemoteOK and EnrolledOK", s.Name)
			}
			if s.Timeout <= 0 {
				t.Errorf("%s has no timeout", s.Name)
			}
		}
	}
	if len(got) != len(want) {
		t.Fatalf("EnrolledOK ops = %v, want %v", got, want)
	}
	for n := range want {
		if !got[n] {
			t.Fatalf("EnrolledOK ops = %v, want %v", got, want)
		}
	}
	if s, _ := SpecFor(OpServerInfo); s.MaxResult != 4<<10 || s.Timeout != 10*time.Second {
		t.Errorf("server_info spec: %+v", s)
	}
	for op, want := range map[string]OpSpec{OpHostJob: {MaxResult: 4 << 10, Timeout: 30 * time.Second},
		OpHostRead: {MaxResult: 1536 << 10, Timeout: time.Minute}, OpHostRecord: {MaxResult: 384 << 10, Timeout: 30 * time.Second}} {
		if s, _ := SpecFor(op); s.MaxResult != want.MaxResult || s.Timeout != want.Timeout || !s.EnrolledOK || s.RemoteOK {
			t.Errorf("%s spec: %+v", op, s)
		}
	}
	// Plan 0032 D5: agent_upgrade, a 1 KiB result and ten minutes.
	if s, _ := SpecFor(OpAgentUpgrade); s.MaxResult != 1<<10 || s.Timeout != 10*time.Minute || !s.EnrolledOK || s.RemoteOK {
		t.Errorf("agent_upgrade spec: %+v", s)
	}
	// Plan 0033 D2: identity_csr returns at most 2 KiB, identity_install a tiny {ok}; both are 10 s.
	if s, _ := SpecFor(OpIdentityCSR); s.MaxResult != 2<<10 || s.Timeout != 10*time.Second || !s.EnrolledOK || s.RemoteOK {
		t.Errorf("identity_csr spec: %+v", s)
	}
	if s, _ := SpecFor(OpIdentityInstall); s.MaxResult <= 0 || s.MaxResult > 1<<10 || s.Timeout != 10*time.Second || !s.EnrolledOK || s.RemoteOK {
		t.Errorf("identity_install spec: %+v", s)
	}
	// Plan 0041: small answers; dns01_next stays open for ten minutes.
	if s, _ := SpecFor(OpDNS01Next); s.MaxResult != 1<<10 || s.Timeout != MaxDNS01Wait+90*time.Second || !s.EnrolledOK || s.RemoteOK {
		t.Errorf("dns01_next spec: %+v", s)
	}
	for _, op := range []string{OpTunnelApply, OpTunnelStatus} {
		if s, _ := SpecFor(op); s.MaxResult != 1<<10 || s.Timeout > 10*time.Minute || !s.EnrolledOK || s.RemoteOK {
			t.Errorf("%s spec: %+v", op, s)
		}
	}
	// Plan 0040: the guard's ops, each with its own answer bound.
	for op, max := range map[string]int{OpGuardPut: 1 << 10, OpGuardRead: 256 << 10, OpGuardUnban: 1 << 10,
		OpRequestsRead: 256 << 10, OpRequestsPrune: 1 << 10, OpNetdataPut: 1 << 10} {
		if s, _ := SpecFor(op); s.MaxResult != max || s.Timeout != 45*time.Second || !s.EnrolledOK || s.RemoteOK {
			t.Errorf("%s spec: %+v", op, s)
		}
	}
	// D2's timeouts: network_ensure is 135 s (it was 45 s), and stays within the pull's 30 minutes.
	for op, d := range map[string]time.Duration{OpNetworkEnsure: 135 * time.Second, OpProjectNetworkEnsure: 135 * time.Second, OpNetworkRemove: 135 * time.Second,
		OpContainerCreate: 135 * time.Second, OpVolumeEnsure: 135 * time.Second, OpImagePull: 30 * time.Minute, OpContainerStop: 390 * time.Second,
		OpContainerRestart: 390 * time.Second, OpVolumeRemove: 6 * time.Minute, OpProxyApply: 20 * time.Second, OpCertStatus: 10 * time.Second} {
		if s, _ := SpecFor(op); s.Timeout != d {
			t.Errorf("%s timeout %v, want %v", op, s.Timeout, d)
		}
	}
	// None of the local-only ops became enrolled.
	for _, n := range []string{OpEvents, OpContainerPorts, OpTLSCertPut, OpTLSCertDrop, OpTLSCertList, OpBackupRun, OpBackupVerify, OpBackupRestore,
		OpImageDistribution,
		OpSitePut, OpSiteRemove, OpSiteList, OpPortsApply, OpPortsRead, OpDBCaRead} {
		if s, ok := SpecFor(n); !ok || s.EnrolledOK || s.RemoteOK {
			t.Errorf("%s must stay local-only: %+v", n, s)
		}
	}
}

// TestEnrolledOpNotInRemoteModeTable: the agent process serves an EnrolledOK op only in
// ModeEnrolled and ModeLocal, never in ModeRemote, and ModeEnrolled never serves a
// local-only op (two-sided scope).
func TestEnrolledOpNotInRemoteModeTable(t *testing.T) {
	h := func(context.Context, json.RawMessage, *Out) (any, error) { return map[string]int{"n": 1}, nil }
	specs := []OpSpec{
		{Name: OpLogs, RemoteOK: true},
		{Name: OpHello, RemoteOK: true, MaxResult: MaxHelloResult, Timeout: time.Second},
		{Name: "test_enrolled", EnrolledOK: true, Timeout: time.Second},
		{Name: "test_local", Timeout: time.Second},
	}
	impls := map[string]Handler{OpHello: Config{}.hello, "test_enrolled": h, "test_local": h}
	for _, c := range []struct {
		mode             Mode
		enrolled, localO bool
	}{{ModeRemote, false, false}, {ModeEnrolled, true, false}, {ModeLocal, true, true}} {
		cfg := Config{Mode: c.mode, specs: specs, impls: impls}
		tbl := cfg.handlerTable()
		if _, ok := tbl["test_enrolled"]; ok != c.enrolled {
			t.Errorf("mode %d: EnrolledOK op served=%v want %v", c.mode, ok, c.enrolled)
		}
		if _, ok := tbl["test_local"]; ok != c.localO {
			t.Errorf("mode %d: local-only op served=%v want %v", c.mode, ok, c.localO)
		}
		if _, ok := tbl[OpHello]; !ok {
			t.Errorf("mode %d: hello missing", c.mode)
		}
		// The agent process refuses it the way it refuses an unknown op.
		ys := pipeAgent(t, cfg)
		got := roundTrip(t, ys, []byte(`{"v":1,"op":"test_enrolled"}`+"\n"))
		if served := strings.Contains(got, `"ok":true`); served != c.enrolled {
			t.Errorf("mode %d: served=%v reply %q", c.mode, served, got)
		}
	}
	// The zero value of Mode is remote: forgetting it fails safe.
	if (Config{}).Mode != ModeRemote {
		t.Error("the zero Mode is not ModeRemote")
	}
}

// TestRunOnceModeFollowsIdentity: a dial-out agent with a certificate serves in
// ModeEnrolled, without one in ModeRemote, which never serves EnrolledOK ops.
func TestRunOnceModeFollowsIdentity(t *testing.T) {
	if m := modeFor(&ClientConfig{}); m != ModeRemote {
		t.Errorf("no certificate: mode %d", m)
	}
	if m := modeFor(&ClientConfig{Cert: &tls.Certificate{}}); m != ModeEnrolled {
		t.Errorf("certificate: mode %d", m)
	}
	// Ops passed to an agent with no certificate change nothing: its table has no EnrolledOK op.
	ran := atomic.Int32{}
	cfg := Config{Mode: modeFor(&ClientConfig{}), Ops: map[string]Handler{OpServerInfo: func(context.Context, json.RawMessage, *Out) (any, error) {
		ran.Add(1)
		return map[string]int{}, nil
	}}}
	got := roundTrip(t, pipeAgent(t, cfg), []byte(`{"v":1,"op":"server_info"}`+"\n"))
	if strings.Contains(got, `"ok":true`) || ran.Load() != 0 {
		t.Errorf("an agent with no certificate served server_info: %q", got)
	}
}

func TestInstanceIDCreatedOnceAndKept(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	id, err := LoadOrCreateInstance(data, os.Geteuid())
	if err != nil || !ValidInstanceID(id) {
		t.Fatalf("create: %q %v", id, err)
	}
	st, err := os.Stat(filepath.Join(data, InstanceFile))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("file: %v %v", st, err)
	}
	for range 3 {
		if again, err := LoadOrCreateInstance(data, os.Geteuid()); err != nil || again != id {
			t.Fatalf("second read: %q %v", again, err)
		}
	}
	other, _ := LoadOrCreateInstance(filepath.Join(t.TempDir(), "d2"), os.Geteuid())
	if other == id {
		t.Fatal("two data directories share an id")
	}
}

func TestInstanceIDRefusesSymlinkLooseAndBadContent(t *testing.T) {
	euid := os.Geteuid()
	// A planted symlink is never followed (O_NOFOLLOW) and never replaced.
	data := t.TempDir()
	target := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(target, []byte("0123456789abcdef0123456789abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(data, InstanceFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateInstance(data, euid); err == nil {
		t.Error("a symlinked instance file was followed")
	}
	if b, _ := os.ReadFile(target); string(b) != "0123456789abcdef0123456789abcdef\n" {
		t.Error("the symlink target was changed")
	}
	// A file others can read, or with a bad id, is refused, not repaired.
	for name, c := range map[string]struct {
		body string
		mode os.FileMode
	}{"loose": {"0123456789abcdef0123456789abcdef\n", 0o644}, "short": {"abc\n", 0o600}, "upper": {strings.Repeat("A", 32) + "\n", 0o600}, "extra": {strings.Repeat("a", 32) + "\nx\n", 0o600}} {
		d := t.TempDir()
		p := filepath.Join(d, InstanceFile)
		if err := os.WriteFile(p, []byte(c.body), c.mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, c.mode); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadOrCreateInstance(d, euid); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A symlinked data directory is refused.
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateInstance(link, euid); err == nil {
		t.Error("a symlinked data directory was accepted")
	}
}

func validInfo() ServerInfoResult {
	r := ServerInfoResult{Instance: strings.Repeat("a", 32), Agent: "1.0.0", Caps: []string{CapDeploy}, OS: "linux", Arch: "amd64", MemBytes: 1 << 30, CPUs: 2, DockerRootFreeBytes: 5 << 30, NowMS: 1_700_000_000_000}
	r.Docker.Engine, r.Docker.API = "27.0.1", "1.46"
	return r
}

func TestServerInfoBoundedAndStrict(t *testing.T) {
	enc := func(r ServerInfoResult) json.RawMessage { b, _ := json.Marshal(r); return b }
	if _, err := DecodeServerInfo(enc(validInfo())); err != nil {
		t.Fatalf("valid: %v", err)
	}
	if s, _ := SpecFor(OpServerInfo); len(enc(validInfo())) > s.MaxResult {
		t.Error("a normal result is over the cap")
	}
	bad := map[string]func(*ServerInfoResult){
		"instance short":    func(r *ServerInfoResult) { r.Instance = "abc" },
		"instance upper":    func(r *ServerInfoResult) { r.Instance = strings.Repeat("A", 32) },
		"too many caps":     func(r *ServerInfoResult) { r.Caps = make([]string, 17) },
		"long cap":          func(r *ServerInfoResult) { r.Caps = []string{"deploy/" + strings.Repeat("1", 40)} },
		"odd cap":           func(r *ServerInfoResult) { r.Caps = []string{"Deploy/1"} },
		"duplicate cap":     func(r *ServerInfoResult) { r.Caps = []string{CapDeploy, CapDeploy} },
		"negative mem":      func(r *ServerInfoResult) { r.MemBytes = -1 },
		"huge cpus":         func(r *ServerInfoResult) { r.CPUs = 1 << 20 },
		"free below -1":     func(r *ServerInfoResult) { r.DockerRootFreeBytes = -2 },
		"negative now":      func(r *ServerInfoResult) { r.NowMS = -5 },
		"subnet not v4":     func(r *ServerInfoResult) { r.AppSubnet = "fd00::/64" },
		"subnet unmasked":   func(r *ServerInfoResult) { r.AppSubnet = "10.0.0.5/24" },
		"proxy cap no flag": func(r *ServerInfoResult) { r.Caps = []string{CapDeploy, CapProxy} },
	}
	for name, mut := range bad {
		r := validInfo()
		mut(&r)
		if _, err := DecodeServerInfo(enc(r)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	good := validInfo()
	good.Caps = []string{CapDeploy, CapProxy}
	good.Proxy.On = true
	good.AppSubnet = "172.30.0.0/24"
	if _, err := DecodeServerInfo(enc(good)); err != nil {
		t.Errorf("edge info: %v", err)
	}
	// Unknown fields, duplicates, trailing bytes, non-objects and oversize are refused.
	base := string(enc(validInfo()))
	for name, raw := range map[string]string{
		"unknown field": strings.Replace(base, `"os"`, `"extra":1,"os"`, 1),
		"duplicate key": strings.Replace(base, `"os":"linux"`, `"os":"linux","os":"x"`, 1),
		"case variant":  strings.Replace(base, `"os":"linux"`, `"OS":"linux"`, 1),
		"trailing":      base + " ",
		"array":         "[]",
		"oversize":      `{"agent":"` + strings.Repeat("x", MaxServerInfoResult) + `"}`,
	} {
		if _, err := DecodeServerInfo(json.RawMessage(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Text is cleaned and cut, never trusted.
	r := validInfo()
	r.Agent = "1.0\x1b[31m" + strings.Repeat("y", 200)
	r.Docker.Engine = "27‮.0"
	r.ProxyState.Reason = "line\nbreak"
	got, err := DecodeServerInfo(enc(r))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Agent) > MaxAgentVersion || strings.ContainsAny(got.Agent, "\x1b") || strings.Contains(got.Docker.Engine, "‮") || strings.Contains(got.ProxyState.Reason, "\n") {
		t.Errorf("not cleaned: %+v", got)
	}
}

// TestAgentDrainsOldSessionBeforeRedial: Serve returns only after every handler of the
// session has finished, so RunClient never redials while an old op still runs (plan 0031 D7).
func TestAgentDrainsOldSessionBeforeRedial(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	h := func(ctx context.Context, _ json.RawMessage, _ *Out) (any, error) {
		close(started)
		<-release // ignores ctx on purpose: the worst case
		return map[string]int{"n": 1}, nil
	}
	cfg := Config{
		specs: []OpSpec{{Name: OpLogs, RemoteOK: true}, {Name: "test_slow", RemoteOK: true, Timeout: time.Minute}},
		impls: map[string]Handler{"test_slow": h},
	}
	a, b := net.Pipe()
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = Serve(context.Background(), b, cfg, 0, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	hubSide, err := yamux.Client(a, YamuxConfig(0))
	if err != nil {
		t.Fatal(err)
	}
	st, err := hubSide.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Write([]byte(`{"v":1,"op":"test_slow"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	<-started
	hubSide.Close() // the session ends while the op still runs
	select {
	case <-served:
		t.Fatal("Serve returned while a handler was still running")
	case <-time.After(150 * time.Millisecond):
	}
	close(release)
	select {
	case <-served:
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after the handler finished")
	}
}

// TestEnrolledAgentRefusesLocalOnlyFrames (plan 0036 D8, Q8): an agent in ModeEnrolled, given a
// handler for every op in the table, still refuses a frame for a local-only op as unknown and never
// calls its handler. container_list is the positive control.
func TestEnrolledAgentRefusesLocalOnlyFrames(t *testing.T) {
	counts := map[string]*atomic.Int32{}
	ops := map[string]Handler{}
	for _, s := range Specs() {
		c := &atomic.Int32{}
		counts[s.Name] = c
		ops[s.Name] = func(context.Context, json.RawMessage, *Out) (any, error) {
			c.Add(1)
			return map[string]int{"n": 1}, nil
		}
	}
	ys := pipeAgent(t, Config{Mode: ModeEnrolled, Ops: ops})
	for _, op := range []string{OpBackupRun, OpBackupVerify, OpBackupRestore, OpContainerPorts, OpEvents, OpImageDistribution} {
		got := roundTrip(t, ys, []byte(`{"v":1,"op":"`+op+`"}`+"\n"))
		if strings.Contains(got, `"ok":true`) || !strings.Contains(got, "unknown") {
			t.Errorf("%s: want an unknown-op refusal, got %q", op, got)
		}
		if n := counts[op].Load(); n != 0 {
			t.Errorf("%s: the handler ran %d times", op, n)
		}
	}
	// The slim agent registers no handler for these ops (agentops.Deps.PanelOps): the answer is
	// the same, byte for byte, with a handler or without one.
	bare := map[string]Handler{}
	for _, s := range Specs() {
		if s.RemoteOK || s.EnrolledOK {
			bare[s.Name] = ops[s.Name]
		}
	}
	without := pipeAgent(t, Config{Mode: ModeEnrolled, Ops: bare})
	for _, s := range Specs() {
		if s.RemoteOK || s.EnrolledOK || s.Name == OpLogs {
			continue
		}
		line := []byte(`{"v":1,"op":"` + s.Name + `"}` + "\n")
		if a, b := roundTrip(t, ys, line), roundTrip(t, without, line); a != b || !strings.Contains(b, "unknown") {
			t.Errorf("%s: %q with a handler, %q without", s.Name, a, b)
		}
	}
	got := roundTrip(t, ys, []byte(`{"v":1,"op":"container_list"}`+"\n"))
	if !strings.Contains(got, `"ok":true`) || counts[OpContainerList].Load() != 1 {
		t.Errorf("container_list was not served: %q (count %d)", got, counts[OpContainerList].Load())
	}
}

// Every capability of plans 0039 to 0046 fits the hub's strict decoder at once.
func TestServerInfoTakesEveryCapability(t *testing.T) {
	caps := []string{CapDeploy, CapProxy, CapTasks, CapFiles, CapRules, CapUpgrade, CapEnvironments, CapDNS01, CapTunnel,
		CapGuard, CapVolumeStream, CapInstances, CapNoRaw, CapIPv6, CapRun, CapIdentity, CapBuild, CapImage, CapDockerID, "server_ops/1", "site_certs/1", "logs/1"}
	r := ServerInfoResult{Instance: "0123456789abcdef0123456789abcdef", Caps: caps, DockerID: "abc"}
	r.Proxy.On = true
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeServerInfo(raw)
	if err != nil || len(got.Caps) != len(caps) || got.DockerID != "abc" {
		t.Fatalf("%v %v (%d bytes)", got.Caps, err, len(raw))
	}
}
