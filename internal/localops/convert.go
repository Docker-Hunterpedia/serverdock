package localops

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// The database helpers of an upgrade (plan 0042 D): a database server in a container without
// any network, on one volume. Errors never quote what a database or Docker printed.

// HelperDocker is what the helpers need of the Docker client.
type HelperDocker interface {
	Docker
	ContainerList(ctx context.Context, opt dockerapi.ListOptions) ([]dockerapi.ContainerSummary, error)
	ContainerCreate(ctx context.Context, name string, spec dockerapi.CreateSpec, verify func(body []byte) error) (string, error)
	ContainerStart(ctx context.Context, id string) error
	ArchiveGet(ctx context.Context, id, path string) (io.ReadCloser, error)
	Stop(ctx context.Context, id string, graceSeconds int) error
	ContainerRemove(ctx context.Context, id string) error
	ImageInspect(ctx context.Context, ref string) (dockerapi.ImageInfo, error)
	VolumeInspect(ctx context.Context, name string) (dockerapi.VolumeInfo, error)
}

// Dumps makes and loads a helper's copy: agentops.Dumps.
type Dumps interface {
	Run(ctx context.Context, a agentops.BackupArgs) (agentops.BackupResult, error)
	Load(ctx context.Context, a agentops.BackupArgs) error
}

// Helpers is what the helper ops need; without it they are not served.
type Helpers struct {
	Docker HelperDocker
	Dumps  Dumps
}

const (
	// helperReady bounds the start of a helper: a server that recovers from a hard stop is slow.
	helperReady = 15 * time.Minute
	// helperStopS is how long a helper gets to write its data out before it is killed.
	helperStopS = 300
	// discardStopS is the grace of a helper whose volume is discarded.
	discardStopS = 10
)

// upgradable are the engines an upgrade starts helpers of.
var upgradable = []string{"postgres", "mysql", "redis"}

func (h *handlers) convertStart(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a agentops.ConvertStartArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if !slices.Contains(upgradable, a.Engine) {
		return nil, opErr(agent.CodeInvalid, "this engine is not upgraded with helpers")
	}
	id, err := h.startHelper(ctx, helperSpec{deploy: a.Deploy, service: a.Service, volume: a.Volume, image: a.Image,
		version: a.Version, engine: a.Engine, memoryMB: a.MemoryMB, env: a.Env.Get(), cmd: a.Command.Get(), isNew: a.New})
	if err != nil {
		return nil, err
	}
	return agentops.ConvertStartResult{Container: id}, nil
}

type helperSpec struct {
	deploy, service                int64
	volume, image, version, engine string
	memoryMB                       int
	env, cmd                       []string
	isNew                          bool
}

// startHelper starts a database server on the volume, without network, and waits until it
// answers. A helper that does not get ready is removed.
func (h *handlers) startHelper(ctx context.Context, a helperSpec) (string, error) {
	// Two servers on one volume can destroy it.
	if err := h.unused(ctx, a.volume); err != nil {
		return "", err
	}
	id, err := h.createHelper(ctx, a)
	if err != nil {
		return "", err
	}
	err = h.Helpers.Docker.ContainerStart(ctx, id)
	if err != nil {
		err = dockerErr(ctx, err)
	} else {
		err = h.waitHelper(ctx, id, a.engine)
	}
	if err != nil {
		h.drop(ctx, id)
		return "", err
	}
	return id, nil
}

