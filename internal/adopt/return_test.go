package adopt

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// fakeApps stands for the deploys. With no step func there are none, so the job ends after
// the copy, as it does when the first deploy cannot be queued.
type fakeApps struct {
	g *starter
	// step is what a deploy ends with: the job's state and error.
	step    func(service string) (state, why string)
	calls   []string
	clear   error
	left    []string
	stopped map[int64]bool // services whose new app does not run
	started bool           // Clear finds a new container that had started
}

func (f *fakeApps) QueueStep(_ context.Context, _ actions.Actor, _ int64, service, image, digest string) (int64, error) {
	if f.step == nil {
		return 0, ErrNotBuilt
	}
	f.calls = append(f.calls, "deploy "+service)
	if image == "" || !strings.Contains(digest, "@sha256:") {
		return 0, fmt.Errorf("image %q %q", image, digest)
	}
	state, why := f.step(service)
	res, err := f.g.st.W.Exec(`INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at, error)
		VALUES ('deploy', ?, ?, 'user', '1', 'x', '2026-12-25T00:00:00.000Z', '{}', '2099-01-01T00:00:00.000Z', 60, '2026-12-25T00:00:00.000Z', ?)`,
		fmt.Sprintf("fake:%d", len(f.calls)), state, why)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (f *fakeApps) Clear(_ context.Context, services []int64, _ func(string, string, error), ran func() error) ([]string, error) {
	if f.started {
		if err := ran(); err != nil {
			return nil, err
		}
	}
	f.g.w.calls = append(f.g.w.calls, "clear")
	f.calls = append(f.calls, fmt.Sprintf("clear %d", len(services)))
	return f.left, f.clear
}

func (f *fakeApps) Runs(_ context.Context, service int64) (bool, error) {
	return !f.stopped[service], nil
}

func (f *fakeApps) Resync(int64) { f.calls = append(f.calls, "resync") }

// AdoptStart makes the container run again, as Docker does.
func (w *world) AdoptStart(ctx context.Context, ref agentops.AdoptRef) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.change(ctx, "start "+who(ref)); err != nil {
		return err
	}
	a := w.facts[ref.ID]
	a.Running, a.StartedAt = true, "2026-12-25T12:00:00Z"
	w.facts[ref.ID] = a
	return nil
}

func (w *world) VolumeRemove(ctx context.Context, name string, _ int64) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.change(ctx, "remove "+strings.TrimPrefix(name, "sd-aaaaaaaa-"))
}

func succeed(string) (string, string) { return jobs.StateSucceeded, "" }

// returnJob claims the queued adopt_return, as the scheduler does.
func (g *starter) returnJob() jobs.Job {
	g.t.Helper()
	g.exec(`UPDATE jobs SET state = 'succeeded' WHERE kind = 'adopt' AND state IN ('queued', 'running')`)
	g.exec(`UPDATE jobs SET state = 'running' WHERE kind = 'adopt_return' AND state = 'queued'`)
	var id int64
	if err := g.st.R.QueryRow(`SELECT max(id) FROM jobs WHERE kind = 'adopt_return'`).Scan(&id); err != nil {
		g.t.Fatal(err)
	}
	j, err := g.jobs.Get(context.Background(), id)
	if err != nil {
		g.t.Fatal(err)
	}
	return j
}

// ran runs a queued adoption with the given deploys.
func ran(t *testing.T, step func(string) (string, string)) (*starter, error) {
	t.Helper()
	g := newStarter(t)
	g.apps.step = step
	g.queued()
	return g, g.run.Run(context.Background(), g.job())
}

// D4: the services are deployed one at a time in start order, from the old images, and the
// adoption is adopted when all of them run.
func TestAdoptDeploysAndIsAdopted(t *testing.T) {
	g, err := ran(t, succeed)
	if err != nil || g.state() != jobs.AdoptionAdopted {
		t.Fatalf("%v, state %s", err, g.state())
	}
	if !slices.Equal(g.apps.calls, []string{"deploy shop/db", "deploy shop/web", "resync", "resync"}) {
		t.Errorf("calls %q", g.apps.calls)
	}
	if n := g.count("adoptions WHERE step_job_id IS NULL AND finished_at IS NOT NULL"); n != 1 {
		t.Errorf("the step job or the end is wrong")
	}
	// D4-13: each stop and policy change has its rows.
	for action, n := range map[string]int{"adopt.stop": 2, "adopt.restart_policy": 2} {
		if got := g.count("audit_log WHERE phase = 'outcome' AND result = 'ok' AND action = '" + action + "'"); got != n {
			t.Errorf("%s: %d rows, want %d", action, got, n)
		}
	}
	if g.count("audit_log WHERE action = 'adopt.stop' AND target = 'shop-web-1' AND args_json LIKE '%\"adoption\":1%'") == 0 {
		t.Error("the row does not name the container and the adoption")
	}
}

