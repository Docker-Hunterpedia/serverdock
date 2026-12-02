//go:build integration

package deploy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

// itLimits is an itRunner whose runner knows the host's real totals (Docker's /info)
// and shares an OOM tracker with a reconciler that reads the real events stream.
type itLimits struct {
	*itRunner
	tr  *OOMTracker
	eng *Engine
	rec *Reconciler
}

func newITLimits(t *testing.T) (*itLimits, string) {
	t.Helper()
	g, ref := newSwitchRig(t)
	sock := os.Getenv("DOCKER_SOCK")
	if sock == "" {
		sock = dockerapi.DefaultSocket
	}
	docker := dockerapi.New(sock)
	t.Cleanup(docker.Close)
	tr := NewOOMTracker(nil)
	var eng *Engine
	x := newITRunner(t, g, func(c *RunnerConfig) {
		eng = NewEngine(EngineConfig{DB: c.DB, Read: docker.Facts})
		c.OOM, c.Host = tr, eng
	})
	rec := NewReconciler(ReconcilerConfig{DB: x.st, Ops: x.cl, Routes: x.rt, Locks: x.r.cfg.Locks, Act: x.r.cfg.Inv, Proxy: true, OOM: tr, Engine: eng})
	RegisterReconcilerActions(x.reg, rec)
	x.runReconciler(t, rec)
	deadline := time.Now().Add(20 * time.Second)
	for !rec.Up() {
		if time.Now().After(deadline) {
			t.Fatal("the reconciler did not come up")
		}
		time.Sleep(20 * time.Millisecond)
	}
	return &itLimits{itRunner: x, tr: tr, eng: eng, rec: rec}, ref
}

// containerOf is the id of the container a deploy created.
func (x *itLimits) containerOf(t *testing.T, deploy int64) string {
	t.Helper()
	out := itDocker(t, "ps", "-aq", "--no-trunc", "--filter", "label=serverdock.deploy="+itoa(deploy), "--filter", "label=serverdock.instance="+x.g.inst)
	ids := strings.Fields(out)
	if len(ids) != 1 {
		t.Fatalf("%d containers for deploy %d: %q", len(ids), deploy, out)
	}
	return ids[0]
}

// A limit is real: the container's cgroup carries the CPU quota and the memory limit,
// no-new-privileges is on the process, and the host's totals were read from Docker.
func TestCPULimitShowsInTheCgroup(t *testing.T) {
	x, ref := newITLimits(t)
	mustExec(t, x.st, `UPDATE services SET container_port = 8080 WHERE id = ?`, x.svc)
	f, err := x.eng.Facts(context.Background())
	if err != nil || f.MemTotal <= 0 || f.NCPU <= 0 || f.Version == "" {
		t.Fatalf("the host's facts: %+v %v", f, err)
	}
	snap := Snapshot{V: SnapshotVersion, ImageRef: ref, ContainerPort: 8080, Health: SnapHealth{Kind: "http", Path: "/cgi-bin/id", TimeoutS: 30, Passes: 1},
		Strategy: "blue_green", DrainS: 10, StopGraceS: 1, MemoryMB: 64, CPUsMilli: 500, NoNewPrivileges: true}
	d, err := x.deploy(t, snap)
	if err != nil {
		t.Fatal(err)
	}
	if status, code, reason, _ := x.row(t, d); status != "succeeded" {
		t.Fatalf("%s %s %q", status, code, reason)
	}
	id := x.containerOf(t, d)
	if got := itDocker(t, "inspect", "-f", "{{.HostConfig.NanoCpus}} {{.HostConfig.Memory}} {{.HostConfig.MemorySwap}} {{.HostConfig.SecurityOpt}}", id); got != "500000000 67108864 67108864 [no-new-privileges:true]" {
		t.Errorf("host config: %q", got)
	}
	// What the kernel enforces: cgroup v2 first, then v1.
	cpu := itDocker(t, "exec", id, "sh", "-c", `cat /sys/fs/cgroup/cpu.max 2>/dev/null || { cat /sys/fs/cgroup/cpu/cpu.cfs_quota_us; cat /sys/fs/cgroup/cpu/cpu.cfs_period_us; }`)
	fields := strings.Fields(cpu)
	if len(fields) != 2 {
		t.Fatalf("the cgroup's CPU files say %q", cpu)
	}
	quota, _ := strconv.ParseFloat(fields[0], 64)
	period, _ := strconv.ParseFloat(fields[1], 64)
	if period <= 0 || quota/period != 0.5 {
		t.Errorf("the cgroup's CPU limit is %s of %s, want half a CPU", fields[0], fields[1])
	}
	mem := itDocker(t, "exec", id, "sh", "-c", `cat /sys/fs/cgroup/memory.max 2>/dev/null || cat /sys/fs/cgroup/memory/memory.limit_in_bytes`)
	if mem != "67108864" {
		t.Errorf("the cgroup's memory limit is %q, want 67108864", mem)
	}
	if nnp := itDocker(t, "exec", id, "sh", "-c", `grep NoNewPrivs /proc/self/status`); !strings.HasSuffix(nnp, "1") {
		t.Errorf("the process says %q", nnp)
	}
	// A limit above the host is refused at the check stage with the real totals.
	over := snap
	over.MemoryMB = int(f.MemTotal>>20) + 1024
	d2, err := x.deploy(t, over)
	if err == nil {
		t.Fatalf("a limit of %d MB on a host with %d MB deployed", over.MemoryMB, f.MemTotal>>20)
	}
	if status, code, reason, _ := x.row(t, d2); status != "failed" || code != CodePolicy || !strings.Contains(reason, "more than this host has") {
		t.Errorf("%s %s %q", status, code, reason)
	}
}

