package agentops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/movein"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// old_records (plan 0056 D6): what Dokploy's database says, read with psql inside its own
// Postgres container, in a read-only transaction, with fixed SQL and named columns. Not one
// byte of the SQL comes from a request. No variable's value and no file's content is asked
// for. Nothing psql says is passed on: its errors can quote data.

const (
	recordsMax     = 4 << 20
	recordsBound   = 30 * time.Second
	recordsMaxRows = 2000
)

// knownMigrations are the newest migrations of the Dokploy versions whose database was
// read and tried: 229 migrations, v0.32.1.
var knownMigrations = []int64{1798194426675}

const unknownVersion = "this Dokploy version is not known to ServerDock, so nothing of its records was read"

// usedColumns are every column the read names, with its type, per table.
var usedColumns = map[string]string{
	"project":     "projectId:text name:text",
	"environment": "environmentId:text name:text projectId:text",
	"application": "applicationId:text appName:text name:text environmentId:text sourceType:sourceType buildType:buildType dockerfile:text autoDeploy:bool " +
		"dockerImage:text username:text registryId:text owner:text repository:text branch:text customGitUrl:text customGitBranch:text " +
		"gitlabPathNamespace:text gitlabBranch:text giteaOwner:text giteaRepository:text giteaBranch:text bitbucketOwner:text bitbucketRepository:text bitbucketBranch:text",
	"compose":           "composeId:text appName:text name:text environmentId:text sourceType:sourceTypeCompose autoDeploy:bool",
	"postgres":          "postgresId:text appName:text name:text environmentId:text dockerImage:text databaseName:text databaseUser:text",
	"mysql":             "mysqlId:text appName:text name:text environmentId:text dockerImage:text databaseName:text databaseUser:text",
	"mariadb":           "mariadbId:text appName:text name:text environmentId:text dockerImage:text databaseName:text databaseUser:text",
	"mongo":             "mongoId:text appName:text name:text environmentId:text dockerImage:text databaseUser:text",
	"redis":             "redisId:text appName:text name:text environmentId:text dockerImage:text",
	"domain":            "applicationId:text composeId:text previewDeploymentId:text serviceName:text host:text path:text port:int4 https:bool certificateType:certificateType stripPath:bool forwardAuthEnabled:bool middlewares:_text customEntrypoint:text enabled:bool",
	"mount":             "applicationId:text composeId:text postgresId:text mysqlId:text mariadbId:text mongoId:text redisId:text type:mountType volumeName:text hostPath:text mountPath:text",
	"redirect":          "applicationId:text regex:text replacement:text permanent:bool",
	"port":              "applicationId:text publishedPort:int4 targetPort:int4 protocol:protocolType",
	"security":          "applicationId:text username:text password:text",
	"schedule":          "applicationId:text composeId:text postgresId:text mysqlId:text mariadbId:text mongoId:text redisId:text name:text cronExpression:text scheduleType:scheduleType enabled:bool command:text",
	"backup":            "composeId:text postgresId:text mysqlId:text mariadbId:text mongoId:text databaseType:databaseType schedule:text enabled:bool",
	"destination":       "name:text",
	"registry":          "registryName:text",
	"webServerSettings": "enableDockerCleanup:bool",
}

// recordsHead starts every session: nothing can be written, nothing in the database can
// stand in for a function or an operator of the check, and nothing waits long.
var recordsHead = []string{
	"BEGIN TRANSACTION READ ONLY",
	"SET LOCAL statement_timeout = '10s'",
	"SET LOCAL lock_timeout = '1s'",
	"SET LOCAL search_path = pg_catalog",
}

// checkSQL lists the columns of the used tables and the newest migration. r is a table:
// a view in a table's place could run code of its own.
func checkSQL() string {
	names := make([]string, 0, len(usedColumns))
	for t := range usedColumns {
		names = append(names, "'"+t+"'")
	}
	slices.Sort(names)
	return `SELECT json_build_object('migration', (SELECT max(created_at) FROM drizzle.__drizzle_migrations),
		'columns', (SELECT json_agg(c.relname || '.' || a.attname || ':' || t.typname || ':' || c.relkind::text)
			FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace JOIN pg_attribute a ON a.attrelid = c.oid JOIN pg_type t ON t.oid = a.atttypid
			WHERE n.nspname = 'public' AND a.attnum > 0 AND NOT a.attisdropped AND c.relname::text = ANY (ARRAY[` + strings.Join(names, ",") + `])))`
}

// rows is a query's result as one JSON list.
func jsonRows(query string) string {
	return `(SELECT coalesce(json_agg(r), '[]'::json) FROM (` + query + ` LIMIT 2000) r)`
}