// createHelper makes, and does not start, a helper container on a volume of this service.
func (h *handlers) createHelper(ctx context.Context, a helperSpec) (string, error) {
	d := h.Helpers.Docker
	v, err := d.VolumeInspect(ctx, a.volume)
	if err != nil {
		return "", dockerErr(ctx, err)
	}
	if err := agentops.CheckOwnVolume(v, h.Instance, a.service); err != nil {
		return "", err
	}
	img, err := d.ImageInspect(ctx, a.image)
	if errors.Is(err, dockerapi.ErrNotFound) {
		return "", opErr(agent.CodeNotFound, "the database's image is not on this server")
	}
	if err != nil {
		return "", dockerErr(ctx, err)
	}
	if img.ID != a.image || img.HasReservedLabel {
		return "", opErr(agent.CodePolicy, "the image is not the expected one, or carries serverdock.* labels")
	}
	if others, err := h.helpers(ctx, a.service); err != nil {
		return "", err
	} else if len(others) > 0 {
		return "", opErr(agent.CodeConflict, "another database helper of this service exists")
	}

	dir, _ := agentops.DataDir(a.engine, a.version)
	mem := int64(a.memoryMB) << 20
	deploy, service := strconv.FormatInt(a.deploy, 10), strconv.FormatInt(a.service, 10)
	labels := map[string]string{agentops.LabelManaged: "1", agentops.LabelInstance: h.Instance, agentops.LabelConvert: deploy, agentops.LabelConvertService: service}
	if a.isNew {
		labels[policy.LabelConvertNew] = "1"
	}
	spec := dockerapi.CreateSpec{
		Image: a.image, Env: a.env, Cmd: a.cmd,
		Labels: labels,
		HostConfig: dockerapi.HostConfig{
			RestartPolicy: dockerapi.RestartPolicy{Name: "no"},
			LogConfig:     dockerapi.LogConfig{Type: "none", Config: map[string]string{}},
			NetworkMode:   "none", PidsLimit: policy.PidsLimit, Memory: mem, MemorySwap: mem,
			Mounts:      []dockerapi.Mount{{Type: "volume", Source: a.volume, Target: dir}},
			SecurityOpt: []string{"no-new-privileges:true"},
			CapDrop:     []string{policy.NetRaw}, // as every database container (plan 0043)
		},
		NetworkingConfig: dockerapi.NetworkingConfig{EndpointsConfig: map[string]dockerapi.EndpointConfig{}},
	}
	exp := policy.ConvertExpect{Instance: h.Instance, Deploy: deploy, Service: service, ImageID: a.image, Volume: a.volume, Target: dir, MemoryBytes: mem, Env: a.env, Cmd: a.cmd, New: a.isNew}
	id, err := d.ContainerCreate(ctx, "sd-"+h.Instance[:8]+"-convert-s"+service+"-d"+deploy, spec, func(body []byte) error {
		return policy.CheckConvert(body, exp)
	})
	if err != nil {
		return "", dockerErr(ctx, err)
	}
	return id, nil
}

// helpers are this install's helpers of the service, in any state.
func (h *handlers) helpers(ctx context.Context, service int64) ([]dockerapi.ContainerSummary, error) {
	s := strconv.FormatInt(service, 10)
	all, err := h.Helpers.Docker.ContainerList(ctx, dockerapi.ListOptions{All: true, Labels: []string{agentops.LabelManaged + "=1", agentops.LabelConvertService + "=" + s}})
	if err != nil {
		return nil, dockerErr(ctx, err)
	}
	return slices.DeleteFunc(all, func(c dockerapi.ContainerSummary) bool { // the filter is Docker's; check anyway
		return c.Labels[agentops.LabelInstance] != h.Instance || c.Labels[agentops.LabelConvertService] != s
	}), nil
}

// unused refuses a volume that a running container of this install mounts.
func (h *handlers) unused(ctx context.Context, volume string) error {
	all, err := h.Helpers.Docker.ContainerList(ctx, dockerapi.ListOptions{Labels: []string{agentops.LabelManaged + "=1"}})
	if err != nil {
		return dockerErr(ctx, err)
	}
	for _, c := range all {
		info, err := h.Docker.ContainerInspect(ctx, c.ID)
		if errors.Is(err, dockerapi.ErrNotFound) {
			continue
		}
		if err != nil {
			return dockerErr(ctx, err)
		}
		if (info.State.Running || info.State.Restarting) && slices.ContainsFunc(info.Mounts, func(m dockerapi.ContainerMount) bool { return m.Name == volume }) {
			return opErr(agent.CodeConflict, "a running container still has the volume")
		}
	}
	return nil
}