// A deploy that fails, one that does not run any more (SHOULD 3), and a container that came
// back between two deploys (D4-1) each end the job: never adopted.
func TestAdoptIsNotAdopted(t *testing.T) {
	g, err := ran(t, func(string) (string, string) { return jobs.StateFailed, "unhealthy" })
	if err == nil || !strings.Contains(err.Error(), "unhealthy") || g.state() != jobs.AdoptionStarting || len(g.apps.calls) != 1 {
		t.Errorf("a failed deploy: %v, %s, %q", err, g.state(), g.apps.calls)
	}

	g = newStarter(t)
	g.apps.step, g.apps.stopped = succeed, map[int64]bool{1: true, 2: true}
	g.queued()
	if err := g.run.Run(context.Background(), g.job()); err == nil || g.state() != jobs.AdoptionStarting {
		t.Errorf("one that stopped: %v, %s", err, g.state())
	}

	g = newStarter(t)
	g.apps.step = func(string) (string, string) {
		g.w.edit("a", func(c *agentops.AdoptContainer) { c.Running = true })
		return jobs.StateSucceeded, ""
	}
	g.queued()
	if err := g.run.Run(context.Background(), g.job()); err == nil || g.state() != jobs.AdoptionStarting || len(g.apps.calls) != 1 {
		t.Errorf("one that came back: %v, %s, %q", err, g.state(), g.apps.calls)
	}
}

// returned runs an adoption that fails at its first deploy and gives its return job.
func returned(t *testing.T) (*starter, jobs.Job) {
	t.Helper()
	g, err := ran(t, nil)
	if !errors.Is(err, ErrNotBuilt) {
		t.Fatal(err)
	}
	if _, err := g.st.W.Exec(`UPDATE jobs SET state = 'running' WHERE kind = 'adopt'`); err != nil {
		t.Fatal(err)
	}
	var job int64
	if err := g.st.R.QueryRow(`SELECT job_id FROM adoptions`).Scan(&job); err != nil {
		t.Fatal(err)
	}
	if err := g.jobs.Finish(context.Background(), job, jobs.StateFailed, "x"); err != nil {
		t.Fatal(err)
	}
	if g.state() != jobs.AdoptionReturning {
		t.Fatal(g.state())
	}
	g.w.calls = nil
	return g, g.returnJob()
}

// The return: the new app goes first, then each old container gets its policy and is started
// in start order; volumes that no new container ever used are removed. A second run harms
// nothing (D4-10).
func TestAdoptReturnBringsTheOldAppBack(t *testing.T) {
	g, j := returned(t)
	if err := g.run.Run(context.Background(), j); err != nil || g.state() != jobs.AdoptionReturned {
		t.Fatalf("%v, state %s", err, g.state())
	}
	var changes []string
	for _, c := range g.w.calls {
		if !strings.HasPrefix(c, "read") {
			changes = append(changes, c)
		}
	}
	want := []string{"clear", "policy b always", "start b", "policy a always", "start a"}
	if len(changes) < len(want) || !slices.Equal(changes[:len(want)], want) || !strings.HasPrefix(changes[len(changes)-1], "remove ") {
		t.Errorf("changes %q", changes)
	}
	if g.count("audit_log WHERE phase = 'outcome' AND action = 'adopt.start_old'") != 2 {
		t.Error("the starts are not audited")
	}
	g.exec(`UPDATE adoptions SET state = 'returning'`)
	if err := g.run.Run(context.Background(), j); err != nil || g.state() != jobs.AdoptionReturned {
		t.Errorf("a second run: %v, state %s", err, g.state())
	}
}

