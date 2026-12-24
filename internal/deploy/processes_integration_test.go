//go:build integration

package deploy

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0043 on a real Docker, with the production create checks: three copies of web and a
// worker, on a project network. The worker is made by the agent's own check, has no name,
// and reaches web by name; Docker gives every copy's address for that name; and a second
// deploy loses no request.
func TestCopiesAndAWorkerOnARealDaemon(t *testing.T) {
	g, ref := newSwitchRig(t)
	x := newITRunner(t, g, itProjectNets(t, g, itPool(t)))
	// Container names are the daemon's: a project of its own keeps runs side by side apart.
	mustExec(t, x.st, `UPDATE projects SET name = ? WHERE id = 1`, "x43a-"+g.inst[:8])
	port := itFreePort(t)
	mustExec(t, x.st, `UPDATE services SET public_port = ?, container_port = 8080 WHERE id = ?`, port, x.svc)
	snap := itPeerSnapshot(ref, "/cgi-bin/id", 30)
	snap.Replicas = 3
	snap.Processes = []Process{{Name: "worker", Command: []string{"sleep", "3600"}, Replicas: 1,
		Health: ProcessHealth{Kind: "running", TimeoutS: 20, Passes: 1}}}
	// The routes are ready, as after the server's first sync.
	if err := x.rt.ApplyRoutes(g.ctx, func() error { x.rt.state.replace(nil); return nil }); err != nil {
		t.Fatal(err)
	}
	d1, err := x.deployService(t, x.svc, snap)
	if err != nil {
		status, code, reason, _ := x.row(t, d1)
		t.Fatalf("%v / %s %s %q", err, status, code, reason)
	}
	project := policy.ProjectNetworkName(g.inst, 1)
	// The containers of a deploy, the worker apart, with each one's project address.
	of := func(d int64) (web map[string]string, worker string) {
		web = map[string]string{}
		for _, id := range x.idsOfDeploy(t, d) {
			out := itDocker(t, "inspect", "-f", `{{index .Config.Labels "`+policy.LabelProcess+`"}}|{{(index .NetworkSettings.Networks "`+project+`").IPAddress}}|{{json (index .NetworkSettings.Networks "`+project+`").Aliases}}`, id)
			part := strings.SplitN(out, "|", 3)
			if part[0] == "worker" {
				worker = id
				if strings.Contains(part[2], `"web"`) {
					t.Error("the worker has web's name:", out)
				}
				continue
			}
			web[id] = part[1]
		}
		if len(web) != 3 || worker == "" {
			t.Fatalf("deploy %d: %d web containers, worker %q", d, len(web), worker)
		}
		return web, worker
	}
	web, worker := of(d1)
	want := []string{}
	for _, ip := range web {
		want = append(want, ip)
	}
	// The dot keeps nslookup from adding the host's search domain, which this network cannot ask.
	out, _ := itRun(t, "busybox:musl", "", []string{project}, "nslookup", "-type=a", "web.")
	for _, ip := range want {
		if !strings.Contains(out, ip) {
			t.Errorf("Docker's DNS does not give %s for web:\n%s", ip, out)
		}
	}
	if got := itDocker(t, "exec", worker, "wget", "-q", "-T", "5", "-O-", "http://web:8080/cgi-bin/id"); !strings.HasPrefix(got, "app-") {
		t.Errorf("the worker asked web: %q", got)
	}
	if out, ok := itRun(t, "busybox:musl", "", []string{project}, "nslookup", "-type=a", "worker."); ok {
		t.Error("the worker resolves by name:", out)
	}

	bodies := func(m map[string]string) (out []string) {
		for id := range m {
			out = append(out, "app-"+id[:12])
		}
		return out
	}
	old := bodies(web)
	load := startLoad(t, []itTarget{{"the app", "http://127.0.0.1:" + strconv.Itoa(port) + "/cgi-bin/id", func(s int, b string) string {
		if s/100 != 2 || !strings.HasPrefix(b, "app-") {
			return fmt.Sprintf("%d %q", s, b)
		}
		return ""
	}, nil}})
	time.Sleep(300 * time.Millisecond)
	d2, err := x.deployService(t, x.svc, snap)
	time.Sleep(300 * time.Millisecond)
	load.finish()
	total, bad, drops, _, fails := load.report(t)
	for _, a := range load.anoms {
		t.Logf("anomaly at %s", a)
	}
	if err != nil {
		t.Fatal(err)
	}
	if total == 0 || bad != 0 || drops != 0 || fails != 0 {
		t.Fatalf("requests %d, wrong %d, dropped %d, failed %d", total, bad, drops, fails)
	}
	web2, _ := of(d2)
	seen := map[string]bool{}
	for _, c := range load.counters {
		for b := range c.seen() {
			seen[b] = true
			if !slices.Contains(old, b) && !slices.Contains(bodies(web2), b) {
				t.Errorf("an answer from neither version's web: %q", b)
			}
		}
	}
	for _, b := range bodies(web2) {
		if !seen[b] {
			t.Errorf("%s was never asked", b)
		}
	}
	if left := x.idsOfDeploy(t, d1); len(left) != 0 {
		t.Errorf("%d containers of the old version are left", len(left))
	}
}
