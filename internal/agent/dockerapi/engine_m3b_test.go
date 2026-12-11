package dockerapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// The M3a create body, byte for byte: the M3b fields are omitempty, so a spec
// that does not use them marshals exactly as before.
const m3aCreateGolden = `{"Image":"sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","Labels":{"serverdock.managed":"1"},"ExposedPorts":{"8080/tcp":{}},"HostConfig":{"RestartPolicy":{"Name":"unless-stopped"},"LogConfig":{"Type":"local","Config":{"max-file":"3","max-size":"10m"}},"NetworkMode":"serverdock-aabbccdd","PidsLimit":4096},"NetworkingConfig":{"EndpointsConfig":{"serverdock-aabbccdd":{"IPAMConfig":{"IPv4Address":"10.250.0.2"}}}}}`

func TestM3aCreateBodyIsByteIdentical(t *testing.T) {
	b, err := goodSpec().Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != m3aCreateGolden {
		t.Fatalf("the M3a create body changed:\n got %s\nwant %s", b, m3aCreateGolden)
	}
}

func fullSpec() CreateSpec {
	s := goodSpec()
	s.Env = []string{"A=1", "SD_ENV=production"}
	s.HostConfig.Mounts = []Mount{
		{Type: "volume", Source: "sd-aabbccdd-s7-data", Target: "/data"},
		{Type: "bind", Source: "/srv/b", Target: "/b", ReadOnly: true, BindOptions: &BindOptions{Propagation: "rprivate"}},
	}
	s.HostConfig.Memory = 256 << 20
	s.HostConfig.MemorySwap = 256 << 20
	s.HostConfig.NanoCpus = 500_000_000
	s.HostConfig.SecurityOpt = []string{"no-new-privileges:true"}
	s.NetworkingConfig.EndpointsConfig["serverdock-aabbccdd-p3"] = EndpointConfig{Aliases: []string{"api"}}
	return s
}

func TestCreateBodyWithEveryM3bField(t *testing.T) {
	b, err := fullSpec().Marshal()
	if err != nil {
		t.Fatal(err)
	}
	var tree map[string]any
	if err := json.Unmarshal(b, &tree); err != nil {
		t.Fatal(err)
	}
	hc := tree["HostConfig"].(map[string]any)
	for _, k := range []string{"Mounts", "Memory", "MemorySwap", "NanoCpus", "SecurityOpt"} {
		if _, ok := hc[k]; !ok {
			t.Errorf("HostConfig.%s is missing", k)
		}
	}
	if _, ok := tree["Env"]; !ok {
		t.Error("Env is missing")
	}
	eps := tree["NetworkingConfig"].(map[string]any)["EndpointsConfig"].(map[string]any)
	if len(eps) != 2 {
		t.Fatalf("endpoints: %v", eps)
	}
	proj := eps["serverdock-aabbccdd-p3"].(map[string]any)
	if len(proj) != 1 || len(proj["Aliases"].([]any)) != 1 || proj["Aliases"].([]any)[0] != "api" {
		t.Errorf("the project endpoint must carry Aliases only: %v", proj)
	}
	app := eps[otherN].(map[string]any)
	if len(app) != 1 || app["IPAMConfig"] == nil {
		t.Errorf("the app endpoint must carry IPAMConfig only: %v", app)
	}
	// A bind mount holds exactly these keys; a volume mount has no BindOptions.
	mounts := hc["Mounts"].([]any)
	if m := mounts[0].(map[string]any); len(m) != 3 {
		t.Errorf("volume mount keys: %v", m)
	}
	if m := mounts[1].(map[string]any); len(m) != 5 || m["BindOptions"].(map[string]any)["Propagation"] != "rprivate" {
		t.Errorf("bind mount keys: %v", m)
	}
	// And it decodes back, as the agent does with the hub's args.
	var back CreateSpec
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if b2, _ := back.Marshal(); !bytes.Equal(b, b2) {
		t.Errorf("round trip changed the body:\n%s\n%s", b, b2)
	}
}

func TestCreateErrorsNeverEchoEnvValues(t *testing.T) {
	ctx := context.Background()
	spec := fullSpec()
	spec.Env = []string{"DB_PASSWORD=hunter2-hunter2", "PLAIN=ab"}
	// The daemon echoes the value in its error.
	c, _ := startEngine(t, reply(400, `{"message":"invalid env DB_PASSWORD=hunter2-hunter2 and hunter2-hunter2"}`))
	_, err := c.ContainerCreate(ctx, "n", spec, okVerify)
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("daemon error: %v", err)
	}
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 400 {
		t.Errorf("the error lost its type: %v", err)
	}
	// A check that quotes the body.
	_, err = c.ContainerCreate(ctx, "n", spec, func(b []byte) error { return errors.New("bad body " + string(b)) })
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("verify error: %v", err)
	}
}

func TestVolumeMethods(t *testing.T) {
	ctx := context.Background()
	t.Run("create sends the local driver, the labels and no options", func(t *testing.T) {
		c, e := startEngine(t, reply(201, `{"Name":"sd-a-s1-data","Driver":"local","Labels":{"serverdock.managed":"1","other":"x"}}`))
		v, err := c.VolumeCreate(ctx, "sd-a-s1-data", map[string]string{"serverdock.managed": "1"})
		if err != nil {
			t.Fatal(err)
		}
		r := e.last()
		if r.Method != "POST" || r.Path != "/volumes/create" {
			t.Fatalf("%s %s", r.Method, r.Path)
		}
		if got := string(r.Body); got != `{"Name":"sd-a-s1-data","Driver":"local","Labels":{"serverdock.managed":"1"}}` {
			t.Fatalf("body %s", got)
		}
		if v.Driver != "local" || v.HasOptions || v.Labels["serverdock.managed"] != "1" || len(v.Labels) != 1 {
			t.Errorf("%+v", v)
		}
	})
	t.Run("inspect reports a driver, options and dropped labels", func(t *testing.T) {
		c, e := startEngine(t, reply(200, `{"Name":"v1","Driver":"nfs","Options":{"o":"addr=x"},"Labels":{"serverdock.k":"bad\u001bvalue"}}`))
		v, err := c.VolumeInspect(ctx, "v1")
		if err != nil || v.Driver != "nfs" || !v.HasOptions || !v.LabelsDropped {
			t.Fatalf("%+v %v", v, err)
		}
		if r := e.last(); r.Method != "GET" || r.Path != "/volumes/v1" {
			t.Errorf("%s %s", r.Method, r.Path)
		}
	})
	t.Run("an answer for another volume is refused", func(t *testing.T) {
		c, _ := startEngine(t, reply(200, `{"Name":"other","Driver":"local"}`))
		if _, err := c.VolumeInspect(ctx, "v1"); err == nil {
			t.Fatal("accepted")
		}
	})
	t.Run("remove never forces and maps in use to a conflict", func(t *testing.T) {
		c, e := startEngine(t, reply(409, `{"message":"volume is in use - [abc]"}`))
		err := c.VolumeRemove(ctx, "v1")
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("%v", err)
		}
		if r := e.last(); r.Method != "DELETE" || r.Path != "/volumes/v1" || r.Query != "force=0" {
			t.Errorf("%s %s ?%s", r.Method, r.Path, r.Query)
		}
	})
	t.Run("inputs are validated before any request", func(t *testing.T) {
		c, e := startEngine(t, reply(200, `{}`))
		for _, bad := range []string{"", "a b", "../x", "a/b", "-x", strings.Repeat("a", 129)} {
			if _, err := c.VolumeCreate(ctx, bad, map[string]string{"a": "b"}); err == nil {
				t.Errorf("create accepted %q", bad)
			}
			if _, err := c.VolumeInspect(ctx, bad); err == nil {
				t.Errorf("inspect accepted %q", bad)
			}
			if c.VolumeRemove(ctx, bad) == nil {
				t.Errorf("remove accepted %q", bad)
			}
		}
		if _, err := c.VolumeCreate(ctx, "v1", nil); err == nil {
			t.Error("create without labels")
		}
		if e.count() != 0 {
			t.Fatal("a request was sent")
		}
	})
}