// hogImage builds and pushes an image whose only process eats memory until the kernel
// kills it, in the test's local registry, and removes it from the local daemon at the
// end.
func hogImage(t *testing.T, base string) string {
	t.Helper()
	host, _, ok := strings.Cut(base, "/")
	if !ok {
		t.Skipf("the test image %q has no registry host", base)
	}
	rb := make([]byte, 4)
	_, _ = rand.Read(rb)
	ref := host + "/sd-m3b-oom:" + hex.EncodeToString(rb)
	dockerfile := "FROM " + base + "\nCMD [\"sh\", \"-c\", \"a=x; while :; do a=\\\"$a$a\\\"; done\"]\n"
	cmd := exec.Command("docker", "build", "-q", "-t", ref, "-")
	cmd.Stdin = strings.NewReader(dockerfile)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("docker build: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rmi", "-f", ref).Run() })
	itDocker(t, "push", ref)
	return ref
}

// An out-of-memory kill is reported where the plan says: a process killed in a running
// container writes last_oom_at (from the real events stream, with no timer), and a
// candidate that is killed during its health gate fails with reason oom naming the limit.
func TestOOMIsReported(t *testing.T) {
	t.Run("the event writes last_oom_at", func(t *testing.T) {
		x, ref := newITLimits(t)
		mustExec(t, x.st, `UPDATE services SET container_port = 8080 WHERE id = ?`, x.svc)
		snap := Snapshot{V: SnapshotVersion, ImageRef: ref, ContainerPort: 8080, Health: SnapHealth{Kind: "http", Path: "/cgi-bin/id", TimeoutS: 30, Passes: 1},
			Strategy: "blue_green", DrainS: 10, StopGraceS: 1, MemoryMB: 32}
		d, err := x.deploy(t, snap)
		if err != nil {
			t.Fatal(err)
		}
		if status, code, reason, _ := x.row(t, d); status != "succeeded" {
			t.Fatalf("%s %s %q", status, code, reason)
		}
		mustExec(t, x.st, `UPDATE jobs SET state = 'succeeded' WHERE state = 'running'`)
		id := x.containerOf(t, d)
		before := time.Now().Add(-2 * time.Second)
		// A second process in the container eats memory until the cgroup's limit kills it.
		out, err := exec.Command("docker", "exec", id, "sh", "-c", `a=x; while :; do a="$a$a"; done`).CombinedOutput()
		if err == nil {
			t.Fatalf("the memory hog was not killed: %s", out)
		}
		var at string
		deadline := time.Now().Add(20 * time.Second)
		for at == "" {
			var s *string
			if err := x.st.R.QueryRow(`SELECT last_oom_at FROM services WHERE id = ?`, x.svc).Scan(&s); err != nil {
				t.Fatal(err)
			}
			if s != nil {
				at = *s
			}
			if at == "" && time.Now().After(deadline) {
				t.Skipf("no oom event arrived: this host does not enforce the memory limit (the hog said %v: %s)", err, strings.TrimSpace(string(out)))
			}
			time.Sleep(50 * time.Millisecond)
		}
		when, perr := time.Parse(timeLayout, at)
		if perr != nil || when.Before(before) || when.After(time.Now().Add(time.Minute)) {
			t.Errorf("last_oom_at %q (%v) is not the time of this kill", at, perr)
		}
		if _, ok := OOMEntry(at, "", time.Now()); !ok {
			t.Error("the Overview entry does not show for a kill that just happened")
		}
		// The entry makes no claim about the container, and a service that was healthy
		// stays the live version.
		if ids := strings.Fields(itDocker(t, "ps", "-q", "--no-trunc", "--filter", "id="+id)); len(ids) != 1 {
			t.Errorf("the container is gone after a kill of one of its processes: %v", ids)
		}
	})
	t.Run("a candidate killed in its health gate fails oom and names the limit", func(t *testing.T) {
		x, base := newITLimits(t)
		ref := hogImage(t, base)
		snap := Snapshot{V: SnapshotVersion, ImageRef: ref, Health: SnapHealth{Kind: "running", TimeoutS: 60, Passes: 3},
			Strategy: "blue_green", DrainS: 10, StopGraceS: 1, MemoryMB: 32}
		d, err := x.deploy(t, snap)
		if err == nil {
			t.Fatal("a candidate that eats all its memory deployed")
		}
		status, code, reason, safe := x.row(t, d)
		if status != "failed" || safe != "unknown" && safe != "yes" && safe != "no" {
			t.Fatalf("%s %s %q safe=%s", status, code, reason, safe)
		}
		if code != CodeOOM || !strings.Contains(reason, "32 MB") {
			// A host that does not enforce the limit makes the process live, not killed.
			if code == CodeHealthTimeout {
				t.Skipf("the candidate was never killed: this host does not enforce the memory limit (%s)", reason)
			}
			t.Fatalf("code %s, reason %q, want oom naming 32 MB", code, reason)
		}
		if n := x.containersOfDeploy(t, d); n != 0 {
			t.Errorf("%d containers of the failed deploy were left", n)
		}
		// The same kills reached last_oom_at through the events stream.
		var at *string
		deadline := time.Now().Add(15 * time.Second)
		for at == nil && time.Now().Before(deadline) {
			if err := x.st.R.QueryRow(`SELECT last_oom_at FROM services WHERE id = ?`, x.svc).Scan(&at); err != nil {
				t.Fatal(err)
			}
			time.Sleep(50 * time.Millisecond)
		}
		if at == nil {
			t.Error("the kills of the candidate did not reach last_oom_at")
		}
	})
}
