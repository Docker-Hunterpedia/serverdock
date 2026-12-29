//go:build integration

package volumes

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/loads"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

func loadAgent(t *testing.T, inst string) *agentops.Client {
	t.Helper()
	docker := dockerapi.New(dockerapi.DefaultSocket)
	t.Cleanup(docker.Close)
	log := slog.New(slog.DiscardHandler)
	ops, err := agentops.Handlers(agentops.Deps{Docker: docker, Instance: inst, CheckCreate: policy.CheckCreateAgent, PanelOps: agentops.PanelOps, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := hub.New(ctx, log)
	a, b := net.Pipe()
	var wg sync.WaitGroup
	wg.Go(func() { _ = h.Attach(ctx, hub.LocalID, a, 0) })
	wg.Go(func() {
		_ = agent.Serve(ctx, b, agent.Config{Logs: docker, Version: "t", Mode: agent.ModeLocal, Ops: ops}, 0, log)
	})
	t.Cleanup(func() { cancel(); wg.Wait() })
	for range 500 {
		if s, ok := h.Get(hub.LocalID); ok {
			<-s.HelloDone()
			return agentops.NewClient(s)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("agent did not attach")
	return nil
}

func dockerOut(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v: %s", args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}

func archive(entries ...tar.Header) string {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	w := tar.NewWriter(z)
	for _, h := range entries {
		h.ModTime = time.Unix(1_700_000_000, 0)
		if h.Mode == 0 {
			h.Mode = 0o640
		}
		if h.Typeflag == tar.TypeReg {
			h.Size = 1
		}
		_ = w.WriteHeader(&h)
		if h.Typeflag == tar.TypeReg {
			_, _ = w.Write([]byte("x"))
		}
	}
	_ = w.Close()
	_ = z.Close()
	return b.String()
}

// An archive into a new volume, with each choice, against real Docker: the volume in use is
// not touched.
func TestIntegrationVolumeLoad(t *testing.T) {
	ctx := context.Background()
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	inst := hex.EncodeToString(b)
	g := newRig(t)
	ops := loadAgent(t, inst)
	g.d.Ops, g.d.Instance = ops, inst
	store := loads.New(loads.Config{DB: g.d.DB, Dir: t.TempDir(), Free: func(string) (uint64, error) { return 1 << 40, nil }, Now: g.d.Now,
		Analyze: func(ctx context.Context, l loads.Load, path string) (string, any, error) {
			return g.d.Analyze(ctx, l, path)
		}})
	store.Register(g.reg, g.d.LoadTarget)
	g.d.Loads = store
	for _, q := range []string{
		`INSERT OR IGNORE INTO users(id, username, scope, created_at) VALUES (1, 'alice', 'admin', 1)`,
		`INSERT INTO sessions(id_hash, public_id, user_id, created_at, last_seen_at, idle_expires_at, abs_expires_at, mfa_fresh_until, ip_key, user_agent) VALUES (x'01', 's1', 1, 1, 1, 4102444800, 4102444800, 4102444800, 'ip', 'ua')`,
	} {
		if _, err := g.d.DB.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	me := actions.UserSessionActor("1", "s1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().AddDate(10, 0, 0))

	live, err := deploy.DockerVolumeName(inst, 1, "data", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		out, _ := exec.Command("docker", "volume", "ls", "-q", "--filter", "label=serverdock.instance="+inst).Output()
		for _, v := range strings.Fields(string(out)) {
			_ = exec.Command("docker", "volume", "rm", "-f", v).Run()
		}
	})
	if err := ops.VolumeCreateNew(ctx, live, 1); err != nil {
		t.Fatal(err)
	}
	dockerOut(t, "run", "--rm", "-v", live+":/v", "alpine", "sh", "-c", "echo old > /v/kept && chown -R 1000:1000 /v")

	files := archive(
		tar.Header{Name: "uploads/", Typeflag: tar.TypeDir, Mode: 0o750, Uid: 501, Gid: 20},
		tar.Header{Name: "uploads/a.txt", Typeflag: tar.TypeReg, Uid: 501, Gid: 20},
		tar.Header{Name: "uploads/deep/er/b.txt", Typeflag: tar.TypeReg, Uid: 501, Gid: 20},
		tar.Header{Name: "uploads/link", Typeflag: tar.TypeSymlink, Linkname: "a.txt", Mode: 0o777, Uid: 501, Gid: 20},
	)
	look := `cd /v && stat -c '%u:%g %a %n' . && find . -mindepth 1 | sort | xargs stat -c '%u:%g %a %n'`
	for _, c := range []struct {
		name, owner string
		strip       bool
		want        []string
	}{
		{"as the volume", "volume", true, []string{"1000:1000 750 .", "1000:1000 640 ./a.txt", "1000:1000 640 ./deep/er/b.txt", "1000:1000 777 ./link"}},
		{"as the archive", "archive", false, []string{"0:0 755 .", "501:20 750 ./uploads", "501:20 640 ./uploads/a.txt", "0:0 755 ./uploads/deep"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, err := g.call(me, "loads.begin", map[string]any{"service": "shop/web", "volume": "data", "name": "f.tar.gz", "bytes": len(files)})
			if err != nil {
				t.Fatal(err)
			}
			id := out.(loads.BeginOut).Upload
			if _, err := store.Receive(ctx, loads.Owner{User: "1", Session: "s1"}, id, strings.NewReader(files)); err != nil {
				t.Fatal(err)
			}
			l, _ := store.Get(ctx, id)
			if !strings.Contains(string(l.Findings), `"owner":"1000:1000"`) || !strings.Contains(string(l.Findings), `"top":"uploads"`) {
				t.Errorf("first reading %s", l.Findings)
			}
			q, err := g.call(me, "volumes.load", map[string]any{"service": "shop/web", "upload": id, "strip_top": c.strip, "owner": c.owner})
			if err != nil {
				t.Fatal(err)
			}
			job := q.(QueuedOut).Job
			g.d.DB.W.Exec(`UPDATE jobs SET state = 'running' WHERE id = ?`, job)
			if err := g.run(job); err != nil {
				l, _ = store.Get(ctx, id)
				t.Fatal(err, l.Error)
			}
			var part string
			var spare int64
			if err := g.d.DB.R.QueryRow(`SELECT id, part FROM spare_volumes WHERE state = 'ready' AND reason = 'load'`).Scan(&spare, &part); err != nil {
				t.Fatal(err)
			}
			name, _ := deploy.DockerVolumeName(inst, 1, "data", part)
			got := dockerOut(t, "run", "--rm", "-v", name+":/v:ro", "alpine", "sh", "-c", look)
			for _, line := range c.want {
				if !strings.Contains(got+"\n", line+"\n") {
					t.Errorf("no %q in\n%s", line, got)
				}
			}
			if was := dockerOut(t, "run", "--rm", "-v", live+":/v:ro", "alpine", "cat", "/v/kept"); was != "old" {
				t.Errorf("the volume in use was changed: %q", was)
			}
			g.d.DB.W.Exec(`UPDATE spare_volumes SET state = 'failed' WHERE id = ?`, spare)
			g.d.DB.W.Exec(`UPDATE jobs SET state = 'succeeded' WHERE id = ?`, job)
		})
	}
}
