//go:build integration

package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream/s3test"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// TestIntegrationRemoteVolumes (plan 0042 B7): the volume of an app on an enrolled server is
// copied over the agent's connection, restored there into a new volume and put in use. ServerDock
// is then restarted during a copy and during a restore, and the agent killed during a restore
// and during a copy with Stop: in each case the app ends on one volume, and the next copy and
// restore work without another restart of ServerDock. Last, the agent restarts in the middle of
// a deploy with a helper of a copy left over.
func TestIntegrationRemoteVolumes(t *testing.T) {
	r := newRemoteRig(t, rigOpts{armed: true})
	const server, ref = "edge1", "rv/web"
	a := r.addAgent(server, true)
	r.waitSynced(server, 60*time.Second)

	// The server refuses a loopback S3 endpoint, so the fake one listens on Docker's bridge.
	gw := strings.TrimSpace(r.docker("network", "inspect", "bridge", "-f", "{{(index .IPAM.Config 0).Gateway}}"))
	ln, err := net.Listen("tcp", net.JoinHostPort(gw, "0"))
	if err != nil {
		m10bSkipOrFail(t, "the Docker bridge address cannot be listened on")
	}
	bucket := s3test.New()
	var front atomic.Value // func(*http.Request): sees a request before the bucket does
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if f, ok := front.Load().(func(*http.Request)); ok {
			f(q)
		}
		bucket.ServeHTTP(w, q)
	}))
	_ = srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)

	r.admin.must("services.create", map[string]any{"project": "rv", "name": "web", "server": server, "image_ref": r.remoteImage,
		"container_port": 8080, "health": map[string]any{"kind": "tcp", "timeout_s": 30, "passes": 1}, "drain_s": 10, "stop_grace_s": 2})
	r.admin.reauth()
	r.admin.mustConfirm("services.set_volumes", ref, map[string]any{"service": ref, "volumes": []any{map[string]any{"kind": "volume", "name": "data", "target": "/data"}}})
	r.admin.must("services.deploy", map[string]any{"service": ref})
	r.waitSucceeded(ref, 1, 180*time.Second)
	// The app's own domain: what a visitor gets, not only whether a container runs.
	const host = "web.rv.example.com"
	r.admin.must("domains.add", map[string]any{"service": ref, "name": host})
	serves := func(within time.Duration) {
		t.Helper()
		r.waitAnswer(host, within, appAnswer)
	}
	serves(90 * time.Second)
	orig := "sd-" + a.instance[:8] + "-s" + i64s(r.serviceID(ref)) + "-data"
	g := &volRig{killRig: &killRig{t: t, instance: a.instance}}
	g.sh(orig, volumeFixture)
	// Enough that does not compress for the copy to be under way while a part is uploaded.
	g.sh(orig, "dd if=/dev/urandom of=/v/big bs=1M count=48 2>/dev/null")

	r.admin.reauth()
	r.admin.must("backups.target_set", map[string]any{"endpoint": srv.URL, "region": "us-east-1", "bucket": "bkt",
		"access_key": "AKID", "secret_key": "S3-SECRET-value", "path_style": true, "allow_http": true, "allow_private": true})

	running := func(want string) {
		t.Helper()
		r.waitFor("one container of the app on "+want, 2*time.Minute, func() bool {
			ids := r.runningOf(a.instance, r.serviceID(ref))
			if len(ids) != 1 {
				return false
			}
			return strings.TrimSpace(r.inspectField(ids[0].ID, "{{range .Mounts}}{{.Name}} {{end}}")) == want
		})
	}
	jobEnds := func(out map[string]any, within time.Duration) string {
		t.Helper()
		id := int64(out["job"].(float64))
		var state string
		r.waitFor("job "+strconv.FormatInt(id, 10), within, func() bool {
			r.scan(`SELECT state FROM jobs WHERE id = ?`, []any{id}, &state)
			return state == "succeeded" || state == "failed" || state == "cancelled" || state == "interrupted"
		})
		return state
	}
	copyNow := func(mode string) map[string]any {
		t.Helper()
		r.admin.reauth()
		return r.admin.must("volumes.backup", map[string]any{"service": ref, "volume": "data", "mode": mode})
	}
	restore := func(backup int64) map[string]any {
		t.Helper()
		r.admin.reauth()
		return r.admin.mustConfirm("volumes.restore", ref, map[string]any{"service": ref, "backup": backup})
	}
	lastBackup := func() (id int64, state, reason string) {
		t.Helper()
		r.scan(`SELECT id, state, COALESCE(error, '') FROM volume_backups ORDER BY id DESC LIMIT 1`, nil, &id, &state, &reason)
		return
	}
	// spares are the rows beside the volume in use, as "id state".
	spare := func(state string) (id int64) {
		t.Helper()
		r.waitFor("a "+state+" volume", time.Minute, func() bool {
			return r.scan(`SELECT id FROM spare_volumes WHERE state = ? ORDER BY id DESC LIMIT 1`, []any{state}, &id)
		})
		return id
	}
	volumes := func() []string {
		return strings.Fields(r.docker("volume", "ls", "-q", "--filter", "label=serverdock.instance="+a.instance))
	}

	// 1. A copy with Stop: verified, and the app runs again on its volume.
	want := g.manifest(orig)
	if st := jobEnds(copyNow("stop"), 5*time.Minute); st != "succeeded" {
		_, _, reason := lastBackup()
		t.Fatalf("the copy ended %s: %s", st, reason)
	}
	backup, state, _ := lastBackup()
	if state != "verified" {
		t.Fatalf("the copy is %q", state)
	}
	running(orig)

	// 2. Restored into a new volume on the server, with the same files; none on the hub's install.
	if st := jobEnds(restore(backup), 5*time.Minute); st != "succeeded" {
		t.Fatalf("the restore ended %s", st)
	}
	ready := spare("ready")
	all := volumes()
	if len(all) != 2 {
		t.Fatalf("volumes on the server's install: %v", all)
	}
	restored := all[0]
	if restored == orig {
		restored = all[1]
	}
	if got := g.manifest(restored); got != want {
		t.Errorf("the restored volume differs:\n--- copied\n%s\n--- restored\n%s", want, got)
	}
	if v := r.docker("volume", "ls", "-q", "--filter", "label=serverdock.instance="+r.hubInstance); strings.TrimSpace(v) != "" {
		t.Errorf("the hub's install has volumes: %s", v)
	}
	running(orig)

	// 3. Put in use by a data deploy.
	r.admin.reauth()
	r.admin.mustConfirm("volumes.switch", ref, map[string]any{"service": ref, "volume": "data", "to": ready})
	r.waitSucceeded(ref, 2, 180*time.Second)
	running(restored)
	kept := spare("kept")

	// 4. ServerDock ends during a copy with Stop: the agent starts the app again, the copy is not
	// called good, and the next one works.
	var held atomic.Int32
	release := make(chan struct{})
	front.Store(func(q *http.Request) {
		if q.Method == http.MethodPut && strings.Contains(q.URL.Path, "/volumes/") && held.Add(1) == 1 {
			select {
			case <-release:
			case <-q.Context().Done():
			case <-time.After(time.Minute):
			}
		}
	})
	copyNow("stop")
	r.waitFor("the copy's first upload", 2*time.Minute, func() bool { return held.Load() > 0 })
	r.stopHub()
	close(release)
	r.startHub()
	r.waitSynced(server, 2*time.Minute)
	running(restored)
	if _, state, _ := lastBackup(); state == "verified" {
		t.Fatal("a copy that was cut off is called verified")
	}
	front.Store(func(*http.Request) {})
	if st := jobEnds(copyNow("live"), 5*time.Minute); st != "succeeded" {
		_, _, reason := lastBackup()
		t.Fatalf("the copy after the restart ended %s: %s", st, reason)
	}
	backup, _, _ = lastBackup()

	// 5. ServerDock ends during a restore: what it left on the server goes with the next sync,
	// and the next restore works (step 6 runs one).
	var reads atomic.Int32
	release = make(chan struct{})
	front.Store(func(q *http.Request) {
		if q.Method == http.MethodGet && strings.Contains(q.URL.Path, "/volumes/") && reads.Add(1) == 1 {
			select {
			case <-release:
			case <-q.Context().Done():
			case <-time.After(time.Minute):
			}
		}
	})
	restore(backup)
	r.waitFor("the restore reads the copy", 2*time.Minute, func() bool { return reads.Load() > 0 })
	r.stopHub()
	close(release)
	front.Store(func(*http.Request) {})
	r.startHub()
	r.waitSynced(server, 2*time.Minute)
	running(restored)
	r.waitFor("the cut restore's volume removed", 2*time.Minute, func() bool { return len(volumes()) == 2 })

	// 6. The agent is killed during a restore: the restore fails, and the next one works.
	var gets atomic.Int32
	release = make(chan struct{})
	front.Store(func(q *http.Request) {
		if q.Method == http.MethodGet && strings.Contains(q.URL.Path, "/volumes/") && gets.Add(1) == 1 {
			select {
			case <-release:
			case <-q.Context().Done():
			case <-time.After(time.Minute):
			}
		}
	})
	cut := restore(backup)
	r.waitFor("the restore reads the copy", 2*time.Minute, func() bool { return gets.Load() > 0 })
	r.killAgent(a)
	close(release)
	if st := jobEnds(cut, 3*time.Minute); st == "succeeded" {
		t.Fatal("a restore without its agent succeeded")
	}
	front.Store(func(*http.Request) {})
	r.startAgent(a)
	r.waitSynced(server, 2*time.Minute)
	running(restored)
	if st := jobEnds(restore(backup), 5*time.Minute); st != "succeeded" {
		t.Fatalf("the restore after the agent came back ended %s", st)
	}
	spare("ready")
	// What the cut restore left is gone; the volume in use, the kept one and the new one stay.
	r.waitFor("three volumes", time.Minute, func() bool { return len(volumes()) == 3 })

	// 7. The kept volume goes only when asked, and only it.
	r.admin.reauth()
	r.admin.mustConfirm("volumes.remove_kept", ref, map[string]any{"service": ref, "spare": kept})
	if got := volumes(); len(got) != 2 || strings.Contains(strings.Join(got, " ")+" ", orig+" ") {
		t.Errorf("volumes after removing the kept one: %v", got)
	}
	running(restored)

	// The helpers of volume copies on the server's install.
	helpers := func() []string {
		return strings.Fields(r.docker("ps", "-aq", "--filter", "label=serverdock.instance="+a.instance, "--filter", "label="+policy.LabelVolumeCopy))
	}

	// 8. The agent is killed (SIGKILL) while the volume of a stopped app is read, and starts
	// again at once: the app runs and answers again (not the maintenance page) as soon as the job
	// ends, though the job held the service's lock through both looks of the new session. The job
	// failed, nothing of the copy is kept, and the next one works.
	var puts atomic.Int32
	hold := func() {
		puts.Store(0)
		release = make(chan struct{})
		front.Store(func(q *http.Request) {
			if q.Method == http.MethodPut && strings.Contains(q.URL.Path, "/volumes/") && puts.Add(1) == 1 {
				select {
				case <-release:
				case <-q.Context().Done():
				case <-time.After(2 * time.Minute):
				}
			}
		})
	}
	hold()
	cutCopy := copyNow("stop")
	r.waitFor("the copy's first upload", 2*time.Minute, func() bool { return puts.Load() > 0 })
	if n := len(r.runningOf(a.instance, r.serviceID(ref))); n != 0 {
		t.Fatalf("%d containers of the app run during a copy with Stop", n)
	}
	r.killAgent(a)
	if h := helpers(); len(h) != 1 {
		t.Fatalf("helpers left by the killed agent: %v", h)
	}
	r.startAgent(a)
	r.waitSynced(server, 2*time.Minute)
	time.Sleep(20 * time.Second) // past the second look, with the lock still held by the job
	close(release)
	front.Store(func(*http.Request) {})
	if st := jobEnds(cutCopy, 3*time.Minute); st != "failed" {
		t.Errorf("the job of a copy without its agent ended %s", st)
	}
	serves(30 * time.Second)
	running(restored)
	_, state, reason := lastBackup()
	var key string
	r.scan(`SELECT object_key FROM volume_backups ORDER BY id DESC LIMIT 1`, nil, &key)
	if state != "failed" || reason == "" {
		t.Errorf("the cut copy: %q %q", state, reason)
	}
	if bucket.Object(key) != nil || bucket.Pending() != 0 {
		t.Errorf("something of the cut copy is in the target: %v bytes, %d uploads open", len(bucket.Object(key)), bucket.Pending())
	}
	r.waitFor("no helper left", time.Minute, func() bool { return len(helpers()) == 0 })
	if st := jobEnds(copyNow("stop"), 5*time.Minute); st != "succeeded" {
		_, _, reason := lastBackup()
		t.Fatalf("the copy after the killed agent ended %s: %s", st, reason)
	}
	serves(30 * time.Second)

	// 8b. The same with ServerDock away when the agent comes back: the agent starts the app by
	// itself, before it has anybody to ask.
	hold()
	copyNow("stop")
	r.waitFor("the copy's first upload", 2*time.Minute, func() bool { return puts.Load() > 0 })
	r.killAgent(a)
	r.stopHub()
	close(release)
	front.Store(func(*http.Request) {})
	r.startAgent(a)
	r.waitFor("the app started by the agent alone", time.Minute, func() bool {
		return len(r.runningOf(a.instance, r.serviceID(ref))) == 1 && len(helpers()) == 0
	})
	r.startHub()
	r.waitSynced(server, 2*time.Minute)
	running(restored)
	serves(time.Minute)

	// 9. A helper of a copy is left over, naming the version that runs, and the agent restarts in
	// the middle of a later deploy, between the stop of the old version and the start of the new:
	// the old version is started, the deploy fails, and two versions never run at once.
	const point = "stop_old_first:after"
	old := r.runningOf(a.instance, r.serviceID(ref))[0].ID
	twoVersions := r.watchVersions(a.instance, r.serviceID(ref))
	r.arm(point)
	r.admin.must("services.redeploy", map[string]any{"service": ref})
	r.waitPaused(point, 2*time.Minute)
	if n := len(r.runningOf(a.instance, r.serviceID(ref))); n != 0 {
		t.Fatalf("%d containers run at %s", n, point)
	}
	r.docker("create", "--label", "serverdock.managed=1", "--label", "serverdock.instance="+a.instance,
		"--label", policy.LabelVolumeCopy+"="+old, "--network", "none", "-v", restored+":/v:ro", "alpine", "true")
	r.killAgent(a)
	r.startAgent(a)
	r.waitFor("the left helper gone and the old version started", 2*time.Minute, func() bool {
		ids := r.runningOf(a.instance, r.serviceID(ref))
		return len(helpers()) == 0 && len(ids) == 1 && ids[0].ID == old
	})
	r.release(point)
	d := r.waitDeploy(ref, 3, 3*time.Minute, "the deploy that lost its agent ends", func(d dstate) bool { return terminalDeploy(d.Status) })
	if d.Status != "failed" {
		t.Errorf("the deploy ended %s", d.Status)
	}
	running(restored)
	if seen := twoVersions(); len(seen) > 0 {
		t.Errorf("two versions ran at once: %v", seen)
	}
	r.admin.must("services.redeploy", map[string]any{"service": ref})
	r.waitSucceeded(ref, 4, 3*time.Minute)
	running(restored)
	serves(time.Minute)

	// 10. The agent is killed while Docker still stops the app for a copy (the test app ignores
	// SIGTERM, so the stop takes its whole grace), and starts again at once: it sees the app
	// running, Docker stops it after that, and ServerDock starts it again.
	const grace = 20
	r.admin.reauth()
	r.admin.must("services.update", map[string]any{"service": ref, "stop_grace_s": grace})
	// deploy, not redeploy: a redeploy keeps the live version's settings, the old grace too.
	r.admin.must("services.deploy", map[string]any{"service": ref})
	r.waitSucceeded(ref, 5, 3*time.Minute)
	serves(time.Minute)
	cutStop := copyNow("stop")
	r.waitFor("the helper of the copy", 2*time.Minute, func() bool { return len(helpers()) == 1 })
	time.Sleep(2 * time.Second)
	if n := len(r.runningOf(a.instance, r.serviceID(ref))); n != 1 {
		t.Fatalf("%d containers run while Docker should still be stopping the app", n)
	}
	r.killAgent(a)
	killed := time.Now()
	r.startAgent(a)
	if st := jobEnds(cutStop, 3*time.Minute); st != "failed" {
		t.Errorf("the job of a copy whose agent died in the stop ended %s", st)
	}
	time.Sleep(time.Until(killed.Add(grace * time.Second))) // Docker's stop has ended by now
	serves(90 * time.Second)
	running(restored)
}