const netID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func TestNetworkRemoveInspectsThenRemovesByFullIDAndNeverForces(t *testing.T) {
	ctx := context.Background()
	t.Run("removes by the full id", func(t *testing.T) {
		c, e := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "DELETE" {
				w.WriteHeader(204)
				return
			}
			io.WriteString(w, strings.Replace(netInspectJSON(otherN, "10.250.0.0/25", nil), `"nid"`, `"`+netID+`"`, 1))
		})
		if err := rmNet(ctx, c, otherN); err != nil {
			t.Fatal(err)
		}
		r := e.last()
		if r.Method != "DELETE" || r.Path != "/networks/"+netID || r.Query != "" {
			t.Fatalf("%s %s ?%s", r.Method, r.Path, r.Query)
		}
	})
	t.Run("an endpoint still connected is a conflict (403 active endpoints, and 409)", func(t *testing.T) {
		c, _ := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "DELETE" {
				w.WriteHeader(403)
				io.WriteString(w, `{"message":"error while removing network: network x has active endpoints"}`)
				return
			}
			io.WriteString(w, strings.Replace(netInspectJSON(otherN, "10.250.0.0/25", nil), `"nid"`, `"`+netID+`"`, 1))
		})
		var ae *APIError
		err := rmNet(ctx, c, otherN)
		if !errors.Is(err, ErrConflict) || !errors.As(err, &ae) || ae.Status != 403 || !strings.Contains(err.Error(), "active endpoints") {
			t.Fatalf("an in-use network must be ErrConflict with the Engine's text: %v", err)
		}
		// Any other 403 stays a plain API error.
		c3, _ := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "DELETE" {
				w.WriteHeader(403)
				io.WriteString(w, `{"message":"bridge is a pre-defined network and cannot be removed"}`)
				return
			}
			io.WriteString(w, strings.Replace(netInspectJSON(otherN, "10.250.0.0/25", nil), `"nid"`, `"`+netID+`"`, 1))
		})
		if err := rmNet(ctx, c3, otherN); errors.Is(err, ErrConflict) || !errors.As(err, &ae) {
			t.Fatalf("%v", err)
		}
		c2, _ := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "DELETE" {
				w.WriteHeader(409)
				io.WriteString(w, `{"message":"in use"}`)
				return
			}
			io.WriteString(w, strings.Replace(netInspectJSON(otherN, "10.250.0.0/25", nil), `"nid"`, `"`+netID+`"`, 1))
		})
		if err := rmNet(ctx, c2, otherN); !errors.Is(err, ErrConflict) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("a name that matches only an id prefix removes nothing", func(t *testing.T) {
		c, e := startEngine(t, reply(200, netInspectJSON("some-other-name", "10.250.0.0/25", nil)))
		if err := rmNet(ctx, c, otherN); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%v", err)
		}
		if e.last().Method != "GET" {
			t.Fatal("sent a delete")
		}
	})
	t.Run("a missing network is not found; a bad id from the daemon is refused", func(t *testing.T) {
		c, _ := startEngine(t, reply(404, `{"message":"x"}`))
		if err := rmNet(ctx, c, otherN); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%v", err)
		}
		c2, e2 := startEngine(t, reply(200, netInspectJSON(otherN, "10.250.0.0/25", nil))) // id "nid"
		if err := rmNet(ctx, c2, otherN); err == nil {
			t.Fatal("removed by a short id")
		}
		if e2.last().Method != "GET" {
			t.Fatal("sent a delete")
		}
	})
}

func projInspectJSON(name, subnet string, labels map[string]string, internal bool, opts string) string {
	l, _ := json.Marshal(labels)
	in := "false"
	if internal {
		in = "true"
	}
	return `{"Id":"` + netID + `","Name":"` + name + `","Driver":"bridge","Internal":` + in + `,"Options":{` + opts + `},"Labels":` + string(l) + `,"IPAM":{"Config":[{"Subnet":"` + subnet + `","Gateway":"10.250.0.1"}]}}`
}

