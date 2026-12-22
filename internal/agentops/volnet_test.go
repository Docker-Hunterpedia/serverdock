package agentops

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

var (
	volName7 = policy.VolumeDockerName(testInstance, 7, "data")
	pnet3    = policy.ProjectNetworkName(testInstance, 3)
)

func ourVol(service string) *fakeVolume {
	return &fakeVolume{Driver: "local", Labels: map[string]string{LabelManaged: "1", LabelInstance: testInstance, LabelService: service}}
}

func ourPNet(project, subnet string) *fakeNet {
	name := policy.ProjectNetworkName(testInstance, 3)
	return &fakeNet{ID: containerID("net-" + name), Name: name, Subnet: subnet, Driver: "bridge", Internal: true,
		Labels: map[string]string{LabelManaged: "1", LabelInstance: testInstance, LabelProject: project}}
}

// ---- volume_ensure / volume_remove ----

func TestVolumeEnsureCreatesAndIsIdempotent(t *testing.T) {
	r := newRig(t)
	got, err := r.cl.VolumeEnsure(ctx5(t), volName7, 7)
	if err != nil || !got.Created || got.Name != volName7 {
		t.Fatalf("first: %+v %v", got, err)
	}
	v := r.fd.volumes[volName7]
	if v == nil || v.Driver != "local" || len(v.Labels) != 3 || v.Labels[LabelManaged] != "1" ||
		v.Labels[LabelInstance] != testInstance || v.Labels[LabelService] != "7" || len(v.Options) != 0 {
		t.Fatalf("volume as created: %+v", v)
	}
	got, err = r.cl.VolumeEnsure(ctx5(t), volName7, 7)
	if err != nil || got.Created {
		t.Fatalf("second: %+v %v", got, err)
	}
	if n := r.fd.called("POST /volumes/create"); n != 1 {
		t.Errorf("create called %d times, want 1", n)
	}
}

