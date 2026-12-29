//go:build integration

package deploy

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Plan 0052 on a real Docker: a Stop ends every container and keeps it, the port answers that
// the service is stopped, the restart policy leaves it stopped, and the same containers serve
// again after a Start.
func TestStopAndStartOnARealDocker(t *testing.T) {
	g, ref := newSwitchRig(t)
	x := newITRunner(t, g, nil)
	mustExec(t, x.st, `UPDATE projects SET name = ? WHERE id = 1`, "x52-"+g.inst[:8])
	port := itFreePort(t)
	mustExec(t, x.st, `UPDATE services SET public_port = ?, container_port = 8080 WHERE id = ?`, port, x.svc)
	if err := x.rt.ApplyRoutes(g.ctx, func() error { x.rt.state.replace(nil); return nil }); err != nil {
		t.Fatal(err)
	}
	snap := itStopFirstSnapshot(ref)
	snap.StrategyForced = false
	d, err := x.deployService(t, x.svc, snap)
	if err != nil {
		status, code, reason, _ := x.row(t, d)
		t.Fatalf("%v / %s %s %q", err, status, code, reason)
	}
	mustExec(t, x.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, x.svc)
	ids := x.idsOfDeploy(t, d)
	inspect := func() string {
		return itDocker(t, append([]string{"inspect", "-f", "{{.State.Running}} {{.HostConfig.RestartPolicy.Name}}"}, ids...)...)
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

	mustExec(t, x.st, `UPDATE services SET stopped_at = 'x', stop_job_id = 1000 WHERE id = ?`, x.svc)
	x.r.applyStoppedRoutes(g.ctx)
	if err := x.r.stopContainers(g.ctx, x.svc); err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(inspect()), "\n") {
		if line != "false unless-stopped" {
			t.Errorf("a stopped service's container: %q", line)
		}
	}
	if code, body := page(); code != http.StatusServiceUnavailable || !strings.Contains(body, StoppedPageMessage) {
		t.Errorf("the port of a stopped service: %d %q", code, body)
	}

	mustExec(t, x.st, `UPDATE services SET stopped_at = NULL, stop_job_id = NULL WHERE id = ?`, x.svc)
	if _, err := x.r.startLive(g.ctx, jobs.Job{}, x.svc); err != nil {
		t.Fatal(err)
	}
	x.r.applyStoppedRoutes(g.ctx)
	for _, line := range strings.Split(strings.TrimSpace(inspect()), "\n") {
		if line != "true unless-stopped" {
			t.Errorf("after the Start: %q", line)
		}
	}
	if code, body := page(); code != http.StatusOK || !strings.HasPrefix(body, "app-") {
		t.Errorf("after the Start: %d %q", code, body)
	}
}
