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
)

// TestIntegrationRemoteVolumes (plan 0042 B7): the volume of an app on an enrolled server is
// copied over the agent's connection, restored there into a new volume and put in use. ServerDock
// is then restarted during a copy and the agent killed during a restore: in each case the app
// ends on one volume, and the next copy and restore work without another restart of ServerDock.
func TestIntegrationRemoteVolumes(t *testing.T) {
	r := newRemoteRig(t, rigOpts{})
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
}