func TestProjectNetworkEnsure(t *testing.T) {
	ctx := context.Background()
	ours := map[string]string{"serverdock.instance": "abc", "serverdock.project": "3"}
	spec := ProjectNetworkSpec{Name: otherN + "-p3", Subnet: "10.250.0.0/25", Labels: ours}
	t.Run("creates an internal bridge with the subnet and the labels", func(t *testing.T) {
		created := false
		c, e := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == "GET" && !created:
				http.NotFound(w, r)
			case r.Method == "POST":
				created = true
				w.WriteHeader(201)
				io.WriteString(w, `{"Id":"`+netID+`"}`)
			default:
				io.WriteString(w, projInspectJSON(spec.Name, "10.250.0.0/25", ours, true, ""))
			}
		})
		info, err := c.ProjectNetworkEnsure(ctx, spec)
		if err != nil || !info.Internal || info.Subnet != "10.250.0.0/25" {
			t.Fatalf("%+v %v", info, err)
		}
		var post recorded
		for _, r := range e.reqs {
			if r.Method == "POST" {
				post = r
			}
		}
		want := `{"Name":"` + spec.Name + `","Driver":"bridge","IPAM":{"Driver":"default","Config":[{"Subnet":"10.250.0.0/25"}]},"Options":{},"Labels":{"serverdock.instance":"abc","serverdock.project":"3"},"Internal":true}`
		if post.Path != "/networks/create" || string(post.Body) != want {
			t.Fatalf("%s\n%s", post.Body, want)
		}
	})
	t.Run("idempotent", func(t *testing.T) {
		c, e := startEngine(t, reply(200, projInspectJSON(spec.Name, "10.250.0.0/25", ours, true, "")))
		for i := 0; i < 2; i++ {
			if _, err := c.ProjectNetworkEnsure(ctx, spec); err != nil {
				t.Fatal(err)
			}
		}
		for _, r := range e.reqs {
			if r.Method != "GET" {
				t.Fatalf("unexpected %s", r.Method)
			}
		}
	})
	refuse := func(name string, body string, want error) {
		t.Run(name, func(t *testing.T) {
			c, e := startEngine(t, reply(200, body))
			if _, err := c.ProjectNetworkEnsure(ctx, spec); !errors.Is(err, want) {
				t.Fatalf("%v", err)
			}
			if e.last().Method != "GET" {
				t.Fatal("touched the network")
			}
		})
	}
	refuse("foreign labels", projInspectJSON(spec.Name, "10.250.0.0/25", map[string]string{"x": "y"}, true, ""), ErrForeignNetwork)
	refuse("another project", projInspectJSON(spec.Name, "10.250.0.0/25", map[string]string{"serverdock.instance": "abc", "serverdock.project": "4"}, true, ""), ErrForeignNetwork)
	refuse("another subnet", projInspectJSON(spec.Name, "10.250.0.128/25", ours, true, ""), ErrSubnetMismatch)
	refuse("not internal", projInspectJSON(spec.Name, "10.250.0.0/25", ours, false, ""), ErrNetworkSettings)
	refuse("nat-unprotected", projInspectJSON(spec.Name, "10.250.0.0/25", ours, true, `"com.docker.network.bridge.gateway_mode_ipv4":"nat-unprotected"`), ErrNetworkSettings)
	refuse("routed v6", strings.Replace(projInspectJSON(spec.Name, "10.250.0.0/25", ours, true, `"com.docker.network.bridge.gateway_mode_ipv6":"routed"`), `"Driver":"bridge",`, `"Driver":"bridge","EnableIPv6":true,`, 1), ErrNetworkSettings)
	t.Run("nat is accepted and bad specs send nothing", func(t *testing.T) {
		c, e := startEngine(t, reply(200, projInspectJSON(spec.Name, "10.250.0.0/25", ours, true, `"com.docker.network.bridge.gateway_mode_ipv4":"nat"`)))
		if _, err := c.ProjectNetworkEnsure(ctx, spec); err != nil {
			t.Fatal(err)
		}
		n := e.count()
		for _, s := range []ProjectNetworkSpec{
			{Name: "bad name", Subnet: "10.250.0.0/25", Labels: ours},
			{Name: spec.Name, Subnet: "10.250.0.5/25", Labels: ours},
			{Name: spec.Name, Subnet: "10.250.0.0/25"},
		} {
			if _, err := c.ProjectNetworkEnsure(ctx, s); err == nil {
				t.Errorf("accepted %+v", s)
			}
		}
		if e.count() != n {
			t.Fatal("a request was sent")
		}
	})
	t.Run("a create that loses a race re-inspects; an overlap is typed", func(t *testing.T) {
		var gets int
		c, _ := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" {
				w.WriteHeader(409)
				io.WriteString(w, `{"message":"exists"}`)
				return
			}
			if gets++; gets == 1 {
				http.NotFound(w, r)
				return
			}
			io.WriteString(w, projInspectJSON(spec.Name, "10.250.0.0/25", ours, true, ""))
		})
		if _, err := c.ProjectNetworkEnsure(ctx, spec); err != nil {
			t.Fatal(err)
		}
		c2, _ := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "GET" {
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(403)
			io.WriteString(w, `{"message":"Pool overlaps with other one on this address space"}`)
		})
		if _, err := c2.ProjectNetworkEnsure(ctx, spec); !errors.Is(err, ErrSubnetOverlap) {
			t.Fatalf("%v", err)
		}
	})
}

func TestNetworkSubnetsReturnsOurLabelsOnly(t *testing.T) {
	c, _ := startEngine(t, reply(200, `[
		{"Id":"n1","Name":"a","Labels":{"serverdock.instance":"abc","serverdock.project":"3","com.example":"x"},"IPAM":{"Config":[{"Subnet":"10.250.0.0/25"}]}},
		{"Id":"n2","Name":"b","Labels":null,"IPAM":{"Config":[]}},
		{"Id":"n3","Name":"c","Labels":{"serverdock.project":"3\u001b"},"IPAM":{"Config":[]}}]`))
	got, err := c.NetworkSubnets(context.Background())
	if err != nil || len(got) != 3 {
		t.Fatalf("%+v %v", got, err)
	}
	if l := got[0].Labels; len(l) != 2 || l["serverdock.project"] != "3" || l["serverdock.instance"] != "abc" || got[0].LabelsDropped {
		t.Errorf("%+v", got[0])
	}
	if len(got[1].Labels) != 0 || got[1].LabelsDropped {
		t.Errorf("%+v", got[1])
	}
	if !got[2].LabelsDropped || len(got[2].Labels) != 0 {
		t.Errorf("an unclean serverdock.* label must be reported dropped: %+v", got[2])
	}
}

// NetworkSubnets stays IPv4-only (subnet choice depends on it); the all-families variant
// also returns the IPv6 IPAM subnets, which the domain check must never probe into.
func TestNetworkSubnetsAllFamiliesAddsIPv6(t *testing.T) {
	body := `[{"Id":"n1","Name":"a","IPAM":{"Config":[{"Subnet":"10.250.0.0/25"},{"Subnet":"2a00:1450:4001:1234::/64"},{"Subnet":"not a prefix"}]}}]`
	c, _ := startEngine(t, reply(200, body))
	v4, err := c.NetworkSubnets(context.Background())
	if err != nil || len(v4) != 1 || len(v4[0].Subnets) != 1 || len(v4[0].Subnets6) != 0 {
		t.Fatalf("%+v %v", v4, err)
	}
	c2, _ := startEngine(t, reply(200, body))
	all, err := c2.NetworkSubnetsAllFamilies(context.Background())
	if err != nil || len(all) != 1 || len(all[0].Subnets) != 1 || len(all[0].Subnets6) != 1 || all[0].Subnets6[0].String() != "2a00:1450:4001:1234::/64" {
		t.Fatalf("%+v %v", all, err)
	}
}

