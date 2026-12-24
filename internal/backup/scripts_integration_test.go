//go:build integration

package backup

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
)

// The dump commands of MongoDB and ClickHouse against their real images, after what can go
// wrong between two backups.
func TestIntegrationDumpScripts(t *testing.T) {
	const pw = "integration-only-password"
	for engine, env := range map[string][]string{
		databases.MongoDB:    {"MONGO_INITDB_ROOT_USERNAME=app", "MONGO_INITDB_ROOT_PASSWORD"},
		databases.ClickHouse: {"CLICKHOUSE_USER=app", "CLICKHOUSE_PASSWORD"},
	} {
		t.Run(engine, func(t *testing.T) {
			tm, _ := databases.TemplateFor(engine)
			if exec.Command("docker", "image", "inspect", tm.Image).Run() != nil {
				t.Skip("image not present: " + tm.Image)
			}
			t.Setenv(tm.PassVar, pw)
			c := "sd-tc-dump-" + engine
			args := []string{"run", "-d", "--name", c, "--memory", "1500m"}
			for _, e := range env {
				args = append(args, "-e", e)
			}
			t.Cleanup(func() { exec.Command("docker", "rm", "-f", "-v", c).Run() })
			itDocker(t, append(args, tm.Image)...)
			spec, err := dumpSpec(prepared{info: databases.Info{Engine: engine, User: "app", DBName: "app"}, env: map[string]string{tm.PassVar: pw}}, false)
			if err != nil {
				t.Fatal(err)
			}
			// command runs argv as the agent does, with the spec's environment.
			command := func(argv, more []string) (string, error) {
				a := []string{"exec"}
				for _, e := range append(append([]string{}, spec.Env...), more...) {
					name, value, _ := strings.Cut(e, "=")
					os.Setenv(name, value)
					a = append(a, "-e", name)
				}
				out, err := exec.Command("docker", append(append(a, c), argv...)...).Output()
				return strings.TrimSpace(string(out)), err
			}
			client := func(script string) (string, error) {
				if engine == databases.MongoDB {
					return command([]string{"mongosh", "--quiet", "--nodb", "--eval",
						`const c = connect("mongodb://127.0.0.1:27017/admin"); c.auth("app", process.env.MONGO_INITDB_ROOT_PASSWORD); const d = c.getSiblingDB("app"); ` + script}, nil)
				}
				return command([]string{"clickhouse-client", "--multiquery", "-q", script}, nil)
			}
			write := `d.x.insertOne({a: "` + strings.Repeat("x", 1000) + `"})`
			if engine == databases.ClickHouse {
				write = "CREATE DATABASE IF NOT EXISTS app; CREATE TABLE app.x ENGINE = MergeTree ORDER BY i AS SELECT number i, randomString(100) s FROM numbers(200000)"
			}
			for i := 0; ; i++ {
				if _, err := client(write); err == nil {
					break
				} else if i > 120 {
					t.Fatal("never started:", err)
				}
				time.Sleep(time.Second)
			}
			size, err := command(spec.SizeCmd, nil)
			if n, perr := strconv.ParseInt(size, 10, 64); err != nil || perr != nil || n < 500 {
				t.Errorf("the size: %q %v %v", size, err, perr)
			}
			if engine != databases.ClickHouse {
				return
			}

			// The server is killed during a BACKUP: the next one must still work.
			itDocker(t, "exec", "-d", c, "clickhouse-client", "-q", "BACKUP DATABASE app TO File('sd-backup.tar') SETTINGS max_backup_bandwidth = 1000000")
			time.Sleep(4 * time.Second)
			itDocker(t, "kill", c)
			itDocker(t, "start", c)
			for i := 0; ; i++ {
				if _, err := client("SELECT 1"); err == nil {
					break
				} else if i > 120 {
					t.Fatal("never started again:", err)
				}
				time.Sleep(time.Second)
			}
			if left := itDocker(t, "exec", c, "ls", "/var/lib/clickhouse/backups"); !strings.Contains(left, ".lock") {
				t.Log("the kill left no lock file, so it is not judged:", left)
			}
			if _, err := command(spec.Cmd, nil); err != nil {
				t.Error("the backup after a kill:", err)
			}

			// A restore cut after the drop: the backup before the next restore still works.
			if _, err := client("DROP DATABASE app SYNC"); err != nil {
				t.Fatal(err)
			}
			if _, err := command(spec.Cmd, nil); err == nil {
				t.Error("an ordinary backup of a missing database passed")
			}
			if _, err := command(spec.Cmd, []string{"SD_CREATE=1"}); err != nil {
				t.Error("the backup before a restore:", err)
			}
		})
	}
}
