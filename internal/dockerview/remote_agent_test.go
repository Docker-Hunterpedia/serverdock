package dockerview

// The page of an enrolled server against the agent's real handlers (plan 0046 C): that agent
// labels what it makes with its own install id, and takes a removal only under it.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

type realAgent map[string]agent.Handler

func (r realAgent) Call(ctx context.Context, op string, args any, _ func(agent.Line)) (json.RawMessage, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	h := r[op]
	if h == nil {
		return nil, &agent.OpError{Code: agent.CodeInvalid, Msg: "not served: " + op}
	}
	v, err := h(ctx, raw, nil)
	if err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

type realServer struct{ ops realAgent }

func (s realServer) For(context.Context, deploy.Server, ...string) (*deploy.Lease, error) {
	return &deploy.Lease{Ops: agentops.NewClient(s.ops)}, nil
}

// newRealServer is an enrolled server in mode with two running containers of ServerDock's and
// one unused image of somebody else's. removed records what was asked of Docker to remove.
func newRealServer(t *testing.T, mode *string, removed *[]string) func() realServer {
	t.Helper()
	ours, theirs, box := "sha256:"+strings.Repeat("1", 64), "sha256:"+strings.Repeat("3", 64), strings.Repeat("a", 64)
	m := http.NewServeMux()
	say := func(format string, args ...any) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprintf(w, format, args...) }
	}
	m.HandleFunc("GET /containers/json", say(`[{"Id":"%s","Names":["/sd-web"],"ImageID":"%s","State":"running","Created":1,"Labels":{"%[3]s":"%[4]s","%[5]s":"1"}},
		{"Id":"%[6]s","Names":["/sd-web2"],"ImageID":"%[2]s","State":"running","Created":1,"Labels":{"%[3]s":"%[4]s","%[5]s":"2"}}]`,
		box, ours, policy.LabelInstance, otherInstall, policy.LabelService, strings.Repeat("b", 64)))
	m.HandleFunc("GET /images/json", say(`[{"Id":"%s","RepoTags":["app:1"],"Size":10},{"Id":"%s","RepoTags":["old:1"],"Size":20}]`, ours, theirs))
	m.HandleFunc("GET /images/{id}/json", say(`{"Id":"%s","RepoTags":["old:1"]}`, theirs))
	m.HandleFunc("GET /volumes", say(`{"Volumes":[]}`))
	m.HandleFunc("GET /networks", say(`[]`))
	m.HandleFunc("GET /version", say(`{"Version":"27.0.1","ApiVersion":"1.46"}`))
	m.HandleFunc("DELETE /images/{id...}", func(w http.ResponseWriter, r *http.Request) {
		*removed = append(*removed, r.PathValue("id"))
		_, _ = io.WriteString(w, `[]`)
	})
	dir, err := os.MkdirTemp("", "sdv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "d.sock"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_ping" {
			w.Header().Set("API-Version", "1.46")
			return
		}
		_, path, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v"), "/")
		r.URL.Path, r.URL.RawPath = "/"+path, ""
		m.ServeHTTP(w, r)
	})}}
	srv.Start()
	t.Cleanup(srv.Close)
	docker := dockerapi.New(filepath.Join(dir, "d.sock"))
	t.Cleanup(docker.Close)
	return func() realServer {
		ops, err := agentops.Handlers(agentops.Deps{Docker: docker, Instance: otherInstall, Remote: true, DockerPage: *mode,
			CheckCreate: policy.CheckCreateAgent, Log: slog.New(slog.DiscardHandler), PulledFile: filepath.Join(dir, "pulled.json")})
		if err != nil {
			t.Fatal(err)
		}
		return realServer{ops}
	}
}

func TestTheRealAgentOfAServerHasItsOwnInstallID(t *testing.T) {
	g := newRig(t)
	g.onServer("shop", "web", "web1")
	// An app of another server: a container here under its number is left over.
	g.exec(`INSERT INTO servers(name, state, created_at, updated_at) VALUES ('web2', 'pending', 'x', 'x')`)
	g.exec(`INSERT INTO projects(id, name, server_name, created_at) VALUES (2, 'far', 'web2', 'x')`)
	g.exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (2, 2, 'other', 'nginx:1', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`)
	g.exec(`UPDATE servers SET instance_id = ?`, otherInstall)
	mode, removed := "clean", []string{}
	agentNow := newRealServer(t, &mode, &removed)
	g.v.Servers = agentNow()
	ctx := context.Background()
	on, err := g.v.On(ctx, "web1")
	if err != nil {
		t.Fatal(err)
	}
	o, err := on.Read(ctx, true)
	classes := map[string]string{}
	for _, c := range o.Containers {
		classes[c.Name] = c.Managed.Class
	}
	if err != nil || classes["sd-web"] != ClassServerDock || classes["sd-web2"] != ClassOrphan {
		t.Fatalf("%v %v", classes, err)
	}
	p, err := on.Preview(ctx, agentops.KindImages)
	if err != nil || len(p.Items) != 1 {
		t.Fatalf("%+v %v", p, err)
	}
	in := PruneIn{Kind: agentops.KindImages, Server: "web1", Items: []PruneItem{{Ref: p.Items[0].Ref, Fingerprint: p.Items[0].Fingerprint}}}
	on.HK = &deploy.Housekeeping{DB: g.st}
	who := actions.Call{Actor: actions.UserActor("u", actions.RoleAdmin, actions.ScopeAdmin, g.clk.Now())}

	// Root took clean back between the preview and the removal: refused, in its words.
	mode = "own"
	on.Full = enrolled{agentNow(), "web1"}
	out, err := on.prune(ctx, who, in)
	if err != nil || out.NotTried != 1 || len(removed) != 0 || strings.Contains(out.Summary, "time limit") || !strings.Contains(out.Summary, "--docker-page=clean") {
		t.Fatalf("%+v %v", out, err)
	}
	mode = "clean"
	on.Full = enrolled{agentNow(), "web1"}
	if out, err = on.prune(ctx, who, in); err != nil || out.Removed != 1 || !slices.Equal(removed, []string{"old:1"}) {
		t.Fatalf("%+v %v %v", out, err, removed)
	}

	// Enrolled again, with another id: what was kept of the old one is dropped.
	g.exec(`UPDATE servers SET instance_id = ?`, strings.Repeat("f", 32))
	again, err := g.v.On(ctx, "web1")
	if err != nil || again == on || again.Install != strings.Repeat("f", 32) {
		t.Fatalf("%v", err)
	}
	g.exec(`UPDATE servers SET instance_id = NULL`)
	if _, err := g.v.On(ctx, "web1"); err == nil || !strings.Contains(err.Error(), "still being checked") {
		t.Fatalf("%v", err)
	}
}
