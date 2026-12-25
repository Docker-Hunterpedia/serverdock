package localops

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// Postgres, MySQL and MongoDB read their password variables only when the folder is empty, so
// an old volume brings its old password back. Before such a volume goes on the network, a
// helper sets it to today's variable and tries it over TCP (plan 0042 D). The values travel in
// the exec environment or the helper's own, never in an argument.

// The commands of the password helpers. They are constants and hold no value.
var (
	// Postgres trusts the socket only, through a file of rules of its own that is written in
	// the container, never in the volume.
	postgresPasswordServer = []string{"sh", "-c", `printf 'local all all trust\nhost all all all scram-sha-256\n' > /tmp/sd_hba.conf && chmod 644 /tmp/sd_hba.conf &&
exec docker-entrypoint.sh postgres -c hba_file=/tmp/sd_hba.conf -c listen_addresses=127.0.0.1 ` +
		// Whatever the volume says: the password must reach no log in it.
		`-c shared_preload_libraries= -c logging_collector=off -c log_statement=none -c log_min_duration_statement=-1 -c log_min_duration_sample=-1 -c log_transaction_sample_rate=0 -c log_duration=off`}
	// MySQL runs the file at its start, with every right. It names every host of both users.
	mysqlPasswordServer = []string{"bash", "-c", `set -e
q() { local v=${1//\\/\\\\}; printf '%s' "${v//\'/\\\'}"; }
umask 077
{
printf "SET SESSION sql_mode='';\nSET SESSION group_concat_max_len=1048576;\n"
printf "DROP USER IF EXISTS 'serverdock_reader'@'localhost';\n"
printf "SET @n='%s';\nSET @a='%s';\nSET @r='%s';\n" "$(q "$MYSQL_USER")" "$(q "$MYSQL_PASSWORD")" "$(q "$MYSQL_ROOT_PASSWORD")"
printf "%s\n" "SELECT GROUP_CONCAT(CONCAT(QUOTE(user), '@', QUOTE(host), ' IDENTIFIED BY ', QUOTE(IF(user = 'root', @r, @a))) SEPARATOR ', ') INTO @u FROM mysql.user WHERE user IN ('root', @n);"
printf "SET @s=CONCAT('ALTER USER ', @u);\nPREPARE s FROM @s;\nEXECUTE s;\n"
} > /tmp/sd-init.sql
chown mysql:mysql /tmp/sd-init.sql
exec docker-entrypoint.sh mysqld --persisted-globals-load=OFF --general-log=OFF --slow-query-log=OFF --event-scheduler=OFF --init-file=/tmp/sd-init.sql`}
	// MongoDB without --auth, on its own port: the image's temporary server uses the other.
	mongoPasswordServer = []string{"mongod", "--port", "27018", "--bind_ip", "127.0.0.1", "--wiredTigerCacheSizeGB", "0.25"}
)

const (
	postgresSet = postgresNoLimit + `exec psql -XAtq -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d postgres <<'SDEOF'
\getenv u POSTGRES_USER
\getenv p POSTGRES_PASSWORD
SET log_statement = 'none';
SET log_min_duration_statement = -1;
SET log_min_duration_sample = -1;
SET log_transaction_sample_rate = 0;
SET log_duration = off;
SET log_min_error_statement = 'panic';
SET password_encryption = 'scram-sha-256';
ALTER ROLE :"u" PASSWORD :'p';
SDEOF`
	// Each try must succeed with the password and fail without it.
	postgresTry = postgresNoLimit + `t() { PGPASSWORD="$1" psql -XAtq -h 127.0.0.1 -U "$POSTGRES_USER" -d postgres -c 'SELECT 1' 2>/dev/null; }
[ "$(t "$POSTGRES_PASSWORD")" = 1 ] && ! t "x$POSTGRES_PASSWORD"`
	mysqlTry = `t() { MYSQL_PWD="$2" mysql -h127.0.0.1 --protocol=tcp -u"$1" -N -e 'SELECT 1' 2>/dev/null; }
[ "$(t "$MYSQL_USER" "$MYSQL_PASSWORD")" = 1 ] && [ "$(t root "$MYSQL_ROOT_PASSWORD")" = 1 ] &&
! t "$MYSQL_USER" "x$MYSQL_PASSWORD" && ! t root "x$MYSQL_ROOT_PASSWORD"`
	mongoSet = `connect("mongodb://127.0.0.1:27018/admin").changeUserPassword(process.env.MONGO_INITDB_ROOT_USERNAME, process.env.MONGO_INITDB_ROOT_PASSWORD)`
	mongoTry = `const u = process.env.MONGO_INITDB_ROOT_USERNAME, p = process.env.MONGO_INITDB_ROOT_PASSWORD
const ok = (w) => { try { return connect("mongodb://127.0.0.1:27018/admin").auth(u, w).ok === 1 } catch (e) { return false } }
if (!ok(p) || ok("x" + p)) quit(1)`
)