func TestNetworkEnsureRefusesNatUnprotected(t *testing.T) {
	ctx := context.Background()
	ours := map[string]string{"serverdock.instance": "abc"}
	spec := NetworkSpec{Name: otherN, Subnet: "10.250.0.0/24", Labels: ours}
	base := netInspectJSON(otherN, "10.250.0.0/24", ours)
	withOpt := func(opt, val string) string {
		return strings.Replace(base, `"Options":{`, `"Options":{"com.docker.network.bridge.`+opt+`":"`+val+`",`, 1)
	}
	v6 := func(body string) string {
		return strings.Replace(body, `"Driver":"bridge",`, `"Driver":"bridge","EnableIPv6":true,`, 1)
	}
	for name, body := range map[string]string{
		"v4 nat-unprotected": withOpt("gateway_mode_ipv4", "nat-unprotected"),
		"v6 nat-unprotected": v6(withOpt("gateway_mode_ipv6", "nat-unprotected")),
		"v4 routed":          withOpt("gateway_mode_ipv4", "routed"),
		"v4 isolated":        withOpt("gateway_mode_ipv4", "isolated"),
	} {
		c, e := startEngine(t, reply(200, body))
		_, err := c.NetworkEnsure(ctx, spec)
		if !errors.Is(err, ErrGatewayMode) || !errors.Is(err, ErrNetworkSettings) {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if e.last().Method != "GET" {
			t.Errorf("%s: touched the network", name)
		}
		// Short, and it keeps the pointer to the recovery steps; the steps are in the docs.
		msg := strings.TrimPrefix(err.Error(), "dockerapi: ")
		if len(msg) > 240 || !strings.HasSuffix(msg, GatewayModeDocs) || !strings.Contains(msg, otherN) || !strings.Contains(msg, "LAN") {
			t.Errorf("%s: %d bytes: %q", name, len(msg), msg)
		}
	}
	// The IPv6 mode is ignored when the network has IPv6 off; nat and unset are fine.
	c0, _ := startEngine(t, reply(200, withOpt("gateway_mode_ipv6", "nat-unprotected")))
	if _, err := c0.NetworkEnsure(ctx, spec); err != nil {
		t.Errorf("an IPv6 mode on a network with IPv6 off was refused: %v", err)
	}
	for _, ok := range []string{"nat", ""} {
		c, _ := startEngine(t, reply(200, withOpt("gateway_mode_ipv4", ok)))
		if _, err := c.NetworkEnsure(ctx, spec); err != nil {
			t.Errorf("mode %q refused: %v", ok, err)
		}
	}
	// The longest message stays under what a boot reason keeps (240).
	long := NetworkSpec{Name: strings.Repeat("n", 64), Subnet: "10.250.0.0/24", Labels: ours}
	cl, _ := startEngine(t, reply(200, strings.Replace(netInspectJSON(long.Name, "10.250.0.0/24", ours), `"Options":{`, `"Options":{"com.docker.network.bridge.gateway_mode_ipv4":"`+strings.Repeat("m", 40)+`",`, 1)))
	_, err := cl.NetworkEnsure(ctx, long)
	if msg := strings.TrimPrefix(fmt.Sprint(err), "dockerapi: "); len(msg) > 240 || !strings.HasSuffix(msg, GatewayModeDocs) {
		t.Errorf("longest message %d bytes: %q", len(msg), msg)
	}
}

// A new network asks for the nat mode itself on an engine that knows the option,
// so a daemon-wide default-network-opts cannot make a fresh install refuse its own
// network; an older engine gets the body it always got.
func TestNetworkCreateSetsTheGatewayModeOnlyOnAPI148(t *testing.T) {
	ctx := context.Background()
	ours := map[string]string{"serverdock.instance": "abc", "serverdock.project": "3"}
	create := func(api string, project bool) []byte {
		created := false
		c, e := startEngineAPI(t, api, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == "GET" && !created:
				http.NotFound(w, r)
			case r.Method == "POST":
				created = true
				w.WriteHeader(201)
				io.WriteString(w, `{"Id":"`+netID+`"}`)
			case project:
				io.WriteString(w, projInspectJSON(otherN+"-p3", "10.250.0.0/25", ours, true, ""))
			default:
				io.WriteString(w, netInspectJSON(otherN, "10.250.0.0/24", ours))
			}
		})
		var err error
		if project {
			_, err = c.ProjectNetworkEnsure(ctx, ProjectNetworkSpec{Name: otherN + "-p3", Subnet: "10.250.0.0/25", Labels: ours})
		} else {
			_, err = c.NetworkEnsure(ctx, NetworkSpec{Name: otherN, Subnet: "10.250.0.0/24", Labels: ours})
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range e.reqs {
			if r.Method == "POST" {
				return r.Body
			}
		}
		t.Fatal("no create")
		return nil
	}
	const nat = `"com.docker.network.bridge.gateway_mode_ipv4":"nat","com.docker.network.bridge.gateway_mode_ipv6":"nat"`
	for _, project := range []bool{false, true} {
		old := string(create("1.45", project))
		if strings.Contains(old, "gateway_mode") {
			t.Errorf("project=%v: an engine before API 1.48 got the option: %s", project, old)
		}
		newer := string(create("1.48", project))
		if !strings.Contains(newer, nat) {
			t.Errorf("project=%v: API 1.48 body lacks the nat mode: %s", project, newer)
		}
	}
	// The pre-28 app network body is exactly what M3a sent.
	want := `{"Name":"` + otherN + `","Driver":"bridge","IPAM":{"Driver":"default","Config":[{"Subnet":"10.250.0.0/24","IPRange":"10.250.0.192/26","Gateway":"10.250.0.1"}]},"Options":{"com.docker.network.bridge.enable_icc":"false"},"Labels":{"serverdock.instance":"abc","serverdock.project":"3"}}`
	if got := string(create("1.45", false)); got != want {
		t.Errorf("the pre-28 app network body changed:\n got %s\nwant %s", got, want)
	}
}

func TestProjectNetworkLostCreateThenGoneIsAConflict(t *testing.T) {
	ours := map[string]string{"serverdock.instance": "abc"}
	c, _ := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			w.WriteHeader(409)
			io.WriteString(w, `{"message":"exists"}`)
			return
		}
		http.NotFound(w, r)
	})
	_, err := c.ProjectNetworkEnsure(context.Background(), ProjectNetworkSpec{Name: otherN + "-p3", Subnet: "10.250.0.0/25", Labels: ours})
	if !errors.Is(err, ErrConflict) || errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "try again") {
		t.Fatalf("%v", err)
	}
}

// A 3xx is not followed, so a request header (X-Registry-Auth) goes to one place only.
func TestRedirectsAreNotFollowed(t *testing.T) {
	auth := "dXNlcjpwdw"
	var mu sync.Mutex
	hits := map[string]int{}
	c, _ := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path+"|"+r.Header.Get("X-Registry-Auth")]++
		mu.Unlock()
		if r.URL.Path == "/images/create" {
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(307)
			return
		}
		io.WriteString(w, `{"Id":"sha256:`+id64+`"}`)
	})
	err := c.ImagePullAuth(context.Background(), "reg.example/app:1", auth, nil)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 307 {
		t.Fatalf("%v", err)
	}
	if _, err := c.ImageInspect(context.Background(), "reg.example/app:1"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if hits["/elsewhere|"+auth] != 0 || hits["/elsewhere|"] != 0 || hits["/images/create|"+auth] != 1 {
		t.Fatalf("%v", hits)
	}
}

// A secret is removed while it is whole: not after the text was cleaned (a tab
// becomes a space) or cut to 256 bytes, and in the forms a JSON body gives it.
func TestErrorsScrubSecretsBeforeCleaningAndCutting(t *testing.T) {
	ctx := context.Background()
	fragmentSurvives := func(text, secret string) (string, bool) {
		for i := 0; i+4 <= len(secret); i++ {
			if f := secret[i : i+4]; strings.Contains(text, f) {
				return f, true
			}
		}
		return "", false
	}
	// Passwords that clean, escape or straddle differently.
	pws := map[string]string{
		"tab":     "pw\tTAB-secret\tvalue",
		"quote":   "q\"uote-secret\"-value",
		"angle":   "<tag>-secret-&-value",
		"percent": "pct secret/100%value",
	}
	for name, pw := range pws {
		pw := pw
		t.Run("pull/"+name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"username": "u", "password": pw, "serveraddress": "reg.example"})
			auth := base64.URLEncoding.EncodeToString(raw)
			for _, pad := range []int{0, 200, 240, 250, 254} { // the password starts at, and straddles, the 256 cut
				prefix := strings.Repeat("x", pad)
				c, _ := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
					m, _ := json.Marshal(map[string]string{"message": prefix + "denied for " + pw + " and again " + pw})
					w.WriteHeader(401)
					w.Write(m)
				})
				err := c.ImagePullAuth(ctx, "reg.example/app:1", auth, nil)
				if err == nil {
					t.Fatal("no error")
				}
				if f, bad := fragmentSurvives(err.Error(), pw); bad {
					t.Errorf("pad %d: fragment %q of the password survived: %v", pad, f, err)
				}
			}
		})
		t.Run("create/"+name, func(t *testing.T) {
			spec := goodSpec()
			spec.Env = []string{"SECRET=" + pw}
			for _, pad := range []int{0, 200, 240, 250, 254} {
				prefix := strings.Repeat("x", pad)
				c, _ := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
					m, _ := json.Marshal(map[string]string{"message": prefix + "bad env SECRET=" + pw})
					w.WriteHeader(400)
					w.Write(m)
				})
				_, err := c.ContainerCreate(ctx, "n", spec, okVerify)
				if err == nil {
					t.Fatal("no error")
				}
				if f, bad := fragmentSurvives(err.Error(), pw); bad {
					t.Errorf("pad %d: fragment %q of the value survived: %v", pad, f, err)
				}
			}
		})
	}
}