func TestVolumeEnsureRefusesBadNamesAndServices(t *testing.T) {
	r := newRig(t)
	for name, c := range map[string]struct {
		name    string
		service int64
	}{
		"another service's name": {policy.VolumeDockerName(testInstance, 8, "data"), 7},
		"another install":        {policy.VolumeDockerName("ffffffffffffffffffffffffffffffff", 7, "data"), 7},
		"prefix of service 70":   {policy.VolumeDockerName(testInstance, 70, "data"), 7},
		"no short name":          {policy.VolumeDockerName(testInstance, 7, ""), 7},
		"upper case":             {policy.VolumeDockerName(testInstance, 7, "Data"), 7},
		"starts with a digit":    {policy.VolumeDockerName(testInstance, 7, "1data"), 7},
		"a path":                 {policy.VolumeDockerName(testInstance, 7, "a/b"), 7},
		"service zero":           {policy.VolumeDockerName(testInstance, 0, "data"), 0},
		"negative service":       {"sd-01234567-s-1-data", -1},
		"a bare name":            {"data", 7},
	} {
		_, err := r.cl.VolumeEnsure(ctx5(t), c.name, c.service)
		if !IsCode(err, agent.CodePolicy) && !IsCode(err, agent.CodeInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(r.fd.calls) != 0 {
		t.Errorf("Docker was called: %v", r.fd.calls)
	}
}

func TestVolumeEnsureRefusesForeignDriverOrOptions(t *testing.T) {
	mk := func(mod func(*fakeVolume)) *fakeVolume { v := ourVol("7"); mod(v); return v }
	for name, v := range map[string]*fakeVolume{
		"another driver":        mk(func(v *fakeVolume) { v.Driver = "nfs" }),
		"a driver option":       mk(func(v *fakeVolume) { v.Options = map[string]string{"type": "tmpfs", "device": "tmpfs"} }),
		"no labels":             mk(func(v *fakeVolume) { v.Labels = nil }),
		"another instance":      mk(func(v *fakeVolume) { v.Labels[LabelInstance] = strings.Repeat("a", 32) }),
		"another service":       mk(func(v *fakeVolume) { v.Labels[LabelService] = "8" }),
		"not managed":           mk(func(v *fakeVolume) { v.Labels[LabelManaged] = "0" }),
		"an extra serverdock.*": mk(func(v *fakeVolume) { v.Labels["serverdock.extra"] = "1" }),
		"service not canonical": mk(func(v *fakeVolume) { v.Labels[LabelService] = "07" }),
	} {
		r := newRig(t)
		r.fd.volumes[volName7] = v
		_, err := r.cl.VolumeEnsure(ctx5(t), volName7, 7)
		wantCode(t, err, agent.CodeRefusedUnowned)
		if n := r.fd.called("POST /volumes/create"); n != 0 {
			t.Errorf("%s: create called", name)
		}
	}
}

func TestVolumeRemoveChecksTheServiceID(t *testing.T) {
	r := newRig(t)
	// A volume named for service 7 but labelled for service 9 is refused, and so
	// is naming service 7's volume with another service id.
	r.fd.volumes[volName7] = ourVol("9")
	wantCode(t, r.cl.VolumeRemove(ctx5(t), volName7, 7), agent.CodeRefusedUnowned)
	wantCode(t, r.cl.VolumeRemove(ctx5(t), volName7, 9), agent.CodePolicy)
	other := policy.VolumeDockerName(testInstance, 9, "data")
	r.fd.volumes[other] = ourVol("9")
	wantCode(t, r.cl.VolumeRemove(ctx5(t), other, 7), agent.CodePolicy)
	if r.fd.volumes[volName7] == nil || r.fd.volumes[other] == nil || len(r.fd.deleteQueries) != 0 {
		t.Fatalf("a refused removal deleted something: %v", r.fd.deleteQueries)
	}
	// A foreign driver is refused too.
	f := ourVol("7")
	f.Driver = "nfs"
	r.fd.volumes[volName7] = f
	wantCode(t, r.cl.VolumeRemove(ctx5(t), volName7, 7), agent.CodeRefusedUnowned)

	// The right one goes, without force.
	r.fd.volumes[volName7] = ourVol("7")
	if err := r.cl.VolumeRemove(ctx5(t), volName7, 7); err != nil {
		t.Fatal(err)
	}
	if r.fd.volumes[volName7] != nil {
		t.Error("volume not removed")
	}
	if q := r.fd.deleteQueries; len(q) != 1 || !strings.HasSuffix(q[0], "?force=0") {
		t.Errorf("delete queries %v, want one with force=0", q)
	}
	wantCode(t, r.cl.VolumeRemove(ctx5(t), volName7, 7), agent.CodeNotFound)
}

func TestVolumeRemoveInUseIsAConflictAndKeepsTheVolume(t *testing.T) {
	r := newRig(t)
	r.fd.volumes[volName7] = ourVol("7")
	r.fd.volInUse[volName7] = true
	wantCode(t, r.cl.VolumeRemove(ctx5(t), volName7, 7), agent.CodeConflict)
	if r.fd.volumes[volName7] == nil {
		t.Error("an in-use volume was removed")
	}
}

// ---- project_network_ensure / network_remove ----

func TestProjectNetworkEnsureCreatesAndIsIdempotent(t *testing.T) {
	r := newRig(t)
	a, err := r.cl.ProjectNetworkEnsure(ctx5(t), pnet3, "10.250.0.0/25", 3)
	if err != nil || a.ID == "" {
		t.Fatalf("%+v %v", a, err)
	}
	n := r.fd.pnets[pnet3]
	if n == nil || !n.Internal || n.Driver != "bridge" || n.Subnet != "10.250.0.0/25" ||
		n.Labels[LabelManaged] != "1" || n.Labels[LabelInstance] != testInstance || n.Labels[LabelProject] != "3" || len(n.Labels) != 3 {
		t.Fatalf("network as created: %+v", n)
	}
	b, err := r.cl.ProjectNetworkEnsure(ctx5(t), pnet3, "10.250.0.0/25", 3)
	if err != nil || b.ID != a.ID || r.fd.pnetCreates != 1 {
		t.Fatalf("second: %+v %v creates=%d", b, err, r.fd.pnetCreates)
	}
}

func TestProjectNetworkEnsureRefusesBadArguments(t *testing.T) {
	r := newRig(t)
	for name, c := range map[string]struct {
		name, subnet string
		project      int64
	}{
		"the app network's name":  {testNet, "10.250.0.0/25", 3},
		"another project's name":  {policy.ProjectNetworkName(testInstance, 4), "10.250.0.0/25", 3},
		"another install's name":  {policy.ProjectNetworkName("ffffffffffffffffffffffffffffffff", 3), "10.250.0.0/25", 3},
		"a non-canonical number":  {testNet + "-p03", "10.250.0.0/25", 3},
		"project zero":            {testNet + "-p0", "10.250.0.0/25", 0},
		"a /24":                   {pnet3, "10.250.0.0/24", 3},
		"a /26":                   {pnet3, "10.250.0.0/26", 3},
		"unaligned":               {pnet3, "10.250.0.1/25", 3},
		"an address with no mask": {pnet3, "10.250.0.0", 3},
		"IPv6":                    {pnet3, "fd00::/25", 3},
		"mapped IPv6":             {pnet3, "::ffff:10.250.0.0/121", 3},
		"empty":                   {pnet3, "", 3},
	} {
		_, err := r.cl.ProjectNetworkEnsure(ctx5(t), c.name, c.subnet, c.project)
		if !IsCode(err, agent.CodePolicy) && !IsCode(err, agent.CodeInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(r.fd.calls) != 0 || r.fd.pnetCreates != 0 {
		t.Errorf("Docker was called: %v", r.fd.calls)
	}
}

func TestProjectNetworkEnsureRefusesWhatItDoesNotOwnOrSet(t *testing.T) {
	mk := func(mod func(*fakeNet)) *fakeNet { n := ourPNet("3", "10.250.0.0/25"); mod(n); return n }
	for name, n := range map[string]*fakeNet{
		"foreign (no labels)":   mk(func(n *fakeNet) { n.Labels = nil }),
		"another instance":      mk(func(n *fakeNet) { n.Labels[LabelInstance] = strings.Repeat("b", 32) }),
		"another project label": mk(func(n *fakeNet) { n.Labels[LabelProject] = "4" }),
		"another subnet":        mk(func(n *fakeNet) { n.Subnet = "10.250.0.128/25" }),
		"not internal":          mk(func(n *fakeNet) { n.Internal = false }),
		"another driver":        mk(func(n *fakeNet) { n.Driver = "macvlan" }),
		"nat-unprotected": mk(func(n *fakeNet) {
			n.Options = map[string]string{"com.docker.network.bridge.gateway_mode_ipv4": "nat-unprotected"}
		}),
		"trusted_host_interface": mk(func(n *fakeNet) {
			n.Options = map[string]string{"com.docker.network.bridge.trusted_host_interfaces": "eth0"}
		}),
		"an unknown option": mk(func(n *fakeNet) {
			n.Options = map[string]string{"com.docker.network.bridge.host_binding_ipv4": "10.0.0.5"}
		}),
	} {
		r := newRig(t)
		r.fd.pnets[pnet3] = n
		_, err := r.cl.ProjectNetworkEnsure(ctx5(t), pnet3, "10.250.0.0/25", 3)
		if !IsCode(err, agent.CodeConflict) {
			t.Errorf("%s: want conflict, got %v", name, err)
		}
		if r.fd.pnetCreates != 0 || len(r.fd.deleteQueries) != 0 {
			t.Errorf("%s: the network was recreated or removed", name)
		}
	}
	// The options Docker records on every network are fine.
	r := newRig(t)
	n := ourPNet("3", "10.250.0.0/25")
	n.Options = map[string]string{"com.docker.network.enable_ipv4": "true", "com.docker.network.enable_ipv6": "false",
		"com.docker.network.bridge.gateway_mode_ipv4": "nat"}
	r.fd.pnets[pnet3] = n
	if _, err := r.cl.ProjectNetworkEnsure(ctx5(t), pnet3, "10.250.0.0/25", 3); err != nil {
		t.Errorf("Docker's own options refused: %v", err)
	}
}

func TestProjectNetworkEnsure409InspectsAndCompares(t *testing.T) {
	// Someone creates the same network between our inspect and our create: the 409
	// leads to an inspect and a comparison.
	r := newRig(t)
	r.fd.pnetRace = ourPNet("3", "10.250.0.0/25")
	got, err := r.cl.ProjectNetworkEnsure(ctx5(t), pnet3, "10.250.0.0/25", 3)
	if err != nil || got.ID == "" {
		t.Fatalf("matching network after a 409: %+v %v", got, err)
	}
	if r.fd.pnetCreates != 1 {
		t.Errorf("creates %d, want 1 (no retry of a 409)", r.fd.pnetCreates)
	}
	for name, n := range map[string]*fakeNet{
		"another subnet": ourPNet("3", "10.250.0.128/25"),
		"foreign":        func() *fakeNet { n := ourPNet("3", "10.250.0.0/25"); n.Labels = nil; return n }(),
	} {
		r := newRig(t)
		r.fd.pnetRace = n
		_, err := r.cl.ProjectNetworkEnsure(ctx5(t), pnet3, "10.250.0.0/25", 3)
		if !IsCode(err, agent.CodeConflict) {
			t.Errorf("%s: want conflict, got %v", name, err)
		}
		if len(r.fd.deleteQueries) != 0 {
			t.Errorf("%s: something was removed", name)
		}
	}
}

func TestNetworkRemoveNeverForces(t *testing.T) {
	r := newRig(t)
	r.fd.pnets[pnet3] = ourPNet("3", "10.250.0.0/25")
	if err := r.cl.NetworkRemove(ctx5(t), pnet3); err != nil {
		t.Fatal(err)
	}
	if r.fd.pnets[pnet3] != nil {
		t.Error("network not removed")
	}
	if q := r.fd.deleteQueries; len(q) != 1 || strings.Contains(q[0], "force") || !strings.HasSuffix(q[0], "?") {
		t.Errorf("delete queries %v: want one without any query", q)
	}
	// One inspect feeds the check and the removal (by id): no second inspect to race.
	if n := r.fd.called("GET /networks/"); n != 1 {
		t.Errorf("%d network inspections, want 1", n)
	}
	wantCode(t, r.cl.NetworkRemove(ctx5(t), pnet3), agent.CodeNotFound)

	// Endpoints still connected: refused by Docker, never forced; the network stays.
	r = newRig(t)
	r.fd.pnets[pnet3] = ourPNet("3", "10.250.0.0/25")
	r.fd.pnetEndpoint[pnet3] = true
	wantCode(t, r.cl.NetworkRemove(ctx5(t), pnet3), agent.CodeConflict)
	if r.fd.pnets[pnet3] == nil {
		t.Error("a network with endpoints was removed")
	}
}

func TestNetworkRemoveTouchesOnlyOurProjectNetworks(t *testing.T) {
	r := newRig(t)
	// The app network and any other name are refused before Docker is asked.
	for _, name := range []string{testNet, "bridge", "host", "serverdock-ffffffff-p3", pnet3 + "0x", testNet + "-p03", testNet + "-p0", testNet + "-p-1", testNet + "-p3 "} {
		wantCode(t, r.cl.NetworkRemove(ctx5(t), name), agent.CodePolicy)
	}
	if len(r.fd.calls) != 0 {
		t.Fatalf("Docker was called: %v", r.fd.calls)
	}
	// Our name with labels that are not ours is refused after the inspect.
	for name, n := range map[string]*fakeNet{
		"no labels": func() *fakeNet { n := ourPNet("3", "10.250.0.0/25"); n.Labels = nil; return n }(),
		"another install": func() *fakeNet {
			n := ourPNet("3", "10.250.0.0/25")
			n.Labels[LabelInstance] = strings.Repeat("c", 32)
			return n
		}(),
		"another project": ourPNet("4", "10.250.0.0/25"),
		"not managed":     func() *fakeNet { n := ourPNet("3", "10.250.0.0/25"); delete(n.Labels, LabelManaged); return n }(),
	} {
		r := newRig(t)
		r.fd.pnets[pnet3] = n
		wantCode(t, r.cl.NetworkRemove(ctx5(t), pnet3), agent.CodeRefusedUnowned)
		if r.fd.pnets[pnet3] == nil || len(r.fd.deleteQueries) != 0 {
			t.Errorf("%s: removed", name)
		}
	}
}

// A project network is never removed while any container labelled with the
// project exists, in any state (plan 0005 Revision 3).
func TestNetworkRemoveKeepsTheNetworkWhileAnyContainerOfTheProjectExists(t *testing.T) {
	for _, state := range []string{"running", "exited", "created"} {
		r := newRig(t)
		r.fd.pnets[pnet3] = ourPNet("3", "10.250.0.0/25")
		r.fd.add(&fakeContainer{Name: "sd-p-web-d1-a1", Labels: ours(map[string]string{LabelProject: "3"}), State: state})
		err := r.cl.NetworkRemove(ctx5(t), pnet3)
		wantCode(t, err, agent.CodeConflict)
		if r.fd.pnets[pnet3] == nil || len(r.fd.deleteQueries) != 0 {
			t.Errorf("%s: network removed", state)
		}
	}
	// A container of another project does not hold it.
	r := newRig(t)
	r.fd.pnets[pnet3] = ourPNet("3", "10.250.0.0/25")
	r.fd.add(&fakeContainer{Name: "sd-q-web-d1-a1", Labels: ours(map[string]string{LabelProject: "4"})})
	if err := r.cl.NetworkRemove(ctx5(t), pnet3); err != nil {
		t.Fatal(err)
	}
}

// ---- pull auth ----

func authValue(password string) string {
	return base64.URLEncoding.EncodeToString([]byte(`{"username":"deploy","password":"` + password + `","serveraddress":"registry.example"}`))
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestPullAuthNeverInAgentLogsOrErrors(t *testing.T) {
	const password = "pw-Sentinel-98765"
	auth := authValue(password)
	forms := []string{auth, strings.TrimRight(auth, "="), password, base64.StdEncoding.EncodeToString([]byte("deploy:" + password))}
	logs := &syncBuf{}
	lg := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r := newRig(t, func(d *Deps) { d.Log = lg })
	r.fd.addImage("registry.example/app:1", imgID)
	ref := "registry.example/app:1"
	clean := func(what, text string) {
		t.Helper()
		for _, f := range forms {
			if strings.Contains(text, f) {
				t.Errorf("%s holds %q", what, f)
			}
		}
	}

	// The header goes on that one request, and only there.
	if _, err := r.cl.ImagePullAuth(ctx5(t), ref, auth, false, 0, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := r.cl.ImagePull(ctx5(t), ref, 0, nil); err != nil {
		t.Fatal(err)
	}
	if got := r.fd.pullAuths; len(got) != 2 || got[0] != auth || got[1] != "" {
		t.Errorf("X-Registry-Auth seen by Docker: %q", got)
	}
	if n := r.fd.called("GET /images/"); n < 2 {
		t.Errorf("image inspects %d", n)
	}

	// Errors that carry the credential back in every form.
	r.fd.pullErr = "pull access denied for " + ref + ": " + auth + " " + password
	_, err := r.cl.ImagePullAuth(ctx5(t), ref, auth, false, 0, nil)
	if err == nil {
		t.Fatal("pull error expected")
	}
	clean("pull API error", err.Error())
	r.fd.pullErr = ""
	r.fd.pull = func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"errorDetail":{"message":"unauthorized: ` + password + `"},"error":"unauthorized: ` + auth + `"}` + "\n"))
	}
	_, err = r.cl.ImagePullAuth(ctx5(t), ref, auth, false, 0, nil)
	if err == nil {
		t.Fatal("pull stream error expected")
	}
	clean("pull stream error", err.Error())

	// Bad values are refused without being echoed (the control plane client and
	// the agent each).
	bad := auth + "!" + password
	if _, err := r.cl.ImagePullAuth(ctx5(t), ref, bad, false, 0, nil); err == nil {
		t.Error("invalid auth accepted by the client")
	} else {
		clean("client refusal", err.Error())
	}
	_, err = r.rawCall(agent.OpImagePull, map[string]any{"ref": ref, "auth": bad})
	wantCode(t, err, agent.CodeInvalid)
	clean("agent refusal", err.Error())
	_, err = r.rawCall(agent.OpImagePull, map[string]any{"ref": ref, "auth": strings.Repeat("A", dockerapi.MaxRegistryAuth+1)})
	wantCode(t, err, agent.CodeInvalid)
	_, err = r.rawCall(agent.OpImagePull, map[string]any{"ref": ref, "auth": auth, "authx": password})
	wantCode(t, err, agent.CodeInvalid)
	clean("unknown field refusal", err.Error())

	clean("the agent, hub and Docker client logs", logs.String())
}

// ---- create: env values and bind paths ----

// captureCheck is a CheckCreate that accepts everything and keeps the bytes it
// was shown: the tests of the agent's own steps (env, bind re-resolve) do not
// depend on the policy's allowlist, which widens in step 4.
type captureCheck struct {
	mu     sync.Mutex
	bodies [][]byte
	err    func(body []byte) error
}

func (c *captureCheck) check(body []byte, _ CreateExpect) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bodies = append(c.bodies, append([]byte(nil), body...))
	if c.err != nil {
		return c.err(body)
	}
	return nil
}

func TestCreateErrorsNeverEchoEnvValues(t *testing.T) {
	const secret = `s3cret"Va<l>ue\n-xyz`
	forms := []string{secret, `s3cret\"Va<l>ue\\n-xyz`, `"s3cret\"Va<l>ue\\n-xyz"`, "s3cret"}
	logs := &syncBuf{}
	lg := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	env := []string{"API_TOKEN=" + secret, "PLAIN=hello"}
	withEnv := func() CreateArgs {
		a := goodCreate()
		a.Spec.Env = env
		return a
	}
	noValue := func(what string, err error) {
		t.Helper()
		if err == nil {
			t.Errorf("%s: no error", what)
			return
		}
		for _, f := range forms {
			if strings.Contains(err.Error(), f) {
				t.Errorf("%s: the error holds %q: %v", what, f, err)
			}
		}
	}

	// The real agent policy refuses an Env today (step 4 widens it): never with the value.
	r := newRig(t, func(d *Deps) { d.Log = lg })
	_, err := r.create(withEnv())
	wantCode(t, err, agent.CodePolicy)
	noValue("real policy", err)

	// A policy hook that echoes the value in its text (in the forms an encoder could produce).
	for name, echo := range map[string]string{
		"plain":        secret,
		"json escaped": `s3cret\"Va<l>ue\\n-xyz`,
		"quoted":       `"s3cret\"Va<l>ue\\n-xyz"`,
		"in a path":    `Env[0]=` + secret + ` is bad`,
	} {
		cc := &captureCheck{err: func([]byte) error { return errors.New("env check failed: " + echo) }}
		r := newRig(t, func(d *Deps) { d.CheckCreate, d.Log = cc.check, lg })
		_, err := r.create(withEnv())
		wantCode(t, err, agent.CodePolicy)
		noValue("hook echoing "+name, err)
	}

	// Docker's own error echoing the body.
	cc := &captureCheck{}
	r = newRig(t, func(d *Deps) { d.CheckCreate, d.Log = cc.check, lg })
	r.fd.errBody = "invalid env: API_TOKEN=" + secret
	_, err = r.create(withEnv())
	noValue("Docker error", err)

	// A conflict path and a bad request shape never print env either.
	r.fd.errBody = ""
	a := withEnv()
	a.Name = "sd-p-web-d9-a1" // name's deploy differs from the label
	_, err = r.create(a)
	wantCode(t, err, agent.CodePolicy)
	noValue("name mismatch", err)
	_, err = r.rawCall(agent.OpContainerCreate, map[string]any{"name": "sd-p-web-d1-a1", "ip": "10.250.7.2", "image_id": imgID,
		"spec": map[string]any{"Env": []string{"X=" + secret}, "Bogus": secret}})
	wantCode(t, err, agent.CodeInvalid)
	noValue("unknown key", err)

	for _, f := range forms {
		if strings.Contains(logs.String(), f) {
			t.Errorf("logs hold %q", f)
		}
	}
	// The env did reach Docker on the one create that passed: that is the point of the op.
	r.fd.errBody = ""
	if _, err := r.create(withEnv()); err != nil {
		t.Fatal(err)
	}
	if len(r.fd.createBodies) != 1 || !bytes.Contains(r.fd.createBodies[0], []byte("API_TOKEN=")) {
		t.Errorf("create bodies: %q", r.fd.createBodies)
	}
}

func TestAgentSendsTheReResolvedBindPath(t *testing.T) {
	root := t.TempDir()
	realDir := filepath.Join(root, "real")
	if err := os.Mkdir(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Fatal(err)
	}
	wantReal, err := filepath.EvalSymlinks(realDir)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	fileLink := filepath.Join(root, "filelink")
	if err := os.Symlink(file, fileLink); err != nil {
		t.Fatal(err)
	}
	mount := func(src string) dockerapi.Mount {
		return dockerapi.Mount{Type: "bind", Source: src, Target: "/data", BindOptions: &dockerapi.BindOptions{Propagation: "rprivate"}}
	}
	withMounts := func(m ...dockerapi.Mount) CreateArgs { a := goodCreate(); a.Spec.HostConfig.Mounts = m; return a }

	var seen []string
	cc := &captureCheck{}
	r := newRig(t, func(d *Deps) {
		d.CheckCreate = cc.check
		d.CheckBindSource = func(p string) error { seen = append(seen, p); return nil }
	})
	vol := dockerapi.Mount{Type: "volume", Source: volName7, Target: "/vol"}
	r.fd.volumes[volName7] = ourVol("7")
	if _, err := r.create(withMounts(mount(wantReal), vol)); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] != wantReal {
		t.Fatalf("the bind hook saw %v, want only %s", seen, wantReal)
	}
	for what, body := range map[string][]byte{"the policy check": cc.bodies[0], "Docker": r.fd.createBodies[0]} {
		if !bytes.Contains(body, []byte(`"Source":"`+wantReal+`"`)) || bytes.Contains(body, []byte(link)) {
			t.Errorf("%s got %s, want the resolved path %s and not the link", what, body, wantReal)
		}
		if !bytes.Contains(body, []byte(`"Source":"`+volName7+`"`)) {
			t.Errorf("%s: the volume mount was changed: %s", what, body)
		}
	}
	if !bytes.Equal(cc.bodies[0], r.fd.createBodies[0]) {
		t.Error("the checked bytes are not the sent bytes")
	}

	// Refusals never reach Docker.
	for name, a := range map[string]CreateArgs{
		"a link":              withMounts(mount(link)),
		"a file":              withMounts(mount(file)),
		"a link to a file":    withMounts(mount(fileLink)),
		"a missing directory": withMounts(mount(filepath.Join(root, "nope"))),
		"a relative path":     withMounts(mount("real")),
		"a comma":             withMounts(mount(realDir + ",x")),
		"a colon":             withMounts(mount(realDir + ":ro")),
		"an unclean path":     withMounts(mount(realDir + "/../real")),
	} {
		r.fd.createBodies = nil
		_, err := r.create(a)
		wantCode(t, err, agent.CodePolicy)
		if len(r.fd.createBodies) != 0 {
			t.Errorf("%s: reached Docker", name)
		}
	}

	// The hook has the last word, and the unresolved path is not what it is asked about.
	r2 := newRig(t, func(d *Deps) {
		d.CheckCreate = cc.check
		d.CheckBindSource = func(p string) error {
			if p == wantReal {
				return errors.New("under a denied path")
			}
			return nil
		}
	})
	_, err = r2.create(withMounts(mount(wantReal)))
	wantCode(t, err, agent.CodePolicy)
	if !strings.Contains(err.Error(), "denied") || len(r2.fd.createBodies) != 0 {
		t.Errorf("hook refusal: %v bodies=%d", err, len(r2.fd.createBodies))
	}

	// With no hook, bind mounts are off, whatever the path.
	r3 := newRig(t, func(d *Deps) { d.CheckCreate = cc.check })
	_, err = r3.create(withMounts(mount(realDir)))
	wantCode(t, err, agent.CodePolicy)
	if len(r3.fd.createBodies) != 0 {
		t.Error("a bind mount reached Docker with no bind hook")
	}
	// A create with no bind mount is unaffected by the missing hook.
	r3.fd.volumes[volName7] = ourVol("7")
	if _, err := r3.create(withMounts(vol)); err != nil {
		t.Fatalf("volume-only create: %v", err)
	}
}

// ---- remote agents ----

// None of the new ops is served by a remote-mode agent, and the hub refuses
// them on a remote session before opening a stream.
func TestRemoteAgentServesNoNewOp(t *testing.T) {
	newOps := []string{agent.OpVolumeEnsure, agent.OpVolumeRemove, agent.OpProjectNetworkEnsure, agent.OpNetworkRemove}
	for _, op := range newOps {
		sp, ok := agent.SpecFor(op)
		if !ok || sp.RemoteOK || sp.Timeout <= 0 {
			t.Errorf("%s: spec %+v ok=%v", op, sp, ok)
		}
	}
	r := newRig(t)
	fd := r.fd
	fd.volumes[volName7] = ourVol("7")
	fd.pnets[pnet3] = ourPNet("3", "10.250.0.0/25")
	remoteMode := attachAgentAs(t, r.deps.Docker, r.deps, hub.LocalID, agent.ModeRemote)
	remoteID := attachAgentAs(t, r.deps.Docker, r.deps, "remote1", agent.ModeLocal)

	args := map[string]any{
		agent.OpVolumeEnsure:         VolumeArgs{Name: volName7, Service: 7},
		agent.OpVolumeRemove:         VolumeArgs{Name: volName7, Service: 7},
		agent.OpProjectNetworkEnsure: ProjectNetworkArgs{Name: pnet3, Subnet: "10.250.0.0/25", Project: 3},
		agent.OpNetworkRemove:        NetworkRemoveArgs{Name: pnet3},
	}

	// A remote-mode agent (the zero Mode) given the handlers serves none of them,
	// even when the hub side is the local session that would send them.
	for _, op := range newOps {
		if _, err := remoteMode.Call(context.Background(), op, args[op], nil); err == nil {
			t.Errorf("%s: a remote-mode agent served it", op)
		}
	}
	// And a hub session that is not the local one refuses to send them.
	for _, op := range newOps {
		if _, err := remoteID.Call(context.Background(), op, args[op], nil); !errors.Is(err, hub.ErrLocalOnly) {
			t.Errorf("%s on a remote session: %v", op, err)
		}
	}
	if len(fd.calls) != 0 || fd.volumes[volName7] == nil || fd.pnets[pnet3] == nil {
		t.Errorf("Docker was reached: %v", fd.calls)
	}
}

// ---- strict decoding of the new ops ----

func TestNewOpsDecodeArgsStrictly(t *testing.T) {
	r := newRig(t)
	for _, op := range []string{agent.OpVolumeEnsure, agent.OpVolumeRemove, agent.OpProjectNetworkEnsure, agent.OpNetworkRemove} {
		for name, args := range map[string]any{
			"an unknown field": map[string]any{"name": volName7, "service": 7, "project": 3, "subnet": "10.250.0.0/25", "extra": 1},
			"a wrong type":     map[string]any{"name": 7, "service": "7"},
			"a float id":       map[string]any{"name": volName7, "service": 7.5, "project": 3.5},
			"an array":         []any{1},
			"a differing case": map[string]any{"Name": volName7, "SERVICE": 7},
			"no arguments":     nil,
			"null name":        map[string]any{"name": nil},
			"a huge id":        map[string]any{"name": volName7, "service": int64(1) << 62, "project": int64(1) << 62},
			"a negative id":    map[string]any{"name": volName7, "service": -7, "project": -3},
			"an overlong name": map[string]any{"name": strings.Repeat("a", 5000), "service": 7, "project": 3},
		} {
			_, err := r.rawCall(op, args)
			if !IsCode(err, agent.CodeInvalid) && !IsCode(err, agent.CodePolicy) {
				t.Errorf("%s with %s: %v", op, name, err)
			}
		}
	}
	if len(r.fd.calls) != 0 {
		t.Errorf("Docker was called: %v", r.fd.calls)
	}
}

// authFor builds an X-Registry-Auth value for a serveraddress.
func authFor(server string) string {
	return base64.URLEncoding.EncodeToString([]byte(`{"username":"u","password":"pw-Sentinel-98765","serveraddress":"` + server + `"}`))
}

func TestPullAuthIsTiedToTheImagesRegistry(t *testing.T) {
	r := newRig(t)
	for _, ref := range []string{"registry.example/app:1", "reg.example:5000/team/app:1", "nginx:1", "library/nginx:1", "someone/app:1"} {
		r.fd.addImage(ref, imgID)
	}
	ok := []struct{ ref, server string }{
		{"registry.example/app:1", "registry.example"},
		{"registry.example/app:1", "https://registry.example/v2/"},
		{"registry.example/app:1", "REGISTRY.example"},
		{"reg.example:5000/team/app:1", "reg.example:5000"},
		{"nginx:1", "https://index.docker.io/v1/"},
		{"library/nginx:1", "index.docker.io"},
		{"someone/app:1", "docker.io"},
		{"someone/app:1", "registry-1.docker.io"},
	}
	for _, c := range ok {
		if _, err := r.cl.ImagePullAuth(ctx5(t), c.ref, authFor(c.server), false, 0, nil); err != nil {
			t.Errorf("%s with %s: %v", c.ref, c.server, err)
		}
	}
	r.fd.pullAuths = nil
	refused := []struct{ ref, server string }{
		{"registry.example/app:1", "evil.example"},
		{"registry.example/app:1", "registry.example.evil.example"},
		{"registry.example/app:1", "registry.example:5000"},
		{"reg.example:5000/team/app:1", "reg.example"},
		{"nginx:1", "registry.example"},
		{"registry.example/app:1", "https://index.docker.io/v1/"},
		{"registry.example/app:1", ""},
	}
	for _, c := range refused {
		_, err := r.cl.ImagePullAuth(ctx5(t), c.ref, authFor(c.server), false, 0, nil)
		if !IsCode(err, agent.CodePolicy) && !IsCode(err, agent.CodeInvalid) {
			t.Errorf("%s with %q: %v", c.ref, c.server, err)
		} else if strings.Contains(err.Error(), "pw-Sentinel") || strings.Contains(err.Error(), c.server+"\"") {
			t.Errorf("echoed: %v", err)
		}
	}
	// Not JSON, or JSON with no serveraddress.
	for _, a := range []string{base64.URLEncoding.EncodeToString([]byte("not json")), base64.URLEncoding.EncodeToString([]byte(`{"username":"u"}`))} {
		_, err := r.cl.ImagePullAuth(ctx5(t), "registry.example/app:1", a, false, 0, nil)
		wantCode(t, err, agent.CodeInvalid)
	}
	if len(r.fd.pullAuths) != 0 {
		t.Errorf("a refused credential reached Docker: %d pulls", len(r.fd.pullAuths))
	}
}

func TestCreateRefusesAnyMountTypeButVolumeAndBind(t *testing.T) {
	cc := &captureCheck{}
	r := newRig(t, func(d *Deps) { d.CheckCreate = cc.check; d.CheckBindSource = func(string) error { return nil } })
	for _, typ := range []string{"tmpfs", "npipe", "cluster", "image", "", "Volume", "BIND"} {
		a := goodCreate()
		a.Spec.HostConfig.Mounts = []dockerapi.Mount{{Type: typ, Source: "x", Target: "/t"}}
		_, err := r.create(a)
		wantCode(t, err, agent.CodePolicy)
	}
	if len(r.fd.createBodies) != 0 {
		t.Error("a mount of another type reached Docker")
	}
}

func TestVolumeOwnershipCountsOnlyServerdockLabels(t *testing.T) {
	// ourLabels keeps serverdock.* labels only, so a foreign label beside our three
	// does not make a volume foreign; an extra serverdock.* label does (tested above).
	r := newRig(t)
	v := ourVol("7")
	v.Labels["com.example.note"] = "x"
	r.fd.volumes[volName7] = v
	if _, err := r.cl.VolumeEnsure(ctx5(t), volName7, 7); err != nil {
		t.Fatal(err)
	}
}

func TestVolumeRemoveOpBudgetCoversTheClientTimeout(t *testing.T) {
	sp, _ := agent.SpecFor(agent.OpVolumeRemove)
	if sp.Timeout < dockerapi.VolumeRemoveTimeout+30*time.Second {
		t.Errorf("op budget %v does not cover inspect + %v", sp.Timeout, dockerapi.VolumeRemoveTimeout)
	}
}

// Docker would create an unlabelled volume for a name that does not exist, and
// would mount one that is not ours. The agent inspects every volume mount and
// runs the ownership check before it calls Docker (plan 0005 step 4).
func TestCreateChecksVolumeOwnershipBeforeDocker(t *testing.T) {
	other7 := policy.VolumeDockerName(testInstance, 7, "other")
	withVol := func(name string) CreateArgs {
		a := goodCreate()
		a.Spec.HostConfig.Mounts = []dockerapi.Mount{{Type: "volume", Source: name, Target: "/vol"}}
		return a
	}
	type tc struct {
		name  string
		setup func(r *rig)
		args  CreateArgs
		code  string
	}
	for _, c := range []tc{
		{"missing volume", func(r *rig) {}, withVol(volName7), agent.CodeNotFound},
		{"another driver", func(r *rig) { v := ourVol("7"); v.Driver = "nfs"; r.fd.volumes[volName7] = v }, withVol(volName7), agent.CodeRefusedUnowned},
		{"driver options", func(r *rig) {
			v := ourVol("7")
			v.Options = map[string]string{"type": "tmpfs"}
			r.fd.volumes[volName7] = v
		}, withVol(volName7), agent.CodeRefusedUnowned},
		{"no labels", func(r *rig) { v := ourVol("7"); v.Labels = nil; r.fd.volumes[volName7] = v }, withVol(volName7), agent.CodeRefusedUnowned},
		{"another service's label", func(r *rig) { r.fd.volumes[volName7] = ourVol("9") }, withVol(volName7), agent.CodeRefusedUnowned},
		{"another install's label", func(r *rig) {
			v := ourVol("7")
			v.Labels[LabelInstance] = strings.Repeat("f", 32)
			r.fd.volumes[volName7] = v
		}, withVol(volName7), agent.CodeRefusedUnowned},
		{"an extra serverdock label", func(r *rig) {
			v := ourVol("7")
			v.Labels["serverdock.extra"] = "1"
			r.fd.volumes[volName7] = v
		}, withVol(volName7), agent.CodeRefusedUnowned},
		{"a volume of another service by name", func(r *rig) {
			n := policy.VolumeDockerName(testInstance, 9, "data")
			r.fd.volumes[n] = ourVol("9")
		}, withVol(policy.VolumeDockerName(testInstance, 9, "data")), agent.CodePolicy},
		{"a foreign name", func(r *rig) { r.fd.volumes["mydata"] = ourVol("7") }, withVol("mydata"), agent.CodePolicy},
		{"a lookalike service id", func(r *rig) {
			n := policy.VolumeDockerName(testInstance, 70, "data")
			r.fd.volumes[n] = ourVol("70")
		}, withVol(policy.VolumeDockerName(testInstance, 70, "data")), agent.CodePolicy},
		{"the second of two volumes", func(r *rig) { r.fd.volumes[volName7] = ourVol("7") }, func() CreateArgs {
			a := withVol(volName7)
			a.Spec.HostConfig.Mounts = append(a.Spec.HostConfig.Mounts, dockerapi.Mount{Type: "volume", Source: other7, Target: "/two"})
			return a
		}(), agent.CodeNotFound},
	} {
		r := newRig(t)
		c.setup(r)
		_, err := r.create(c.args)
		wantCode(t, err, c.code)
		if n := r.fd.called("POST /containers/create"); n != 0 {
			t.Errorf("%s: Docker was asked to create (%d)", c.name, n)
		}
		if n := r.fd.called("POST /volumes/create"); n != 0 {
			t.Errorf("%s: a volume was created", c.name)
		}
	}
	// Ours, for this service: it goes through, and the volume is left as it was.
	r := newRig(t)
	r.fd.volumes[volName7] = ourVol("7")
	r.fd.volumes[other7] = ourVol("7")
	a := withVol(volName7)
	a.Spec.HostConfig.Mounts = append(a.Spec.HostConfig.Mounts, dockerapi.Mount{Type: "volume", Source: other7, Target: "/two", ReadOnly: true})
	if _, err := r.create(a); err != nil {
		t.Fatal(err)
	}
	if n := r.fd.called("POST /containers/create"); n != 1 {
		t.Fatalf("create calls: %d", n)
	}
	if n := r.fd.called("POST /volumes/create"); n != 0 {
		t.Error("a volume was created")
	}
}

// The create check also refuses what the agent's ownership check would let
// through: a bind source that is a volume name, a second mount type, and
// BindOptions that are not rprivate.
func TestCreateRefusesBindPropagationOtherThanRprivate(t *testing.T) {
	root := t.TempDir()
	r := newRig(t, func(d *Deps) { d.CheckBindSource = func(string) error { return nil } })
	for _, p := range []string{"shared", "rshared", "slave", "rslave", "private", ""} {
		a := goodCreate()
		a.Spec.HostConfig.Mounts = []dockerapi.Mount{{Type: "bind", Source: root, Target: "/d", BindOptions: &dockerapi.BindOptions{Propagation: p}}}
		_, err := r.create(a)
		wantCode(t, err, agent.CodePolicy)
	}
	if n := r.fd.called("POST /containers/create"); n != 0 {
		t.Errorf("Docker was asked to create %d times", n)
	}
	a := goodCreate()
	a.Spec.HostConfig.Mounts = []dockerapi.Mount{{Type: "bind", Source: root, Target: "/d"}}
	if _, err := r.create(a); err != nil {
		t.Errorf("a bind with no BindOptions: %v", err)
	}
}

// BindCheck is asked once for each create, however many bind mounts it has (so
// Docker's data root is read once, not once per mount), and it takes the place of
// CheckBindSource. A BindCheck that returns nothing refuses every bind.
func TestBindCheckRunsOncePerCreate(t *testing.T) {
	root := t.TempDir()
	var dirs []string
	for _, n := range []string{"a", "b", "c"} {
		d := filepath.Join(root, n)
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
		real, err := filepath.EvalSymlinks(d)
		if err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, real)
	}
	mount := func(src, target string) dockerapi.Mount {
		return dockerapi.Mount{Type: "bind", Source: src, Target: target, BindOptions: &dockerapi.BindOptions{Propagation: "rprivate"}}
	}
	cc := &captureCheck{}
	began, judged := 0, 0
	r := newRig(t, func(d *Deps) {
		d.CheckCreate = cc.check
		d.CheckBindSource = func(string) error { t.Error("CheckBindSource ran although BindCheck is set"); return nil }
		d.BindCheck = func() func(string) error {
			began++
			return func(string) error { judged++; return nil }
		}
	})
	a := goodCreate()
	a.Spec.HostConfig.Mounts = []dockerapi.Mount{mount(dirs[0], "/a"), mount(dirs[1], "/b"), mount(dirs[2], "/c")}
	if _, err := r.create(a); err != nil {
		t.Fatal(err)
	}
	if began != 1 || judged != 3 {
		t.Errorf("BindCheck began %d times and judged %d sources, want 1 and 3", began, judged)
	}
	// A create with no bind mount never asks.
	began = 0
	if _, err := r.create(goodCreate()); err != nil {
		t.Fatal(err)
	}
	if began != 0 {
		t.Errorf("BindCheck began for a create with no bind mount")
	}
	// A BindCheck with no check refuses.
	r2 := newRig(t, func(d *Deps) {
		d.CheckCreate = cc.check
		d.BindCheck = func() func(string) error { return nil }
	})
	_, err := r2.create(a)
	wantCode(t, err, agent.CodePolicy)
	if len(r2.fd.createBodies) != 0 {
		t.Error("a bind mount reached Docker without a check")
	}
}
