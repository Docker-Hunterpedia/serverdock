package agentops

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

func nilDial(bool) stream.DialFunc { return nil }

// remoteRig is an agent as `serverdock agent` builds it for an enrolled server: ModeEnrolled
// and Deps.Remote. (The hub session is the in-process one: only the agent side is under test.)
func remoteRig(t *testing.T, mods ...func(*Deps)) *rig {
	t.Helper()
	return newRigMode(t, agent.ModeEnrolled, append([]func(*Deps){func(d *Deps) { d.Remote = true; d.pulledSeed = []string{goodCreate().ImageID} }}, mods...)...)
}

func opCode(err error) string {
	var oe *agent.OpError
	if errors.As(err, &oe) {
		return oe.Code
	}
	return ""
}

func TestRemoteCreateRefusesBindsPortsForeignNetworks(t *testing.T) {
	r := remoteRig(t)
	// The good create works on a remote agent.
	if _, err := r.create(goodCreate()); err != nil {
		t.Fatalf("good create: %v", err)
	}
	// A bind mount, even one a local rule would allow, is refused.
	bind := goodCreate()
	bind.Name, bind.IP = "sd-p-web-d2-a1", "10.250.7.3"
	bind.Spec.Labels[LabelDeploy] = "2"
	bind.Spec.HostConfig.Mounts = []dockerapi.Mount{{Type: "bind", Source: "/srv/data", Target: "/data"}}
	if _, err := r.create(bind); opCode(err) != agent.CodePolicy || !strings.Contains(err.Error(), "bind mounts are not available") {
		t.Errorf("bind mount: %v", err)
	}
	// A published port is not a field of the create body at all: the strict decoder refuses it.
	raw, _ := json.Marshal(goodCreate())
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	m["name"], m["ip"] = "sd-p-web-d3-a1", "10.250.7.4"
	m["spec"].(map[string]any)["Labels"].(map[string]any)["serverdock.deploy"] = "3"
	m["spec"].(map[string]any)["HostConfig"].(map[string]any)["PortBindings"] = map[string]any{"8080/tcp": []map[string]string{{"HostPort": "80"}}}
	if _, err := r.rawCall(agent.OpContainerCreate, m); opCode(err) != agent.CodeInvalid {
		t.Errorf("PortBindings: %v", err)
	}
	// Host networking and any network other than the app network are refused.
	for _, mode := range []string{"host", "bridge", "container:abc", "serverdock-ffffffff"} {
		a := goodCreate()
		a.Name, a.IP = "sd-p-web-d4-a1", "10.250.7.5"
		a.Spec.Labels[LabelDeploy] = "4"
		a.Spec.HostConfig.NetworkMode = mode
		if _, err := r.create(a); opCode(err) != agent.CodePolicy {
			t.Errorf("network mode %q: %v", mode, err)
		}
	}
	// A second network that is not this agent's own project network is refused.
	a := goodCreate()
	a.Name, a.IP = "sd-p-web-d5-a1", "10.250.7.6"
	a.Spec.Labels[LabelDeploy] = "5"
	a.Spec.NetworkingConfig.EndpointsConfig["bridge"] = dockerapi.EndpointConfig{}
	if _, err := r.create(a); opCode(err) != agent.CodePolicy {
		t.Errorf("foreign second network: %v", err)
	}
	// The caller cannot set the instance label.
	l := goodCreate()
	l.Name, l.IP = "sd-p-web-d6-a1", "10.250.7.7"
	l.Spec.Labels[LabelDeploy] = "6"
	l.Spec.Labels[LabelInstance] = "ffffffffffffffffffffffffffffffff"
	if _, err := r.create(l); opCode(err) != agent.CodePolicy {
		t.Errorf("instance label: %v", err)
	}
	// An address outside the static range (gateway, broadcast, dynamic range) is refused.
	for _, ip := range []string{"10.250.7.1", "10.250.7.255", "10.250.7.0", "10.250.7.200", "127.0.0.1"} {
		a := goodCreate()
		a.Name, a.IP = "sd-p-web-d7-a1", ip
		a.Spec.Labels[LabelDeploy] = "7"
		a.Spec.NetworkingConfig.EndpointsConfig[testNet] = dockerapi.EndpointConfig{IPAMConfig: dockerapi.EndpointIPAM{IPv4Address: ip}}
		if _, err := r.create(a); err == nil {
			t.Errorf("address %s accepted", ip)
		}
	}
}

