//go:build integration

package volumes

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/binrows"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// ServerDock has no managed MariaDB: an app with one keeps its data in a volume. A copy of
// that volume, taken with the app stopped and restored, gives a MariaDB with the same
// checksum for every column of every row, BINARY(16) keys and BLOBs included.
func TestIntegrationMariaDBVolumeBinaryRoundTrip(t *testing.T) {
	const image = "mariadb:11.8"
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	inst := hex.EncodeToString(b)
	g := newRig(t)
	g.target()
	g.d.Instance, g.d.Ops = inst, itAgent(t, inst)
	old, err := deploy.DockerVolumeName(inst, 1, "data", "")
	if err != nil {
		t.Fatal(err)
	}
	label := "serverdock.instance=" + inst
	t.Cleanup(func() {
		ids, _ := exec.Command("docker", "ps", "-aq", "--filter", "label="+label).Output()
		for _, id := range strings.Fields(string(ids)) {
			_ = exec.Command("docker", "rm", "-f", "-v", id).Run()
		}
		vols, _ := exec.Command("docker", "volume", "ls", "-q", "--filter", "label="+label).Output()
		for _, v := range strings.Fields(string(vols)) {
			_ = exec.Command("docker", "volume", "rm", v).Run()
		}
	})
	itDocker(t, "volume", "create", "--label", agentops.LabelManaged+"=1", "--label", label, "--label", agentops.LabelService+"=1", old)
	start := func(name, volume string, labels ...string) string {
		args := []string{"run", "-d", "--network", "none", "--memory", "600m", "--name", name, "-v", volume + ":/var/lib/mysql",
			"-e", "MARIADB_ROOT_PASSWORD=integration-only", "-e", "MARIADB_DATABASE=app"}
		for _, l := range labels {
			args = append(args, "--label", l)
		}
		return itDocker(t, append(args, image)...)
	}
	sql := func(id, script string) (string, error) {
		cmd := exec.Command("docker", "exec", "-i", id, "mariadb", "-N", "-h127.0.0.1", "--protocol=tcp", "-uroot", "-pintegration-only", "app")
		cmd.Stdin = strings.NewReader(script)
		out, err := cmd.Output()
		return string(out), err
	}
	must := func(id, script string) string {
		t.Helper()
		out, err := sql(id, script)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	ready := func(id string) {
		t.Helper()
		for i := 0; ; i++ {
			if _, err := sql(id, "SELECT 1;"); err == nil {
				return
			} else if i > 180 {
				t.Fatal("MariaDB did not start")
			}
			time.Sleep(time.Second)
		}
	}
	app := start("sd-rt-maria-"+inst[:8], old, agentops.LabelManaged+"=1", label, agentops.LabelProject+"=1", agentops.LabelService+"=1",
		agentops.LabelDeploy+"=1", agentops.LabelAttempt+"=1")
	g.d.Hold = func(context.Context, int64) (*deploy.AppHold, error) {
		return &deploy.AppHold{Containers: []string{app}, Grace: 30}, nil
	}
	ready(app)
	must(app, binrows.SQL())
	seeded := must(app, binrows.Sum)
	if n := strings.Count(seeded, "\n"); n < binrows.Rows+5 {
		t.Fatalf("%d lines", n)
	}
	g.schedule(map[string]any{"schedule": ""})
	if err := g.copyNow("stop"); err != nil {
		t.Fatal(err)
	}
	ready(app)
	must(app, binrows.Scribble)
	if err := g.run(g.must(admin(), "volumes.restore", map[string]any{"service": svc, "backup": g.copies()[0].ID}).(QueuedOut).Job); err != nil {
		t.Fatal(err)
	}
	var restored string
	for _, v := range strings.Fields(itDocker(t, "volume", "ls", "-q", "--filter", "label="+label)) {
		if v != old {
			restored = v
		}
	}
	second := start("sd-rt-maria2-"+inst[:8], restored, label)
	ready(second)
	if got := must(second, binrows.Sum); got != seeded {
		t.Errorf("the restored MariaDB differs:\n%.2000s\n%.2000s", got, seeded)
	}
	if got := strings.TrimSpace(must(second, binrows.Fires)); got != "1\t1" {
		t.Errorf("the triggers after the restore: %q", got)
	}
}
