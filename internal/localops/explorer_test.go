package localops

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"context"
	"encoding/json"
	"errors"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"io"
	"maps"
)

// A script longer than one environment entry holds is split between characters, and joins
// to what it was.
func TestSplitScript(t *testing.T) {
	for _, script := range []string{"", "SELECT 1", strings.Repeat("é€x", 2500), strings.Repeat("a", sqlPart*sqlParts)} {
		env, ok := splitScript([]string{"A=1", "SD_SQL=" + script})
		if !ok || env[0] != "A=1" {
			t.Fatalf("%d bytes: %v", len(script), ok)
		}
		var joined strings.Builder
		for _, e := range env[1:] {
			name, value, _ := strings.Cut(e, "=")
			if !strings.HasPrefix(name, "SD_SQL") || len(e) > dockerapi.MaxExecArg || !utf8.ValidString(value) {
				t.Errorf("%d bytes: part %s of %d", len(script), name, len(e))
			}
			joined.WriteString(value)
		}
		// All of them, also empty ones: a variable of the container's own never joins the script.
		if len(env) != 1+sqlParts {
			t.Errorf("%d bytes: %d parts are set", len(script), len(env)-1)
		}
		if joined.String() != script {
			t.Errorf("%d bytes do not join", len(script))
		}
	}
	if _, ok := splitScript([]string{"SD_SQL=" + strings.Repeat("a", sqlPart*sqlParts+1)}); ok {
		t.Error("too long is not refused")
	}
}

// The removal is one argument of an exec.
func TestRemovalScriptFitsAnArgument(t *testing.T) {
	if n := len(postgresNoLimit + pgRemoveReader); n > dockerapi.MaxExecArg {
		t.Errorf("%d bytes", n)
	}
}

// scripted answers each client program by its script.
type scripted struct {
	*fakeDocker
	answer  func(script string) (out, errOut string, code int, err error)
	markers int
	script  string
	slow    func(script string) time.Duration // how long a client takes, if its limit lets it
}

func (f *scripted) ExecCreate(ctx context.Context, c string, argv, env []string) (string, error) {
	f.script = ""
	if len(env) == 0 {
		f.markers++
	}
	for _, e := range env {
		if name, value, _ := strings.Cut(e, "="); strings.HasPrefix(name, "SD_SQL") {
			f.script += value
		}
	}
	return f.fakeDocker.ExecCreate(ctx, c, argv, env)
}

func (f *scripted) ExecStart(ctx context.Context, _ string, stdout, stderr io.Writer) (int, error) {
	if f.slow != nil && f.script != "" {
		select {
		case <-time.After(f.slow(f.script)):
		case <-ctx.Done():
			return -1, ctx.Err()
		}
	}
	out, errOut, code, err := f.answer(f.script)
	_, _ = io.WriteString(stdout, out)
	_, _ = io.WriteString(stderr, errOut)
	return code, err
}

func (f *scripted) ExecExitCode(context.Context, string) (int, error) { return 0, nil }

func readWith(f *scripted, args map[string]any) (agentops.ExplorerReadResult, error) {
	all := map[string]any{"container": testContainer, "service": 7, "password": strings.Repeat("a", 64)}
	maps.Copy(all, args)
	raw, _ := json.Marshal(all)
	res, err := Handlers(Deps{Docker: f, Instance: "me"})[agent.OpExplorerRead](context.Background(), raw, nil)
	out, _ := res.(agentops.ExplorerReadResult)
	return out, err
}

var (
	pgRead    = map[string]any{"engine": "postgres", "database": "app", "what": "rows", "schema": "public", "table": "t"}
	myRead    = map[string]any{"engine": "mysql", "database": "app", "what": "rows", "schema": "app", "table": "t"}
	redisScan = map[string]any{"engine": "redis", "what": "keys", "cursor": "0"}
)

