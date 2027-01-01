//go:build integration

package volumes

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log/slog"
	"net"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

func itDocker(t *testing.T, args ...string) string {
	t.Helper()
	// Only stdout: the first run of an image that is not here writes its pull to stderr.
	var stderr strings.Builder
	cmd := exec.Command("docker", args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("docker %s: %v: %s%s", args[0], err, out, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// itAgent is the real agent against the real Docker.
func itAgent(t *testing.T, inst string) *agentops.Client {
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

// A damaged, incomplete, empty or wrong-key copy of a volume, and a download that fails, end
// with the app's own volume as it was, the app running, the restore failed and no new volume
// left. Then the whole copy restores into a new volume with the same files.
func TestIntegrationDamagedVolumeCopyNeverTouchesLive(t *testing.T) {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	inst := hex.EncodeToString(b)
	g := newRig(t)
	g.target()
	g.d.Instance, g.d.Ops = inst, itAgent(t, inst)
	old, err := deploy.DockerVolumeName(inst, 1, "data", "")
	if err != nil {
		t.Fatal(err)
	}
	label := "serverdock.instance=" + inst
	t.Cleanup(func() {
		ids, _ := exec.Command("docker", "ps", "-aq", "--filter", "label="+label).Output()
		for _, id := range strings.Fields(string(ids)) {
			_ = exec.Command("docker", "rm", "-f", "-v", id).Run()
		}
		vols, _ := exec.Command("docker", "volume", "ls", "-q", "--filter", "label="+label).Output()
		for _, v := range strings.Fields(string(vols)) {
			_ = exec.Command("docker", "volume", "rm", v).Run()
		}
	})
	itDocker(t, "volume", "create", "--label", agentops.LabelManaged+"=1", "--label", label, "--label", agentops.LabelService+"=1", old)
	app := itDocker(t, "run", "-d", "--network", "none", "--name", "sd-rt-volume-"+inst[:8], "-v", old+":/data",
		"--label", agentops.LabelManaged+"=1", "--label", label, "--label", agentops.LabelProject+"=1", "--label", agentops.LabelService+"=1",
		"--label", agentops.LabelDeploy+"=1", "--label", agentops.LabelAttempt+"=1", "alpine:3.22", "sleep", "900")
	// Random files of a few MB, so that the copy has several encrypted chunks.
	itDocker(t, "exec", app, "sh", "-c", "cd /data && mkdir d && for i in 1 2 3 4; do head -c 1200000 /dev/urandom > d/f$i; done && echo hello > a")
	sum := func(volume string) string {
		return itDocker(t, "run", "--rm", "--network", "none", "-v", volume+":/data:ro", "alpine:3.22", "sh", "-c",
			"cd /data && find . | sort | xargs stat -c '%F %a %u:%g %n' && find . -type f | sort | xargs sha256sum")
	}
	seeded := sum(old)
	g.schedule(map[string]any{"schedule": "", "mode": "live"})
	if err := g.copyNow("live"); err != nil {
		t.Fatal(err)
	}
	var key string
	if err := g.d.DB.R.QueryRow(`SELECT object_key FROM volume_backups WHERE state = 'verified'`).Scan(&key); err != nil {
		t.Fatal(err)
	}
	good := g.bucket.Object(key)
	if len(good) < 3<<20 {
		t.Fatalf("the copy is %d bytes", len(good))
	}
	itDocker(t, "exec", app, "sh", "-c", "echo later > /data/a && head -c 100 /dev/urandom > /data/d/f1")
	live := sum(old)
	started := itDocker(t, "inspect", "-f", "{{.State.Running}} {{.State.StartedAt}}", app)

	flip := func(at int) []byte {
		c := slices.Clone(good)
		c[at] ^= 1
		return c
	}
	in := map[string]any{"service": svc, "backup": g.copies()[0].ID}
	restore := func() error {
		t.Helper()
		return g.run(g.must(admin(), "volumes.restore", in).(QueuedOut).Job)
	}
	put := func(object []byte) {
		g.bucket.Lock()
		g.bucket.Objects[key] = object
		g.bucket.Unlock()
	}
	openWrapped := g.d.OpenWrapped
	for _, c := range []struct {
		name   string
		object []byte
		key    bool // the data key cannot be opened
		other  bool // another data key opens
	}{
		{name: "a byte changed at the start", object: flip(0)},
		{name: "a byte changed in the first chunk", object: flip(200)},
		{name: "a byte changed in the middle", object: flip(len(good) / 2)},
		{name: "the last byte changed", object: flip(len(good) - 1)},
		{name: "cut in the middle", object: good[:len(good)/2]},
		{name: "the last byte cut off", object: good[:len(good)-1]},
		{name: "a byte added at the end", object: append(slices.Clone(good), 0)},
		{name: "empty", object: []byte{}},
		{name: "an error page", object: []byte("<html><body>502 Bad Gateway</body></html>")},
		{name: "another master key", object: good, key: true},
		{name: "another data key", object: good, other: true},
	} {
		put(c.object)
		if c.key {
			g.d.OpenWrapped = func(string, []byte) ([]byte, error) { return nil, io.ErrUnexpectedEOF }
		}
		if c.other {
			g.d.OpenWrapped = func(string, []byte) ([]byte, error) { return make([]byte, 32), nil }
		}
		err := restore()
		g.d.OpenWrapped = openWrapped
		var state, why string
		if serr := g.d.DB.R.QueryRow(`SELECT state, COALESCE(error, '') FROM spare_volumes ORDER BY id DESC LIMIT 1`).Scan(&state, &why); serr != nil {
			t.Fatal(serr)
		}
		t.Logf("%s: %s", c.name, why)
		if err == nil || state != "failed" || why != "the copy could not be read from the backup target" {
			t.Errorf("%s: %v, %s, %q", c.name, err, state, why)
		}
		if now := sum(old); now != live {
			t.Errorf("%s: the app's volume changed", c.name)
		}
		if now := itDocker(t, "inspect", "-f", "{{.State.Running}} {{.State.StartedAt}}", app); now != started {
			t.Errorf("%s: the app was touched: %s", c.name, now)
		}
		itDocker(t, "exec", app, "true")
		if v := itDocker(t, "volume", "ls", "-q", "--filter", "label="+label); v != old {
			t.Errorf("%s: volumes left: %q", c.name, v)
		}
		if h := itDocker(t, "ps", "-aq", "--filter", "label="+label); len(strings.Fields(h)) != 1 {
			t.Errorf("%s: a helper is left: %q", c.name, h)
		}
	}

	put(good)
	if err := restore(); err != nil {
		t.Fatal(err)
	}
	var restored string
	for _, v := range strings.Fields(itDocker(t, "volume", "ls", "-q", "--filter", "label="+label)) {
		if v != old {
			restored = v
		}
	}
	if now := sum(restored); now != seeded {
		t.Errorf("the restored volume differs:\n%s\n%s", now, seeded)
	}
	if now := sum(old); now != live {
		t.Error("a restore changed the app's own volume")
	}
}