// TestRemoteOwnershipIgnoresHubInstance: nothing in a request can name another instance, and
// an object that carries another instance (or none) is never touched. Logs are covered by
// dockerapi's TestRemoteLogsRefuseUnownedContainer.
func TestRemoteOwnershipIgnoresHubInstance(t *testing.T) {
	r := remoteRig(t)
	foreign := r.fd.add(&fakeContainer{Name: "sd-q-app-d1-a1", Labels: ours(map[string]string{LabelInstance: "ffffffffffffffffffffffffffffffff"})})
	bare := r.fd.add(&fakeContainer{Name: "other-app", Labels: map[string]string{}})
	for _, c := range []*fakeContainer{foreign, bare} {
		id := containerID(c.Name)
		if err := r.cl.ContainerStart(context.Background(), id); opCode(err) != agent.CodeRefusedUnowned {
			t.Errorf("start %s: %v", c.Name, err)
		}
		if err := r.cl.ContainerStop(context.Background(), id, 1); opCode(err) != agent.CodeRefusedUnowned {
			t.Errorf("stop %s: %v", c.Name, err)
		}
		if err := r.cl.ContainerRemove(context.Background(), id); opCode(err) != agent.CodeRefusedUnowned {
			t.Errorf("remove %s: %v", c.Name, err)
		}
	}
	// An instance argument is an unknown field.
	if _, err := r.rawCall(agent.OpContainerStart, map[string]any{"id": containerID(foreign.Name), "instance": testInstance}); opCode(err) != agent.CodeInvalid {
		t.Errorf("instance argument: %v", err)
	}
	// A network and a volume of another instance are refused.
	if _, err := r.rawCall(agent.OpNetworkEnsure, map[string]any{"name": "serverdock-ffffffff"}); opCode(err) != agent.CodePolicy {
		t.Errorf("foreign network name: %v", err)
	}
	if _, err := r.rawCall(agent.OpVolumeEnsure, map[string]any{"name": "sd-ffffffff-s7-data", "service": 7}); opCode(err) != agent.CodePolicy {
		t.Errorf("foreign volume name: %v", err)
	}
	// The list holds our instance only.
	ours1 := r.fd.add(&fakeContainer{Name: "sd-p-web-d1-a1", Labels: ours(nil), IP: "10.250.7.2", Configured: "10.250.7.2"})
	res, err := r.cl.ContainerList(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Containers) != 1 || res.Containers[0].ID != ours1.ID {
		t.Errorf("list: %+v", res.Containers)
	}
}

func TestRemotePullRefusesLoopbackLinkLocalMetadata(t *testing.T) {
	answers := map[string][]netip.Addr{
		"loop.example":    {netip.MustParseAddr("127.0.0.1")},
		"link.example":    {netip.MustParseAddr("169.254.1.1")},
		"meta.example":    {netip.MustParseAddr("169.254.169.254")},
		"private.example": {netip.MustParseAddr("10.1.2.3")},
		"mixed.example":   {netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("127.0.0.1")},
		"public.example":  {netip.MustParseAddr("93.184.216.34")},
	}
	r := remoteRig(t, func(d *Deps) {
		d.lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
			if a, ok := answers[host]; ok {
				return a, nil
			}
			return nil, errors.New("no such host")
		}
	})
	for h := range answers {
		r.fd.addImage(h+"/team/app:1", imgID)
	}
	pull := func(host string, allowPrivate bool) error {
		_, err := r.rawCall(agent.OpImagePull, PullArgs{Ref: host + "/team/app:1", AllowPrivate: allowPrivate})
		return err
	}
	for _, h := range []string{"loop.example", "link.example", "meta.example", "mixed.example", "nosuch.example"} {
		for _, ap := range []bool{false, true} { // allow_private never covers these
			if err := pull(h, ap); opCode(err) != agent.CodePolicy {
				t.Errorf("%s allow_private=%v: %v", h, ap, err)
			}
		}
	}
	if err := pull("private.example", false); opCode(err) != agent.CodePolicy {
		t.Errorf("private without allow_private: %v", err)
	}
	if err := pull("private.example", true); err != nil {
		t.Errorf("private with allow_private: %v", err)
	}
	if err := pull("public.example", false); err != nil {
		t.Errorf("public: %v", err)
	}
	// An IP literal is judged without a lookup; loopback needs a flag a remote agent never has.
	for _, ref := range []string{"127.0.0.1:5000/app:1", "169.254.169.254/app:1", "localhost:5000/app:1"} {
		if _, err := r.rawCall(agent.OpImagePull, PullArgs{Ref: ref, AllowPrivate: true}); opCode(err) != agent.CodePolicy {
			t.Errorf("%s: %v", ref, err)
		}
	}
}

