package databases

import (
	"strings"
	"testing"
)

func TestCheckEnv(t *testing.T) {
	for engine, tm := range templates {
		full := map[string]string{tm.PassVar: "x"}
		if tm.RootVar != "" {
			full[tm.RootVar] = "y"
		}
		if err := CheckEnv(engine, full); err != nil {
			t.Error(engine, err)
		}
		for _, env := range []map[string]string{nil, {tm.PassVar: "", tm.RootVar: "y"}} {
			if err := CheckEnv(engine, env); err == nil || !strings.Contains(err.Error(), tm.PassVar) {
				t.Error(engine, env, err)
			}
		}
	}
	for _, v := range []string{"1", "0", ""} {
		err := CheckEnv(ClickHouse, map[string]string{"CLICKHOUSE_PASSWORD": "s3cret-value", "CLICKHOUSE_SKIP_USER_SETUP": v})
		if err == nil || strings.Contains(err.Error(), "s3cret-value") {
			t.Error(v, err)
		}
	}
	if err := CheckEnv("", nil); err != nil {
		t.Error("a service that is no database is not judged:", err)
	}
}