// waitHelper waits until the helper's server answers. The first start of Postgres and MySQL
// runs a temporary server that listens on the Unix socket only: over TCP only the real one
// answers.
func (h *handlers) waitHelper(ctx context.Context, id, engine string) error {
	argv, want := []string{"pg_isready", "-q", "-h", "127.0.0.1"}, ""
	switch engine {
	case "mongodb": // the password helper's, which listens on its own port
		argv = []string{"mongosh", "--quiet", "--nodb", "--eval", `connect("mongodb://127.0.0.1:27018/admin").runCommand({ping: 1})`}
	case "mysql":
		argv = []string{"mysqladmin", "-h127.0.0.1", "--protocol=tcp", "--silent", "-uroot", "ping"}
	case "redis":
		// The shell reads the password from the helper's own environment; it exits 0 while
		// the data is still loading, too.
		argv, want = []string{"sh", "-c", `REDISCLI_AUTH="$REDIS_PASSWORD" exec redis-cli --no-auth-warning ping`}, "PONG"
	}
	ctx, cancel := context.WithTimeout(ctx, helperReady)
	defer cancel()
	for {
		info, err := h.Docker.ContainerInspect(ctx, id)
		if err != nil {
			return dockerErr(ctx, err)
		}
		if !info.State.Running {
			if info.State.OOMKilled {
				return opErr(agent.CodeOutOfMemory, "the database helper ran out of memory")
			}
			return opErr(agent.CodeDocker, "the database helper stopped (exit %d)", info.State.ExitCode)
		}
		out, _, code, err := h.run(ctx, id, argv, nil)
		if err == nil && code == 0 && (want == "" || strings.TrimSpace(out) == want) {
			return nil
		}
		select {
		case <-ctx.Done():
			return opErr(agent.CodeTimeout, "the database helper did not get ready")
		case <-time.After(time.Second):
		}
	}
}

// drop removes a helper whose op failed, also when the op was cancelled. What stays is
// removed by convert_end, and nothing starts until that has confirmed it.
func (h *handlers) drop(ctx context.Context, id string) { h.dropAfter(ctx, id, helperStopS) }

// dropAfter is drop with the grace given to the server to stop.
func (h *handlers) dropAfter(ctx context.Context, id string, graceS int) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Duration(graceS+60)*time.Second)
	defer cancel()
	_ = h.Helpers.Docker.Stop(ctx, id, graceS)
	_ = h.Helpers.Docker.ContainerRemove(ctx, id)
}

// helper is the running helper of this deploy.
func (h *handlers) helper(ctx context.Context, service, deploy int64) (string, error) {
	all, err := h.helpers(ctx, service)
	if err != nil {
		return "", err
	}
	if len(all) != 1 || all[0].Labels[agentops.LabelConvert] != strconv.FormatInt(deploy, 10) || all[0].State != "running" {
		return "", opErr(agent.CodeConflict, "the deploy's database helper is not running")
	}
	return all[0].ID, nil
}

