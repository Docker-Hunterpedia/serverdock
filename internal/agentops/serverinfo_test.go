package agentops

import (
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// infoDocker serves what server_info reads that the shared fake does not.
func infoDocker(f *fakeDocker) { infoDockerWith(f, "") }

// infoDockerWith puts more fields into /info.
func infoDockerWith(f *fakeDocker, more string) {
	f.extra = http.NewServeMux()
	f.extra.HandleFunc("GET /version", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"Version":"27.0.1","ApiVersion":"1.46"}`)
	})
	f.extra.HandleFunc("GET /info", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{`+more+`"DockerRootDir":"/var/lib/docker","MemTotal":2147483648,"NCPU":2}`)
	})
}

func TestServerInfoResult(t *testing.T) {
	r := newRig(t, func(d *Deps) {
		d.Version = "9.9.9"
		d.ProxyFacts = ProxyFacts{On: true, HTTP: ":80", HTTPS: ":443"}
		d.ProxyState = func() (bool, string) { return false, "disk full" }
	})
	infoDocker(r.fd)
	raw, err := r.rawCall(agent.OpServerInfo, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := agent.DecodeServerInfo(raw)
	if err != nil {
		t.Fatalf("the hub's strict decoder refused the agent's own result: %v (%s)", err, raw)
	}
	if got.Instance != testInstance || got.Agent != "9.9.9" || got.Docker.Engine != "27.0.1" || got.Docker.API != "1.46" {
		t.Errorf("facts: %+v", got)
	}
	if got.MemBytes != 2<<30 || got.CPUs != 2 || got.DockerRootFreeBytes != 100<<30 {
		t.Errorf("host: %+v", got)
	}
	if !got.HasCap(agent.CapDeploy) || !got.HasCap(agent.CapProxy) || !got.Proxy.On || got.Proxy.HTTP != ":80" {
		t.Errorf("caps/proxy: %+v", got)
	}
	if got.ProxyState.Saved || got.ProxyState.Reason != "disk full" || got.NowMS == 0 {
		t.Errorf("proxy_state/now: %+v", got)
	}
	// No proxy: no proxy/1; unreadable free space is the unknown value, not zero.
	r2 := newRig(t, func(d *Deps) { d.freeBytes = func(string) (uint64, error) { return 0, io.EOF } })
	infoDocker(r2.fd)
	raw, err = r2.rawCall(agent.OpServerInfo, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err = agent.DecodeServerInfo(raw)
	if err != nil || got.HasCap(agent.CapProxy) || got.DockerRootFreeBytes != agent.FreeUnknown || !got.ProxyState.Saved {
		t.Errorf("no proxy: %+v %v", got, err)
	}
	// Arguments are refused: the op takes none.
	if _, err := r.rawCall(agent.OpServerInfo, map[string]any{"x": 1}); err == nil {
		t.Error("server_info accepted an argument")
	}
}

// Docker's own id (plan 0045) is sent only to a hub that asks, after the agent listed it.
func TestServerInfoDockerID(t *testing.T) {
	r := newRig(t)
	infoDockerWith(r.fd, `"ID":"abc-123",`)
	for _, args := range []agent.ServerInfoArgs{{}, {DockerID: true}} {
		raw, err := r.rawCall(agent.OpServerInfo, args)
		if err != nil {
			t.Fatal(err)
		}
		got, err := agent.DecodeServerInfo(raw)
		want := ""
		if args.DockerID {
			want = "abc-123"
		}
		if err != nil || !got.HasCap(agent.CapDockerID) || !got.HasCap(agent.CapLogs) || got.DockerID != want {
			t.Errorf("%+v: %q %v %v", args, got.DockerID, got.Caps, err)
		}
	}
	info, _, err := r.cl.ServerInfo(t.Context())
	if err != nil || info.DockerID != "abc-123" {
		t.Errorf("client: %q %v", info.DockerID, err)
	}
}

// The builder's limits are told only when they are asked for, and only while it is one.
func TestServerInfoTellsABuildersLimits(t *testing.T) {
	data := t.TempDir()
	r := newRigMode(t, agent.ModeEnrolled, func(d *Deps) {
		d.Remote, d.Data, d.Builder = true, data, struct{ BuildKit }{}
		d.PulledFile = filepath.Join(data, "pulled.json")
	})
	infoDocker(r.fd)
	info, _, err := r.cl.ServerInfo(t.Context())
	if err != nil || info.HasCap(agent.CapBuild) || info.Builder != nil {
		t.Fatalf("off: %+v %v", info, err)
	}
	if err := WriteBuilder(data, BuilderLimits{MemoryMB: 2048, CPUsMilli: 1500, CacheMB: 4096}); err != nil {
		t.Fatal(err)
	}
	info, _, err = r.cl.ServerInfo(t.Context())
	if err != nil || info.Builder == nil || *info.Builder != (agent.BuilderFacts{MemoryMB: 2048, CPUsMilli: 1500, CacheMB: 4096}) {
		t.Fatalf("on: %+v %v", info.Builder, err)
	}
}

// The processor of an image is what wrong_arch judges: the agent has to tell it.
func TestImageInspectTellsTheProcessor(t *testing.T) {
	r := newRig(t)
	r.fd.images["x:1"] = `{"Id":"sha256:` + strings.Repeat("a", 64) + `","Architecture":"mips64"}`
	info, err := r.cl.ImageInspect(t.Context(), "x:1", false)
	if err != nil || info.Arch != "mips64" {
		t.Fatalf("%+v %v", info, err)
	}
}
