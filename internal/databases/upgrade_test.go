package databases

import (
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

func TestUpgradeOf(t *testing.T) {
	for _, c := range []struct{ engine, from, to, err string }{
		{Postgres, "17", "18", ""}, {MySQL, "8.4", "9.7", ""}, {Redis, "7.4", "8.8", ""},
		{Postgres, "18", "", "newest"}, {Postgres, "16", "", "does not know"}, {Postgres, "", "", "not known"},
		{MongoDB, "8.0", "", "cannot upgrade this one"}, {ClickHouse, "26.8", "", "cannot upgrade this one"},
	} {
		from, to, err := UpgradeOf(c.engine, c.from)
		if c.err == "" && (err != nil || from.Version != c.from || to.Version != c.to) || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
			t.Error(c.engine, c.from, from, to, err)
		}
	}
}

func TestLosses(t *testing.T) {
	got := Losses(agentops.DBCheckResult{Databases: []string{"other"}, Roles: []string{"boss"}, Settings: []string{"server: work_mem"}, Truncated: true})
	want := []string{"database: other", "user or role: boss", "server setting: server: work_mem", "more than are listed here"}
	if !slices.Equal(got, want) || len(Losses(agentops.DBCheckResult{})) != 0 {
		t.Error(got)
	}
}

// A function that runs with its owner's rights gets a line that says what becomes of it.
func TestLossesNameSecurityDefiners(t *testing.T) {
	got := Losses(agentops.DBCheckResult{SecurityDefiners: []string{"adminonly()"}})
	if len(got) != 1 || !strings.Contains(got[0], "runs with all rights") || !strings.HasSuffix(got[0], ": adminonly()") {
		t.Fatal(got)
	}
}

// Code that loads and then fails is acknowledged like anything else that does not come along.
func TestLossesNameCodeThatStopsWorking(t *testing.T) {
	got := Losses(agentops.DBCheckResult{NoRun: []string{"procedure report"}})
	want := []string{"code that fails when it runs after the upgrade, as MySQL 9.7 has no MD5(), SHA1() or SHA(): procedure report"}
	if !slices.Equal(got, want) {
		t.Fatal(got)
	}
}