// The statements of a comparison. Table names go into SQL only, quoted by the database itself.
// A line that starts with # is compared and not counted. The session's settings are its own:
// one a person set for the role must not end or change the count.
const (
	// noTimeLimit is part of the environment of every psql: a time limit a person set for the role
	// would cut even the SET that lifts it. And every psql runs with a fixed search path: it is a
	// superuser's, so no name in it is looked up where a user of the database can write.
	noTimeLimit     = `PGOPTIONS=-c statement_timeout=0 -c search_path=pg_catalog`
	postgresNoLimit = `export PGOPTIONS='-c statement_timeout=0 -c search_path=pg_catalog'
`
	postgresSession = `SET lock_timeout = 0; SET search_path = pg_catalog; SET row_security = off;`
	postgresSchemas = `n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'`
	postgresOwn     = ` AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.objid = `
	postgresCompare = postgresNoLimit + `exec psql -XAtq -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "${POSTGRES_DB:-$POSTGRES_USER}" <<'SDEOF'
` + postgresSession + `
SELECT format('SELECT %L, count(*) FROM ONLY %I.%I', n.nspname || '.' || c.relname, n.nspname, c.relname)
 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE c.relkind IN ('r', 'p') AND ` + postgresSchemas + postgresOwn + `c.oid AND d.classid = 'pg_class'::regclass AND d.deptype = 'e')
 ORDER BY n.nspname COLLATE "C", c.relname COLLATE "C" \gexec
SELECT format('SELECT %L, last_value, is_called FROM %I.%I', '#seq ' || n.nspname || '.' || c.relname, n.nspname, c.relname)
 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE c.relkind = 'S' AND ` + postgresSchemas + ` ORDER BY n.nspname COLLATE "C", c.relname COLLATE "C" \gexec
SELECT '#relations', c.relkind, count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE ` + postgresSchemas + postgresOwn + `c.oid AND d.classid = 'pg_class'::regclass AND d.deptype = 'e') GROUP BY 2 ORDER BY 2;
-- 'n' is left out: version 18 records NOT NULL there.
SELECT '#constraints', c.contype, count(*) FROM pg_constraint c JOIN pg_namespace n ON n.oid = c.connamespace
 WHERE c.contype <> 'n' AND ` + postgresSchemas + ` GROUP BY 2 ORDER BY 2;
SELECT '#function', p.oid::regprocedure::text COLLATE "C", p.prosecdef, md5(p.prosrc) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
 WHERE ` + postgresSchemas + postgresOwn + `p.oid AND d.classid = 'pg_proc'::regclass AND d.deptype = 'e') ORDER BY 2;
SELECT '#trigger', tgrelid::regclass::text COLLATE "C", tgname::text COLLATE "C", tgenabled FROM pg_trigger WHERE NOT tgisinternal ORDER BY 2, 3;
SELECT '#policy', schemaname::text COLLATE "C", tablename::text COLLATE "C", policyname::text COLLATE "C" FROM pg_policies ORDER BY 2, 3, 4;
SELECT '#extension', extname::text COLLATE "C" FROM pg_extension ORDER BY 2;
SELECT '#large objects', count(DISTINCT m.oid), coalesce(sum(length(l.data)), 0) FROM pg_largeobject_metadata m LEFT JOIN pg_largeobject l ON l.loid = m.oid;
SELECT '#database', pg_encoding_to_char(encoding), datcollate, datctype FROM pg_database WHERE datname = current_database();
SDEOF`
	// postgresState is everything a dump of one database has no business changing, so what a
	// load changed of it was done by code in the dump.
	postgresState = postgresNoLimit + `set -e
psql -XAtq -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "${POSTGRES_DB:-$POSTGRES_USER}" <<'SDEOF'
` + postgresSession + `
SELECT 'role', rolname::text COLLATE "C", rolsuper, rolinherit, rolcreaterole, rolcreatedb, rolcanlogin, rolreplication, rolbypassrls, md5(coalesce(rolpassword, '')), rolvaliduntil FROM pg_authid WHERE rolname !~ '^pg_' ORDER BY 2;
SELECT 'membership', roleid::regrole::text, member::regrole::text, admin_option FROM pg_auth_members ORDER BY 2, 3;
SELECT 'database', datname::text COLLATE "C", datdba::regrole::text, datacl::text, datallowconn FROM pg_database ORDER BY 2;
SELECT 'setting', setdatabase, setrole, setconfig::text FROM pg_db_role_setting ORDER BY 2, 3;
SELECT 'server setting', name::text, setting FROM pg_file_settings WHERE sourcefile LIKE '%postgresql.auto.conf' ORDER BY 2, 3;
SELECT 'configuration', f, md5(pg_read_binary_file(f)) FROM (SELECT sourcefile FROM pg_file_settings UNION SELECT file_name FROM pg_hba_file_rules
 UNION SELECT current_setting(n) FROM unnest(ARRAY['config_file', 'hba_file', 'ident_file']) n) q(f) WHERE f IS NOT NULL ORDER BY 2;
SDEOF
sed -n 's/^[^#]/pg_hba.conf|&/p' "$PGDATA/pg_hba.conf"
md5sum "$PGDATA"/*.conf | sed 's/^/configuration file|/'
if [ -d "$PGDATA/conf.d" ]; then find "$PGDATA/conf.d" -type f -exec md5sum {} + | sed 's/^/configuration file|/'; fi
ls -A "$PGDATA" | sed 's/^/file in the data directory|/'`
	mysqlState = `exec mysql -uroot -N <<'SDEOF'
SELECT 'user', user, host, plugin, SHA2(authentication_string, 256), account_locked, Super_priv, Grant_priv FROM mysql.user ORDER BY 2, 3;
SELECT 'global grant', grantee, privilege_type, is_grantable FROM information_schema.user_privileges ORDER BY 2, 3;
SELECT 'schema grant', grantee, table_schema, privilege_type FROM information_schema.schema_privileges ORDER BY 2, 3, 4;
SELECT 'role', from_user, from_host, to_user, to_host FROM mysql.role_edges ORDER BY 2, 3, 4, 5;
SELECT 'database', schema_name FROM information_schema.schemata ORDER BY 2;
SELECT 'server setting', variable_name, variable_value FROM performance_schema.persisted_variables ORDER BY 2;
SDEOF`
	mysqlCompare = `set -e -o pipefail
mysql -uroot -N -r "$MYSQL_DATABASE" <<'SDEOF' | mysql -uroot -N "$MYSQL_DATABASE"
SELECT CONCAT('SELECT ', QUOTE(table_name), ', COUNT(*) FROM ` + "`" + `', REPLACE(table_name, '` + "`" + `', '` + "``" + `'), '` + "`" + `;')
 FROM information_schema.tables WHERE table_schema = DATABASE() AND table_type = 'BASE TABLE' ORDER BY BINARY table_name;
SDEOF
mysql -uroot -N "$MYSQL_DATABASE" <<'SDEOF'
SELECT '#views', COUNT(*) FROM information_schema.views WHERE table_schema = DATABASE()
 UNION ALL SELECT '#routines', COUNT(*) FROM information_schema.routines WHERE routine_schema = DATABASE()
 UNION ALL SELECT '#triggers', COUNT(*) FROM information_schema.triggers WHERE trigger_schema = DATABASE()
 UNION ALL SELECT '#events', COUNT(*) FROM information_schema.events WHERE event_schema = DATABASE();
SDEOF`
)

