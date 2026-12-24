//go:build integration

package deploy

import (
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plans 0042 and 0043 on a real Docker: two web copies and a worker on one volume are all
// stopped for a copy with Stop, the maintenance page is up meanwhile, and all three run again
// after it.
func TestACopyStopsEveryContainerOfTheApp(t *testing.T) {
	g, ref := newSwitchRig(t)
	x := newITRunner(t, g, nil)
	mustExec(t, x.st, `UPDATE projects SET name = ? WHERE id = 1`, "x43a-"+g.inst[:8])
	port := itFreePort(t)
	mustExec(t, x.st, `UPDATE services SET public_port = ?, container_port = 8080 WHERE id = ?`, port, x.svc)
	mustExec(t, x.st, `INSERT INTO service_volumes(service_id, kind, name, target, read_only, created_at) VALUES (?, 'volume', 'data', '/data', 1, 'x')`, x.svc)
	// Read-only, so that two web copies may mount it.
	snap := itStopFirstSnapshot(ref, SnapMount{Kind: "volume", Source: "data", Target: "/data", ReadOnly: true})
	snap.StrategyForced = false
	snap.Replicas = 2
	snap.Processes = []Process{{Name: "worker", Command: []string{"sleep", "3600"}, Replicas: 1,
		Health: ProcessHealth{Kind: "running", TimeoutS: 20, Passes: 1}}}
	if err := x.rt.ApplyRoutes(g.ctx, func() error { x.rt.state.replace(nil); return nil }); err != nil {
		t.Fatal(err)
	}
	d, err := x.deployService(t, x.svc, snap)
	if err != nil {
		status, code, reason, _ := x.row(t, d)
		t.Fatalf("%v / %s %s %q", err, status, code, reason)
	}
	mustExec(t, x.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, x.svc)
	ids := x.idsOfDeploy(t, d)
	if len(ids) != 3 {
		t.Fatalf("%d containers", len(ids))
	}
	// Whether each runs, and when each last ended and started.
	state := func() (running int, finished, started []time.Time) {
		out := itDocker(t, append([]string{"inspect", "-f", "{{.State.Running}} {{.State.FinishedAt}} {{.State.StartedAt}}"}, ids...)...)
		for _, line := range strings.Split(out, "\n") {
			f := strings.Fields(line)
			end, err1 := time.Parse(time.RFC3339Nano, f[1])
			start, err2 := time.Parse(time.RFC3339Nano, f[2])
			if err1 != nil || err2 != nil {
				t.Fatal(line)
			}
			if f[0] == "true" {
				running++
			}
			finished, started = append(finished, end), append(started, start)
		}
		return running, finished, started
	}
	page := func() (int, string) {
		resp, err := (&http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}).Get("http://127.0.0.1:" + strconv.Itoa(port) + "/cgi-bin/id")
		if err != nil {
			return 0, err.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	_, _, before := state()

	h, err := x.r.HoldApp(g.ctx, x.svc)
	if err != nil || len(h.Containers) != 3 {
		t.Fatalf("%+v %v", h, err)
	}
	if code, body := page(); code != http.StatusServiceUnavailable {
		t.Errorf("no maintenance page: %d %q", code, body)
	}
	volume := policy.VolumeDockerName(g.inst, x.svc, "data")
	// The agent starts the app as soon as it has read the volume, so what was stopped is read
	// from Docker's times afterwards.
	_, err = agentops.NewClient(g.sess).VolumeOut(g.ctx, agentops.VolumeOutArgs{Service: x.svc, Volume: volume, Hold: h.Containers[0], Also: h.Containers[1:], Grace: h.Grace, MaxS: 120},
		func(r io.Reader) error {
			_, err := io.Copy(io.Discard, r)
			return err
		})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Release(g.ctx); err != nil {
		t.Fatal(err)
	}
	running, finished, started := state()
	if running != 3 {
		t.Errorf("%d of 3 containers run after the copy", running)
	}
	// All three were stopped at the same time: the last one ended before the first started again.
	if !slices.MaxFunc(finished, time.Time.Compare).Before(slices.MinFunc(started, time.Time.Compare)) {
		t.Errorf("not all were stopped at once: ended %v, started %v", finished, started)
	}
	for i := range started {
		if !started[i].After(before[i]) {
			t.Errorf("container %d was not started again", i)
		}
	}
	if code, body := page(); code != 200 || !strings.HasPrefix(body, "app-") {
		t.Errorf("after the copy: %d %q", code, body)
	}
	if !x.r.AppAnswers(g.ctx, x.svc) {
		t.Error("the app does not answer")
	}
}