// recordsSQL builds the one query. It names every column and never says *.
func recordsSQL() string {
	const at = ` LEFT JOIN public."environment" e ON e."environmentId" = x."environmentId" LEFT JOIN public."project" p ON p."projectId" = e."projectId"`
	app := func(table, kind, engine, more string) string {
		return `SELECT x."appName" AS app_name, '` + kind + `' AS kind, '` + engine + `' AS engine, x."name" AS name, p."name" AS project, e."name" AS environment` + more +
			` FROM public."` + table + `" x` + at
	}
	apps := app("application", "application", "", `, x."sourceType"::text AS source, x."buildType"::text AS build_type, x."dockerfile" AS dockerfile, x."autoDeploy" AS auto_deploy,
		x."dockerImage" AS image, (x."sourceType"::text = 'docker' AND (coalesce(x."username", '') <> '' OR x."registryId" IS NOT NULL)) AS needs_login,
		CASE x."sourceType"::text WHEN 'git' THEN x."customGitUrl" WHEN 'github' THEN x."owner" || '/' || x."repository" WHEN 'gitlab' THEN x."gitlabPathNamespace"
			WHEN 'gitea' THEN x."giteaOwner" || '/' || x."giteaRepository" WHEN 'bitbucket' THEN x."bitbucketOwner" || '/' || x."bitbucketRepository" END AS repository,
		CASE x."sourceType"::text WHEN 'git' THEN x."customGitBranch" WHEN 'github' THEN x."branch" WHEN 'gitlab' THEN x."gitlabBranch"
			WHEN 'gitea' THEN x."giteaBranch" WHEN 'bitbucket' THEN x."bitbucketBranch" END AS branch`)
	compose := app("compose", "compose", "", `, x."sourceType"::text AS source, x."autoDeploy" AS auto_deploy`)
	database := func(table, engine, more string) string {
		return jsonRows(app(table, "database", engine, `, x."dockerImage" AS image`+more))
	}
	const user, db = `, x."databaseUser" AS "user"`, `, x."databaseName" AS database`
	svc := `(SELECT "applicationId" AS id, "appName" AS app FROM public."application" UNION ALL SELECT "composeId", "appName" FROM public."compose"
		UNION ALL SELECT "postgresId", "appName" FROM public."postgres" UNION ALL SELECT "mysqlId", "appName" FROM public."mysql"
		UNION ALL SELECT "mariadbId", "appName" FROM public."mariadb" UNION ALL SELECT "mongoId", "appName" FROM public."mongo"
		UNION ALL SELECT "redisId", "appName" FROM public."redis") s`
	const anyID = `coalesce(x."applicationId", x."composeId", x."postgresId", x."mysqlId", x."mariadbId", x."mongoId", x."redisId")`
	const dbID = `coalesce(x."composeId", x."postgresId", x."mysqlId", x."mariadbId", x."mongoId")`
	of := func(table, id, cols string) string {
		return jsonRows(`SELECT s.app AS app_name, ` + cols + ` FROM public."` + table + `" x JOIN ` + svc + ` ON s.id = ` + id)
	}
	return `SELECT json_build_object(
	'cleanup', (SELECT CASE bool_or("enableDockerCleanup") WHEN true THEN 'yes' WHEN false THEN 'no' END FROM public."webServerSettings"),
	'apps', ` + jsonRows(apps) + `,
	'compose', ` + jsonRows(compose) + `,
	'postgres', ` + database("postgres", "postgres", db+user) + `,
	'mysql', ` + database("mysql", "mysql", db+user) + `,
	'mariadb', ` + database("mariadb", "mariadb", db+user) + `,
	'mongo', ` + database("mongo", "mongo", user) + `,
	'redis', ` + database("redis", "redis", "") + `,
	'domains', ` + jsonRows(`SELECT s.app AS app_name, x."serviceName" AS service, x."host" AS host, x."path" AS path, x."port" AS port, x."https" AS https,
		x."certificateType"::text AS certificate, x."stripPath" AS strip_path, x."forwardAuthEnabled" AS forward_auth,
		coalesce(cardinality(x."middlewares"), 0) > 0 AS middlewares, coalesce(x."customEntrypoint", '') <> '' AS entry_point, NOT x."enabled" AS off
		FROM public."domain" x JOIN `+svc+` ON s.id = coalesce(x."applicationId", x."composeId") WHERE x."previewDeploymentId" IS NULL`) + `,
	'mounts', ` + of("mount", anyID, `x."type"::text AS type, x."volumeName" AS volume, x."hostPath" AS folder, x."mountPath" AS target`) + `,
	'redirects', ` + of("redirect", `x."applicationId"`, `x."regex" AS regex, x."replacement" AS replacement, x."permanent" AS permanent`) + `,
	'ports', ` + of("port", `x."applicationId"`, `x."publishedPort" AS published, x."targetPort" AS target, x."protocol"::text AS protocol`) + `,
	'logins', ` + of("security", `x."applicationId"`, `x."username" AS "user", x."password" AS password`) + `,
	'schedules', ` + jsonRows(`SELECT s.app AS app_name, x."name" AS name, x."cronExpression" AS cron, x."scheduleType"::text AS kind, x."enabled" AS enabled, x."command" AS command
		FROM public."schedule" x LEFT JOIN `+svc+` ON s.id = `+anyID) + `,
	'backups', ` + jsonRows(`SELECT s.app AS app_name, x."databaseType"::text AS engine, x."schedule" AS schedule, x."enabled" AS enabled
		FROM public."backup" x LEFT JOIN `+svc+` ON s.id = `+dbID) + `,
	'destinations', (SELECT coalesce(json_agg(x."name"), '[]'::json) FROM public."destination" x),
	'registries', (SELECT coalesce(json_agg(x."registryName"), '[]'::json) FROM public."registry" x))`
}

