//go:build integration

package main

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
)

// Plan 0046 A, "Crash points": an app with a volume moves between the panel's server and enrolled
// ones, and something is cut at one step: ServerDock is killed (K1 to K12), or an agent, its
// connection or its Docker goes away. After the cut and a restart exactly one copy of the app
// runs, on the side the row names, its data is there, no volume that a person may need is gone,
// and a new try or the way back works.
//
// Each case has its own hub and agents (the M10b rig). All of them use the one Docker daemon of
// the machine, not two as the plan's test plan says; installs are told apart by their instance
// label. So an image is never pulled to a daemon that lacks it. An agent's Docker "goes away" by
// cutting the relay between the agent and the daemon's socket, so its containers run on.
//
// Not here: a DNS record that ServerDock itself changes (the rig has no Cloudflare); K10 is run with
// a record of the person's own.
//
// To run them: SD_TEST_APP_IMAGE, SD_TEST_REMOTE_APP_IMAGE (a TLS registry on the Docker bridge)
// and Pebble as for the other remote-agent tests (job integration-moves of ci.yml sets them up),
// then for one group, here the cases where only Docker goes away:
//
//	go test -tags integration -count=1 -timeout 20m -v \
//	  -run '^TestIntegrationMoveServerGone$/./^docker-away$' ./cmd/serverdock

// moveMarker is what version 1 writes into its volume.
const (
	moveMarker = "data-of-the-old-app"
	newMarker  = "written-after-the-move"
	// backWithin is the time within which exactly one of the two apps must run, and nothing of a
	// failed move be left, once every server is there again.
	backWithin = 3 * time.Minute
)

// cable is a relay that can be cut: open connections are closed and new ones are refused until it
// is mended.
type cable struct {
	ln     net.Listener
	mu     sync.Mutex
	broken bool
	conns  []net.Conn
}

func startCable(t *testing.T, network, listen, target string) *cable {
	t.Helper()
	ln, err := net.Listen(network, listen)
	if err != nil {
		t.Fatal(err)
	}
	c := &cable{ln: ln}
	var wg sync.WaitGroup
	t.Cleanup(func() { _ = ln.Close(); c.cut(); wg.Wait() })
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial(network, target)
			c.mu.Lock()
			if err != nil || c.broken {
				c.mu.Unlock()
				_ = in.Close()
				if err == nil {
					_ = out.Close()
				}
				continue
			}
			c.conns = append(c.conns, in, out)
			c.mu.Unlock()
			wg.Add(2)
			pipe := func(dst, src net.Conn) {
				defer wg.Done()
				if _, err := io.Copy(dst, src); err != nil {
					// Nobody takes what src sends: left open, Docker would go on holding an
					// archive that its reader has closed, and the container it reads from.
					_, _ = dst.Close(), src.Close()
					return
				}
				// A stream that ends one way still has an answer to come the other way.
				if h, ok := dst.(interface{ CloseWrite() error }); ok {
					_ = h.CloseWrite()
				} else {
					_ = dst.Close()
				}
			}
			go pipe(out, in)
			go pipe(in, out)
		}
	}()
	return c
}

func (c *cable) cut() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.broken = true
	for _, n := range c.conns {
		_ = n.Close()
	}
	c.conns = nil
}

func (c *cable) mend() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.broken = false
}

// moveRoute is where the app is and where it goes: "" is the panel's server.
type moveRoute struct{ from, to string }

var (
	outward = moveRoute{"", "web1"}
	inward  = moveRoute{"web1", ""}
	across  = moveRoute{"web1", "web2"}
)

type moveRig struct {
	*remoteRig
	route          moveRoute
	side           map[string]*rigAgent
	agentCable     map[string]*cable
	dockerCable    map[string]*cable
	oldSvc, newSvc int64
	job            int64
}

func newMoveRig(t *testing.T, route moveRoute) *moveRig {
	t.Helper()
	return newMoveRigOn(t, route, "")
}

// newMoveRigOn is newMoveRig; with a repository's URL the app is built from it, not pulled.
func newMoveRigOn(t *testing.T, route moveRoute, gitURL string) *moveRig {
	t.Helper()
	return newMoveRigWith(t, route, gitURL, false)
}

