//go:build integration

package main

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// TestIntegrationAgentKillNineMatrix (plan 0036 D6, plan 0031 D10 as amended): the agent is killed with SIGKILL at a
// stage boundary of a remote deploy while the hub goes on. Each row checks the outcome after the job (status, reason,
// app_safe, attention), what the agent's sync settles after it comes back, that the active version alone serves,
// that a stop-first service never has two versions running at once, and the audit trail. Every row prints
// "M10B OUTAGE row=<name> ms=<n>"; the test ends with "M10B MATRIX rows=<n> passed=<n>".
func TestIntegrationAgentKillNineMatrix(t *testing.T) {
	r := newRemoteRig(t, rigOpts{armed: true})
	const server = "km1"
	a := r.addAgent(server, true)
	r.waitSynced(server, 60*time.Second)
	health := map[string]any{"kind": "tcp", "timeout_s": 10, "passes": 1}
	svcs := map[string]string{"blue_green": "km/bg", "stop_first": "km/sf"}
	hosts := map[string]string{"km/bg": "bg.km.example.com", "km/sf": "sf.km.example.com"}
	r.deployWithDomain("km/bg", server, hosts["km/bg"], map[string]any{"strategy": "blue_green", "health": health})
	r.deployWithDomain("km/sf", server, hosts["km/sf"], map[string]any{"strategy": "stop_first", "health": health})

	full := os.Getenv("SD_M10B_FULL") == "1"
	ran, passed := 0, 0
	for _, row := range m10bMatrix {
		if !row.PR && !full {
			continue
		}
		ran++
		name := map[string]string{"blue_green": "bg-", "stop_first": "sf-"}[row.Strategy] + row.Name
		ok := t.Run(name, func(st *testing.T) {
			parent, parentAdmin := r.t, r.admin.t
			r.t, r.admin.t = st, st
			defer func() { r.t, r.admin.t = parent, parentAdmin }()
			r.killRow(a, server, svcs[row.Strategy], hosts[svcs[row.Strategy]], name, row)
		})
		if !ok {
			break // later rows would start from a state nobody checked
		}
		passed++
	}
	fmt.Printf("M10B MATRIX rows=%d passed=%d\n", ran, passed)
}

// activeOf is the service's active deploy id and its attention flag.
func (r *remoteRig) activeOf(svc int64) (int64, string) {
	var id int64
	var att string
	r.scan(`SELECT COALESCE(active_deploy_id, 0), COALESCE(needs_attention, '') FROM services WHERE id = ?`, []any{svc}, &id, &att)
	return id, att
}

// checkRowInvariants: before a row, each service has exactly one running container (the active deploy's), no
// attention flag, and no hook file is left. A violation stops the matrix.
func (r *remoteRig) checkRowInvariants(a *rigAgent, refs ...string) {
	r.t.Helper()
	for _, ref := range refs {
		svc := r.serviceID(ref)
		active, att := r.activeOf(svc)
		run := r.runningOf(a.instance, svc)
		if len(run) != 1 || run[0].Deploy != i64s(active) {
			r.t.Fatalf("invariant: %s has running containers %v, want exactly the active deploy %d's", ref, run, active)
		}
		if att != "" {
			r.t.Fatalf("invariant: %s needs attention (%s)", ref, att)
		}
	}
	if left := r.hookFilesLeft(); len(left) != 0 {
		r.t.Fatalf("invariant: hook files left: %v", left)
	}
}

