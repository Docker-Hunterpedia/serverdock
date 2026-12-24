//go:build integration

package localops

import (
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// Each engine's question against its real image: it becomes true during a first start.
func TestReadyRealImages(t *testing.T) {
	docker := dockerapi.New("/var/run/docker.sock")
	net := agentops.NetworkName(instance)
	run := func(args ...string) string {
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %v: %v %s", args[:2], err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("network", "create", net)
	t.Cleanup(func() { exec.Command("docker", "network", "rm", net).Run() })
	for engine, c := range map[string]struct {
		image string
		env   []string
		cmd   []string
	}{
		"postgres":   {"postgres:17.6-alpine", []string{"POSTGRES_PASSWORD"}, nil},
		"mysql":      {"mysql:8.4.6", []string{"MYSQL_ROOT_PASSWORD"}, nil},
		"redis":      {"redis:7.4.5-alpine", nil, []string{"redis-server", "--requirepass", "integration-only"}},
		"mongodb":    {"mongo:8.0.40", []string{"MONGO_INITDB_ROOT_USERNAME", "MONGO_INITDB_ROOT_PASSWORD"}, []string{"mongod", "--auth"}},
		"clickhouse": {"clickhouse/clickhouse-server:26.8.73-alpine", []string{"CLICKHOUSE_PASSWORD", "CLICKHOUSE_USER"}, nil},
	} {
		t.Run(engine, func(t *testing.T) {
			if exec.Command("docker", "image", "inspect", c.image).Run() != nil {
				t.Skip("image not present: " + c.image)
			}
			args := []string{"run", "-d", "--name", "sd-tc-ready-" + engine, "--network", net, "--memory", "1g", "--memory-swap", "1g",
				"--label", agentops.LabelManaged + "=1", "--label", agentops.LabelInstance + "=" + instance, "--label", agentops.LabelService + "=7"}
			for _, e := range c.env {
				t.Setenv(e, "integrationonly")
				args = append(args, "-e", e)
			}
			id := run(append(append(args, c.image), c.cmd...)...)
			t.Cleanup(func() { exec.Command("docker", "rm", "-f", "-v", id).Run() })
			old := cid
			cid = id
			defer func() { cid = old }()
			for start := time.Now(); ; time.Sleep(2 * time.Second) {
				r, err := ask(t, Deps{Docker: docker, Instance: instance}, engine, 7)
				if err != nil {
					t.Fatal(err)
				}
				if r.Ready {
					if engine == "clickhouse" && run("exec", id, "clickhouse-client", "-q", "EXISTS DATABASE app") != "1" {
						t.Fatal("the database app was not made")
					}
					return
				}
				if time.Since(start) > 10*time.Minute {
					t.Fatal("never ready: " + r.Detail)
				}
			}
		})
	}
}