func (h *handlers) setPassword(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a agentops.DBSetPasswordArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	env := a.Env.Get()
	spec := helperSpec{deploy: a.Deploy, service: a.Service, volume: a.Volume, image: a.Image, version: a.Version,
		engine: a.Engine, memoryMB: a.MemoryMB, env: env}
	// set is nil where the server's start does it.
	var set, try []string
	switch a.Engine {
	case "postgres":
		spec.cmd, set, try = postgresPasswordServer, []string{"sh", "-c", postgresSet}, []string{"sh", "-c", postgresTry}
	case "mysql":
		spec.cmd, try = mysqlPasswordServer, []string{"bash", "-c", mysqlTry}
	case "mongodb":
		// With the variables in its environment the image would start it with --auth.
		spec.cmd, spec.env = mongoPasswordServer, nil
		set, try = []string{"mongosh", "--quiet", "--nodb", "--eval", mongoSet}, []string{"mongosh", "--quiet", "--nodb", "--eval", mongoTry}
	default:
		return nil, opErr(agent.CodeInvalid, "this engine takes its password at every start")
	}
	for _, name := range passwordVars[a.Engine] {
		if !hasVar(env, name) {
			return nil, opErr(agent.CodeInvalid, "the variable %s is missing", name)
		}
	}
	id, err := h.startHelper(ctx, spec)
	if err != nil {
		return nil, err
	}
	var res agentops.DBSetPasswordResult
	err = func() error {
		// Plan 0047: the explorer's account does not come back with an old volume.
		if a.Engine == "postgres" {
			out, _, code, err := h.run(ctx, id, []string{"sh", "-c", postgresNoLimit + pgRemoveReader}, env)
			if err != nil {
				return err
			}
			if code != 0 || strings.HasSuffix(strings.TrimSpace(out), "part") {
				return opErr(agent.CodeDocker, "the data explorer's account could not be shut: the volume keeps the password it had")
			}
			res.ReaderKept = strings.HasSuffix(strings.TrimSpace(out), "kept")
		}
		if set != nil {
			if _, _, code, err := h.run(ctx, id, set, env); err != nil {
				return err
			} else if code != 0 {
				return opErr(agent.CodeDocker, "the password was not set (exit %d): the volume keeps the one it had", code)
			}
		}
		if _, _, code, err := h.run(ctx, id, try, env); err != nil {
			return err
		} else if code != 0 {
			return opErr(agent.CodeDocker, "the volume does not take the stored password, or takes a wrong one; it was not put in use")
		}
		return nil
	}()
	if err != nil {
		h.drop(ctx, id)
		return nil, err
	}
	if _, unclean, err := h.finish(ctx, id, helperStopS); err != nil {
		return nil, err
	} else if unclean {
		return nil, opErr(agent.CodeDocker, "the database helper did not stop cleanly")
	}
	return res, nil
}

var passwordVars = map[string][]string{
	"postgres": {"POSTGRES_USER", "POSTGRES_PASSWORD"},
	"mysql":    {"MYSQL_USER", "MYSQL_PASSWORD", "MYSQL_ROOT_PASSWORD"},
	"mongodb":  {"MONGO_INITDB_ROOT_USERNAME", "MONGO_INITDB_ROOT_PASSWORD"},
}

func hasVar(env []string, name string) bool {
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, name+"="); ok && v != "" {
			return true
		}
	}
	return false
}
