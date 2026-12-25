package deploy

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// The size question against a real enrolled agent over a fake Docker (plan 0046 A with C): in
// the default mode "own" its Docker ops still tell the size of an app's volume, and it
// announces server_ops/1, without which a move from it is blocked.
func TestMoveRoomOfAnEnrolledAgent(t *testing.T) {
	m := newMoveRig(t)
	vol := volumeName(sendInstance, m.old, "data", "")
	f := &sendDaemon{root: t.TempDir(), names: map[string]string{}}
	dir, err := os.MkdirTemp("", "room")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "d.sock"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/system/df"):
			_ = json.NewEncoder(w).Encode(map[string]any{"Volumes": []any{
				map[string]any{"Name": vol, "UsageData": map[string]any{"Size": 1234}},
				map[string]any{"Name": "somebody-elses", "UsageData": map[string]any{"Size": 9}}}})
		case strings.HasSuffix(r.URL.Path, "/volumes"):
			_ = json.NewEncoder(w).Encode(map[string]any{"Volumes": []any{map[string]any{"Name": vol, "Driver": "local"}, map[string]any{"Name": "somebody-elses", "Driver": "local"}}})
		default:
			f.ServeHTTP(w, r)
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	docker := dockerapi.New(filepath.Join(dir, "d.sock"))
	t.Cleanup(docker.Close)
	ops, err := agentops.Handlers(agentops.Deps{Docker: docker, Instance: sendInstance, CheckCreate: policy.CheckCreateAgent,
		Log: slog.New(slog.DiscardHandler), Remote: true, PulledFile: filepath.Join(t.TempDir(), "pulled.json"), DiskFree: roomyDisk})
	if err != nil {
		t.Fatal(err)
	}
	s, _ := pipeAgent(t, ops)
	client := agentops.NewClient(s)
	info, _, err := client.ServerInfo(context.Background())
	if err != nil || !info.HasCap(agent.CapServerOps) || !info.HasCap(agent.CapVolumeStream) {
		t.Fatal(info.Caps, err)
	}
	src := &Runner{cfg: m.runner.cfg}
	src.cfg.Ops, src.cfg.Instance = client, sendInstance
	room := m.runner.readRoom(context.Background(), m.old, src, src)
	// What is free is the real disk's here; only that it was said is looked at.
	if room.Why != "" || room.Sizes["data"] != 1234 || len(room.Sizes) != 1 || room.Free < 0 || room.Total <= 0 {
		t.Fatalf("%+v", room)
	}
}