// tally hashes a comparison's lines and counts the tables and their rows. A line is a name and
// a number; one that starts with # is hashed only.
type tally struct {
	sum         hash.Hash
	line        []byte
	items, rows int64
}

func (t *tally) Write(p []byte) (int, error) {
	t.sum.Write(p)
	for _, b := range p {
		if b != '\n' {
			if len(t.line) < 1<<12 {
				t.line = append(t.line, b)
			}
			continue
		}
		if i := bytes.LastIndexAny(t.line, "|\t"); i >= 0 && t.line[0] != '#' {
			if n, err := strconv.ParseInt(string(t.line[i+1:]), 10, 64); err == nil {
				t.items, t.rows = t.items+1, t.rows+n
			}
		}
		t.line = t.line[:0]
	}
	return len(p), nil
}

// serverState reads the users, settings and access rules of a helper's server.
func (h *handlers) serverState(ctx context.Context, id, engine string, env []string) ([]string, error) {
	argv := []string{"sh", "-c", postgresState}
	if engine == "mysql" {
		argv = []string{"bash", "-c", mysqlState}
	}
	out, _, code, err := h.run(ctx, id, argv, env)
	if err != nil {
		return nil, err
	}
	if code != 0 || out == "" || len(out) >= maxOutput {
		return nil, opErr(agent.CodeDocker, "the new server's users and settings could not be read (exit %d)", code)
	}
	return strings.Split(out, "\n"), nil
}