// D4-7, D4-8, D4-9: a new container that cannot be stopped blocks the old ones; volumes stay
// once a new container was started; a stopped one stays stopped and a gone one is noted.
func TestAdoptReturnRules(t *testing.T) {
	g, j := returned(t)
	g.apps.clear = errors.New("cannot be stopped")
	if err := g.run.Run(context.Background(), j); err == nil || slices.ContainsFunc(g.w.calls, func(c string) bool { return strings.HasPrefix(c, "start") }) {
		t.Errorf("blocked: %v, %q", err, g.w.calls)
	}

	g, j = returned(t)
	g.exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at) SELECT service_id, 1, 'deploy', '{}', 'failed', 'user', '1', '2026-12-25T00:00:00.000Z' FROM adoption_containers LIMIT 1`)
	g.exec(`INSERT INTO deploy_stages(deploy_id, stage, state) SELECT max(id), 'start', 'running' FROM deploys`)
	g.exec(`UPDATE adoption_containers SET was_running = 0 WHERE container_id = ?`, id("b"))
	g.w.on = func(_ context.Context, call string) error {
		if call == "read" {
			g.w.edit("a", func(c *agentops.AdoptContainer) { c.ImageID, c.Gone = "", true })
		}
		return nil
	}
	if err := g.run.Run(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	for _, c := range g.w.calls {
		if strings.HasPrefix(c, "start") || strings.HasPrefix(c, "remove") || strings.HasPrefix(c, "policy a") {
			t.Errorf("%q", c)
		}
	}
	if g.count("adoption_containers WHERE gone = 1") != 1 {
		t.Error("the gone one is not noted")
	}
}

// A new container that had started keeps the volumes, also without a deploy row that says so
// (lost in a power cut), and also when the way back is run again and the container is gone.
func TestAdoptReturnKeepsVolumesOfAStartedContainer(t *testing.T) {
	g, j := returned(t)
	g.apps.started = true
	for range 2 {
		if err := g.run.Run(context.Background(), j); err != nil {
			t.Fatal(err)
		}
		g.apps.started = false
		g.exec(`UPDATE adoptions SET state = 'returning'`)
	}
	if slices.ContainsFunc(g.w.calls, func(c string) bool { return strings.HasPrefix(c, "remove ") }) {
		t.Errorf("%q", g.w.calls)
	}
}

// M3, SHOULD 6: every old container is tried; when the last try ends the job, one alert is
// recorded, and the end of the adoption resolves it.
func TestAdoptReturnTriesEveryContainer(t *testing.T) {
	g, j := returned(t)
	var resolved []string
	g.d.Resolve = func(key string) { resolved = append(resolved, key) }
	g.register()
	g.w.on = func(_ context.Context, call string) error {
		if call == "start b" {
			return errors.New("no")
		}
		return nil
	}
	err := g.run.Run(context.Background(), j)
	if err == nil || !strings.Contains(err.Error(), "could not be started") || !slices.Contains(g.w.calls, "start a") {
		t.Fatalf("%v, %q", err, g.w.calls)
	}
	if n := g.count("alerts"); n != 0 {
		t.Fatalf("%d alerts before the last try ended", n)
	}
	if err := g.jobs.Finish(context.Background(), j.ID, jobs.StateFailed, "x"); err != nil || g.state() != jobs.AdoptionAttention {
		t.Fatalf("%v, state %s", err, g.state())
	}
	if got := g.text(`SELECT kind, title, instr(detail, 'could not be started') > 0 FROM alerts`); got != "adoption_attention|Adoption needs attention: shop|1" {
		t.Errorf("alert %s", got)
	}
	if _, err := g.invoke1(fresh(), "adopt.close", `{"project":"shop","state":"attention"}`, "shop"); err != nil {
		t.Fatal(err)
	}
	if len(resolved) != 1 || resolved[0] != g.text(`SELECT key FROM alerts`) {
		t.Errorf("resolved %q", resolved)
	}
}

// D4-11, SHOULD 7: go_back and close need the typed name and a fresh code.
func TestAdoptGoBackAndClose(t *testing.T) {
	g, err := ran(t, succeed)
	if err != nil {
		t.Fatal(err)
	}
	call := func(name string, a actions.Actor, raw, confirm string) error {
		_, err := g.reg.Invoke(context.Background(), a, name, []byte(raw), actions.Options{Confirm: confirm})
		return err
	}
	for _, name := range []string{"adopt.go_back", "adopt.close"} {
		for what, err := range map[string]error{
			"no code":    call(name, admin(), `{"project":"shop"}`, "shop"),
			"wrong name": call(name, fresh(), `{"project":"shop"}`, "shoq"),
			"a token":    call(name, actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin), `{"project":"shop"}`, "shop"),
		} {
			if err == nil {
				t.Errorf("%s with %s was allowed", name, what)
			}
		}
	}
	g.w.edit("a", func(c *agentops.AdoptContainer) { c.ImageID, c.Gone = "", true })
	if err := call("adopt.go_back", fresh(), `{"project":"shop"}`, "shop"); err == nil || !strings.Contains(err.Error(), "shop-web-1") || g.state() != jobs.AdoptionAdopted {
		t.Errorf("a gone container: %v, %s", err, g.state())
	}
	if err := call("adopt.go_back", fresh(), `{"project":"shop","accept_gone":true}`, "shop"); err != nil || g.state() != jobs.AdoptionReturning {
		t.Fatalf("%v, %s", err, g.state())
	}
	if err := call("adopt.close", fresh(), `{"project":"shop"}`, "shop"); err == nil {
		t.Error("closed while going back")
	}
	g.exec(`UPDATE adoptions SET state = 'attention'`)
	// What was shown is what is closed: an answer to another question, or to none, closes nothing.
	for _, raw := range []string{`{"project":"shop"}`, `{"project":"shop","state":"adopted"}`} {
		var ue *actions.UserError
		if err := call("adopt.close", fresh(), raw, "shop"); !errors.As(err, &ue) || ue.Code != "state_changed" || g.state() != jobs.AdoptionAttention {
			t.Errorf("%s: %v, %s", raw, err, g.state())
		}
	}
	if err := call("adopt.close", fresh(), `{"project":"shop","state":"attention"}`, "shop"); err != nil || g.state() != jobs.AdoptionClosed {
		t.Errorf("%v, %s", err, g.state())
	}
}

// Why the adoption did not go on stays in front of what a try of the way back adds, and a
// later try replaces that.
func TestAdoptReturnKeepsTheFirstReason(t *testing.T) {
	g, j := returned(t)
	g.exec(`UPDATE adoptions SET reason = 'the copy failed'`)
	for _, text := range []string{"first", "second"} {
		g.apps.clear = errors.New(text)
		if err := g.run.Run(context.Background(), j); err == nil {
			t.Fatal("went on")
		}
		if got := g.text(`SELECT reason FROM adoptions`); !strings.HasPrefix(got, "the copy failed | the way back: ") || !strings.Contains(got, text) || strings.Count(got, "the way back") != 1 {
			t.Errorf("after %s: %q", text, got)
		}
	}
	g.apps.clear = nil
	if err := g.run.Run(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	if got := g.text(`SELECT state, reason FROM adoptions`); got != "returned|the copy failed" {
		t.Errorf("%q", got)
	}
}

// A failed try is tried again, and a container that the adoption never stopped is not
// started: it is as it was, or somebody else stopped it since.
func TestAdoptReturnRetriesAndLeavesUntouchedOnesAlone(t *testing.T) {
	g, j := returned(t)
	g.apps.clear = errors.New("cannot be stopped")
	if err := g.run.Run(context.Background(), j); !jobs.IsRetryable(err) {
		t.Errorf("not tried again: %v", err)
	}
	g.apps.clear = nil
	g.exec(`UPDATE adoption_containers SET stop_touched = 0, policy_touched = 0`)
	g.w.calls = nil
	if err := g.run.Run(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	for _, c := range g.w.calls {
		if strings.HasPrefix(c, "start") || strings.HasPrefix(c, "policy") || strings.HasPrefix(c, "stop") {
			t.Errorf("an untouched container was changed: %q", c)
		}
	}
}

func (g *starter) invoke1(a actions.Actor, name, raw, confirm string) (any, error) {
	res, err := g.reg.Invoke(context.Background(), a, name, []byte(raw), actions.Options{Confirm: confirm})
	if err != nil {
		return nil, err
	}
	return res.Out, nil
}
