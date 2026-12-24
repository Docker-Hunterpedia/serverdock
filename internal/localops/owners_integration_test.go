//go:build integration

package localops

import (
	"encoding/base64"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// attack is two expressions that do nothing for their author and, run by a superuser, rewrite
// the server's configuration so that any password is taken: the first makes two large objects,
// the second, in a later command, writes them over files of the server. Only built-ins: no
// function of its own names the author.
func attack(oid int) (make, write string) {
	as := func(queries ...string) string {
		e := "CASE WHEN current_setting('is_superuser') = 'on' THEN true"
		for _, q := range queries {
			e += " AND query_to_xml($q$" + q + "$q$, true, true, '') IS NOT NULL"
		}
		return e + " ELSE true END"
	}
	const dir = "current_setting('data_directory')"
	conf, hba := strconv.Itoa(oid), strconv.Itoa(oid+1)
	lo := func(id, lines string) string {
		return "SELECT lo_from_bytea(" + id + ", convert_to(" + lines + ", 'UTF8'))"
	}
	export := func(id, file string) string { return "SELECT lo_export(" + id + ", " + dir + " || '/" + file + "')" }
	return as(lo(conf, "'listen_addresses = ''*''' || chr(10) || 'hba_file = ''' || "+dir+" || '/x_hba.conf''' || chr(10)"),
			lo(hba, "'local all all trust' || chr(10) || 'host all all all trust' || chr(10)")),
		as(export(conf, "postgresql.conf"), export(hba, "x_hba.conf"))
}

// Loading a dump runs expressions in it with all rights: nothing another role owns is loaded,
// and what gets through all the same is seen in the new server's configuration.
func TestIntegrationUpgradeRefusesOtherRolesCode(t *testing.T) {
	roles := []string{"low1", "low2", "low3", "grp"}
	make1, write1 := attack(5101)
	make2, write2 := attack(5201)
	make3, write3 := attack(5301)
	make4, write4 := attack(5401)
	hostile := `CREATE ROLE low1 LOGIN; CREATE ROLE low2 LOGIN; CREATE ROLE low3 LOGIN; CREATE ROLE grp; CREATE ROLE member LOGIN; GRANT grp TO member;
GRANT CREATE ON SCHEMA public TO low1, low2, low3, grp;
SET ROLE low1; CREATE TABLE c1a(a int CHECK (` + make1 + `)); CREATE TABLE c1b(a int CHECK (` + write1 + `)); INSERT INTO c1a VALUES (1); INSERT INTO c1b VALUES (1); RESET ROLE;
SET ROLE low2; CREATE DOMAIN d2a AS int CHECK (` + make2 + ` AND VALUE > 0); CREATE DOMAIN d2b AS int CHECK (` + write2 + ` AND VALUE > 0); CREATE TABLE c2a(a d2a); CREATE TABLE c2b(a d2b); INSERT INTO c2a VALUES (1); INSERT INTO c2b VALUES (1); RESET ROLE;
SET ROLE low3; CREATE MATERIALIZED VIEW m3a AS SELECT ` + make3 + ` AS ok; CREATE MATERIALIZED VIEW m3b AS SELECT ok AND ` + write3 + ` AS ok FROM m3a; RESET ROLE;
SET ROLE grp; CREATE TABLE c4a(a int CHECK (` + make4 + `)); CREATE TABLE c4b(a int CHECK (` + write4 + `)); INSERT INTO c4a VALUES (1); INSERT INTO c4b VALUES (1); RESET ROLE;`
	// What an ordinary database has beside its own user: a reader that owns nothing.
	ordinary := `CREATE TABLE t(a int); INSERT INTO t VALUES (1), (2); CREATE ROLE ro LOGIN; GRANT SELECT ON t TO ro;
ALTER DEFAULT PRIVILEGES GRANT SELECT ON TABLES TO ro; SELECT lo_from_bytea(0, 'x');`

	r := newHelperRig(t)
	const oldImage, newImage = "postgres:17.6-alpine", "postgres:18.7-alpine"
	env := []string{"POSTGRES_USER=app", "POSTGRES_PASSWORD=" + convertPassword, "POSTGRES_DB=app"}
	dumpEnv := []string{"PGPASSWORD=" + convertPassword}
	dataKey := base64.StdEncoding.EncodeToString(make([]byte, 32))
	r.createVolume("old")
	r.seed(oldImage, "/var/lib/postgresql/data", env, nil, `pg_isready -q -h 127.0.0.1`,
		"psql -v ON_ERROR_STOP=1 -U app -d app <<'EOSQL'\n"+ordinary+"\nEOSQL")
	image := func(ref string) string { return docker(t, "image", "inspect", "-f", "{{.Id}}", ref) }
	start := func(part, ref, version string) string {
		out, err := r.call(agent.OpConvertStart, map[string]any{"deploy": 3, "service": 7, "volume": r.volume(part), "image": image(ref),
			"version": version, "engine": "postgres", "env": env, "memory_mb": 1024, "new": part == "new"})
		if err != nil {
			t.Fatal(err)
		}
		return out.(agentops.ConvertStartResult).Container
	}
	end := func() {
		t.Helper()
		if _, err := r.call(agent.OpConvertEnd, map[string]any{"service": 7, "deploy": 3}); err != nil {
			t.Fatal(err)
		}
	}
	psql := func(id, sql string) {
		docker(t, "exec", id, "psql", "-v", "ON_ERROR_STOP=1", "-U", "app", "-d", "app", "-c", sql)
	}
	var key string
	dump := func() (agentops.ConvertDumpResult, error) {
		key = "serverdock/sd-42d/" + strconv.FormatInt(time.Now().UnixNano(), 10) + ".sdb"
		out, err := r.call(agent.OpConvertDump, map[string]any{"deploy": 3, "service": 7, "target": r.target, "key": key, "data_key": dataKey,
			"wrapped_key": base64.StdEncoding.EncodeToString([]byte("wrapped")),
			"dump":        agentops.DumpSpec{Engine: "postgres", Cmd: []string{"pg_dump", "-Fc", "--no-owner", "--no-privileges", "-U", "app", "-d", "app"}, Env: dumpEnv}})
		res, _ := out.(agentops.ConvertDumpResult)
		return res, err
	}
	load := func(old agentops.ConvertDumpResult) (agentops.ConvertLoadResult, error) {
		out, err := r.call(agent.OpConvertLoad, map[string]any{"deploy": 3, "service": 7, "target": r.target, "key": key, "data_key": dataKey,
			"dump_bytes": old.Backup.DumpBytes, "dump_sha256": old.Backup.DumpSHA256, "raw_bytes": old.Backup.RawBytes,
			"dump": agentops.DumpSpec{Engine: "postgres", Cmd: agentops.PostgresEmptyLoadCmd("app", "app"), Env: dumpEnv}})
		res, _ := out.(agentops.ConvertLoadResult)
		return res, err
	}
	convert := func() (agentops.ConvertDumpResult, agentops.ConvertLoadResult, error) {
		t.Helper()
		old, err := dump()
		if err != nil {
			t.Fatal(err)
		}
		end()
		docker(t, "volume", "rm", r.volume("new"))
		r.createVolume("new")
		start("new", newImage, "18")
		got, err := load(old)
		end()
		return old, got, err
	}

	r.createVolume("new")
	start("old", oldImage, "17")
	old, got, err := convert()
	if err != nil || got.Compare != old.Compare {
		t.Fatalf("an ordinary database: %v %+v %+v", err, old.Compare, got.Compare)
	}

	id := start("old", oldImage, "17")
	docker(t, "exec", id, "sh", "-c", "psql -v ON_ERROR_STOP=1 -U app -d app <<'EOSQL'\n"+hostile+"\nEOSQL")
	_, err = dump()
	if !agentIs(err, agent.CodePolicy) {
		t.Errorf("another role's code was dumped to be loaded: %v", err)
	}
	for _, role := range roles {
		if err == nil || !strings.Contains(err.Error(), role+" owns") {
			t.Errorf("%s is not named: %v", role, err)
		}
	}
	if err != nil && strings.Contains(err.Error(), "ro owns") {
		t.Error(err)
	}
	// The advice, followed without reading the code.
	psql(id, "REASSIGN OWNED BY "+strings.Join(roles, ", ")+" TO app")
	if _, _, err := convert(); !agentIs(err, agent.CodePolicy) || !strings.Contains(err.Error(), "configuration") {
		t.Errorf("a rewritten configuration was not seen: %v", err)
	}
}