// watchVersions samples docker ps until the returned function is called, which returns every moment at which
// containers of two deploys of the service ran together (a stop-first service must never have that).
func (r *remoteRig) watchVersions(instance string, svc int64) func() []string {
	stop, done := make(chan struct{}), make(chan []string, 1)
	go func() {
		var seen []string
		for {
			select {
			case <-stop:
				done <- seen
				return
			default:
			}
			out := r.docker("ps", "--filter", "label=serverdock.instance="+instance, "--filter", "label=serverdock.service="+i64s(svc),
				"--filter", "status=running", "--format", `{{.ID}} {{.Label "serverdock.deploy"}}`)
			deploys := map[string]bool{}
			for _, l := range strings.Split(out, "\n") {
				if f := strings.Fields(l); len(f) == 2 {
					deploys[f[1]] = true
				}
			}
			if len(deploys) > 1 {
				seen = append(seen, strings.ReplaceAll(out, "\n", "; "))
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	var once sync.Once
	var res []string
	end := func() []string {
		once.Do(func() { close(stop); res = <-done })
		return res
	}
	r.t.Cleanup(func() { end() })
	return end
}

func sameContainers(a, b []ctr) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// checkAuditOf: every attempt of the deploy's job has one jobs.run_deploy intent with exactly one outcome row
// (actor user/1, executor system); the last outcome is ok for a succeeded deploy and error for a failed one.
// It returns the number of attempts.
func (r *remoteRig) checkAuditOf(deployID int64, status string) int {
	r.t.Helper()
	var job int64
	var attempts int
	if !r.scan(`SELECT j.id, j.attempt FROM jobs j JOIN deploys d ON d.job_id = j.id WHERE d.id = ?`, []any{deployID}, &job, &attempts) {
		r.t.Fatalf("deploy %d has no job", deployID)
	}
	ro, err := store.OpenReadOnly(r.hubData, store.ReadOnlyOptions{})
	if err != nil {
		r.t.Fatal(err)
	}
	defer ro.Close()
	last := ""
	for n := 1; n <= attempts; n++ {
		var intent int64
		var kind, id, exec string
		req := jobs.RequestID(job, n)
		if err := ro.DB.QueryRow(`SELECT id, actor_kind, actor_id, COALESCE(executor, '') FROM audit_log WHERE phase = 'intent' AND action = 'jobs.run_deploy' AND request_id = ?`, req).
			Scan(&intent, &kind, &id, &exec); err != nil {
			r.t.Errorf("attempt %d (%s) has no run_deploy intent: %v", n, req, err)
			continue
		}
		rows, err := ro.DB.Query(`SELECT actor_kind, actor_id, COALESCE(executor, ''), result FROM audit_log WHERE phase = 'outcome' AND intent_id = ?`, intent)
		if err != nil {
			r.t.Fatal(err)
		}
		cnt := 0
		for rows.Next() {
			var ak, ai, ex, res string
			if err := rows.Scan(&ak, &ai, &ex, &res); err != nil {
				rows.Close()
				r.t.Fatal(err)
			}
			cnt++
			last = res
			if ak != "user" || ai != "1" || ex != "system" {
				r.t.Errorf("attempt %d outcome: actor %s/%s executor %q, want user/1, system", n, ak, ai, ex)
			}
		}
		rows.Close()
		if cnt != 1 {
			r.t.Errorf("attempt %d has %d outcome rows, want exactly 1", n, cnt)
		}
	}
	want := "error"
	if status == "succeeded" {
		want = "ok"
	}
	if last != want {
		r.t.Errorf("the last outcome is %q, want %q for a %s deploy", last, want, status)
	}
	return attempts
}

func isGone(code string) bool {
	return code == deploy.CodeServerDisconnected || code == deploy.CodeServerOffline
}

// killRow runs one row of the matrix.
func (r *remoteRig) killRow(a *rigAgent, server, ref, host, name string, row m10bRow) {
	t := r.t
	r.checkRowInvariants(a, "km/bg", "km/sf")
	svc := r.serviceID(ref)
	prev, _ := r.activeOf(svc)
	prevCtr := r.containerOfDeploy(a.instance, prev)
	fast := strings.HasSuffix(row.Name, "-fast")
	point := row.Point
	var twoVersions func() []string
	if row.Strategy == "stop_first" {
		twoVersions = r.watchVersions(a.instance, svc)
	}

	r.arm(point)
	r.admin.must("services.redeploy", map[string]any{"service": ref})
	number := r.countDeploys(ref)
	r.waitPaused(point, 60*time.Second)
	before := r.containers(a.instance, svc)

	killedAt := time.Now()
	r.killAgent(a)
	r.waitDisconnected(server)
	var d dstate
	var released time.Time
	if fast {
		// The agent is back and synced while the job still holds the service's lock: the sync leaves the service
		// alone (its containers are unchanged and the deploy has not ended); the job's own retry settles it.
		r.startAgent(a)
		r.waitSynced(server, 120*time.Second)
		if after := r.containers(a.instance, svc); !sameContainers(before, after) {
			t.Fatalf("the sync touched the service while its job held the lock: %v then %v", before, after)
		}
		if cur := r.deployState(ref, number); terminalDeploy(cur.Status) {
			t.Fatalf("the deploy ended (%s) while paused", cur.Status)
		}
		released = time.Now()
		r.release(point)
		d = r.waitDeploy(ref, number, 120*time.Second, "ending (the retry)", func(d dstate) bool { return terminalDeploy(d.Status) })
	} else {
		released = time.Now()
		r.release(point)
		d = r.waitDeploy(ref, number, 90*time.Second, "ending with the agent down", func(d dstate) bool { return terminalDeploy(d.Status) })
	}
	endedIn := time.Since(released)
	_, att := r.activeOf(svc)
	t.Logf("%s: deploy %d ended %s (%s) %.0fs after the release; attention %q", name, number, d.Status, d.Code, endedIn.Seconds(), att)

	// After the job.
	switch row.Class {
	case m10bOffline:
		if d.Status != "failed" || d.Code != deploy.CodeServerOffline || d.AppSafe != deploy.AppSafeUnknown {
			t.Errorf("after the job: %s %s app_safe %q, want failed, server_offline, unknown", d.Status, d.Code, d.AppSafe)
		}
	case m10bRetried:
		if d.Status != "succeeded" {
			t.Errorf("after the retry: %s %s: %s, want succeeded", d.Status, d.Code, d.Reason)
		}
	case m10bFailedPre, m10bFailedGap:
		if d.Status != "failed" || !isGone(d.Code) {
			t.Errorf("after the job: %s %s: %s, want failed with server_disconnected or server_offline", d.Status, d.Code, d.Reason)
		}
	case m10bSucceeded:
		if d.Status != "succeeded" {
			t.Errorf("after the job: %s %s: %s, want succeeded", d.Status, d.Code, d.Reason)
		}
	case m10bSucceededWarn:
		if d.Status != "succeeded" || d.Code != "warning" || !strings.Contains(d.Reason, "previous container could not be stopped") {
			t.Errorf("after the job: %s code %q reason %q, want succeeded with the warning about the old container", d.Status, d.Code, d.Reason)
		}
	}
	if row.PR {
		switch row.Strategy + " " + row.Point {
		case "blue_green switch:before", "blue_green health:before":
			if d.Code != deploy.CodeServerDisconnected || d.AppSafe != deploy.AppSafeYes {
				t.Errorf("after the job: %s app_safe %q, want server_disconnected, yes", d.Code, d.AppSafe)
			}
		case "stop_first stop_old_first:after", "stop_first health:before":
			if d.Code != deploy.CodeServerDisconnected || d.AppSafe != deploy.AppSafeNo {
				t.Errorf("after the job: %s app_safe %q, want server_disconnected, no", d.Code, d.AppSafe)
			}
			// At the health gate the new container runs and cannot be removed: nothing may start beside it.
			want := deploy.AttentionPreviousDown
			if row.Point == "health:before" {
				want = deploy.AttentionVersionsKept
			}
			if att != want {
				t.Errorf("after the job: attention %q, want %q", att, want)
			}
		}
		if point == "health:before" && endedIn > 20*time.Second {
			t.Errorf("the deploy took %s to end after the release: a revoked or lost session must end the health gate at once", endedIn.Round(time.Second))
		}
	}
	if row.Class == m10bOffline && !sameContainers(before, r.containers(a.instance, svc)) {
		t.Errorf("a candidate or another container appeared while the agent was down")
	}

	// The agent comes back. It applies its saved routes before it dials, then syncs.
	if !fast {
		r.startAgent(a)
	}
	r.waitSynced(server, 120*time.Second)
	succeeded := d.Status == "succeeded"
	wantDeploy := prev
	if succeeded {
		wantDeploy = d.ID
	}
	wantCtr := r.containerOfDeploy(a.instance, wantDeploy)
	if wantCtr == "" {
		t.Fatalf("the deploy that must serve (%d) has no container", wantDeploy)
	}
	body, _ := r.waitAnswer(host, 90*time.Second, func(b string) bool { return b == appOf(wantCtr) })
	fmt.Printf("M10B OUTAGE row=%s ms=%d\n", name, time.Since(killedAt).Milliseconds())

	// After the sync: only the serving deploy's container runs, and a failed deploy's candidate is gone.
	r.waitFor("only the serving container to run for "+ref, 90*time.Second, func() bool {
		run := r.runningOf(a.instance, svc)
		return len(run) == 1 && run[0].ID == wantCtr
	})
	if !succeeded {
		r.waitFor("the failed deploy's container to be removed", 90*time.Second, func() bool {
			for _, c := range r.containers(a.instance, svc) {
				if c.Deploy == i64s(d.ID) {
					return false
				}
			}
			return true
		})
	} else if prevCtr != "" {
		r.waitFor("the old version's container to be removed", 90*time.Second, func() bool { return r.containerOfDeploy(a.instance, prev) == "" })
	}
	cl := r.edgeClient(host, true)
	for i := 0; i < 50; i++ {
		resp, err := cl.Get("https://" + host + "/cgi-bin/id")
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		b := make([]byte, 256)
		n, _ := resp.Body.Read(b)
		resp.Body.Close()
		if got := strings.TrimSpace(string(b[:n])); resp.StatusCode/100 != 2 || got != body {
			t.Fatalf("request %d: HTTP %d %q, want 2xx from the one container %q", i, resp.StatusCode, got, body)
		}
	}
	cl.CloseIdleConnections()
	if twoVersions != nil {
		if seen := twoVersions(); len(seen) != 0 {
			t.Errorf("a stop-first service had two versions running at once: %v", seen)
		}
	}
	if id, a2 := r.activeOf(svc); id != wantDeploy || a2 != "" {
		t.Errorf("after the sync: active deploy %d attention %q, want %d and none", id, a2, wantDeploy)
	}

	attempts := r.checkAuditOf(d.ID, d.Status)
	switch row.Class {
	case m10bOffline, m10bRetried:
		if attempts != 2 {
			t.Errorf("the job ran %d attempts, want 2 (one retry)", attempts)
		}
	}
}