// More forms of a registry credential: the "auth" field (user:pass) and its base64,
// and a password quoted in the progress status that goes to onProgress.
func TestAuthScrubberCoversTheOtherForms(t *testing.T) {
	const pw = "p4ss-w0rd-xyz"
	std := base64.StdEncoding.EncodeToString([]byte("u:" + pw))
	raw, _ := json.Marshal(map[string]string{"username": "u", "password": pw, "auth": std, "serveraddress": "reg.example"})
	auth := base64.URLEncoding.EncodeToString(raw)
	scrub := authScrubber(auth)
	for _, form := range []string{pw, "u:" + pw, std, strings.TrimRight(std, "="), auth, string(raw), "%22" + pw} {
		if out := scrub("see " + form + " here"); strings.Contains(out, pw) || strings.Contains(out, std) {
			t.Errorf("form %q survived: %q", form, out)
		}
	}
	c, _ := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"status":"Pulling with `+pw+`"}`+"\r\n"+`{"status":"Status: Image is up to date for x"}`+"\r\n")
	})
	var seen []string
	if err := c.ImagePullAuth(context.Background(), "reg.example/app:1", auth, func(p PullProgress) { seen = append(seen, p.Status) }); err != nil {
		t.Fatal(err)
	}
	for _, s := range seen {
		if strings.Contains(s, pw) {
			t.Errorf("a progress status carries the password: %q", s)
		}
	}
}

func TestPullSendsRegistryAuthOnlyOnThatRequest(t *testing.T) {
	ctx := context.Background()
	auth := base64.URLEncoding.EncodeToString([]byte(`{"username":"u","password":"pw-pw-pw-1","serveraddress":"reg.example"}`))
	var mu sync.Mutex
	seen := map[string]string{} // method path -> header
	c, e := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.Method+" "+r.URL.Path] = r.Header.Get("X-Registry-Auth")
		mu.Unlock()
		switch r.URL.Path {
		case "/images/create":
			io.WriteString(w, `{"status":"Status: Image is up to date for x"}`+"\r\n")
		default:
			io.WriteString(w, `{"Id":"sha256:`+id64+`"}`)
		}
	})
	if err := c.ImagePullAuth(ctx, "reg.example/app:1", auth, nil); err != nil {
		t.Fatal(err)
	}
	if got := seen["POST /images/create"]; got != auth {
		t.Fatalf("the pull sent header %q", got)
	}
	// Nothing else carries it: not the next pull, not an inspect, not another call.
	if err := c.ImagePull(ctx, "reg.example/app:1", nil); err != nil {
		t.Fatal(err)
	}
	if got := seen["POST /images/create"]; got != "" {
		t.Errorf("the next pull kept the header: %q", got)
	}
	if _, err := c.ImageInspect(ctx, "reg.example/app:1"); err != nil {
		t.Fatal(err)
	}
	if got := seen["GET /images/reg.example/app:1/json"]; got != "" {
		t.Errorf("inspect carried the header: %q", got)
	}
	// The auth is not in the URL or the body either.
	for _, r := range e.reqs {
		if strings.Contains(r.Query, auth) || bytes.Contains(r.Body, []byte(auth)) {
			t.Errorf("the auth travelled in %s %s", r.Method, r.Path)
		}
	}
	// A value that is not base64url, or too long, is refused before any request.
	n := e.count()
	for _, bad := range []string{"a b", "a\r\nX-Evil: 1", "ü", strings.Repeat("a", MaxRegistryAuth+1), "a.b"} {
		if err := c.ImagePullAuth(ctx, "reg.example/app:1", bad, nil); err == nil {
			t.Errorf("accepted auth %q", bad)
		}
	}
	if e.count() != n {
		t.Error("a request was sent for a bad auth value")
	}
}

func TestPullErrorNeverEchoesTheAuthHeader(t *testing.T) {
	ctx := context.Background()
	const pw = "pw-pw-pw-1"
	raw := `{"username":"u","password":"` + pw + `","serveraddress":"reg.example"}`
	auth := base64.URLEncoding.EncodeToString([]byte(raw))
	leaks := []string{auth, strings.TrimRight(auth, "="), raw, pw}
	check := func(t *testing.T, err error) {
		t.Helper()
		if err == nil {
			t.Fatal("no error")
		}
		for _, l := range leaks {
			if strings.Contains(err.Error(), l) {
				t.Errorf("the error contains %q: %v", l, err)
			}
		}
	}
	t.Run("an error status that echoes the header", func(t *testing.T) {
		c, _ := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(401)
			io.WriteString(w, `{"message":"unauthorized: got `+r.Header.Get("X-Registry-Auth")+`"}`)
		})
		err := c.ImagePullAuth(ctx, "reg.example/app:1", auth, nil)
		check(t, err)
		var ae *APIError
		if !errors.As(err, &ae) || ae.Status != 401 {
			t.Errorf("the error lost its type: %v", err)
		}
	})
	t.Run("an error line in the stream that quotes the password or the decoded JSON", func(t *testing.T) {
		for _, quote := range []string{pw, raw, auth} {
			c, _ := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
				m, _ := json.Marshal(map[string]string{"error": "denied for " + quote})
				w.Write(append(m, '\r', '\n'))
			})
			err := c.ImagePullAuth(ctx, "reg.example/app:1", auth, nil)
			check(t, err)
			var pe *PullError
			if !errors.As(err, &pe) || !strings.Contains(pe.Msg, "denied for") {
				t.Errorf("the error lost its type or text: %v", err)
			}
		}
	})
	t.Run("a pull without auth keeps ordinary errors untouched", func(t *testing.T) {
		c, _ := startEngine(t, reply(500, `{"message":"boom"}`))
		if err := c.ImagePull(ctx, "reg.example/app:1", nil); err == nil || !strings.Contains(err.Error(), "boom") {
			t.Errorf("%v", err)
		}
	})
	t.Run("a refused auth value is not echoed", func(t *testing.T) {
		c, _ := startEngine(t, reply(200, `{}`))
		bad := "bad value with spaces " + pw
		if err := c.ImagePullAuth(ctx, "reg.example/app:1", bad, nil); err == nil || strings.Contains(err.Error(), pw) {
			t.Errorf("%v", err)
		}
	})
}

func TestInfoParsesVersionsLeniently(t *testing.T) {
	for _, tc := range []struct {
		in           string
		major, minor int
		ok           bool
		pre, known   bool
	}{
		{"29.10.0", 29, 10, true, false, true},
		{"28.0.0", 28, 0, true, false, true},
		{"28.0.0-rc.1", 28, 0, true, false, true},
		{"27.5.1", 27, 5, true, true, true},
		{"25.0.3+azure", 25, 0, true, true, true},
		{"27.4", 27, 4, true, true, true},
		{"27.4.", 27, 4, true, true, true},
		{"28.0.0 (custom build)", 28, 0, true, false, true},
		{"20.10.24", 20, 10, true, true, true},
		{"", 0, 0, false, false, false},
		{"unknown", 0, 0, false, false, false},
		{"v28.0.0", 0, 0, false, false, false},
		{" 28.0.0", 0, 0, false, false, false},
		{"28", 0, 0, false, false, false},
		{"28.x", 0, 0, false, false, false},
		{".5", 0, 0, false, false, false},
		{"-1.2", 0, 0, false, false, false},
		{"99999999.1", 0, 0, false, false, false},
		{"2024.06.1-ee", 2024, 6, true, false, true},
	} {
		major, minor, ok := ParseEngineVersion(tc.in)
		if major != tc.major || minor != tc.minor || ok != tc.ok {
			t.Errorf("%q: got %d.%d %v, want %d.%d %v", tc.in, major, minor, ok, tc.major, tc.minor, tc.ok)
		}
		if pre, known := Pre28(tc.in); pre != tc.pre || known != tc.known {
			t.Errorf("%q: Pre28 = %v,%v, want %v,%v", tc.in, pre, known, tc.pre, tc.known)
		}
	}

	// Facts reads /version and /info and cleans what the daemon says.
	ctx := context.Background()
	c, e := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			io.WriteString(w, `{"Version":"27.5.1\u001b[31m","ApiVersion":"1.47"}`)
		case "/info":
			io.WriteString(w, `{"MemTotal":1073741824,"NCPU":2,"DockerRootDir":"/var/lib/docker","ServerVersion":"x"}`)
		default:
			http.NotFound(w, r)
		}
	})
	f, err := c.Facts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(f.Version, "27.5.1") || strings.Contains(f.Version, "\x1b") ||
		f.DaemonAPIVersion != "1.47" || f.MemTotal != 1<<30 || f.NCPU != 2 || f.DockerRootDir != "/var/lib/docker" {
		t.Errorf("%+v", f)
	}
	if pre, known := Pre28(f.Version); !pre || !known {
		t.Errorf("a 27.5.1 daemon: pre=%v known=%v", pre, known)
	}
	if e.count() != 2 {
		t.Errorf("%d requests", e.count())
	}
	// An unknown version string is tolerated, with no claim; a reply with no memory or no
	// CPUs (garbage, a zero, a negative number) is a failed read, never a host of size 0.
	c2, _ := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/version" {
			io.WriteString(w, `{"Version":"custom-build","ApiVersion":""}`)
			return
		}
		io.WriteString(w, `{"MemTotal":1073741824,"NCPU":2}`)
	})
	f2, err := c2.Facts(ctx)
	if err != nil {
		t.Fatalf("%+v %v", f2, err)
	}
	if pre, known := Pre28(f2.Version); pre || known {
		t.Errorf("an unknown version made a claim: pre=%v known=%v", pre, known)
	}
	for _, info := range []string{`{"MemTotal":-5,"NCPU":-1}`, `{"MemTotal":0,"NCPU":2}`, `{"MemTotal":1073741824,"NCPU":0}`, `{}`} {
		cz, _ := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/version" {
				io.WriteString(w, `{"Version":"29.9.3","ApiVersion":"1.54"}`)
				return
			}
			io.WriteString(w, info)
		})
		if _, err := cz.Facts(ctx); err == nil {
			t.Errorf("Facts accepted /info %s", info)
		}
	}
	// An error from either call fails Facts (the caller logs it and goes on).
	c3, _ := startEngine(t, reply(500, `{"message":"x"}`))
	if _, err := c3.Facts(ctx); err == nil {
		t.Error("no error")
	}
	// The existing Info is unchanged.
	c4, _ := startEngine(t, reply(200, `{"Version":"28.1.1"}`))
	if v, _, err := c4.Info(ctx); err != nil || v != "28.1.1" {
		t.Errorf("Info: %q %v", v, err)
	}
}

func TestNetworkRemoveIfChecksTheInspectedNetworkAndDeletesThatID(t *testing.T) {
	ctx := context.Background()
	inspect := strings.Replace(netInspectJSON(otherN, "10.250.0.0/25", map[string]string{"serverdock.project": "3"}), `"nid"`, `"`+netID+`"`, 1)
	handler := func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}
		io.WriteString(w, inspect)
	}
	t.Run("the check sees the inspected network, and one inspect serves both", func(t *testing.T) {
		c, e := startEngine(t, handler)
		var seen NetworkInfo
		if err := c.NetworkRemoveIf(ctx, otherN, func(n NetworkInfo) error { seen = n; return nil }); err != nil {
			t.Fatal(err)
		}
		if seen.ID != netID || seen.Labels["serverdock.project"] != "3" {
			t.Fatalf("check saw %+v", seen)
		}
		gets := 0
		for _, r := range e.reqs {
			if r.Method == "GET" {
				gets++
			}
		}
		if gets != 1 || e.last().Method != "DELETE" || e.last().Path != "/networks/"+netID {
			t.Fatalf("%d inspects, last %s %s", gets, e.last().Method, e.last().Path)
		}
	})
	t.Run("a refusing check sends no delete and its error is returned as is", func(t *testing.T) {
		c, e := startEngine(t, handler)
		refuse := errors.New("not ours")
		if err := c.NetworkRemoveIf(ctx, otherN, func(NetworkInfo) error { return refuse }); err != refuse {
			t.Fatalf("%v", err)
		}
		if e.last().Method != "GET" {
			t.Fatal("sent a delete")
		}
	})
}

func TestProjectNetworkRefusesOptionsItDoesNotSet(t *testing.T) {
	ctx := context.Background()
	ours := map[string]string{"serverdock.instance": "abc", "serverdock.project": "3"}
	spec := ProjectNetworkSpec{Name: otherN + "-p3", Subnet: "10.250.0.0/25", Labels: ours}
	for name, opts := range map[string]string{
		"trusted_host_interfaces": `"com.docker.network.bridge.trusted_host_interfaces":"eth0"`,
		"host_binding_ipv4":       `"com.docker.network.bridge.host_binding_ipv4":"10.0.0.5"`,
		"a masquerade switch":     `"com.docker.network.bridge.enable_ip_masquerade":"false"`,
		"an unknown option":       `"x.y":"z"`,
	} {
		c, e := startEngine(t, reply(200, projInspectJSON(spec.Name, "10.250.0.0/25", ours, true, opts)))
		_, err := c.ProjectNetworkEnsure(ctx, spec)
		if !errors.Is(err, ErrNetworkSettings) || !strings.HasSuffix(err.Error(), OptionsDocs) || e.last().Method != "GET" {
			t.Errorf("%s: %v", name, err)
		}
	}
	// What Docker records itself, and the gateway modes ServerDock sets, pass.
	ok := `"com.docker.network.enable_ipv4":"true","com.docker.network.enable_ipv6":"false","com.docker.network.bridge.gateway_mode_ipv4":"nat","com.docker.network.bridge.enable_icc":"true"`
	c, _ := startEngine(t, reply(200, projInspectJSON(spec.Name, "10.250.0.0/25", ours, true, ok)))
	if _, err := c.ProjectNetworkEnsure(ctx, spec); err != nil {
		t.Fatalf("Docker's own options refused: %v", err)
	}
}

func TestValidRegistryAuth(t *testing.T) {
	for _, s := range []string{"", "a b", "a+b", "a/b", "a\nb", strings.Repeat("A", MaxRegistryAuth+1), "é"} {
		if ValidRegistryAuth(s) {
			t.Errorf("%q accepted", s)
		}
	}
	for _, s := range []string{"abc", "ab-_=", strings.Repeat("A", MaxRegistryAuth)} {
		if !ValidRegistryAuth(s) {
			t.Errorf("%q refused", s)
		}
	}
}

// rmNet is the removal the old unchecked NetworkRemove did, for tests of the
// Engine's behaviour: a check that accepts every network.
func rmNet(ctx context.Context, c *Client, name string) error {
	return c.NetworkRemoveIf(ctx, name, func(NetworkInfo) error { return nil })
}

func TestNetworkRemoveNeedsACheck(t *testing.T) {
	c, e := startEngine(t, reply(200, "{}"))
	if err := c.NetworkRemoveIf(context.Background(), otherN, nil); err == nil || len(e.reqs) != 0 {
		t.Fatalf("a removal with no check: %v, %d requests", err, len(e.reqs))
	}
}

// appInspectJSON is netInspectJSON (the M3a app network as Docker reports it)
// with the given extra options.
func appInspectJSON(name string, labels map[string]string, extra string) string {
	s := netInspectJSON(name, "10.250.0.0/24", labels)
	if extra != "" {
		s = strings.Replace(s, `"Options":{`, `"Options":{`+extra+`,`, 1)
	}
	return s
}

func TestAppNetworkRefusesOptionsItDoesNotSet(t *testing.T) {
	ctx := context.Background()
	ours := map[string]string{"serverdock.instance": "abc"}
	spec := NetworkSpec{Name: otherN, Subnet: "10.250.0.0/24", Labels: ours}
	for name, opt := range map[string]string{
		"trusted_host_interfaces": `"com.docker.network.bridge.trusted_host_interfaces":"eth0"`,
		"host_binding_ipv4":       `"com.docker.network.bridge.host_binding_ipv4":"10.0.0.5"`,
		"a masquerade switch":     `"com.docker.network.bridge.enable_ip_masquerade":"false"`,
		"an unknown option":       `"x.y":"z"`,
		"mtu below 68":            `"com.docker.network.driver.mtu":"67"`,
		"mtu above 65535":         `"com.docker.network.driver.mtu":"65536"`,
		"mtu not a number":        `"com.docker.network.driver.mtu":"big"`,
		"mtu with a plus":         `"com.docker.network.driver.mtu":"+1500"`,
		"mtu with a space":        `"com.docker.network.driver.mtu":"1500 "`,
		"mtu empty":               `"com.docker.network.driver.mtu":""`,
	} {
		c, e := startEngine(t, reply(200, appInspectJSON(otherN, ours, opt)))
		_, err := c.NetworkEnsure(ctx, spec)
		if !errors.Is(err, ErrNetworkSettings) || !strings.HasSuffix(err.Error(), OptionsDocs) || e.last().Method != "GET" {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The boot reason keeps 240 bytes: the longest message must still end with the anchor.
	long := checkNetworkOptions(strings.Repeat("n", 64), NetworkInfo{Options: map[string]string{"com.docker." + strings.Repeat("k", 80): "v"}})
	if msg := strings.TrimPrefix(long.Error(), "dockerapi: "); len(msg) > 240 || !strings.HasSuffix(msg, OptionsDocs) {
		t.Errorf("%d bytes: %s", len(msg), msg)
	}
}

func TestMTUIsAcceptedOnTheAppNetworkAndOnProjectNetworks(t *testing.T) {
	ctx := context.Background()
	for _, mtu := range []string{"68", "1450", "1500", "9000", "65535"} {
		opt := `"com.docker.network.driver.mtu":"` + mtu + `"`
		ours := map[string]string{"serverdock.instance": "abc"}
		c, _ := startEngine(t, reply(200, appInspectJSON(otherN, ours, opt)))
		if _, err := c.NetworkEnsure(ctx, NetworkSpec{Name: otherN, Subnet: "10.250.0.0/24", Labels: ours}); err != nil {
			t.Errorf("app network, mtu %s: %v", mtu, err)
		}
		pl := map[string]string{"serverdock.instance": "abc", "serverdock.project": "3"}
		spec := ProjectNetworkSpec{Name: otherN + "-p3", Subnet: "10.250.0.0/25", Labels: pl}
		c2, _ := startEngine(t, reply(200, projInspectJSON(spec.Name, "10.250.0.0/25", pl, true, opt)))
		if _, err := c2.ProjectNetworkEnsure(ctx, spec); err != nil {
			t.Errorf("project network, mtu %s: %v", mtu, err)
		}
	}
	// And a bad one is refused on a project network too.
	pl := map[string]string{"serverdock.instance": "abc", "serverdock.project": "3"}
	spec := ProjectNetworkSpec{Name: otherN + "-p3", Subnet: "10.250.0.0/25", Labels: pl}
	c, _ := startEngine(t, reply(200, projInspectJSON(spec.Name, "10.250.0.0/25", pl, true, `"com.docker.network.driver.mtu":"20"`)))
	if _, err := c.ProjectNetworkEnsure(ctx, spec); !errors.Is(err, ErrNetworkSettings) {
		t.Errorf("mtu 20: %v", err)
	}
}

// A network this very call created, whose check then fails (a daemon-wide
// default-network-opts added an option), is removed again, best effort and
// never forced; one that already existed is never removed.
func TestNetworkCreatedByThisCallIsRemovedWhenItsCheckFails(t *testing.T) {
	ctx := context.Background()
	ours := map[string]string{"serverdock.instance": "abc"}
	pl := map[string]string{"serverdock.instance": "abc", "serverdock.project": "3"}
	inject := `"com.docker.network.bridge.host_binding_ipv4":"10.0.0.5"`
	run := func(t *testing.T, inspect func() string, ensure func(*Client) error) {
		created, deleted := false, ""
		c, e := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == "GET" && !created:
				http.NotFound(w, r)
			case r.Method == "POST":
				created = true
				w.WriteHeader(201)
				io.WriteString(w, `{"Id":"`+netID+`"}`)
			case r.Method == "DELETE":
				deleted = r.URL.Path + "?" + r.URL.RawQuery
				w.WriteHeader(204)
			default:
				io.WriteString(w, inspect())
			}
		})
		err := ensure(c)
		if !errors.Is(err, ErrNetworkSettings) || !strings.HasSuffix(err.Error(), OptionsDocs) {
			t.Fatalf("%v", err)
		}
		if deleted != "/networks/"+netID+"?" {
			t.Fatalf("the created network was not removed (without force) by id: %q (%d requests)", deleted, len(e.reqs))
		}
	}
	t.Run("app network", func(t *testing.T) {
		run(t, func() string { return strings.Replace(appInspectJSON(otherN, ours, inject), `"nid"`, `"`+netID+`"`, 1) },
			func(c *Client) error {
				_, err := c.NetworkEnsure(ctx, NetworkSpec{Name: otherN, Subnet: "10.250.0.0/24", Labels: ours})
				return err
			})
	})
	t.Run("project network", func(t *testing.T) {
		spec := ProjectNetworkSpec{Name: otherN + "-p3", Subnet: "10.250.0.0/25", Labels: pl}
		run(t, func() string { return projInspectJSON(spec.Name, "10.250.0.0/25", pl, true, inject) },
			func(c *Client) error { _, err := c.ProjectNetworkEnsure(ctx, spec); return err })
	})
	t.Run("a network that already existed is left alone", func(t *testing.T) {
		c, e := startEngine(t, reply(200, appInspectJSON(otherN, ours, inject)))
		_, err := c.NetworkEnsure(ctx, NetworkSpec{Name: otherN, Subnet: "10.250.0.0/24", Labels: ours})
		if !errors.Is(err, ErrNetworkSettings) {
			t.Fatal(err)
		}
		for _, r := range e.reqs {
			if r.Method != "GET" {
				t.Fatalf("sent %s", r.Method)
			}
		}
	})
}

// VolumeRemove has its own, longer timeout: a slow delete is not cut at the
// client's 30 s short timeout (300 ms in these tests).
func TestVolumeRemoveHasItsOwnLongerTimeout(t *testing.T) {
	c, _ := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(700 * time.Millisecond) // twice the short timeout
		w.WriteHeader(204)
	})
	if err := c.VolumeRemove(context.Background(), "sd-01234567-s1-data"); err != nil {
		t.Fatalf("a slow removal failed at the short timeout: %v", err)
	}
	if got := New("/x"); got.volRemove != VolumeRemoveTimeout || VolumeRemoveTimeout < 5*time.Minute {
		t.Errorf("production timeout %v", got.volRemove)
	}
}

// A post-create inspect that fails (Docker unwell, a timeout) is no verdict on the
// network: it must not be removed, since another caller may have adopted it.
func TestFailedInspectAfterCreateDoesNotRemoveTheNetwork(t *testing.T) {
	ctx := context.Background()
	ours := map[string]string{"serverdock.instance": "abc"}
	pl := map[string]string{"serverdock.instance": "abc", "serverdock.project": "3"}
	for name, ensure := range map[string]func(*Client) error{
		"app": func(c *Client) error {
			_, err := c.NetworkEnsure(ctx, NetworkSpec{Name: otherN, Subnet: "10.250.0.0/24", Labels: ours})
			return err
		},
		"project": func(c *Client) error {
			_, err := c.ProjectNetworkEnsure(ctx, ProjectNetworkSpec{Name: otherN + "-p3", Subnet: "10.250.0.0/25", Labels: pl})
			return err
		},
	} {
		created := false
		c, e := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == "GET" && !created:
				http.NotFound(w, r)
			case r.Method == "POST":
				created = true
				w.WriteHeader(201)
				io.WriteString(w, `{"Id":"`+netID+`"}`)
			default:
				w.WriteHeader(500)
				io.WriteString(w, `{"message":"docker is unwell"}`)
			}
		})
		if err := ensure(c); err == nil || errors.Is(err, ErrNetworkSettings) {
			t.Fatalf("%s: %v", name, err)
		}
		for _, r := range e.reqs {
			if r.Method == "DELETE" {
				t.Errorf("%s: a failed inspect removed the network", name)
			}
		}
	}
}

// Plan 0005 step 10 reports an out-of-memory kill from the events the watcher
// already reads: the `oom` action must stay in the filter, and the filter must not
// grow (every extra action is traffic the idle watcher would carry). This pins the
// whole filter, not just the actions.
func TestEventsFilterUnchanged(t *testing.T) {
	c, e := startEngine(t, reply(200, ``))
	if err := c.Events(context.Background(), []string{"serverdock.instance=abc"}, func(Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	q, err := url.ParseQuery(e.last().Query)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"event":["start","stop","die","oom","destroy","restart","kill"],"label":["serverdock.instance=abc"],"type":["container"]}`
	if got := q.Get("filters"); got != want {
		t.Fatalf("the events filter changed:\n got %s\nwant %s", got, want)
	}
}

// Info, DataRoot and Facts share two readers: each endpoint is asked once, and a
// call asks only for what it needs (a create's bind check reads /info alone; the
// startup log reads /version alone).
func TestInfoDataRootAndFactsReadOnlyWhatTheyNeed(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var paths []string
	c, _ := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/version":
			io.WriteString(w, `{"Version":"29.9.3","ApiVersion":"1.54"}`)
		case "/info":
			io.WriteString(w, `{"MemTotal":2147483648,"NCPU":4,"DockerRootDir":"/var/lib/docker"}`)
		default:
			w.WriteHeader(404)
		}
	})
	take := func() string {
		mu.Lock()
		defer mu.Unlock()
		s := strings.Join(paths, ",")
		paths = nil
		return s
	}
	take() // negotiation
	if v, _, err := c.Info(ctx); err != nil || v != "29.9.3" || take() != "/version" {
		t.Errorf("Info: %q %v", v, err)
	}
	if d, err := c.DataRoot(ctx); err != nil || d != "/var/lib/docker" || take() != "/info" {
		t.Errorf("DataRoot: %q %v", d, err)
	}
	f, err := c.Facts(ctx)
	if err != nil || f.Version != "29.9.3" || f.DaemonAPIVersion != "1.54" || f.MemTotal != 2<<30 || f.NCPU != 4 || f.DockerRootDir != "/var/lib/docker" || take() != "/version,/info" {
		t.Errorf("Facts: %+v %v", f, err)
	}
}