// newMoveRigWith is newMoveRigOn; with proxy the server the app goes to serves names.
func newMoveRigWith(t *testing.T, route moveRoute, gitURL string, proxy bool) *moveRig {
	t.Helper()
	if gitURL != "" {
		// An image left by one rig is one that the next rig's server "did not load".
		removeNewBuiltImages(t)
	}
	m := &moveRig{remoteRig: newRemoteRig(t, rigOpts{armed: true, gitURL: gitURL}), route: route, side: map[string]*rigAgent{},
		agentCable: map[string]*cable{}, dockerCable: map[string]*cable{}}
	// A case that did not get where it waits says what became of the move.
	t.Cleanup(func() {
		if t.Failed() && m.job != 0 {
			state, reason, _ := m.row()
			t.Logf("the move's row: %q %q", state, reason)
		}
	})
	for _, name := range []string{route.from, route.to} {
		if name == "" {
			continue
		}
		ac := startCable(t, "tcp", "127.0.0.1:0", m.agentListen)
		sock := filepath.Join(m.dir, "d-"+name+".sock")
		dc := startCable(t, "unix", sock, "/var/run/docker.sock")
		m.via, m.viaDocker = "wss://"+ac.ln.Addr().String()+agent.ConnectPath, sock
		m.side[name] = m.addAgent(name, proxy && name == route.to)
		m.agentCable[name], m.dockerCable[name] = ac, dc
		m.waitSynced(name, 90*time.Second)
	}
	in := map[string]any{"project": "mv", "name": "app", "image_ref": m.remoteImage, "container_port": 8080,
		"health": map[string]any{"kind": "tcp", "timeout_s": 60, "passes": 1}, "drain_s": 10, "stop_grace_s": 2}
	if gitURL != "" {
		delete(in, "image_ref")
		in["git"] = map[string]any{"repo_url": "https://github.com/acme/app.git", "branch": "main"}
		t.Cleanup(func() { m.removeBuildObjects() })
	}
	if route.from != "" {
		in["server"] = route.from
	}
	m.admin.must("services.create", in)
	m.admin.reauth()
	m.admin.mustConfirm("services.set_volumes", "mv/app", map[string]any{"service": "mv/app", "volumes": []any{map[string]any{"kind": "volume", "name": "data", "target": "/data"}}})
	start := "services.deploy"
	if gitURL != "" {
		start = "builds.start"
	}
	m.admin.must(start, map[string]any{"service": "mv/app"})
	m.waitSucceeded("mv/app", 1, 4*time.Minute)
	m.oldSvc = m.serviceID("mv/app")
	// Enough that does not compress for the copy to be more than one write.
	m.exec(m.only(route.from, m.oldSvc), "dd if=/dev/urandom of=/data/big bs=1M count=64 2>/dev/null && printf %s "+moveMarker+" > /data/file")
	return m
}

func (m *moveRig) instance(side string) string {
	if side == "" {
		return m.hubInstance
	}
	return m.side[side].instance
}

func (m *moveRig) volume(side string, svc int64) string {
	return "sd-" + m.instance(side)[:8] + "-s" + i64s(svc) + "-data"
}

func (m *moveRig) exec(container, script string) {
	m.t.Helper()
	if out, err := exec.Command("docker", "exec", container, "sh", "-c", script).CombinedOutput(); err != nil {
		m.t.Fatalf("docker exec: %v: %s", err, out)
	}
}

// only is the one running container of the service on that side.
func (m *moveRig) only(side string, svc int64) string {
	m.t.Helper()
	c := m.runningOf(m.instance(side), svc)
	if len(c) != 1 {
		m.t.Fatalf("%d running containers of service %d on %q, want 1", len(c), svc, side)
	}
	return c[0].ID
}

func (m *moveRig) hasVolume(volume string) bool {
	return exec.Command("docker", "volume", "inspect", volume).Run() == nil
}

// read answers data/file of a volume, or "" with false when there is no such volume.
func (m *moveRig) read(volume string) (string, bool) {
	m.t.Helper()
	if !m.hasVolume(volume) {
		return "", false // docker run would make it
	}
	out, err := exec.Command("docker", "run", "--rm", "--network", "none", "-v", volume+":/d:ro", m.localImage, "cat", "/d/file").Output()
	if err != nil {
		m.t.Fatalf("reading volume %s: %v", volume, err)
	}
	return string(out), true
}

func (m *moveRig) holds(volume, want, when string) {
	m.t.Helper()
	if got, ok := m.read(volume); !ok || got != want {
		m.t.Errorf("%s: volume %s holds %q (there: %v), want %q", when, volume, got, ok, want)
	}
}

