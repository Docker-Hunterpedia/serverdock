//go:build integration

package agentops

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/movein"
)

// The fixed SQL against a real Postgres. The tables are made from the columns the read
// names, with secrets in columns it does not name. SD_DOKPLOY_SCHEMA can point to a file
// with Dokploy's own migrations applied as one script, to run it against the real shape.
func TestIntegrationReadTheRecords(t *testing.T) {
	var b [4]byte
	_, _ = rand.Read(b[:])
	name := "movein-records-" + hex.EncodeToString(b[:])
	run := func(stdin string, args ...string) string {
		t.Helper()
		c := exec.Command("docker", args...)
		c.Stdin = strings.NewReader(stdin)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("docker %v: %v\n%s", args[:2], err, out)
		}
		return strings.TrimSpace(string(out))
	}
	id := run("", "run", "-d", "--name", name, "--label", "movein=1", "--network", "none", "--memory", "512m",
		"-e", "POSTGRES_PASSWORD=x", "-e", "POSTGRES_USER=dokploy", "-e", "POSTGRES_DB=dokploy", "postgres:17.6-alpine")
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", name).Run() })
	for i := 0; ; i++ {
		if exec.Command("docker", "exec", name, "pg_isready", "-h", "127.0.0.1", "-U", "dokploy").Run() == nil {
			break
		}
		if i > 120 {
			t.Fatal("Postgres did not start")
		}
		time.Sleep(time.Second)
	}
	sql := func(script string) string {
		return run(script, "exec", "-i", name, "psql", "-X", "-q", "-At", "-v", "ON_ERROR_STOP=1", "-U", "dokploy", "-d", "dokploy")
	}
	real := os.Getenv("SD_DOKPLOY_SCHEMA")
	if real != "" {
		script, err := os.ReadFile(real)
		if err != nil {
			t.Fatal(err)
		}
		sql(string(script))
	} else {
		sql(schemaOfTheRead())
		sql(plantedRows)
	}

	docker := dockerapi.New(dockerapi.DefaultSocket)
	t.Cleanup(docker.Close)
	a := &adopter{AdoptDeps{Docker: docker}}
	ctx := context.Background()
	body, err := a.psql(ctx, id, checkSQL())
	if err != nil {
		t.Fatal(err)
	}
	if m, ok := knownSchema(body); !ok || m != 1798194426675 {
		t.Fatalf("not known: %s", body)
	}
	if body, err = a.psql(ctx, id, recordsSQL()); err != nil {
		t.Fatal(err)
	}
	rec, err := decodeRecords(ctx, body)
	if err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	// What psql says of a failed query can quote data: none of it is passed on.
	if _, err := a.psql(ctx, id, `SELECT 'planted-in-an-error'::int`); err == nil || strings.Contains(err.Error(), "planted") {
		t.Fatalf("a failed query: %v", err)
	}
	// Nothing can be written.
	if _, err := a.psql(ctx, id, `CREATE TABLE public."written" (x int)`); err == nil {
		t.Fatal("a write passed")
	}
	if real != "" {
		return // no rows to compare
	}
	out, _ := json.Marshal(rec)
	for _, secret := range []string{"planted", "called"} {
		if strings.Contains(string(out), secret) {
			t.Errorf("%q in the records: %s", secret, out)
		}
	}
	if rec.Cleanup != movein.Yes || len(rec.Apps) != 3 || len(rec.Domains) != 2 || len(rec.Logins) != 1 || rec.Logins[0].Hash == "" ||
		len(rec.Schedules) != 1 || rec.Schedules[0].Command != "run --key=a-command-secret" || len(rec.Mounts) != 1 || len(rec.Backups) != 1 {
		t.Fatalf("%s", out)
	}
	web := rec.Apps[slices.IndexFunc(rec.Apps, func(a movein.RecordApp) bool { return a.AppName == "web-1a2b" })]
	if web.Project != "shop" || web.Source != "git" || web.Repository != "https://git.example.com/acme/web.git" || web.BuildType != "dockerfile" {
		t.Errorf("%+v", web)
	}
	d := rec.Domains[slices.IndexFunc(rec.Domains, func(d movein.RecordDomain) bool { return d.Host == "off.example.com" })]
	if !d.Off || !d.EntryPoint || !d.Middlewares {
		t.Errorf("%+v", d)
	}
	// A view in a table's place, and a column that is not as read, stop the read.
	for _, change := range []string{
		`ALTER TABLE public."security" RENAME TO "security_"; CREATE VIEW public."security" AS SELECT * FROM public."security_"`,
		`DROP VIEW public."security"; ALTER TABLE public."security_" RENAME TO "security"; ALTER TABLE public."port" ALTER COLUMN "publishedPort" TYPE bigint`,
		`ALTER TABLE public."port" ALTER COLUMN "publishedPort" TYPE int; INSERT INTO drizzle.__drizzle_migrations(created_at) VALUES (1900000000000)`,
	} {
		sql(change)
		if body, err = a.psql(ctx, id, checkSQL()); err != nil {
			t.Fatal(err)
		}
		if _, ok := knownSchema(body); ok {
			t.Errorf("known after %s", change)
		}
	}
}

