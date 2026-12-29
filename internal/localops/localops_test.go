package localops

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

const testContainer = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"

type fakeDocker struct {
	info        dockerapi.ContainerInfo
	out, errOut string
	code        int
	argv, env   []string
}

func (f *fakeDocker) ContainerInspect(context.Context, string) (dockerapi.ContainerInfo, error) {
	return f.info, nil
}

func (f *fakeDocker) ExecCreate(_ context.Context, _ string, argv, env []string) (string, error) {
	f.argv, f.env = argv, env
	return testContainer, nil
}

func (f *fakeDocker) ExecStart(_ context.Context, _ string, stdout, stderr io.Writer) (int, error) {
	_, _ = io.WriteString(stdout, f.out)
	_, _ = io.WriteString(stderr, f.errOut)
	return f.code, nil
}

func newFake() *fakeDocker {
	return &fakeDocker{info: dockerapi.ContainerInfo{ID: testContainer, State: dockerapi.ContainerState{Running: true},
		Labels:   map[string]string{agentops.LabelManaged: "1", agentops.LabelInstance: "me", agentops.LabelService: "7", agentops.LabelDeploy: "1"},
		Networks: map[string]dockerapi.ContainerNet{"a-lo": {IPAddress: "127.0.0.1"}, "b": {}, "c": {IPAddress: "10.1.2.3"}}}}
}

func call(f *fakeDocker, op string, args map[string]any) (any, error) {
	raw, _ := json.Marshal(args)
	return Handlers(Deps{Docker: f, Instance: "me"})[op](context.Background(), raw, nil)
}

func checkArgs(engine string, env ...string) map[string]any {
	return map[string]any{"container": testContainer, "service": 7, "engine": engine, "env": env}
}

func TestCheckKeepsPasswordsOutOfArgvAndUsesTheContainersAddress(t *testing.T) {
	const pw = "s3cret-password"
	for engine, c := range map[string]struct {
		out string
		env []string
	}{
		"postgres": {`{"max_connections": 100}`, []string{"POSTGRES_USER=app", "POSTGRES_DB=app", "POSTGRES_PASSWORD=" + pw}},
		"mysql":    {`{}`, []string{"MYSQL_USER=app", "MYSQL_DATABASE=app", "MYSQL_PASSWORD=" + pw, "MYSQL_ROOT_PASSWORD=root-" + pw}},
		"redis":    {"PONG\n", []string{"REDIS_PASSWORD=" + pw}},
	} {
		f := newFake()
		f.out = c.out
		res, err := call(f, agent.OpDBCheck, checkArgs(engine, c.env...))
		if r, ok := res.(agentops.DBCheckResult); err != nil || !ok || !r.OK {
			t.Errorf("%s: %+v %v", engine, res, err)
		}
		argv := strings.Join(f.argv, " ")
		if strings.Contains(argv, pw) || !strings.Contains(argv, "-h 10.1.2.3") || !strings.Contains(strings.Join(f.env, " "), pw) {
			t.Errorf("%s: %s", engine, argv)
		}
	}
}

func TestCheckAnswers(t *testing.T) {
	env := []string{"REDIS_PASSWORD=x"}
	f := newFake()
	// redis-cli exits 0 when it is refused.
	f.out, f.errOut = "NOAUTH Authentication required.\n", "AUTH failed: WRONGPASS invalid username-password pair\n"
	res, err := call(f, agent.OpDBCheck, checkArgs("redis", env...))
	if r := res.(agentops.DBCheckResult); err != nil || r.OK || r.Detail != refused {
		t.Errorf("%+v %v", r, err)
	}
	f.out, f.errOut = "LOADING\n", ""
	if _, err := call(f, agent.OpDBCheck, checkArgs("redis", env...)); err == nil {
		t.Error("anything but PONG counted")
	}
	f.out, f.errOut, f.code = "", "psql: error: connection refused", 2
	pg := []string{"POSTGRES_USER=app", "POSTGRES_DB=app", "POSTGRES_PASSWORD=x"}
	if _, err := call(f, agent.OpDBCheck, checkArgs("postgres", pg...)); err == nil {
		t.Error("a database that does not answer is not a refused password")
	}
	for name, args := range map[string]map[string]any{
		"no check for the engine": checkArgs("mongodb", "A=b"),
		"missing variables":       checkArgs("postgres", "POSTGRES_PASSWORD=x"),
		"a user that is no name":  checkArgs("postgres", "POSTGRES_USER=a'; x", "POSTGRES_DB=app", "POSTGRES_PASSWORD=x"),
	} {
		if _, err := call(f, agent.OpDBCheck, args); err == nil {
			t.Error(name)
		}
	}
}

func TestOwnContainerOnly(t *testing.T) {
	scramArgs := map[string]any{"container": testContainer, "service": 7, "user": "app"}
	for name, change := range map[string]func(*fakeDocker){
		"another install": func(f *fakeDocker) { f.info.Labels[agentops.LabelInstance] = "you" },
		"another service": func(f *fakeDocker) { f.info.Labels[agentops.LabelService] = "8" },
		"not a deploy's":  func(f *fakeDocker) { delete(f.info.Labels, agentops.LabelDeploy) },
		"stopped":         func(f *fakeDocker) { f.info.State.Running = false },
	} {
		f := newFake()
		change(f)
		if _, err := call(f, agent.OpDBScramSecret, scramArgs); err == nil || f.argv != nil {
			t.Error(name, err)
		}
	}
	f := newFake()
	f.out = "md5abcdef\n"
	if _, err := call(f, agent.OpDBScramSecret, scramArgs); err == nil {
		t.Error("an md5 hash passed for a SCRAM secret")
	}
	if !slices.Contains(f.env, "PGOPTIONS=-c statement_timeout=0") {
		t.Error("a time limit of the role can cut the query:", f.env)
	}
}

// A time limit a person set for the role cuts even the SET that would lift it, so the
// connection itself has none.
func TestEveryPsqlStartsWithoutATimeLimit(t *testing.T) {
	for name, script := range map[string]string{"compare": postgresCompare, "state": postgresState, "set": postgresSet, "try": postgresTry} {
		before, _, ok := strings.Cut(script, "psql ")
		if !ok || !strings.Contains(before, "export PGOPTIONS='-c statement_timeout=0'\n") {
			t.Error(name, "can be cut by the role's time limit")
		}
	}
	// Database health has a limit of its own, which replaces the role's in the same way.
	if !strings.HasPrefix(pgBounds, "-c statement_timeout=") || !strings.HasPrefix(pgReadOnly, pgBounds) {
		t.Error("database health can be cut by the role's time limit")
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(f, "_test.go") && strings.Contains(string(src), "psql") && !strings.Contains(string(src), "postgresNoLimit") && !strings.Contains(string(src), "noTimeLimit") && f != "dbhealth.go" && f != "querytext.go" {
			t.Error(f, "has a psql without it")
		}
	}
}

// Docker refuses an exec argument over its bound, which no fake sees.
func TestCheckQueriesFitAnExecArgument(t *testing.T) {
	for _, q := range pgQueries() {
		if len(q) > dockerapi.MaxExecArg {
			t.Error(len(q))
		}
	}
	for _, q := range []string{myQuery(strings.Repeat("a", 63), strings.Repeat("b", 63)), myRemoved(strings.Repeat("b", 63)), postgresOwners, postgresState, postgresCompare, mysqlCompare, postgresState, mysqlState} {
		if len(q) > dockerapi.MaxExecArg {
			t.Error(len(q))
		}
	}
}

func (f *fakeDocker) ExecExitCode(context.Context, string) (int, error) { return 0, nil }
