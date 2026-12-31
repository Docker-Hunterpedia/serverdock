//go:build integration

package dockerapi

import (
	"context"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// A line over 16 KiB with a line of the other stream written while it was open comes out in
// one piece, with a secret across Docker's cut whole, for a read by time too. Docker's own
// stream has the other line between the two parts.
func TestRealDockerLongLineKeptTogether(t *testing.T) {
	sock := os.Getenv("DOCKER_SOCK")
	if sock == "" {
		sock = DefaultSocket
	}
	const name = "sd-itest-longline"
	_ = exec.Command("docker", "rm", "-f", name).Run()
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", name).Run() })
	// The secret SECRET-ACROSS-THE-CUT begins 6 characters before the 16 KiB.
	script := `echo first; head -c 16378 /dev/zero | tr '\0' x; printf SECRET-ACROSS; sleep 1; echo from-the-other >&2; sleep 1; echo -THE-CUT; echo last`
	if out, err := exec.Command("docker", "run", "--name", name, "--log-driver", "local", "busybox:1", "sh", "-c", script).CombinedOutput(); err != nil {
		t.Fatalf("%v: %.200s", err, out)
	}
	raw, err := exec.Command("docker", "logs", "-t", name).CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	if other := strings.Index(string(raw), "from-the-other"); strings.Contains(string(raw), "SECRET-ACROSS-THE-CUT") || other < 0 || other > strings.Index(string(raw), "-THE-CUT") {
		t.Fatalf("Docker did not put the other line inside the long one: the test shows nothing")
	}
	c := New(sock)
	t.Cleanup(c.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stamp := regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{9}Z `)
	for how, win := range map[string]agent.LogWindow{"tail": {}, "stamped": {Timestamps: true}, "until": {Timestamps: true, Until: time.Now().Unix() + 5}} {
		var got strings.Builder
		if err := c.LogsWindow(ctx, name, 100, win, &got); err != nil {
			t.Fatal(how, err)
		}
		var long string
		for _, line := range strings.Split(got.String(), "\n") {
			if strings.Contains(line, "xxxx") {
				long = line
			}
		}
		// Docker's time of the second part stays in: the hub takes it off.
		whole := stamp.ReplaceAllString(long, "")
		if !strings.Contains(whole, "xSECRET-ACROSS-THE-CUT") || len(whole) < 16390 || strings.Count(got.String(), "from-the-other") != 1 || strings.Contains(long, "from-the-other") {
			t.Errorf("%s: %d bytes, the long line ends %.120q", how, got.Len(), long[max(len(long)-120, 0):])
		}
	}
}

// A read with an end shows a last line without a line break only when the app really ended
// there. While the app runs, neither a short one nor the start of a long one is in it.
func TestRealDockerWindowShowsAnUnendedLineOnlyAfterTheEnd(t *testing.T) {
	sock := os.Getenv("DOCKER_SOCK")
	if sock == "" {
		sock = DefaultSocket
	}
	c := New(sock)
	t.Cleanup(c.Close)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for name, k := range map[string]struct {
		script, shows string
		running       string // what a read gives while the app runs
	}{
		"sd-itest-unended-short": {`echo first; printf last-words-here; sleep 60`, "last-words-here", ""},
		"sd-itest-unended-long":  {`echo first; head -c 16378 /dev/zero | tr '\0' x; printf SECRET-ACROSS; sleep 60`, "xSECRE", agent.LogWindowOpenLine},
	} {
		_ = exec.Command("docker", "rm", "-f", name).Run()
		t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", name).Run() })
		if out, err := exec.Command("docker", "run", "-d", "--name", name, "--log-driver", "local", "busybox:1", "sh", "-c", k.script).CombinedOutput(); err != nil {
			t.Fatalf("%v: %.200s", err, out)
		}
		time.Sleep(3 * time.Second)
		read := func() string {
			var got strings.Builder
			if err := c.LogsWindow(ctx, name, 100, agent.LogWindow{Timestamps: true, Until: time.Now().Unix() + 2}, &got); err != nil {
				t.Fatal(name, err)
			}
			return got.String()
		}
		got := read()
		if !strings.Contains(got, " first\n") || strings.Contains(got, k.shows) || strings.Contains(got, agent.LogWindowOpenLine) != (k.running != "") {
			t.Errorf("%s while it runs: %d bytes, ends %q", name, len(got), got[max(0, len(got)-120):])
		}
		if out, err := exec.Command("docker", "kill", name).CombinedOutput(); err != nil {
			t.Fatalf("%v: %.200s", err, out)
		}
		got = read()
		if !strings.Contains(got, k.shows) {
			t.Errorf("%s after its end: %d bytes, ends %q", name, len(got), got[max(0, len(got)-120):])
		}
	}
}