// refOf is the service's name now ("" when it was deleted).
func (m *moveRig) refOf(svc int64) string {
	var ref string
	m.scan(`SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, []any{svc}, &ref)
	return ref
}

func (m *moveRig) row() (state, reason string, stopped bool) {
	m.scan(`SELECT state, COALESCE(reason, ''), stopped_at IS NOT NULL FROM app_moves ORDER BY id DESC LIMIT 1`, nil, &state, &reason, &stopped)
	return
}

// waitPaused is the remote rig's, and ends at once when the move has failed: it cannot reach
// the point then.
func (m *moveRig) waitPaused(point string, limit time.Duration) {
	m.t.Helper()
	p := filepath.Join(m.hookDir, "paused-"+hookName(point))
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(p); err == nil {
			return
		}
		var state, reason string
		if m.scan(`SELECT state, COALESCE(reason, '') FROM app_moves ORDER BY id DESC LIMIT 1`, nil, &state, &reason) && state == "failed" {
			m.t.Fatalf("the hub did not pause at %s: the move is %q %q", point, state, reason)
		}
		time.Sleep(50 * time.Millisecond)
	}
	m.t.Fatalf("the hub did not pause at %s within %s", point, limit)
}

// askMove reads the plan and confirms it with every tick it asks for.
func (m *moveRig) askMove(ref string, in map[string]any) map[string]any {
	m.t.Helper()
	confirmed(in, m.admin.must("moves.plan", in), m.t)
	m.admin.reauth()
	return m.admin.mustConfirm("moves.move", ref, in)
}

// confirmed puts a plan's value and its ticks into the confirmation.
func confirmed(in, plan map[string]any, t *testing.T) {
	t.Helper()
	if ready, _ := plan["ready"].(bool); !ready {
		t.Fatalf("blocked: %v", plan["blocks"])
	}
	var accept []string
	ticks, _ := plan["ticks"].([]any)
	for _, v := range ticks {
		tick, _ := v.(map[string]any)
		key, _ := tick["key"].(string)
		accept = append(accept, key)
	}
	in["accept"], in["plan"] = accept, plan["plan"]
}

// move asks for the move and remembers the new app.
func (m *moveRig) move() {
	m.t.Helper()
	ref := m.refOf(m.oldSvc)
	in := map[string]any{"service": ref, "server": m.route.to, "keep_name": true}
	if m.route.to == "" {
		in["server"] = "local"
	}
	out := m.askMove(ref, in)
	job, _ := out["job"].(float64)
	m.job = int64(job)
	newRef, _ := out["service"].(string)
	m.newSvc = m.serviceID(newRef)
	if m.job == 0 || m.newSvc == 0 {
		m.t.Fatalf("moves.move answered without a job or an app (keys: %v)", keysOf(out))
	}
}

func (m *moveRig) goBack() {
	m.t.Helper()
	ref := m.refOf(m.newSvc)
	in := map[string]any{"service": ref}
	confirmed(in, m.admin.must("moves.back_plan", in), m.t)
	m.admin.reauth()
	out := m.admin.mustConfirm("moves.go_back", ref, in)
	job, _ := out["job"].(float64)
	m.job = int64(job)
}

// settled waits until the job has ended and the move is in no open state.
func (m *moveRig) settled() string {
	m.t.Helper()
	var state string
	m.waitFor("the move to end", 6*time.Minute, func() bool {
		var job string
		m.scan(`SELECT state FROM jobs WHERE id = ?`, []any{m.job}, &job)
		state, _, _ = m.row()
		return job != "" && job != "queued" && job != "running" && state != "preparing" && state != "running" && state != "returning"
	})
	return state
}

// oneRuns waits until the one running container of the two apps is that side's app.
func (m *moveRig) oneRuns(oldRuns bool) string {
	m.t.Helper()
	var id string
	var seen string
	deadline := time.Now().Add(backWithin)
	for time.Now().Before(deadline) {
		a, b := m.runningOf(m.instance(m.route.from), m.oldSvc), m.runningOf(m.instance(m.route.to), m.newSvc)
		seen = "old " + i64s(int64(len(a))) + ", new " + i64s(int64(len(b)))
		if oldRuns && len(a) == 1 && len(b) == 0 {
			return a[0].ID
		}
		if !oldRuns && len(a) == 0 && len(b) == 1 {
			return b[0].ID
		}
		time.Sleep(250 * time.Millisecond)
	}
	state, reason, _ := m.row()
	m.t.Fatalf("not the one copy that should run (old app: %v); running: %s; move %s %q", oldRuns, seen, state, reason)
	return id
}

// gone waits until nothing of the service is on that side: no row, no container, no volume.
func (m *moveRig) gone(side string, svc int64) {
	m.t.Helper()
	var left string
	deadline := time.Now().Add(backWithin)
	for time.Now().Before(deadline) {
		ref, ctrs, vol := m.refOf(svc), m.containers(m.instance(side), svc), m.hasVolume(m.volume(side, svc))
		if ref == "" && len(ctrs) == 0 && !vol {
			return
		}
		left = fmt.Sprintf("app %q, %d containers, volume %v", ref, len(ctrs), vol)
		time.Sleep(250 * time.Millisecond)
	}
	var job, spare string
	m.scan(`SELECT COALESCE((SELECT kind || ' ' || state || ' ' || COALESCE(error, '') FROM jobs ORDER BY id DESC LIMIT 1), '')`, nil, &job)
	m.scan(`SELECT COALESCE((SELECT group_concat(volume || ' ' || state || ' ' || reason) FROM spare_volumes), '')`, nil, &spare)
	m.t.Fatalf("the failed move left: %s (last job %q; spare volumes %q)", left, job, spare)
}

func (m *moveRig) activeNull(svc int64) bool {
	var null bool
	m.scan(`SELECT active_deploy_id IS NULL FROM services WHERE id = ?`, []any{svc}, &null)
	return null
}

// isFailed is the state after a move that did not happen: the old app as before, under its name,
// and nothing of the new one.
func (m *moveRig) isFailed() {
	m.t.Helper()
	state, reason, _ := m.row()
	if state != "failed" || reason == "" {
		m.t.Errorf("the move is %q with reason %q, want failed with a reason", state, reason)
	}
	ctr := m.oneRuns(true)
	m.exec(ctr, `test "$(cat /data/file)" = `+moveMarker)
	if ref := m.refOf(m.oldSvc); ref != "mv/app" || m.activeNull(m.oldSvc) {
		m.t.Errorf("the old app is %q (no live version: %v), want mv/app, live", ref, m.activeNull(m.oldSvc))
	}
	m.gone(m.route.to, m.newSvc)
	m.holds(m.volume(m.route.from, m.oldSvc), moveMarker, "after a failed move")
}

// isSwitched is the state after a move that happened.
func (m *moveRig) isSwitched() {
	m.t.Helper()
	if state, reason, _ := m.row(); state != "switched" {
		m.t.Errorf("the move is %q %q, want switched", state, reason)
	}
	ctr := m.oneRuns(false)
	m.exec(ctr, `test "$(cat /data/file)" = `+moveMarker)
	if o, n := m.refOf(m.oldSvc), m.refOf(m.newSvc); o != "mv-2/app" || n != "mv/app" || !m.activeNull(m.oldSvc) || m.activeNull(m.newSvc) {
		m.t.Errorf("old %q (no live version: %v), new %q (no live version: %v): want the names swapped and the new one live",
			o, m.activeNull(m.oldSvc), n, m.activeNull(m.newSvc))
	}
	m.waitFor("the old container removed", 3*time.Minute, func() bool { return len(m.containers(m.instance(m.route.from), m.oldSvc)) == 0 })
	m.holds(m.volume(m.route.from, m.oldSvc), moveMarker, "after the switch")
	// One owner of the data: nothing starts the app that was moved away.
	if code, _ := m.admin.action("services.redeploy", map[string]any{"service": m.refOf(m.oldSvc)}); code == 200 {
		m.t.Error("the old app of a switched move could be redeployed")
	}
}

// isReturned is the state after the way back.
func (m *moveRig) isReturned() {
	m.t.Helper()
	if state, reason, _ := m.row(); state != "returned" {
		m.t.Errorf("the move is %q %q, want returned", state, reason)
	}
	ctr := m.oneRuns(true)
	m.exec(ctr, `test "$(cat /data/file)" = `+moveMarker)
	if o, n := m.refOf(m.oldSvc), m.refOf(m.newSvc); o != "mv/app" || n != "mv-2/app" || m.activeNull(m.oldSvc) || !m.activeNull(m.newSvc) {
		m.t.Errorf("old %q (no live version: %v), new %q (no live version: %v): want the names as before and the old one live",
			o, m.activeNull(m.oldSvc), n, m.activeNull(m.newSvc))
	}
	m.waitFor("the new app's container removed", 3*time.Minute, func() bool { return len(m.containers(m.instance(m.route.to), m.newSvc)) == 0 })
	m.holds(m.volume(m.route.from, m.oldSvc), moveMarker, "after the way back")
	m.holds(m.volume(m.route.to, m.newSvc), newMarker, "after the way back")
}

// switchedThenBack writes on the new app and goes back.
func (m *moveRig) switchedThenBack() {
	m.t.Helper()
	m.exec(m.only(m.route.to, m.newSvc), "printf %s "+newMarker+" > /data/file")
	m.goBack()
	m.settled()
	m.isReturned()
}

// after judges the end of a cut move by what runs and what data it has, not by the row alone,
// then does what a person does next: a new try after a failure, the way back after a switch. An
// end other than want fails the test, and what runs is still looked at.
func (m *moveRig) after(want string) {
	m.t.Helper()
	state := m.settled()
	if want != "" && state != want {
		_, reason, _ := m.row()
		m.t.Errorf("the move ended %q %q, want %q", state, reason, want)
	}
	if state == "switched" {
		m.isSwitched()
		m.switchedThenBack()
		return
	}
	m.isFailed()
	m.move()
	if st := m.settled(); st != "switched" {
		_, reason, _ := m.row()
		m.t.Fatalf("the second try ended %q %q", st, reason)
	}
	m.isSwitched()
}

// killHub ends ServerDock with SIGKILL, starts it again and waits for every server.
func (m *moveRig) killHub() {
	m.t.Helper()
	if err := m.hub.Cmd.Process.Kill(); err != nil {
		m.t.Fatal(err)
	}
	if _, err := m.hub.Wait(10 * time.Second); err != nil {
		m.t.Fatal(err)
	}
	m.startHub()
	m.admin.reauth()
	for name := range m.side {
		m.waitSynced(name, 2*time.Minute)
	}
}

// TestIntegrationMoveKillNine: ServerDock is killed at each row of the plan's table.
func TestIntegrationMoveKillNine(t *testing.T) {
	for _, c := range []struct {
		name  string
		route moveRoute
		point string
		want  string
	}{
		{"K2-pull", outward, "pull:before", "failed"},
		{"K3-jobs-held", outward, "move_held:after", "failed"},
		{"K4-before-the-stop", outward, "move_stopped:before", "failed"},
		{"K5-after-the-stop", outward, "move_stopped:after", "failed"},
		{"K6-in-the-copy", outward, "move_copy:during", "failed"},
		{"K6-in-the-copy-to-the-panel", inward, "move_copy:during", "failed"},
		{"K6-in-the-copy-between-servers", across, "move_copy:during", "failed"},
		{"K7-new-runs", outward, "commit:before", "failed"},
		{"K8-in-the-commit", outward, "move_commit:inside", "failed"},
		{"K9-after-the-commit", outward, "commit:after", "switched"},
		{"K9-after-the-commit-to-the-panel", inward, "commit:after", "switched"},
		{"K9-after-the-commit-between-servers", across, "commit:after", "switched"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMoveRig(t, c.route)
			// Cut before the old app is stopped, it must never stop: the same container, not
			// started again.
			var old, started string
			if c.point == "pull:before" || c.point == "move_held:after" || c.point == "move_stopped:before" {
				old = m.only(c.route.from, m.oldSvc)
				started = m.inspectField(old, "{{.State.StartedAt}}")
			}
			m.arm(c.point)
			m.move()
			m.waitPaused(c.point, 4*time.Minute)
			m.killHub()
			if old != "" {
				m.settled()
				if now := m.only(c.route.from, m.oldSvc); now != old || m.inspectField(now, "{{.State.StartedAt}}") != started {
					m.t.Error("the old app was stopped or made again")
				}
			}
			m.after(c.want)
		})
	}
	// K2, the move queued behind another long job (another move): it simply runs after the
	// restart, and the one that was cut fails.
	t.Run("K2-queued", func(t *testing.T) {
		m := newMoveRig(t, outward)
		m.admin.must("services.create", map[string]any{"project": "other", "name": "app", "image_ref": m.remoteImage, "container_port": 8080,
			"health": map[string]any{"kind": "tcp", "timeout_s": 60, "passes": 1}, "deploy": true})
		m.waitSucceeded("other/app", 1, 4*time.Minute)
		m.arm("pull:before")
		m.askMove("other/app", map[string]any{"service": "other/app", "server": outward.to})
		m.waitPaused("pull:before", 2*time.Minute)
		m.move()
		var job string
		m.scan(`SELECT state FROM jobs WHERE id = ?`, []any{m.job}, &job)
		if job != "queued" {
			t.Fatalf("the move's job is %q, want queued: the case tests nothing", job)
		}
		m.killHub()
		m.after("switched")
	})
	// Between making the new volume and recording it as the move's own: the empty volume stays,
	// and the clean-up says that it did not touch it. A new try has a volume of its own.
	t.Run("volume-made-not-recorded", func(t *testing.T) {
		m := newMoveRig(t, outward)
		m.arm("move_volume:made")
		m.move()
		m.waitPaused("move_volume:made", 4*time.Minute)
		volume := m.volume(outward.to, m.newSvc)
		m.killHub()
		if st := m.settled(); st != "failed" {
			t.Fatalf("the move is %q, want failed", st)
		}
		m.waitFor("the new app deleted", 4*time.Minute, func() bool { return m.refOf(m.newSvc) == "" })
		var result string
		m.scan(`SELECT COALESCE(result, '') FROM jobs WHERE kind = 'service_delete' ORDER BY id DESC LIMIT 1`, nil, &result)
		if !strings.Contains(result, volume+" not touched") {
			t.Errorf("the clean-up does not say that it left %s: %q", volume, result)
		}
		if !m.hasVolume(volume) {
			t.Errorf("the volume %s is gone", volume)
		}
		m.oneRuns(true)
		m.holds(m.volume(outward.from, m.oldSvc), moveMarker, "after the failed move")
		m.move()
		m.settled()
		m.isSwitched()
	})
	for _, c := range []struct{ name, point, want string }{
		{"K11-way-back-before-its-commit", "commit:before", "switched"},
		{"K12-way-back-after-its-commit", "commit:after", "returned"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMoveRig(t, outward)
			m.move()
			m.settled()
			m.isSwitched()
			m.exec(m.only(m.route.to, m.newSvc), "printf %s "+newMarker+" > /data/file")
			m.arm(c.point)
			m.goBack()
			m.waitPaused(c.point, 4*time.Minute)
			m.killHub()
			if st := m.settled(); st != c.want {
				t.Fatalf("the move is %q, want %q", st, c.want)
			}
			if c.want == "returned" {
				m.isReturned()
				return
			}
			_, reason, _ := m.row()
			if reason != "Going back did not happen: it was interrupted" {
				t.Errorf("the reason shown is %q", reason)
			}
			m.oneRuns(false)
			m.holds(m.volume(m.route.from, m.oldSvc), moveMarker, "after an interrupted way back")
			m.goBack()
			m.settled()
			m.isReturned()
		})
	}
}

// TestIntegrationMoveServerGone: an agent dies, its connection drops or its Docker goes away
// while ServerDock waits at one step, and comes back afterwards.
func TestIntegrationMoveServerGone(t *testing.T) {
	cuts := []struct {
		name      string
		cut, back func(m *moveRig, server string)
	}{
		{"agent-dies",
			func(m *moveRig, s string) { m.killAgent(m.side[s]); m.waitDisconnected(s) },
			func(m *moveRig, s string) { m.startAgent(m.side[s]) }},
		{"connection-drops",
			func(m *moveRig, s string) { m.agentCable[s].cut(); m.waitDisconnected(s) },
			func(m *moveRig, s string) { m.agentCable[s].mend() }},
		{"docker-away",
			func(m *moveRig, s string) { m.dockerCable[s].cut() },
			func(m *moveRig, s string) { m.dockerCable[s].mend() }},
	}
	for _, step := range []struct {
		name  string
		route moveRoute
		gone  string // the server that is cut
		point string
		want  string // the plan's answer; "" is either, judged by what the row says
	}{
		{"new-after-the-stop", outward, "web1", "move_stopped:after", "failed"},
		{"new-in-the-copy", outward, "web1", "move_copy:during", "failed"},
		{"new-before-the-commit", outward, "web1", "commit:before", "failed"},
		{"new-after-the-commit", outward, "web1", "commit:after", "switched"},
		{"old-after-the-stop", inward, "web1", "move_stopped:after", "failed"},
		{"old-in-the-copy", inward, "web1", "move_copy:during", "failed"},
	} {
		for _, c := range cuts {
			t.Run(step.name+"/"+c.name, func(t *testing.T) {
				want := step.want
				if c.name == "docker-away" && step.point == "commit:before" {
					want = "" // the server is there and its new app runs: switching is right too
				}
				m := newMoveRig(t, step.route)
				m.arm(step.point)
				m.move()
				m.waitPaused(step.point, 4*time.Minute)
				c.cut(m, step.gone)
				m.release(step.point)
				// The move ends, or says where it stands, while the server is still away.
				if state := m.settled(); want != "" && state != want {
					_, reason, _ := m.row()
					t.Errorf("with the server away the move is %q %q, want %q", state, reason, want)
				}
				if step.gone == step.route.from {
					if n := len(m.runningOf(m.instance(step.route.to), m.newSvc)); n != 0 {
						t.Errorf("%d containers of the new app run although the move did not happen", n)
					}
					if _, _, stopped := m.row(); !stopped {
						t.Error("the row does not say that the old app was stopped")
					}
				}
				if state, _, _ := m.row(); state == "failed" && step.gone == step.route.to && c.name != "docker-away" {
					if ref := m.refOf(m.newSvc); ref != "" {
						if got := m.admin.must("services.get", map[string]any{"service": ref}); got["move_left"] == nil {
							t.Error("the app that the failed move left does not say so")
						}
					} else {
						t.Error("the new app's rows are gone although its server cannot have removed anything")
					}
				}
				c.back(m, step.gone)
				m.waitSynced(step.gone, 3*time.Minute)
				m.after(want)
			})
		}
	}
}

// TestIntegrationMoveKeepsAVolumeThatWasThere: the target already has a volume under the name
// the new app's volume would get, as after a restore of an older state gave out an id again. The
// move fails, and the file in that volume is still there after everything the failure starts.
func TestIntegrationMoveKeepsAVolumeThatWasThere(t *testing.T) {
	for _, labelled := range []bool{true, false} {
		name := map[bool]string{true: "with-our-labels", false: "without-labels"}[labelled]
		t.Run(name, func(t *testing.T) {
			m := newMoveRig(t, outward)
			var next int64
			if !m.scan(`SELECT seq + 1 FROM sqlite_sequence WHERE name = 'services'`, nil, &next) {
				t.Fatal("the next service id could not be read")
			}
			volume := m.volume(m.route.to, next)
			args := []string{"volume", "create"}
			if labelled {
				args = append(args, "--label", agentops.LabelManaged+"=1", "--label", agentops.LabelInstance+"="+m.instance(m.route.to), "--label", agentops.LabelService+"="+i64s(next))
			}
			if out, err := exec.Command("docker", append(args, volume)...).CombinedOutput(); err != nil {
				t.Fatalf("docker volume create: %v: %s", err, out)
			}
			t.Cleanup(func() { _ = exec.Command("docker", "volume", "rm", "-f", volume).Run() })
			const kept = "data-nobody-else-has"
			if out, err := exec.Command("docker", "run", "--rm", "--network", "none", "-v", volume+":/d", m.localImage, "sh", "-c", "printf %s "+kept+" > /d/file").CombinedOutput(); err != nil {
				t.Fatalf("writing the volume: %v: %s", err, out)
			}
			m.move()
			if m.newSvc != next {
				t.Fatalf("the new app got id %d, not %d: the case tests nothing", m.newSvc, next)
			}
			if st := m.settled(); st != "failed" {
				t.Errorf("the move is %q, want failed", st)
			}
			if _, reason, _ := m.row(); !strings.Contains(reason, "already on that server") {
				t.Errorf("the move failed for another reason: %q", reason)
			}
			m.waitFor("the new app deleted", 4*time.Minute, func() bool { return m.refOf(m.newSvc) == "" })
			m.holds(volume, kept, "after the failed move")
			m.oneRuns(true)
			m.holds(m.volume(m.route.from, m.oldSvc), moveMarker, "after the failed move")
		})
	}
}

// enrollAgain enrolls the server anew while its agent is stopped, and starts the agent: the same
// machine (its data directory, so its instance id stays, with a new certificate) or another one
// under the same name (an empty data directory).
func (m *moveRig) enrollAgain(name string, sameMachine bool) {
	m.t.Helper()
	a := m.side[name]
	a.proc.Stop()
	m.waitDisconnected(name)
	m.admin.reauth()
	got := m.admin.must("servers.add", map[string]any{"name": name, "reenroll": true})
	tok, _ := got["token"].(string)
	if tok == "" {
		m.t.Fatalf("servers.add gave no token (keys: %v)", keysOf(got))
	}
	m.addSecret("second enrollment token "+name, tok)
	before := a.instance
	if !sameMachine {
		// The first machine's containers and volumes stay, and are removed with the rest.
		m.agents = append(m.agents, &rigAgent{name: name + "-before", instance: before})
		a.data += "-other"
	}
	file := filepath.Join(m.dir, "token-again-"+name)
	if err := os.WriteFile(file, []byte(tok), 0o600); err != nil {
		m.t.Fatal(err)
	}
	args := []string{"agent", "enroll", "--data", a.data, "--server", m.agentURL(), "--ca-fingerprint", m.fp, "--enroll-token-file", file}
	if sameMachine {
		args = append(args, "--force")
	}
	res := testbin.Run(m.t, testbin.Options{Args: args})
	_ = os.Remove(file)
	if res.Code != 0 {
		m.t.Fatalf("agent enroll exited %d:\n%s%s", res.Code, m.redact(res.Stdout), m.redact(res.Stderr))
	}
	m.startAgent(a)
	m.waitSynced(name, 2*time.Minute)
	if (a.instance == before) != sameMachine {
		m.t.Fatalf("the instance id is the same: %v, want %v", a.instance == before, sameMachine)
	}
}

// TestIntegrationMoveEnrolledAgain: a server is enrolled again during a move, or between the
// move and the way back.
func TestIntegrationMoveEnrolledAgain(t *testing.T) {
	for _, c := range []struct {
		name  string
		route moveRoute
		point string
	}{
		{"new-before-the-commit", outward, "commit:before"},
		{"old-in-the-copy", inward, "move_copy:during"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMoveRig(t, c.route)
			m.arm(c.point)
			m.move()
			m.waitPaused(c.point, 4*time.Minute)
			m.enrollAgain("web1", true)
			m.release(c.point)
			// The confirmed certificate is not the one that answers: the move stops.
			m.after("failed")
		})
	}
	switched := func(t *testing.T, route moveRoute) *moveRig {
		m := newMoveRig(t, route)
		m.move()
		m.settled()
		m.isSwitched()
		m.exec(m.only(route.to, m.newSvc), "printf %s "+newMarker+" > /data/file")
		return m
	}
	// An old server that was enrolled again cannot be gone back to in this version, also as the
	// same machine: fail closed (ADR 0050).
	for _, c := range []struct {
		name        string
		sameMachine bool
	}{{"way-back/old-same-machine", true}, {"way-back/old-another-machine", false}} {
		t.Run(c.name, func(t *testing.T) {
			m := switched(t, inward)
			first := m.instance(inward.from)
			m.enrollAgain("web1", c.sameMachine)
			ref := m.refOf(m.newSvc)
			plan := m.admin.must("moves.back_plan", map[string]any{"service": ref})
			blocks := fmt.Sprint(plan["blocks"])
			if ready, _ := plan["ready"].(bool); ready || !strings.Contains(blocks, "enrolled again") {
				t.Errorf("going back is offered or does not say why not: %s", blocks)
			}
			m.admin.reauth()
			m.admin.confirm = ref
			code, got := m.admin.action("moves.go_back", map[string]any{"service": ref})
			m.admin.confirm = ""
			if msg, _ := got["error_message"].(string); code == 200 || !strings.Contains(msg, "enrolled again") {
				t.Errorf("moves.go_back answered %d %q, want a refusal that says the server was enrolled again", code, msg)
			}
			if state, _, _ := m.row(); state != "switched" {
				t.Errorf("the move is %q, want switched", state)
			}
			m.exec(m.oneRuns(false), `test "$(cat /data/file)" = `+newMarker)
			if n := len(m.containers(first, m.oldSvc)); n != 0 {
				t.Errorf("%d containers of the old app on its old server, want none as after the switch", n)
			}
			m.holds("sd-"+first[:8]+"-s"+i64s(m.oldSvc)+"-data", moveMarker, "on the old server")
		})
	}
	t.Run("way-back/new-another-machine", func(t *testing.T) {
		m := switched(t, outward)
		first := m.instance(outward.to)
		m.enrollAgain("web1", false)
		m.goBack()
		if st := m.settled(); st != "returned" {
			_, reason, _ := m.row()
			t.Fatalf("the move is %q %q, want returned", st, reason)
		}
		ctr := m.only(outward.from, m.oldSvc)
		m.exec(ctr, `test "$(cat /data/file)" = `+moveMarker)
		// Nothing is sent to what is not the confirmed machine: its app and data are as they were.
		if n := len(m.runningOf(first, m.newSvc)); n != 1 {
			t.Errorf("%d containers run on the machine that was replaced, want the 1 that did", n)
		}
		m.holds("sd-"+first[:8]+"-s"+i64s(m.newSvc)+"-data", newMarker, "on the machine that was replaced")
	})
}

func (m *moveRig) removeBuildObjects() {
	label := "label=" + build.LabelBuilder + "=" + m.hubInstance
	for _, id := range strings.Fields(m.docker("ps", "-aq", "--filter", label)) {
		_ = exec.Command("docker", "rm", "-f", "-v", id).Run()
	}
	for _, id := range strings.Fields(m.docker("network", "ls", "-q", "--filter", label)) {
		_ = exec.Command("docker", "network", "rm", id).Run()
	}
	for _, id := range strings.Fields(m.docker("volume", "ls", "-q", "--filter", label)) {
		_ = exec.Command("docker", "volume", "rm", "-f", id).Run()
	}
}

// muslBusybox is busybox:musl by digest: one static program, so an image can be built from
// nothing, without a registry that the builder would have to trust.
const muslBusybox = "busybox@sha256:d08c8fa1bd2ff48a2e28bab531d5076edf66eed42730a526557206210ebe529c"

// builtRepo is a repository whose Dockerfile takes 20 s to build: long enough to cut.
func builtRepo(t *testing.T) *e2eRepo {
	t.Helper()
	repo := newE2ERepo(t)
	id, err := exec.Command("docker", "create", muslBusybox).Output()
	if err != nil {
		t.Fatalf("docker create busybox: %v", err)
	}
	c := strings.TrimSpace(string(id))
	defer func() { _ = exec.Command("docker", "rm", c).Run() }()
	file := filepath.Join(t.TempDir(), "busybox")
	if out, err := exec.Command("docker", "cp", c+":/bin/busybox", file).CombinedOutput(); err != nil {
		t.Fatalf("docker cp: %v: %s", err, out)
	}
	bin, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	dockerfile := "FROM scratch\n"
	for _, name := range []string{"busybox", "sh", "cat", "dd"} {
		dockerfile += "COPY --chmod=0755 busybox /bin/" + name + "\n"
	}
	dockerfile += "COPY index.html /www/index.html\n" +
		"RUN [\"/bin/busybox\", \"sleep\", \"20\"]\n" +
		"CMD [\"/bin/busybox\", \"httpd\", \"-f\", \"-p\", \"8080\", \"-h\", \"/www\"]\n"
	repo.publish(map[string]string{"Dockerfile": dockerfile, "busybox": string(bin), "index.html": "ok\n"})
	return repo
}

// TestIntegrationMoveKillNineInTheBuild is K1: ServerDock is killed while the move builds the
// recorded commit again. The build is interrupted, so the move failed; the old app never
// stopped; the new app is deleted; and a new try moves it.
func TestIntegrationMoveKillNineInTheBuild(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		m10bSkipOrFail(t, "no docker CLI")
	}
	m := newMoveRigOn(t, outward, builtRepo(t).url)
	old := m.only(outward.from, m.oldSvc)
	started := m.inspectField(old, "{{.State.StartedAt}}")
	m.move()
	m.waitFor("the move's build to run", 3*time.Minute, func() bool {
		var status string
		m.scan(`SELECT status FROM builds WHERE service_id = ? ORDER BY id DESC LIMIT 1`, []any{m.newSvc}, &status)
		if status == "succeeded" || status == "failed" {
			t.Fatalf("the build ended %q before it could be cut: the case tests nothing", status)
		}
		return status != "" && status != "queued" && m.docker("ps", "-q", "--filter", "label="+build.LabelBuilder+"="+m.hubInstance) != ""
	})
	m.killHub()
	if st := m.settled(); st != "failed" {
		t.Errorf("the move is %q, want failed", st)
	}
	if now := m.only(outward.from, m.oldSvc); now != old || m.inspectField(now, "{{.State.StartedAt}}") != started {
		t.Error("the old app was stopped or made again, although only the build was cut")
	}
	if _, _, stopped := m.row(); stopped {
		t.Error("the row says the old app was stopped")
	}
	m.after("failed")
}

// TestIntegrationMoveKillNineDomains is K10: ServerDock is killed once the new server answers
// the app's name and before anything about DNS is done.
func TestIntegrationMoveKillNineDomains(t *testing.T) {
	const host = "app.mv.example.com"
	m := newMoveRigWith(t, outward, "", true)
	m.admin.reauth()
	m.admin.must("domains.add", map[string]any{"service": "mv/app", "name": host})
	m.arm("move_dns:before")
	m.move()
	m.waitPaused("move_dns:before", 6*time.Minute)
	m.killHub()
	if st := m.settled(); st != "switched" {
		_, reason, _ := m.row()
		t.Fatalf("the move is %q %q, want switched", st, reason)
	}
	ctr := m.oneRuns(false)
	m.exec(ctr, `test "$(cat /data/file)" = `+moveMarker)
	// The new server serves the name with the new app.
	if body, _ := m.waitAnswer(host, backWithin, appAnswer); body != appOf(ctr) {
		t.Errorf("%s answers %q, want the new app %q", host, body, appOf(ctr))
	}
	var owner int64
	m.scan(`SELECT service_id FROM domains WHERE name = ?`, []any{host}, &owner)
	if owner != m.newSvc {
		t.Errorf("the name belongs to service %d, want the new app %d", owner, m.newSvc)
	}
	// The page says what is still open: the record is the person's to change.
	list := fmt.Sprint(m.admin.must("moves.list", map[string]any{})["moves"])
	if !strings.Contains(list, "waiting_names:["+host+"]") {
		t.Errorf("the list does not say that %s waits for its record: %s", host, list)
	}
	m.holds(m.volume(outward.from, m.oldSvc), moveMarker, "after the switch")
}

// copyApp asks for a copy and remembers the new app as the rig's new one.
func (m *moveRig) copyApp() {
	m.t.Helper()
	ref := m.refOf(m.oldSvc)
	ask := map[string]any{"service": ref, "server": m.route.to, "mode": "copy"}
	in := map[string]any{"service": ref, "server": m.route.to}
	confirmed(in, m.admin.must("moves.plan", ask), m.t)
	m.admin.reauth()
	out := m.admin.mustConfirm("moves.copy", ref, in)
	job, _ := out["job"].(float64)
	m.job = int64(job)
	newRef, _ := out["service"].(string)
	m.newSvc = m.serviceID(newRef)
	if m.job == 0 || m.newSvc == 0 {
		m.t.Fatalf("moves.copy answered without a job or an app (keys: %v)", keysOf(out))
	}
}

// TestIntegrationMoveKillNineOfACopy: ServerDock is killed during a copy. The original runs on,
// untouched; nothing of the failed copy stays; and it can be copied again.
func TestIntegrationMoveKillNineOfACopy(t *testing.T) {
	for _, c := range []struct {
		name  string
		built bool
		point string
	}{
		{"in-the-transfer", false, "move_copy:during"},
		{"built-and-not-yet-live", true, "commit:before"},
	} {
		t.Run(c.name, func(t *testing.T) {
			url := ""
			if c.built {
				url = builtRepo(t).url
			}
			m := newMoveRigOn(t, outward, url)
			old := m.only(outward.from, m.oldSvc)
			started := m.inspectField(old, "{{.State.StartedAt}}")
			untouched := func() {
				t.Helper()
				if now := m.only(outward.from, m.oldSvc); now != old || m.inspectField(now, "{{.State.StartedAt}}") != started {
					t.Error("the original was stopped or made again")
				}
				m.exec(old, `test "$(cat /data/file)" = `+moveMarker)
				if ref := m.refOf(m.oldSvc); ref != "mv/app" || m.activeNull(m.oldSvc) {
					t.Errorf("the original is %q (no live version: %v), want mv/app, live", ref, m.activeNull(m.oldSvc))
				}
			}
			m.arm(c.point)
			m.copyApp()
			m.waitPaused(c.point, 6*time.Minute)
			untouched()
			m.killHub()
			state := m.settled()
			_, reason, _ := m.row()
			t.Logf("after the restart the copy is %q %q", state, reason)
			untouched()
			if state == "failed" {
				m.gone(outward.to, m.newSvc)
				m.copyApp()
				state = m.settled()
			}
			if state != "done" {
				_, reason, _ := m.row()
				t.Fatalf("the copy is %q %q, want done", state, reason)
			}
			untouched()
			m.waitFor("the copy to run", backWithin, func() bool { return len(m.runningOf(m.instance(outward.to), m.newSvc)) == 1 })
			m.exec(m.only(outward.to, m.newSvc), `test "$(cat /data/file)" = `+moveMarker)
		})
	}
}