// DataRoot is the path the daemon sent, byte for byte: cleaning (for display) removes
// characters, so a cleaned path can name another directory, and the bind rules judge
// this one. HostFacts carries the cleaned text.
func TestDataRootIsTheRawPath(t *testing.T) {
	const rawJSON = `"/var/lib/dock\u200ber\u0007x"` // a zero-width space and a bell inside the name
	c, _ := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/version" {
			io.WriteString(w, `{"Version":"29.9.3","ApiVersion":"1.54"}`)
			return
		}
		io.WriteString(w, `{"MemTotal":1073741824,"NCPU":2,"DockerRootDir":`+rawJSON+`}`)
	})
	got, err := c.DataRoot(context.Background())
	if err != nil || got != "/var/lib/dock\u200ber\x07x" {
		t.Fatalf("DataRoot %q %v", got, err)
	}
	f, err := c.Facts(context.Background())
	if err != nil || f.DockerRootDir != "/var/lib/dockerx" {
		t.Fatalf("Facts %q %v", f.DockerRootDir, err)
	}
}

// Counts asks /info once and only that (plan 0017 D4).
func TestCountsReadsInfoOnly(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	c, _ := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/version":
			io.WriteString(w, `{"Version":"29.9.3","ApiVersion":"1.54"}`)
		case "/info":
			io.WriteString(w, `{"MemTotal":1,"NCPU":1,"Containers":9,"ContainersRunning":6,"ContainersPaused":0,"DockerRootDir":"/x"}`)
		default:
			w.WriteHeader(404)
		}
	})
	mu.Lock()
	paths = nil // negotiation
	mu.Unlock()
	run, total, err := c.Counts(context.Background())
	mu.Lock()
	defer mu.Unlock()
	if err != nil || run != 6 || total != 9 || strings.Join(paths, ",") != "/info" {
		t.Fatalf("%d %d %v %v", run, total, err, paths)
	}
}
