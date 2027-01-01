//go:build integration

package main

// Plan 0069 on a real daemon, S3 and S4: an app that is killed for memory, the window services.get
// gives and what reading it shows after Docker has restarted the app; output that Docker no longer
// keeps; and the count of a stop of an app that ignores SIGTERM.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
)

func TestIntegrationLogsByTimeAndStop(t *testing.T) {
	docker := func(args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cancel()
		out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %v: %v: %.300s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	base := testbin.ShortDir(t)
	r := &dbRig{t: t, data: filepath.Join(base, "data")}
	if err := os.MkdirAll(r.data, 0o700); err != nil {
		t.Fatal(err)
	}
	srv, release := testbin.ReserveAddrs(t, 2)
	args := []string{"server", "--data", r.data, "--control-socket", filepath.Join(base, "cp.sock"), "--listen", srv[0], "--https-listen", srv[1],
		"--docker-socket", "/var/run/docker.sock", "--app-subnet", "10.231.246.0/24", "--project-pool", "10.232.246.0/24"}
	release()
	r.proc = testbin.Start(t, testbin.Options{Args: args})
	var instance string
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("server log:\n%s", r.proc.Logs())
		}
		if instance == "" {
			return
		}
		label := "label=serverdock.instance=" + instance
		for _, k := range [][2][]string{{{"ps", "-aq"}, {"rm", "-f", "-v"}}, {{"volume", "ls", "-q"}, {"volume", "rm"}}, {{"network", "ls", "-q"}, {"network", "rm"}}} {
			out, _ := exec.Command("docker", append(k[0], "--filter", label)...).Output()
			for _, id := range strings.Fields(string(out)) {
				_ = exec.Command("docker", append(k[1], id)...).Run()
			}
		}
	})
	if err := r.proc.WaitLog("control plane listening", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	r.scan(`SELECT value FROM meta WHERE key = 'install_id'`, &instance)
	_, httpsPort, _ := strings.Cut(srv[1], ":")
	r.admin, r.authed = newAdminSession(t, "127.0.0.1:"+httpsPort, r.data), time.Now()

	const ref = "lt/app"
	start := time.Now().UTC()
	r.must("services.create", "", map[string]any{"project": "lt", "name": "app", "image_ref": "busybox:1", "container_port": 80,
		"health": map[string]any{"kind": "tcp", "timeout_s": 60, "passes": 1}, "drain_s": 10, "stop_grace_s": 30})
	// The first run is killed for memory after the deploy has succeeded; the next one serves.
	r.must("services.set_command", "", map[string]any{"service": ref, "command": []string{"sh", "-c",
		"if [ ! -f /tmp/killed ]; then httpd -p 80 -h /tmp; i=1; while [ $i -le 25 ]; do echo alive-$i; sleep 1; i=`expr $i + 1`; done; touch /tmp/killed; echo last-words-before-the-kill; exec tail /dev/zero; fi; echo started-again; exec httpd -f -p 80 -h /tmp"}})
	r.must("services.set_resources", "", map[string]any{"service": ref, "memory_mb": 64, "no_new_privileges": true})
	r.must("services.deploy", "", map[string]any{"service": ref})
	r.settled()

	var oom map[string]any
	r.wait("the memory kill to be seen", 3*time.Minute, func() bool {
		oom, _ = r.must("services.get", "", map[string]any{"service": ref})["oom"].(map[string]any)
		return oom != nil
	})
	since, _ := oom["logs_from"].(string)
	until, _ := oom["logs_until"].(string)
	if oom["live"] != true || since == "" || until == "" {
		t.Fatalf("oom: %v", oom)
	}
	container := docker("ps", "-q", "--filter", "label=serverdock.instance="+instance, "--filter", "label=serverdock.service")
	r.wait("Docker to restart the app", time.Minute, func() bool { return strings.Contains(docker("logs", container), "started-again") })
	// The window reaches 10 seconds past the kill.
	time.Sleep(3 * time.Second)
	search := func(in map[string]any) (lines, note string) {
		t.Helper()
		in["services"] = []string{ref}
		out := r.must("logs.search", "", in)
		matches, _ := out["matches"].([]any)
		var b strings.Builder
		for _, m := range matches {
			b.WriteString(m.(map[string]any)["line"].(string) + "\n")
		}
		list, _ := out["services"].([]any)
		note, _ = list[0].(map[string]any)["note"].(string)
		return b.String(), note
	}
	lines, note := search(map[string]any{"query": "", "since": since, "until": until})
	if !strings.Contains(lines, "alive-25\nlast-words-before-the-kill\n") {
		t.Fatalf("the output before the kill: %q (%s)", lines, note)
	}
	t.Logf("window %s to %s, note %q, ends %q", since, until, note, lines[max(len(lines)-120, 0):])

	// S3, second half: 35 MB of output, more than Docker keeps. Lines of 10,000 bytes, 50 a second.
	docker("exec", container, "sh", "-c", `l=$(head -c 10000 /dev/zero | tr '\0' x); for s in $(seq 1 70); do for i in $(seq 1 50); do echo $l; done >/proc/1/fd/1; sleep 1; done`)
	first, _, _ := strings.Cut(docker("logs", "-t", container), " ")
	oldest, err := time.Parse(time.RFC3339Nano, first)
	if err != nil || oldest.Sub(start) < 40*time.Second {
		t.Fatalf("Docker still has the start of the output: %q %v", first, err)
	}
	lines, note = search(map[string]any{"query": "last-words", "since": start.Add(-time.Minute).Format(time.RFC3339), "until": oldest.Add(time.Second).Format(time.RFC3339Nano)})
	if lines != "" || !strings.Contains(note, "The oldest line in this time is from "+oldest.Format("15:04")) {
		t.Errorf("after the rotation: %q, note %q", lines, note)
	}
	t.Logf("oldest %s, note %q", first, note)

	// S4: busybox httpd as the first process takes no SIGTERM, so Docker waits the 30 s.
	asked := time.Now()
	r.must("services.stop", "", map[string]any{"service": ref})
	var seen []float64
	var after map[string]any
	r.wait("the stop to end", 2*time.Minute, func() bool {
		after = r.must("services.get", "", map[string]any{"service": ref})
		stop, _ := after["stop"].(map[string]any)
		if p, _ := stop["progress"].(map[string]any); p != nil {
			if p["longest_s"] != 30.0 {
				t.Errorf("progress %v", p)
			}
			seen = append(seen, p["elapsed_s"].(float64))
		}
		return after["state"] == "stopped"
	})
	took := time.Since(asked)
	stop, _ := after["stop"].(map[string]any)
	if took < 29*time.Second || len(seen) < 15 || seen[0] > 3 || seen[len(seen)-1] < 25 || stop["progress"] != nil {
		t.Errorf("the stop took %s, seconds seen %v, after %v", took.Round(time.Second), seen, stop)
	}
	for i := 1; i < len(seen); i++ {
		if seen[i] < seen[i-1] {
			t.Errorf("the count went back: %v", seen)
			break
		}
	}
	t.Logf("the stop took %s, seconds seen %v", took.Round(time.Second), seen)
}
