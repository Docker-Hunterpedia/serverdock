//go:build integration

package metrics

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func peakDocker(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// inContainer runs a container of script, waits until it says "ready" and reads it as the collector
// does, several times. It returns the graph's number and the peak, in MB.
func inContainer(t *testing.T, name, script string, run ...string) (use, peak int64) {
	t.Helper()
	args := append([]string{"run", "-d", "--name", name, "--network", "none"}, run...)
	id := peakDocker(t, append(args, "alpine:3.22", "sh", "-c", script)...)
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", "-v", name).Run() })
	for deadline := time.Now().Add(3 * time.Minute); !strings.Contains(peakDocker(t, "logs", name), "ready"); time.Sleep(time.Second) {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not get ready: %s", name, peakDocker(t, "logs", name))
		}
	}
	c := New(Config{Targets: func() []Target { return []Target{{ID: id, Service: 1}} }})
	for range 5 {
		time.Sleep(time.Second)
		c.Tick(context.Background())
	}
	s := c.by[1]
	if s == nil || !s.peak.Valid || s.nMem == 0 {
		t.Fatalf("%s was not measured: %+v", name, s)
	}
	return int64(s.sumMem/float64(s.nMem)) >> 20, s.peak.Int64 >> 20
}

// Plan 0067 M4, on a real kernel: an app holds 200 MB and reads a 300 MB file again and again.
// The kernel keeps the file in its cache, which the graph counts and the peak does not: a limit
// of 250 MB is above the peak (no warning), a limit of 128 MB is below it (a warning).
func TestIntegrationPeakLeavesOutTheFileCache(t *testing.T) {
	use, peak := inContainer(t, "sd-memwarn-cache", `dd if=/dev/zero of=/mem/held bs=1M count=200 2>/dev/null
		dd if=/dev/zero of=/big bs=1M count=300 2>/dev/null
		sync; cat /big >/dev/null; cat /big >/dev/null; cat /big >/dev/null; echo ready
		while true; do cat /big >/dev/null; sleep 1; done`, "--tmpfs", "/mem:size=256m")
	t.Logf("graph %d MB, peak %d MB", use, peak)
	if peak < 195 || peak >= 250 {
		t.Errorf("peak %d MB, want the 200 MB the app holds and a little more", peak)
	}
	if use < 400 {
		t.Errorf("graph %d MB: the kernel did not keep the file as active cache, so this test proves nothing", use)
	}
}

// An app that opens 200,000 small files fills the kernel's memory for names, which it can take
// back. cgroup v2 says how much that is; v1 does not, so there it is in the peak (plan 0067 D6).
func TestIntegrationPeakLeavesOutReclaimableSlab(t *testing.T) {
	use, peak := inContainer(t, "sd-memwarn-files", `mkdir /many; cd /many; seq 1 200000 | xargs touch; sync
		ls -lR /many >/dev/null; echo ready; sleep 600`)
	t.Logf("graph %d MB, peak %d MB", use, peak)
	if _, err := os.Stat("/sys/fs/cgroup/cgroup.controllers"); err != nil {
		t.Logf("cgroup v1 does not list the reclaimable slab: not checked here")
		return
	}
	if peak >= 64 {
		t.Errorf("peak %d MB from small files alone", peak)
	}
}