// The database's refusals become ServerDock's sentences, and a missing account is told apart.
func TestExplorerRefusalsAreSaid(t *testing.T) {
	for _, c := range []struct {
		args        map[string]any
		out, errOut string
		missing     bool
		want        string
	}{
		{myRead, "", "ERROR 1045 (28000): Access denied", true, ""},
		{myRead, "", "ERROR 1524 (HY000): Plugin 'mysql_native_password' is not loaded", true, ""},
		{myRead, "", "ERROR 3118 (HY000): Access denied for user. Account is locked.", true, ""},
		{myRead, "", "ERROR 1040 (HY000): Too many connections", false, "busy"},
		{myRead, "", "ERROR 1226 (42000): User has exceeded", false, "busy"},
		{pgRead, "", `FATAL:  role "serverdock_reader" is not permitted to log in`, true, ""},
		{pgRead, "", `FATAL:  too many connections for role "serverdock_reader"`, false, "busy"},
		{pgRead, "", `ERROR:  materialized view "m" has not been populated`, false, explorerUnread},
		{pgRead, "", `ERROR:  invalid byte sequence for encoding "UTF8": 0xe9`, false, explorerUnread},
		{redisScan, "ERROR,LOADING Redis is loading the dataset in memory\n", "", false, explorerLoading},
		{redisScan, "", "AUTH failed: WRONGPASS invalid username-password pair", true, ""},
	} {
		f := &scripted{fakeDocker: newFake()}
		f.answer = func(string) (string, string, int, error) { return c.out, c.errOut, 2, nil }
		if c.args["engine"] == "redis" {
			f.answer = func(string) (string, string, int, error) { return c.out, c.errOut, 0, nil }
		}
		got, err := readWith(f, c.args)
		if got.NoAccount != c.missing || (c.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s%s: missing %v, %v", c.out, c.errOut, got.NoAccount, err)
		}
	}
}

// A client whose stream ends without it is ended in the container.
func TestAReadThatDidNotEndIsEnded(t *testing.T) {
	f := &scripted{fakeDocker: newFake()}
	f.answer = func(string) (string, string, int, error) {
		if f.markers > 0 {
			return "", "", 0, nil
		}
		return "", "", 0, errors.New("the stream broke")
	}
	if _, err := readWith(f, pgRead); err == nil || f.markers != 1 {
		t.Errorf("%d marker scripts: %v", f.markers, err)
	}
}

// Every client is the exec's own process, below no shell.
func TestExplorerClientsAreTheExecsProcess(t *testing.T) {
	for _, c := range []string{pgClient, myClient, redisClient} {
		if !strings.HasPrefix(c, "exec ") || strings.Contains(c, "|") || !strings.HasSuffix(c, sqlDoc) {
			t.Error(c)
		}
	}
}

func TestRowsSayWhatWasCut(t *testing.T) {
	out := `{"head":1,"n":2,"columns":1,"pk":1}
{"c":"a","y":"text","p":1}
[["text","é",2048,false]]
[["text","aaaa",2,true]]
[["binary","0AFF",100]]
`
	res := agentops.ExplorerReadResult{}
	if err := rowsResult(clientRun{out: out}, &res); err != nil || res.CutShort || res.More {
		t.Fatal(res.CutShort, err)
	}
	// The database says whether a text is cut, whatever its bytes count.
	if res.Rows[0][0].Cut || !res.Rows[1][0].Cut || !res.Rows[2][0].Cut || res.Rows[2][0].Text != "0aff" {
		t.Errorf("%+v %+v %+v", res.Rows[0][0], res.Rows[1][0], res.Rows[2][0])
	}
	// More output than is kept: the answer says that it is short.
	var l limited
	_, _ = l.Write([]byte(out))
	_, _ = l.Write(make([]byte, explorerOutput))
	if !l.cut || l.b.Len() != explorerOutput {
		t.Fatal(l.cut, l.b.Len())
	}
	res = agentops.ExplorerReadResult{}
	if err := rowsResult(clientRun{out: l.String(), cut: l.cut}, &res); err != nil || !res.CutShort || !res.More || len(res.Rows) != 3 {
		t.Errorf("%v %v %d rows: %v", res.CutShort, res.More, len(res.Rows), err)
	}
}

// Redis: 50 elements of a key, and a page of keys that does not fit says it.
func TestRedisAnswersAreBounded(t *testing.T) {
	long := strings.Repeat("k", 4000)
	asked := 0
	f := &scripted{fakeDocker: newFake()}
	f.answer = func(script string) (string, string, int, error) {
		var out strings.Builder
		for _, line := range strings.Split(strings.TrimRight(script, "\n"), "\n") {
			switch verb, _, _ := strings.Cut(line, " "); verb {
			case "SCAN":
				out.WriteString(`"0"` + strings.Repeat(`,"`+long+`"`, 100) + "\n")
			case "TYPE":
				asked++
				out.WriteString(`"list"` + "\n")
			case "PTTL", "MEMORY":
				out.WriteString("-1\n")
			case "LLEN":
				out.WriteString("80\n")
			case "LRANGE":
				out.WriteString(`"v"` + strings.Repeat(`,"v"`, 79) + "\n")
			}
		}
		return out.String(), "", 0, nil
	}
	got, err := readWith(f, redisScan)
	if err != nil || !got.CutShort || len(got.Keys) == 0 || len(got.Keys) >= 100 || asked != len(got.Keys) {
		t.Errorf("%d keys, %d asked about, cut %v: %v", len(got.Keys), asked, got.CutShort, err)
	}
	key, err := readWith(f, map[string]any{"engine": "redis", "what": "key", "key": []byte("k")})
	if err != nil || key.Value == nil || len(key.Value.Items) != agentops.ExplorerPage || key.Value.Count != 80 {
		t.Errorf("%+v %v", key.Value, err)
	}
}