// readRecords is the answer of the query, before passwords are hashed.
type readRecords struct {
	Cleanup                                movein.Fact
	Apps, Compose                          []movein.RecordApp
	Postgres, Mysql, Mariadb, Mongo, Redis []movein.RecordApp
	Domains                                []movein.RecordDomain
	Mounts                                 []movein.RecordMount
	Redirects                              []movein.RecordRedirect
	Ports                                  []movein.RecordPort
	Logins                                 []struct {
		AppName  string `json:"app_name"`
		User     string `json:"user"`
		Password string `json:"password"`
	}
	Schedules    []movein.RecordSchedule
	Backups      []movein.RecordBackup
	Destinations []string
	Registries   []string
}

func (readRecords) String() string   { return "[records]" }
func (readRecords) GoString() string { return "[records]" }

// psql runs one query in the old panel's Postgres. Only fixed words of ServerDock's leave it.
func (a *adopter) psql(ctx context.Context, container, query string) ([]byte, error) {
	argv := []string{"psql", "-X", "-q", "-At", "-v", "ON_ERROR_STOP=1", "-U", "dokploy", "-d", "dokploy", "-f", "-"}
	// The script is fixed text of this program; it goes in on stdin because it is long.
	script := strings.Join(append(append(slices.Clone(recordsHead), query), "ROLLBACK"), ";\n") + ";\n"
	failed := opErr(agent.CodeConflict, "the records of the old panel could not be read")
	id, err := a.Docker.ExecCreateStdin(ctx, container, argv, nil)
	if err != nil {
		return nil, failed
	}
	out := &cappedBuffer{max: recordsMax}
	said := &cappedBuffer{max: 4096} // never passed on
	if err := a.Docker.ExecStdin(ctx, id, strings.NewReader(script), out, said); err != nil {
		return nil, failed
	}
	code, err := a.Docker.ExecExitCode(ctx, id)
	switch {
	case out.over:
		return nil, opErr(agent.CodeConflict, "the old panel's records are too large to read")
	case err != nil || code != 0:
		return nil, failed
	}
	return bytes.TrimSpace(out.b.Bytes()), nil
}

// cappedBuffer keeps at most max bytes and says when there was more.
type cappedBuffer struct {
	b    bytes.Buffer
	max  int
	over bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.b.Len()+len(p) > c.max {
		c.over = true
	} else {
		c.b.Write(p)
	}
	return len(p), nil
}

// panelPostgres is the running container of Dokploy's own Postgres.
func (a *adopter) panelPostgres(ctx context.Context) (string, error) {
	missing := opErr(agent.CodeConflict, "Dokploy's database is not running on this server")
	services, err := a.Docker.ServiceList(ctx)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(services, func(s dockerapi.SwarmService) bool { return s.Spec.Name == "dokploy-postgres" })
	if i < 0 {
		return "", missing
	}
	image, _, _ := strings.Cut(services[i].Spec.TaskTemplate.ContainerSpec.Image, "@")
	image, _, _ = strings.Cut(strings.TrimPrefix(image, "docker.io/library/"), ":")
	if image != "postgres" {
		return "", missing
	}
	list, err := a.Docker.ContainerList(ctx, dockerapi.ListOptions{Labels: []string{"com.docker.swarm.service.id=" + services[i].ID}})
	if err != nil {
		return "", err
	}
	for _, c := range list {
		if c.State == "running" {
			return c.ID, nil
		}
	}
	return "", missing
}

