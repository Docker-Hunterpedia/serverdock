package backup

import (
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// Every engine with a template is wired all the way: a fifth one fails here until it is.
func TestEveryEngineIsWired(t *testing.T) {
	const pw = "pw-sentinel-8c1f"
	for _, engine := range databases.Engines() {
		tm, _ := databases.TemplateFor(engine)
		env := map[string]string{tm.PassVar: pw}
		if tm.RootVar != "" {
			env[tm.RootVar] = pw
		}
		p := prepared{info: databases.Info{Engine: engine, User: "app", DBName: "app"}, env: env}
		for _, restore := range []bool{false, true} {
			s, err := dumpSpec(p, restore)
			if err != nil {
				t.Fatal(engine, err)
			}
			if !slices.ContainsFunc(s.Env, func(e string) bool { return strings.HasSuffix(e, "="+pw) }) {
				t.Error(engine, restore, "the password is not in the environment")
			}
			if strings.Contains(strings.Join(append(s.Cmd, s.SizeCmd...), " "), pw) {
				t.Error(engine, restore, "the password is in the argument list")
			}
			if len(s.Cmd) == 0 && !(engine == databases.Redis && restore) {
				t.Error(engine, restore, "has no command")
			}
			if !restore && len(s.SizeCmd) == 0 {
				t.Error(engine, "has no question for its size")
			}
		}
		// 256 is what an engine without a case of its own gets.
		if mem := testMemoryMB(engine, 1<<30); mem < databases.MemoryLimitMB(engine) || mem == 256 && engine != databases.Postgres {
			t.Error(engine, "has no memory limit of its own for a restore test")
		}
		if _, ok := databases.ImageVersion(engine, tm.Image); !ok {
			t.Error(engine, "has no version for its image")
		}
		ready := agentops.DBReadyArgs{Container: strings.Repeat("a", 64), Service: 1, Engine: engine}
		if err := ready.Check(); err != nil {
			t.Error(engine, "is not known to the database ops:", err)
		}
		if len(deploy.DatabasePasswords(engine)) == 0 || deploy.CheckDatabaseEnv(engine, nil) == nil {
			t.Error(engine, "has no password rule")
		}
		if err := deploy.CheckDatabaseEnv(engine, env); err != nil {
			t.Error(engine, err)
		}
	}
}

// MongoDB 8 is not test-restored where it does not start, or in a release that is too old.
func TestRestoreTestMongoDBRefusals(t *testing.T) {
	was := kernelRelease
	t.Cleanup(func() { kernelRelease = was })
	g, _ := testRig(t, databases.MongoDB)
	kernelRelease = func() string { return "7.0.5" }
	_ = g.test(map[string]any{})
	if l := g.lastTest(); l.State != "not_run" || !strings.Contains(l.Detail, "MongoDB 8 does not start on Linux 7.0.5.") {
		t.Fatalf("%+v", l)
	}
	if len(g.ops.starts) != 0 {
		t.Fatal("a container was started")
	}
}
