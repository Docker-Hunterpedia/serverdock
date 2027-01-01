package localops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// The questions are constants and nothing from a person reaches them (plan 0064 A2). A change
// of one is a change to what runs as a database's superuser: review it (A3), then set the sum.
func TestHealthQuestionsArePinned(t *testing.T) {
	all := pgBounds + pgReadOnly + pgLibs + pgNumbers + pgSize + pgSlowRead(false) + pgSlowRead(true) + pgSetup + pgReset +
		myBounds + myNumbers + mySize + mySlowRead(false) + mySlowRead(true) + redisSlowScript + mongoScript
	sum := sha256.Sum256([]byte(all))
	if got := hex.EncodeToString(sum[:]); got != "f683f816347324871649bc31d8e83c2dd9c2fdda0f2c0ea45ae4eee9bbfcf85d" {
		t.Errorf("the questions of database health changed: %s", got)
	}
}

// scriptedDB runs one op against a database that answers each script as answer says.
func scriptedDB(t *testing.T, op string, answer func(script string) (string, string, int), args map[string]any) (any, error) {
	t.Helper()
	f := &scripted{fakeDocker: newFake()}
	f.answer = func(s string) (string, string, int, error) {
		out, errOut, code := answer(s)
		return out, errOut, code, nil
	}
	all := map[string]any{"container": testContainer, "service": 7, "admin": "app", "password": "pw"}
	for k, v := range args {
		all[k] = v
	}
	raw, _ := json.Marshal(all)
	return Handlers(Deps{Docker: f, Instance: "me"})[op](context.Background(), raw, nil)
}

const (
	pgConn  = `{"q":"libs","libs":"pg_stat_statements","has":true,"there":true,"ok":true,"free":true}` + "\n" + `{"q":"conn","used":3,"max":100}` + "\n"
	timeout = "ERROR:  canceling statement due to statement timeout"
)

// Each question has its own limit: one that fails marks its own card, not the page.
func TestOneSlowQuestionLeavesTheRest(t *testing.T) {
	health := func(engine string, answer func(string) (string, string, int)) (agentops.DBHealthResult, error) {
		res, err := scriptedDB(t, agent.OpDBHealth, answer, map[string]any{"engine": engine})
		out, _ := res.(agentops.DBHealthResult)
		return out, err
	}
	res, err := health("postgres", func(s string) (string, string, int) {
		if strings.Contains(s, "pg_database_size") {
			return "", timeout, 0
		}
		return pgConn + `{"q":"slowok"}` + "\n", "", 0
	})
	if err != nil || res.Connections == nil || res.SizeBytes != nil || res.SlowFailed || res.SlowState != agentops.SlowOn {
		t.Errorf("a size that times out: %+v %v", res, err)
	}
	// No line that says the slow queries were read: not the same as none.
	res, err = health("postgres", func(s string) (string, string, int) { return pgConn, timeout, 0 })
	if err != nil || res.Connections == nil || !res.SlowFailed {
		t.Errorf("slow queries that fail: %+v %v", res, err)
	}
	_, err = health("postgres", func(string) (string, string, int) { return "", timeout, 0 })
	saysOp(t, err, agent.CodeTimeout, "did not answer within 10 seconds")
	res, err = health("mysql", func(s string) (string, string, int) {
		switch {
		case strings.Contains(s, "data_length"), strings.Contains(s, "events_statements_summary"):
			return "", "ERROR 3024 (HY000): Query execution was interrupted", 1
		}
		return "Threads_connected\t4\n" + `{"q":"conn","used":null,"max":151}` + "\n" + `{"q":"perf","on":1}` + "\n", "", 0
	})
	if err != nil || res.Connections == nil || res.SizeBytes != nil || !res.SlowFailed {
		t.Errorf("mysql: %+v %v", res, err)
	}
}

func TestStartingAgainFromZeroIsOnlySaidWhenItRan(t *testing.T) {
	_, err := scriptedDB(t, agent.OpDBSlowQueries, func(string) (string, string, int) {
		return `{"q":"check","ok":true}` + "\n", "ERROR:  pg_stat_statements must be loaded via shared_preload_libraries", 0
	}, map[string]any{"engine": "postgres", "what": agentops.SlowReset})
	saysOp(t, err, agent.CodeConflict, "could not be cleared")
}

func TestAnExtensionThatCannotBeMadeIsSaidToBeBlocked(t *testing.T) {
	for _, what := range []string{agentops.SlowState, agentops.SlowSetup} {
		res, err := scriptedDB(t, agent.OpDBSlowQueries, func(string) (string, string, int) {
			return `{"q":"libs","libs":"","has":true,"there":true,"ok":false,"free":true}` + "\n", "", 0
		}, map[string]any{"engine": "postgres", "what": what})
		if out, _ := res.(agentops.DBSlowResult); err != nil || !out.Blocked {
			t.Errorf("%s: %+v %v", what, res, err)
		}
	}
}

func saysOp(t *testing.T, err error, code, text string) {
	t.Helper()
	var oe *agent.OpError
	if !errors.As(err, &oe) || oe.Code != code || !strings.Contains(oe.Msg, text) {
		t.Errorf("error %v, want %s with %q", err, code, text)
	}
}