// Making or removing the account is never ended in the container, and ends here when
// ServerDock stops.
func TestAnAccountScriptIsNeverEnded(t *testing.T) {
	f := &scripted{fakeDocker: newFake()}
	stopped, stop := context.WithCancel(context.Background())
	f.answer = func(string) (string, string, int, error) {
		stop()
		return "", "", 0, errors.New("the stream broke")
	}
	raw, _ := json.Marshal(map[string]any{"container": testContainer, "service": 7, "engine": "postgres", "database": "app", "admin": "app",
		"enable": false, "password": "", "admin_password": ""})
	_, err := Handlers(Deps{Docker: f, Instance: "me"})[agent.OpExplorerAccount](stopped, raw, nil)
	if err == nil || f.markers != 0 {
		t.Errorf("%d marker scripts: %v", f.markers, err)
	}
}

// A MySQL account is locked until it has its right.
func TestTheMySQLAccountIsUnlockedLast(t *testing.T) {
	create, grant, unlock := strings.Index(myCreate, "ACCOUNT LOCK"), strings.Index(myCreate, "EXECUTE g;"), strings.Index(myCreate, "ACCOUNT UNLOCK")
	if create < 0 || grant < create || unlock < grant {
		t.Error(create, grant, unlock)
	}
}

// Redis: one limit for the whole read, which is many client programs; the keys that were
// asked about in time are shown, and the answer says that others were left out.
func TestRedisHasOneLimitForTheWholeRead(t *testing.T) {
	f := &scripted{fakeDocker: newFake()}
	f.slow = func(script string) time.Duration {
		if strings.HasPrefix(script, "TYPE ") {
			return 6 * time.Second
		}
		return 0
	}
	f.answer = func(script string) (string, string, int, error) {
		var out strings.Builder
		for _, line := range strings.Split(strings.TrimRight(script, "\n"), "\n") {
			switch verb, _, _ := strings.Cut(line, " "); verb {
			case "SCAN":
				out.WriteString(`"0"` + strings.Repeat(`,"k"`, 40) + "\n")
			case "TYPE":
				out.WriteString(`"string"` + "\n")
			case "PTTL":
				out.WriteString("-1\n")
			}
		}
		return out.String(), "", 0, nil
	}
	began := time.Now()
	got, err := readWith(f, redisScan)
	if took := time.Since(began); err != nil || !got.CutShort || len(got.Keys) != 2*redisKeysAsked || took > 17*time.Second {
		t.Errorf("%d keys, cut %v, after %s: %v", len(got.Keys), got.CutShort, took, err)
	}
}

// A connection lost while the account is made is no refusal: the account may be there.
func TestALostConnectionIsNoRefusal(t *testing.T) {
	for engine, lost := range map[string]struct {
		errOut string
		code   int
	}{"postgres": {"server closed the connection unexpectedly", 2}, "mysql": {"ERROR 2013 (HY000): Lost connection to MySQL server during query", 1}} {
		f := &scripted{fakeDocker: newFake()}
		f.answer = func(script string) (string, string, int, error) {
			// PostgreSQL removes first, with a script that is the command itself.
			if engine == "postgres" && !strings.Contains(script, "CREATE ROLE") {
				return "gone\n", "", 0, nil
			}
			return "", lost.errOut, lost.code, nil
		}
		raw, _ := json.Marshal(map[string]any{"container": testContainer, "service": 7, "engine": engine, "database": "app", "admin": "app",
			"enable": true, "password": strings.Repeat("a", 64), "admin_password": "x"})
		_, err := Handlers(Deps{Docker: f, Instance: "me"})[agent.OpExplorerAccount](context.Background(), raw, nil)
		var oe *agent.OpError
		if !errors.As(err, &oe) || oe.Code != agent.CodeDocker {
			t.Errorf("%s: %v", engine, err)
		}
	}
}
