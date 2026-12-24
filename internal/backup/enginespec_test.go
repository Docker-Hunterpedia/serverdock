package backup

import (
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
)

// Every engine with a template has a dump and a restore, and no password is in an argument.
func TestDumpSpecOfEveryEngine(t *testing.T) {
	const pw = "pw-sentinel-8c1f"
	engines := 0
	for _, engine := range []string{databases.Postgres, databases.MySQL, databases.Redis, databases.MongoDB, databases.ClickHouse} {
		tm, ok := databases.TemplateFor(engine)
		if !ok {
			t.Fatal(engine)
		}
		engines++
		env := map[string]string{tm.PassVar: pw, tm.RootVar: pw}
		p := prepared{info: databases.Info{Engine: engine, User: "app", DBName: "app"}, env: env}
		for _, restore := range []bool{false, true} {
			s, err := dumpSpec(p, restore)
			if err != nil {
				t.Fatal(engine, err)
			}
			if !slices.ContainsFunc(s.Env, func(e string) bool { return strings.HasSuffix(e, "="+pw) }) {
				t.Error(engine, restore, "the password is not in the environment")
			}
			if strings.Contains(strings.Join(s.Cmd, " "), pw) {
				t.Error(engine, restore, "the password is in the argument list")
			}
			if len(s.Cmd) == 0 && !(engine == databases.Redis && restore) {
				t.Error(engine, restore, "has no command")
			}
		}
		if testMemoryMB(engine, 1) < databases.MemoryLimitMB(engine) {
			t.Error(engine, "is tested in less memory than it runs in")
		}
	}
	if engines != 5 {
		t.Fatal(engines)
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