// changed says what differs between two states, "" when nothing does: the kind and the name of
// the first line that is new, or gone. The names are the database's: cleaned.
func changed(before, after []string) string {
	for _, c := range []struct {
		what       string
		have, want []string
	}{{"added or changed", after, before}, {"removed", before, after}} {
		for _, line := range c.have {
			if !slices.Contains(c.want, line) {
				f := strings.FieldsFunc(line, func(r rune) bool { return r == '|' || r == '\t' })
				return c.what + ": " + agent.CleanText(strings.Join(f[:min(2, len(f))], " "), 80)
			}
		}
	}
	return ""
}

// compare reads what must be equal on both sides of a Postgres or MySQL upgrade.
func (h *handlers) compare(ctx context.Context, id, engine string, env []string) (agentops.Comparison, error) {
	argv := []string{"sh", "-c", postgresCompare}
	if engine == "mysql" {
		argv = []string{"bash", "-c", mysqlCompare}
	}
	exec, err := h.Docker.ExecCreate(ctx, id, argv, env)
	if err != nil {
		return agentops.Comparison{}, dockerErr(ctx, err)
	}
	t := &tally{sum: sha256.New()}
	code, err := h.Docker.ExecStart(ctx, exec, t, io.Discard)
	if err != nil {
		return agentops.Comparison{}, dockerErr(ctx, err)
	}
	if code != 0 {
		return agentops.Comparison{}, opErr(agent.CodeDocker, "the database's tables could not be counted (exit %d)", code)
	}
	return agentops.Comparison{SHA256: hex.EncodeToString(t.sum.Sum(nil)), Items: t.items, Rows: t.rows}, nil
}

func (h *handlers) convertDump(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a agentops.ConvertDumpArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	dump := a.Dump.Get()
	id, err := h.helper(ctx, a.Service, a.Deploy)
	if err != nil {
		return nil, err
	}
	if dump.Engine == "postgres" {
		if err := h.otherOwners(ctx, id, dump.Env); err != nil {
			return nil, err
		}
	}
	var res agentops.ConvertDumpResult
	if dump.Engine != "redis" {
		if res.Compare, err = h.compare(ctx, id, dump.Engine, dump.Env); err != nil {
			return nil, err
		}
	}
	res.Backup, err = h.Helpers.Dumps.Run(ctx, agentops.BackupArgs{Container: id, Service: a.Service, Target: a.Target,
		Key: a.Key, DataKey: a.DataKey.Get(), Wrapped: a.Wrapped, Dump: dump, Estimate: a.Estimate})
	if err != nil {
		return nil, err
	}
	if dump.Engine == "redis" { // the file itself is what is compared; keys expire
		res.Compare = agentops.Comparison{SHA256: res.Backup.RawSHA256}
	}
	return res, nil
}