// netList serves GET /networks with the given subnets, as Docker's network list.
func netList(f *fakeDocker, subnets ...string) {
	if f.extra == nil {
		f.extra = http.NewServeMux()
	}
	f.extra.HandleFunc("GET /networks", func(w http.ResponseWriter, _ *http.Request) {
		var out []map[string]any
		for i, s := range subnets {
			out = append(out, map[string]any{"Id": strings.Repeat("a", 63) + string(rune('0'+i)), "Name": "net" + string(rune('0'+i)),
				"IPAM": map[string]any{"Config": []map[string]string{{"Subnet": s}}}})
		}
		_ = json.NewEncoder(w).Encode(out)
	})
}

func TestRemoteSubnetPickAvoidsHostAndDockerNetworks(t *testing.T) {
	r := remoteRig(t)
	r.fd.mu.Lock()
	r.fd.netMissing = true
	r.fd.mu.Unlock()
	netList(r.fd, "10.250.0.0/24", "10.250.1.0/24", "10.250.3.0/25") // /25 inside the third /24
	var created []byte
	r.fd.extra.HandleFunc("POST /networks/create", func(w http.ResponseWriter, req *http.Request) {
		created, _ = io.ReadAll(req.Body)
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"Id":"net1"}`)
	})
	_, _ = r.rawCall(agent.OpNetworkEnsure, NetworkArgs{Name: testNet}) // the fake then inspects its own fixed subnet
	if !bytes.Contains(created, []byte(`"Subnet":"10.250.2.0/24"`)) {
		t.Fatalf("created with %s, want the first free /24 (10.250.2.0/24)", created)
	}
	// A subnet the hub names that is not the agent's choice is refused.
	r2 := remoteRig(t)
	r2.fd.mu.Lock()
	r2.fd.netMissing = true
	r2.fd.mu.Unlock()
	netList(r2.fd)
	if _, err := r2.rawCall(agent.OpNetworkEnsure, NetworkArgs{Name: testNet, Subnet: "10.99.0.0/24"}); opCode(err) != agent.CodeConflict {
		t.Errorf("hub-chosen subnet: %v", err)
	}
}

func TestRemoteSubnetPickReturnsExistingOwnNetwork(t *testing.T) {
	r := remoteRig(t) // the fake's app network exists with testSubnet and our label
	netList(r.fd, "10.250.0.0/24")
	raw, err := r.rawCall(agent.OpNetworkEnsure, NetworkArgs{Name: testNet})
	if err != nil {
		t.Fatal(err)
	}
	var got NetworkResult
	_ = json.Unmarshal(raw, &got)
	if got.Subnet != testSubnet {
		t.Fatalf("existing own network: %q, want %q", got.Subnet, testSubnet)
	}
	// The same subnet from the hub is accepted; another is a conflict.
	if _, err := r.rawCall(agent.OpNetworkEnsure, NetworkArgs{Name: testNet, Subnet: testSubnet}); err != nil {
		t.Errorf("same subnet: %v", err)
	}
	if _, err := r.rawCall(agent.OpNetworkEnsure, NetworkArgs{Name: testNet, Subnet: "10.250.9.0/24"}); opCode(err) != agent.CodeConflict {
		t.Errorf("other subnet: %v", err)
	}
	// A foreign network under our name is refused, never adopted.
	r.fd.mu.Lock()
	r.fd.netLabels = map[string]string{LabelInstance: "ffffffffffffffffffffffffffffffff"}
	r.fd.mu.Unlock()
	if _, err := r.rawCall(agent.OpNetworkEnsure, NetworkArgs{Name: testNet}); opCode(err) != agent.CodeRefusedUnowned {
		t.Errorf("foreign network: %v", err)
	}
	// Project networks: first free /25, then the same again.
	name := "serverdock-" + testInstance[:8] + "-p12"
	netList2 := remoteRig(t)
	netList(netList2.fd, "10.250.0.0/25", "10.250.0.128/25")
	raw, err = netList2.rawCall(agent.OpProjectNetworkEnsure, ProjectNetworkArgs{Name: name, Project: 12})
	if err != nil {
		t.Fatal(err)
	}
	var pn ProjectNetworkResult
	_ = json.Unmarshal(raw, &pn)
	if pn.Subnet != "10.250.1.0/25" {
		t.Fatalf("project subnet %q, want 10.250.1.0/25", pn.Subnet)
	}
	raw, err = netList2.rawCall(agent.OpProjectNetworkEnsure, ProjectNetworkArgs{Name: name, Project: 12})
	var again ProjectNetworkResult
	_ = json.Unmarshal(raw, &again)
	if err != nil || again.Subnet != pn.Subnet {
		t.Fatalf("second ensure: %q %v", again.Subnet, err)
	}
}

func TestUpstreamAndHealthTargetMustBeOwnRunningContainer(t *testing.T) {
	ap := &fakeDesired{}
	r := remoteRig(t, func(d *Deps) { d.Proxy = ap })
	own := r.fd.add(&fakeContainer{Name: "sd-p-web-d1-a1", Labels: ours(nil), IP: "10.250.7.2", Configured: "10.250.7.2"})
	_ = own
	r.fd.add(&fakeContainer{Name: "sd-p-web-d1-a2", Labels: ours(map[string]string{LabelAttempt: "2"}), State: "exited", IP: "", Configured: "10.250.7.3"})
	r.fd.add(&fakeContainer{Name: "foreign", Labels: ours(map[string]string{LabelInstance: "ffffffffffffffffffffffffffffffff"}), IP: "10.250.7.4", Configured: "10.250.7.4"})
	r.fd.add(&fakeContainer{Name: "plain", Labels: map[string]string{}, IP: "10.250.7.5", Configured: "10.250.7.5"})

	bad := map[string]string{
		"gateway":       "10.250.7.1",
		"network":       "10.250.7.0",
		"broadcast":     "10.250.7.255",
		"dynamic range": "10.250.7.200",
		"stopped own":   "10.250.7.3",
		"foreign":       "10.250.7.4",
		"no label":      "10.250.7.5",
		"unused static": "10.250.7.9",
		"loopback":      "127.0.0.1",
		"other subnet":  "10.99.0.5",
	}
	for name, ip := range bad {
		_, err := r.cl.HealthCheck(context.Background(), HealthArgs{Target: ip + ":8080", Kind: KindTCP})
		if opCode(err) != agent.CodePolicy {
			t.Errorf("health %s: %v", name, err)
		}
		_, err = r.rawCall(agent.OpProxyApply, ApplyArgs{Domains: []DomainSpec{{Host: "app.example.com", Upstream: ip + ":8080"}}})
		if opCode(err) != agent.CodePolicy {
			t.Errorf("proxy_apply %s: %v", name, err)
		}
	}
	if len(ap.want) != 0 {
		t.Error("an apply with a bad upstream reached the proxy")
	}
	// The own running container is accepted by both (the health probe itself may not connect).
	if _, err := r.cl.HealthCheck(context.Background(), HealthArgs{Target: "10.250.7.2:8080", Kind: KindTCP, TimeoutMS: 100}); err != nil {
		t.Errorf("health on an own running container: %v", err)
	}
	if _, err := r.rawCall(agent.OpProxyApply, ApplyArgs{Domains: []DomainSpec{{Host: "app.example.com", Upstream: "10.250.7.2:8080"}}}); err != nil {
		t.Errorf("proxy_apply to an own running container: %v", err)
	}
}

func TestRemoteProxyApplyRefusesPanelUploadsCARootIssuerPorts(t *testing.T) {
	ap := &fakeDesired{}
	r := remoteRig(t, func(d *Deps) { d.Proxy = ap })
	cases := map[string]ApplyArgs{
		"routes":      {Routes: []Route{{Port: 9000, Page: PageNotRunning}}},
		"panel":       {Panel: &PanelSpec{Domain: "panel.example.com"}},
		"uploaded":    {Uploaded: []string{"app.example.com"}},
		"ca root":     {ACME: &ACMESpec{CARootFile: "/etc/ssl/ca.pem"}},
		"issuer":      {ACME: &ACMESpec{Issuer: "internal"}},
		"http dir":    {ACME: &ACMESpec{Directory: "http://ca.example.com/dir"}},
		"file scheme": {ACME: &ACMESpec{Directory: "file:///etc/passwd"}},
		// Security C3: only the Let's Encrypt directories, by exact host and path; never an
		// address of the server's own network, whatever the name resolves to. ZeroSSL needs
		// External Account Binding, which a remote server cannot be given.
		"other host":  {ACME: &ACMESpec{Directory: "https://acme.example.com/dir"}},
		"loopback":    {ACME: &ACMESpec{Directory: "https://127.0.0.1/dir"}},
		"metadata":    {ACME: &ACMESpec{Directory: "https://169.254.169.254/latest"}},
		"private":     {ACME: &ACMESpec{Directory: "https://10.0.0.5:14000/dir"}},
		"port":        {ACME: &ACMESpec{Directory: "https://acme-v02.api.letsencrypt.org:8443/directory"}},
		"userinfo":    {ACME: &ACMESpec{Directory: "https://acme-v02.api.letsencrypt.org@10.0.0.5/directory"}},
		"suffix host": {ACME: &ACMESpec{Directory: "https://acme-v02.api.letsencrypt.org.evil.example/directory"}},
		"prefix host": {ACME: &ACMESpec{Directory: "https://evil-acme.zerossl.com/v2/DV90"}},
		"zerossl":     {ACME: &ACMESpec{Directory: "https://acme.zerossl.com/v2/DV90"}},
		"query":       {ACME: &ACMESpec{Directory: "https://acme-v02.api.letsencrypt.org/directory?x=1"}},
		"other path":  {ACME: &ACMESpec{Directory: "https://acme-v02.api.letsencrypt.org/acme/new-order"}},
		"subpath":     {ACME: &ACMESpec{Directory: "https://acme-v02.api.letsencrypt.org/directory/x"}},
		"slash":       {ACME: &ACMESpec{Directory: "https://acme-v02.api.letsencrypt.org/directory/"}},
		"root":        {ACME: &ACMESpec{Directory: "https://acme-v02.api.letsencrypt.org"}},
		"dot dot":     {ACME: &ACMESpec{Directory: "https://acme-v02.api.letsencrypt.org/x/../directory"}},
		"encoded":     {ACME: &ACMESpec{Directory: "https://acme-v02.api.letsencrypt.org/%64irectory"}},
		"staging dir": {ACME: &ACMESpec{Directory: "https://acme-staging-v02.api.letsencrypt.org/dir"}},
		"empty query": {ACME: &ACMESpec{Directory: "https://acme-v02.api.letsencrypt.org/directory?"}},
		"not a url":   {ACME: &ACMESpec{Directory: "https://acme-v02.api.letsencrypt.org/dir%zz"}},
	}
	for name, a := range cases {
		if _, err := r.rawCall(agent.OpProxyApply, a); opCode(err) != agent.CodePolicy {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(ap.want) != 0 {
		t.Error("a refused apply reached the proxy")
	}
	for _, dir := range []string{
		"https://acme-v02.api.letsencrypt.org/directory",
		"https://acme-staging-v02.api.letsencrypt.org/directory",
		"",
	} {
		ok := ApplyArgs{ACME: &ACMESpec{Directory: dir, Email: "ops@example.com"}}
		if _, err := r.rawCall(agent.OpProxyApply, ok); err != nil {
			t.Errorf("directory %q and e-mail: %v", dir, err)
		}
	}
	// Local mode is unchanged: routes and a panel are still accepted there.
	l := newRig(t, func(d *Deps) { d.Proxy = &fakeDesired{} })
	if _, err := l.rawCall(agent.OpProxyApply, ApplyArgs{Routes: []Route{{Port: 9000, Page: PageNotRunning}}}); err != nil {
		t.Errorf("local routes: %v", err)
	}
}

func TestRemoteDepsRefusesBindsS3AndLoopback(t *testing.T) {
	base := Deps{Docker: dockerapi.New("/nonexistent"), Instance: testInstance, CheckCreate: func([]byte, CreateExpect) error { return nil }, Remote: true}
	if _, err := Handlers(base); err != nil {
		t.Fatalf("least-privilege deps: %v", err)
	}
	for name, mod := range map[string]func(*Deps){
		"bind check":      func(d *Deps) { d.BindCheck = func() func(string) error { return nil } },
		"bind source":     func(d *Deps) { d.CheckBindSource = func(string) error { return nil } },
		"s3":              func(d *Deps) { d.S3Dial = nilDial },
		"loopback regist": func(d *Deps) { d.AllowLoopbackRegistry = true },
	} {
		d := base
		mod(&d)
		if _, err := Handlers(d); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// secretHandler stands in for a handler that fails with the request's secret in its error.
func secretHandler(secret string) agent.Handler {
	return func(context.Context, json.RawMessage, *agent.Out) (any, error) {
		return nil, errors.New("docker said: bad env " + secret + " and " + secret)
	}
}

func TestAgentErrorsRedactRequestSecrets(t *testing.T) {
	const secret = "hunter2-SUPER-secret-value"
	var logs bytes.Buffer
	h := &handlers{Deps: Deps{Remote: true, Log: slog.New(slog.NewTextHandler(&logs, nil))}}
	create := json.RawMessage(`{"name":"sd-p-web-d1-a1","spec":{"Env":["TOKEN=` + secret + `","PLAIN="]}}`)
	// A plain error: logged redacted and cut, returned generic.
	_, err := h.redacting(agent.OpContainerCreate, secretHandler(secret))(context.Background(), create, nil)
	if opCode(err) != agent.CodeDocker || strings.Contains(err.Error(), secret) {
		t.Errorf("plain error: %v", err)
	}
	if strings.Contains(logs.String(), secret) {
		t.Errorf("secret in the log: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "op failed") || !strings.Contains(logs.String(), "container_create") {
		t.Errorf("log line lacks the op name: %s", logs.String())
	}
	// A protocol error that echoes the secret is cleaned and cut, in every encoded form.
	for _, msg := range []string{"refused " + secret, "refused " + `"` + secret + `"`, "refused " + strings.Repeat("x", 600)} {
		fn := func(context.Context, json.RawMessage, *agent.Out) (any, error) {
			return nil, &agent.OpError{Code: agent.CodePolicy, Msg: msg}
		}
		_, err := h.redacting(agent.OpContainerCreate, fn)(context.Background(), create, nil)
		var oe *agent.OpError
		if !errors.As(err, &oe) || strings.Contains(oe.Msg, secret) || len(oe.Msg) > 256 || oe.Code != agent.CodePolicy {
			t.Errorf("protocol error %.40q: %+v", msg, err)
		}
	}
	// image_pull: the auth value.
	const auth = "eyJ1c2VybmFtZSI6InUiLCJwYXNzd29yZCI6InBwcHBwcHBwIn0"
	pull := json.RawMessage(`{"ref":"ghcr.io/o/a:1","auth":"` + auth + `"}`)
	logs.Reset()
	_, err = h.redacting(agent.OpImagePull, secretHandler(auth))(context.Background(), pull, nil)
	if strings.Contains(err.Error(), auth) || strings.Contains(logs.String(), auth) {
		t.Errorf("auth leaked: %v %s", err, logs.String())
	}
	// Success passes through untouched.
	if res, err := h.redacting(agent.OpImagePull, func(context.Context, json.RawMessage, *agent.Out) (any, error) { return "ok", nil })(context.Background(), pull, nil); err != nil || res != "ok" {
		t.Errorf("success: %v %v", res, err)
	}
}

// TestRemoteAgentLogsNoArguments: the `op failed` line names the op and the cleaned text, and
// none of the request's arguments.
func TestRemoteAgentLogsNoArguments(t *testing.T) {
	var logs bytes.Buffer
	h := &handlers{Deps: Deps{Remote: true, Log: slog.New(slog.NewTextHandler(&logs, nil))}}
	args := json.RawMessage(`{"name":"sd-p-web-d1-a1","ip":"10.250.7.77","spec":{"Env":["A=secretvalue1"],"Cmd":["unique-command-marker"]}}`)
	fn := func(context.Context, json.RawMessage, *agent.Out) (any, error) { return nil, io.ErrUnexpectedEOF }
	_, _ = h.redacting(agent.OpContainerCreate, fn)(context.Background(), args, nil)
	line := logs.String()
	for _, leak := range []string{"10.250.7.77", "unique-command-marker", "secretvalue1", "sd-p-web-d1-a1"} {
		if strings.Contains(line, leak) {
			t.Errorf("the log line holds an argument %q: %s", leak, line)
		}
	}
}

// TestRemoteCreateOnlyFromImagesItPulled (review C2): a remote agent starts containers only from
// images it pulled itself, and remembers them across a restart in a 0600 file.
func TestRemoteCreateOnlyFromImagesItPulled(t *testing.T) {
	file := filepath.Join(t.TempDir(), "pulled-images.json")
	r := remoteRig(t, func(d *Deps) {
		d.pulledSeed = nil
		d.PulledFile = file
		d.lookup = func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		}
	})
	if _, err := r.create(goodCreate()); opCode(err) != agent.CodePolicy || !strings.Contains(err.Error(), "did not pull") {
		t.Fatalf("an image the agent never pulled: %v", err)
	}
	r.fd.addImage("public.example/team/app:1", imgID)
	if _, err := r.rawCall(agent.OpImagePull, PullArgs{Ref: "public.example/team/app:1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.create(goodCreate()); err != nil {
		t.Fatalf("after the pull: %v", err)
	}
	st, err := os.Stat(file)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the pulled file: %v %v", st, err)
	}
	if !loadPulled(file).has(imgID) {
		t.Error("a restart forgets the pulled image")
	}
}

func TestPulledSetIsBoundedAndSurvivesDamage(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.json")
	p := loadPulled(file)
	id := func(i int) string { return fmt.Sprintf("sha256:%064x", i) }
	for i := 0; i < maxPulled+10; i++ {
		if err := p.add(id(i)); err != nil {
			t.Fatal(err)
		}
	}
	if p.has(id(0)) || !p.has(id(maxPulled+9)) || len(p.ids) != maxPulled {
		t.Fatalf("not bounded to the newest: %d", len(p.ids))
	}
	if q := loadPulled(file); len(q.ids) != maxPulled || !q.has(id(maxPulled+9)) {
		t.Fatalf("reload: %d", len(q.ids))
	}
	if err := os.WriteFile(file, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if q := loadPulled(file); len(q.ids) != 0 {
		t.Fatal("a damaged file was believed")
	}
}

// TestRemoteInspectRefusesUnownedContainers (review C6).
func TestRemoteInspectRefusesUnownedContainers(t *testing.T) {
	r := remoteRig(t)
	foreign := r.fd.add(&fakeContainer{Name: "other-app", Labels: map[string]string{}})
	mine := r.fd.add(&fakeContainer{Name: "sd-p-web-d1-a1", Labels: ours(nil), IP: "10.250.7.2", Configured: "10.250.7.2"})
	if _, err := r.rawCall(agent.OpContainerInspect, map[string]any{"id": containerID(foreign.Name)}); opCode(err) != agent.CodeRefusedUnowned {
		t.Errorf("unowned: %v", err)
	}
	if _, err := r.rawCall(agent.OpContainerInspect, map[string]any{"id": mine.ID}); err != nil {
		t.Errorf("owned: %v", err)
	}
}

// TestHandlerLogLinesAreRedactedToo (review C4): a log line written inside a handler (h.fail) on
// a remote agent carries no part of the request's secrets, an image_pull auth value included.
func TestHandlerLogLinesAreRedactedToo(t *testing.T) {
	var logs bytes.Buffer
	h := &handlers{Deps: Deps{Remote: true, Log: slog.New(slog.NewTextHandler(&logs, nil))}}
	const pass = "registry-PASSWORD-1234"
	dec := `{"username":"u","password":"` + pass + `","serveraddress":"ghcr.io"}`
	auth := base64.RawURLEncoding.EncodeToString([]byte(dec))
	pull := json.RawMessage(`{"ref":"ghcr.io/o/a:1","auth":"` + auth + `"}`)
	fn := func(ctx context.Context, _ json.RawMessage, _ *agent.Out) (any, error) {
		return nil, h.fail(ctx, agent.OpImagePull, errors.New("dial tcp ghcr.io: connect failed (auth "+auth+", password "+pass+")"))
	}
	_, err := h.redacting(agent.OpImagePull, fn)(context.Background(), pull, nil)
	if err == nil {
		t.Fatal("no error")
	}
	for _, leak := range []string{auth, pass, strings.TrimRight(auth, "=")} {
		if strings.Contains(logs.String(), leak) || strings.Contains(err.Error(), leak) {
			t.Errorf("a secret reached the log or the error: %s", logs.String())
		}
	}
	if !strings.Contains(logs.String(), "docker call failed") {
		t.Errorf("the handler's own line is gone: %s", logs.String())
	}
}

// TestOpSecretsCoverTheDecodedAuthAndExpandedCommands (review C5).
func TestOpSecretsCoverTheDecodedAuthAndExpandedCommands(t *testing.T) {
	dec := `{"username":"u","password":"pw-1234567","identitytoken":"idtok-123","registrytoken":"regtok-12"}`
	auth := base64.RawURLEncoding.EncodeToString([]byte(dec))
	got := strings.Join(opSecrets(agent.OpImagePull, json.RawMessage(`{"ref":"x","auth":"`+auth+`"}`)), "|")
	for _, want := range []string{auth, "pw-1234567", "idtok-123", "regtok-12"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in the secrets", want)
		}
	}
	create := json.RawMessage(`{"spec":{"Env":["TOKEN=s3cr3t-value"],"Cmd":["serve","--key=s3cr3t-value","--port=80"]}}`)
	got = strings.Join(opSecrets(agent.OpContainerCreate, create), "|")
	if !strings.Contains(got, "--key=s3cr3t-value") || strings.Contains(got, "--port=80") || strings.Contains(got, "|serve") {
		t.Errorf("secrets %q", got)
	}
}

// Two new projects are deployed at the same moment: this server picks each its own range.
func TestRemoteSubnetPickOfTwoProjectsAtOnce(t *testing.T) {
	r := remoteRig(t)
	var first atomic.Bool
	read, other := make(chan struct{}), make(chan struct{})
	r.fd.extra = http.NewServeMux()
	r.fd.extra.HandleFunc("GET /networks", func(w http.ResponseWriter, _ *http.Request) {
		out := []map[string]any{}
		r.fd.mu.Lock()
		for _, n := range r.fd.pnets {
			out = append(out, map[string]any{"Id": n.ID, "Name": n.Name, "IPAM": map[string]any{"Config": []map[string]string{{"Subnet": n.Subnet}}}})
		}
		r.fd.mu.Unlock()
		if first.CompareAndSwap(false, true) { // held back until the other project has its network, or cannot get it
			close(read)
			select {
			case <-other:
			case <-time.After(300 * time.Millisecond):
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	ensure := func(project int64) string {
		raw, err := r.rawCall(agent.OpProjectNetworkEnsure, ProjectNetworkArgs{Name: policy.ProjectNetworkName(testInstance, project), Project: project})
		if err != nil {
			t.Errorf("project %d: %v", project, err)
		}
		var got ProjectNetworkResult
		_ = json.Unmarshal(raw, &got)
		return got.Subnet
	}
	slow := make(chan string, 1)
	go func() { slow <- ensure(12) }()
	<-read
	fast := make(chan string, 1)
	go func() { fast <- ensure(13); close(other) }()
	if a, b := <-slow, <-fast; a == b {
		t.Errorf("both projects got %s", a)
	}
}

// A project's network that was lost (docker network prune) is made again with the range the
// hub recorded, as long as that range is a free one of the pool.
func TestRemoteLostProjectNetworkGetsItsRangeBack(t *testing.T) {
	for _, c := range []struct {
		wanted string
		code   string
	}{
		{"10.250.77.128/25", ""},
		{"10.250.5.0/25", agent.CodeConflict},    // taken since
		{"192.168.9.0/25", agent.CodeConflict},   // outside the pool
		{"10.250.78.0/24", agent.CodeConflict},   // not a /25
		{"10.250.77.129/25", agent.CodeConflict}, // not canonical
	} {
		r := remoteRig(t)
		netList(r.fd, "10.250.5.0/24")
		raw, err := r.rawCall(agent.OpProjectNetworkEnsure, ProjectNetworkArgs{Name: policy.ProjectNetworkName(testInstance, 12), Project: 12, Subnet: c.wanted})
		if c.code != "" {
			if opCode(err) != c.code {
				t.Errorf("%s: %v", c.wanted, err)
			}
			continue
		}
		var got ProjectNetworkResult
		_ = json.Unmarshal(raw, &got)
		if err != nil || got.Subnet != c.wanted {
			t.Errorf("%s: %q, %v", c.wanted, got.Subnet, err)
		}
	}
}

// Plan 0046 C: an enrolled agent serves its Docker ops only through the mode gate, and
// the certificate ops not yet. In the mode own, and in one it does not know, nothing that is
// not ServerDock's is removed; a docker_ op without a gate is not served at all.
func TestAnEnrolledAgentServesNoDockerPageBeyondItsOwn(t *testing.T) {
	for _, mode := range []string{"", DockerPageOwn, "everything"} {
		x := remoteRig(t)
		x.deps.DockerPage = mode
		ops, err := Handlers(x.deps)
		if err != nil {
			t.Fatal(err)
		}
		for op, served := range map[string]bool{agent.OpImageRemove: true, agent.OpDiskUsage: true, agent.OpDockerInventory: true,
			agent.OpDockerVolumeSizes: true, agent.OpDockerPrunePreview: true, agent.OpDockerRemove: true, agent.OpSiteCertRequest: false, agent.OpSiteCertInstall: false} {
			if s, ok := agent.SpecFor(op); !ok || !s.EnrolledOK {
				t.Errorf("%s is not EnrolledOK", op)
			}
			if _, has := ops[op]; has != served {
				t.Errorf("an enrolled agent serves %s: %v", op, has)
			}
		}
		if _, has := ops[agent.OpImageList]; has {
			t.Error("an enrolled agent serves image_list, which nothing asks it for")
		}
		_, err = ops[agent.OpDockerRemove](context.Background(), json.RawMessage(`{}`), nil)
		var oe *agent.OpError
		if !errors.As(err, &oe) || oe.Code != agent.CodeConflict || oe.Msg != msgNotClean {
			t.Errorf("mode %q removes what is not ServerDock's: %v", mode, err)
		}
	}
	h := &handlers{Deps: Deps{Remote: true}}
	table := map[string]agent.Handler{"docker_new": func(context.Context, json.RawMessage, *agent.Out) (any, error) { return nil, nil }}
	h.enrolledDockerOps(table)
	if len(table) != 0 {
		t.Errorf("served without a gate: %v", table)
	}
}