// knownSchema holds the database's answer against what this version of ServerDock reads.
func knownSchema(body []byte) (int64, bool) {
	var in struct {
		Migration int64
		Columns   []string
	}
	if json.Unmarshal(body, &in) != nil || !slices.Contains(knownMigrations, in.Migration) {
		return 0, false
	}
	have := map[string]bool{}
	for _, c := range in.Columns {
		have[c] = true
	}
	for table, cols := range usedColumns {
		for _, c := range strings.Fields(cols) {
			if !have[table+"."+c+":r"] {
				return 0, false
			}
		}
	}
	return in.Migration, true
}

func (a *adopter) oldRecords(ctx context.Context, _ json.RawMessage, _ *agent.Out) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, recordsBound)
	defer cancel()
	container, err := a.panelPostgres(ctx)
	if err != nil {
		return nil, a.fail(err)
	}
	body, err := a.psql(ctx, container, checkSQL())
	if err != nil {
		return nil, a.fail(err)
	}
	migration, ok := knownSchema(body)
	if !ok {
		return nil, opErr(agent.CodeConflict, unknownVersion)
	}
	if body, err = a.psql(ctx, container, recordsSQL()); err != nil {
		return nil, a.fail(err)
	}
	out, err := decodeRecords(body)
	if err != nil {
		return nil, opErr(agent.CodeConflict, "the records of the old panel could not be read")
	}
	out.Migration = migration
	spec, _ := agent.SpecFor(agent.OpOldRecords)
	if fits(out, spec) != nil {
		return nil, opErr(agent.CodeConflict, "the old panel's records are too large to read")
	}
	return out, nil
}

// decodeRecords reads the query's answer strictly, hashes the passwords and cleans the text.
func decodeRecords(body []byte) (movein.Records, error) {
	var in readRecords
	d := json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return movein.Records{}, errors.New("records: bad answer") // the decoder's words can quote data
	}
	clean := func(s *string, n int) { *s = agent.CleanText(*s, n) }
	out := movein.Records{Cleanup: in.Cleanup, Domains: in.Domains, Mounts: in.Mounts, Redirects: in.Redirects, Ports: in.Ports, Backups: in.Backups}
	for _, list := range [][]movein.RecordApp{in.Apps, in.Compose, in.Postgres, in.Mysql, in.Mariadb, in.Mongo, in.Redis} {
		for _, a := range list {
			for _, s := range []*string{&a.AppName, &a.Name, &a.Project, &a.Environment, &a.Source, &a.BuildType, &a.Branch, &a.Dockerfile, &a.Database, &a.User, &a.Engine} {
				clean(s, 200)
			}
			clean(&a.Image, 256)
			a.Repository = withoutLogin(a.Repository)
			out.Apps = append(out.Apps, a)
		}
	}
	for i := range out.Domains {
		x := &out.Domains[i]
		clean(&x.Host, 253)
		clean(&x.Path, 200)
		clean(&x.Service, 128)
	}
	for i := range out.Mounts {
		x := &out.Mounts[i]
		clean(&x.Volume, 255)
		clean(&x.Folder, 512)
		clean(&x.Target, 512)
	}
	for i := range out.Redirects {
		x := &out.Redirects[i]
		clean(&x.Regex, 500)
		clean(&x.Replacement, 500)
	}
	for _, l := range in.Logins {
		x := movein.RecordLogin{AppName: agent.CleanText(l.AppName, 200), User: agent.CleanText(l.User, proxyspec.MaxLoginUser)}
		if h, err := proxyspec.HashPassword(l.Password); err == nil {
			x.Hash = h
		}
		out.Logins = append(out.Logins, x)
	}
	for _, s := range in.Schedules {
		clean(&s.Name, 200)
		clean(&s.Cron, 100)
		if len(s.Command) > 4096 {
			s.Command = "" // too long to keep: set it up again
		}
		out.Schedules = append(out.Schedules, s)
	}
	for _, n := range in.Destinations[:min(len(in.Destinations), recordsMaxRows)] {
		out.Destinations = append(out.Destinations, agent.CleanText(n, 200))
	}
	for _, n := range in.Registries[:min(len(in.Registries), recordsMaxRows)] {
		out.Registries = append(out.Registries, agent.CleanText(n, 200))
	}
	return out, nil
}

// withoutLogin takes a user name, a password and a query out of a Git address.
func withoutLogin(s string) string {
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil {
			return ""
		}
		u.User, u.RawQuery, u.Fragment = nil, "", ""
		s = u.String()
	}
	return agent.CleanText(s, 300)
}

// OldRecords reads the old panel's database. The result holds secrets (see movein.Records).
func (c *Client) OldRecords(ctx context.Context) (movein.Records, error) {
	var r movein.Records
	if err := c.call(ctx, agent.OpOldRecords, struct{}{}, &r, nil); err != nil {
		return movein.Records{}, err
	}
	return r, nil
}