func (h *handlers) convertLoad(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a agentops.ConvertLoadArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	dump := a.Dump.Get()
	id, err := h.helper(ctx, a.Service, a.Deploy)
	if err != nil {
		return nil, err
	}
	// The dump is loaded with all rights: code in it must not have made users or opened the
	// server.
	var before []string
	if dump.Engine != "redis" {
		if before, err = h.serverState(ctx, id, dump.Engine, dump.Env); err != nil {
			return nil, err
		}
	}
	err = h.Helpers.Dumps.Load(ctx, agentops.BackupArgs{Container: id, Service: a.Service, Target: a.Target, Key: a.Key,
		DataKey: a.DataKey.Get(), DumpBytes: a.DumpBytes, DumpSHA256: a.DumpSHA256, RawBytes: a.RawBytes, Dump: dump})
	if err != nil {
		if info, ierr := h.Docker.ContainerInspect(ctx, id); ctx.Err() == nil && ierr == nil && info.State.OOMKilled {
			err = opErr(agent.CodeOutOfMemory, "the new database ran out of memory under the service's memory limit: raise the limit and upgrade again")
		}
		// A restore command goes on inside the container without its input. The new volume is
		// thrown away, so its server is not waited for: one on a full disk does not stop by
		// itself, and the old version starts only after it.
		h.dropAfter(ctx, id, discardStopS)
		return nil, err
	}
	var res agentops.ConvertLoadResult
	if dump.Engine != "redis" {
		after, err := h.serverState(ctx, id, dump.Engine, dump.Env)
		if err != nil {
			return nil, err
		}
		if what := changed(before, after); what != "" {
			return nil, opErr(agent.CodePolicy, "loading the data changed the new server's users or settings, which no database dump should (%s): code in the database did that", what)
		}
		res.Compare, err = h.compare(ctx, id, dump.Engine, dump.Env)
		return res, err
	}
	// Redis reads the file while it starts, and stops when it cannot.
	if err := h.waitHelper(ctx, id, dump.Engine); err != nil {
		return nil, err
	}
	out, _, code, err := h.run(ctx, id, []string{"sha256sum", "/data/dump.rdb"}, nil)
	if err != nil {
		return nil, err
	}
	sum, _, _ := strings.Cut(out, " ")
	if code != 0 || len(sum) != 2*sha256.Size {
		return nil, opErr(agent.CodeDocker, "the loaded file could not be read")
	}
	res.Compare = agentops.Comparison{SHA256: sum}
	return res, nil
}

// finish stops a helper, waits for it to write its data out and removes it. unclean: it was
// killed or ended with an error.
func (h *handlers) finish(ctx context.Context, id string, graceS int) (removed, unclean bool, err error) {
	d := h.Helpers.Docker
	if err := d.Stop(ctx, id, graceS); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
		return false, false, dockerErr(ctx, err)
	}
	info, err := h.Docker.ContainerInspect(ctx, id)
	if errors.Is(err, dockerapi.ErrNotFound) {
		return false, false, nil
	}
	if err != nil {
		return false, false, dockerErr(ctx, err)
	}
	if err := d.ContainerRemove(ctx, id); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
		if !errors.Is(err, dockerapi.ErrConflict) {
			return false, false, dockerErr(ctx, err)
		}
		// Another removal is under way: that of a step that was cancelled.
		if err := h.removed(ctx, id); err != nil {
			return false, false, err
		}
	}
	return true, info.State.ExitCode != 0, nil
}

// removed waits until the container is gone.
func (h *handlers) removed(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for {
		_, err := h.Docker.ContainerInspect(ctx, id)
		if errors.Is(err, dockerapi.ErrNotFound) {
			return nil
		}
		if err != nil {
			return dockerErr(ctx, err)
		}
		select {
		case <-ctx.Done():
			return opErr(agent.CodeDocker, "a database helper is still being removed")
		case <-time.After(removedPoll):
		}
	}
}

const removedPoll = 500 * time.Millisecond

func (h *handlers) convertEnd(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a agentops.ConvertEndArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	all, err := h.helpers(ctx, a.Service)
	if err != nil {
		return nil, err
	}
	res, unclean := agentops.ConvertEndResult{}, false
	for _, c := range all {
		if a.Deploy != 0 && c.Labels[agentops.LabelConvert] != strconv.FormatInt(a.Deploy, 10) {
			continue
		}
		grace := helperStopS
		if a.Deploy == 0 && c.Labels[policy.LabelConvertNew] == "1" {
			grace = discardStopS
		}
		removed, dirty, err := h.finish(ctx, c.ID, grace)
		if err != nil {
			return nil, err
		}
		if removed {
			res.Removed++
		}
		unclean = unclean || dirty
	}
	// A reply means none is left. The end of one deploy's helper also says it stopped cleanly.
	if a.Deploy != 0 && unclean {
		return nil, opErr(agent.CodeDocker, "the database helper did not stop cleanly")
	}
	return res, nil
}