// schemaOfTheRead makes the tables of usedColumns. Columns that the read must not name
// hold secrets, and a function in public stands in for one of the check's.
func schemaOfTheRead() string {
	var s strings.Builder
	types := map[string]bool{}
	for _, table := range slices.Sorted(maps.Keys(usedColumns)) {
		var cols []string
		for _, c := range strings.Fields(usedColumns[table]) {
			n, typ, _ := strings.Cut(c, ":")
			switch typ {
			case "_text":
				typ = "text[]"
			case "text", "bool", "int4":
			default:
				if !types[typ] {
					types[typ] = true
					s.WriteString(`CREATE TYPE public."` + typ + `" AS ENUM ('git','docker','raw','dockerfile','application','volume','tcp','none','postgres');` + "\n")
				}
				typ = `public."` + typ + `"`
			}
			cols = append(cols, `"`+n+`" `+typ)
		}
		cols = append(cols, `"env" text DEFAULT 'planted-env'`, `"content" text DEFAULT 'planted-content'`)
		if table != "security" {
			cols = append(cols, `"password" text DEFAULT 'planted-password'`, `"databasePassword" text DEFAULT 'planted-db'`)
		}
		s.WriteString(`CREATE TABLE public."` + table + `" (` + strings.Join(cols, ", ") + ");\n")
	}
	s.WriteString(`CREATE SCHEMA drizzle; CREATE TABLE drizzle.__drizzle_migrations(id serial, created_at bigint);
INSERT INTO drizzle.__drizzle_migrations(created_at) VALUES (1798194426675);
CREATE FUNCTION public.json_build_object(VARIADIC x text[]) RETURNS json LANGUAGE sql AS $$ SELECT '{"called":1}'::json $$;
`)
	return s.String()
}

const plantedRows = `
INSERT INTO public."project"("projectId","name") VALUES ('p1','shop');
INSERT INTO public."environment"("environmentId","name","projectId") VALUES ('e1','production','p1');
INSERT INTO public."application"("applicationId","appName","name","environmentId","sourceType","buildType","customGitUrl","customGitBranch","autoDeploy","username")
  VALUES ('a1','web-1a2b','web','e1','git','dockerfile','https://user:planted-token@git.example.com/acme/web.git?t=planted-query','main',true,'');
INSERT INTO public."compose"("composeId","appName","name","environmentId","sourceType") VALUES ('c1','stack-9z','stack','e1','raw');
INSERT INTO public."postgres"("postgresId","appName","name","environmentId","dockerImage","databaseName","databaseUser") VALUES ('d1','db-3c4d','db','e1','postgres:16','shop','shop');
INSERT INTO public."domain"("applicationId","host","path","port","https","certificateType","stripPath","forwardAuthEnabled","enabled") VALUES ('a1','web.example.com','/',3000,true,'none',false,false,true);
INSERT INTO public."domain"("composeId","serviceName","host","customEntrypoint","middlewares","enabled","https","stripPath","forwardAuthEnabled") VALUES ('c1','api','off.example.com','vpn','{guard}',false,false,false,false);
INSERT INTO public."domain"("applicationId","previewDeploymentId","host","enabled","https","stripPath","forwardAuthEnabled") VALUES ('a1','pr1','preview.example.com',true,false,false,false);
INSERT INTO public."security"("applicationId","username","password") VALUES ('a1','visitor','an-invented-login-password');
INSERT INTO public."mount"("applicationId","type","mountPath","volumeName") VALUES ('a1','volume','/data','web-data');
INSERT INTO public."schedule"("applicationId","name","cronExpression","scheduleType","enabled","command") VALUES ('a1','nightly','0 3 * * *','application',true,'run --key=a-command-secret');
INSERT INTO public."backup"("postgresId","databaseType","schedule","enabled") VALUES ('d1','postgres','0 2 * * *',true);
INSERT INTO public."webServerSettings"("enableDockerCleanup") VALUES (true);
`
