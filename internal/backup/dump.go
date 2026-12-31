package backup

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Taking one backup of a database: what the run needs, the dump command and the upload.

// errSkippedStopped is the end of a dump that was not made because the database is stopped:
// recorded on its row, and no failure to tell anyone about.
var errSkippedStopped = errors.New("skipped: the database is stopped")

func (r *Runner) runBackup(ctx context.Context, job int64, kind string) (runOut, error) {
	p, err := r.payload(ctx, job)
	if err != nil {
		return runOut{}, err
	}
	if kind == "manual" && p.Token {
		kind = "token"
	}
	unlock, err := r.lock(ctx, p.Service)
	if err != nil {
		return runOut{}, err
	}
	defer unlock()
	id, err := r.backup(ctx, p.Service, kind, job)
	if err != nil {
		return runOut{Backup: id, State: "failed"}, err
	}
	r.checkMissing(ctx, p.Service, id) // before retention, so it keeps N copies that really exist
	r.prune(ctx, p.Service)
	// Last: a disk that is slow to answer it must not cost the backup.
	r.sweepPartials(ctx, p.Service)
	if kind == "scheduled" {
		r.queueDueTest(ctx, p.Service, id)
	}
	return runOut{Backup: id, State: "verified"}, nil
}

// PreUpdate takes and verifies a backup of one database before an automatic app update
// (plan 0021 D6). It is the same backup as a manual one, with kind pre_update, under the
// service's lock, and WITHOUT the retention pass that runBackup makes (so an update never
// deletes an older backup). It reports no backup_failed alert: the caller says what
// happened. The returned id is the backup's row, also on failure.
func (r *Runner) PreUpdate(ctx context.Context, service int64) (int64, error) {
	unlock, err := r.lock(ctx, service)
	if err != nil {
		return 0, err
	}
	defer unlock()
	return r.backup(ctx, service, "pre_update", 0)
}

// prepared is what a run needs about the database right now.
type prepared struct {
	info      databases.Info
	target    target
	container string
	env       map[string]string
	rd        *redact.Redactor
}

func (r *Runner) prepare(ctx context.Context, service, backup int64) (prepared, error) {
	p, live, err := r.prepareTarget(ctx, service, backup)
	if err != nil {
		return p, err
	}
	p.container, err = r.liveContainer(ctx, service, live.Deploy)
	return p, err
}

// liveContainer is the running container of a database's live deploy.
func (r *Runner) liveContainer(ctx context.Context, service, deployID int64) (string, error) {
	d := r.d
	if d.Ops == nil {
		return "", errors.New("the local agent is not available")
	}
	list, err := d.Ops.ContainerList(ctx)
	if err != nil {
		return "", errors.New("Docker could not list the containers")
	}
	svc, dep := strconv.FormatInt(service, 10), strconv.FormatInt(deployID, 10)
	for _, c := range list.Containers {
		if c.Unowned || c.Labels.Service != svc || c.Labels.Deploy != dep {
			continue
		}
		st, err := d.Ops.ContainerInspect(ctx, c.ID)
		if err == nil && st.Owned && st.Running && st.ID == c.ID {
			return c.ID, nil
		}
	}
	return "", errors.New("the database's live container is not running")
}

// prepareTarget is prepare without the live container: the database, the target and the
// variables.
func (r *Runner) prepareTarget(ctx context.Context, service, backup int64) (prepared, deploy.LiveVersion, error) {
	d := r.d
	var p prepared
	var live deploy.LiveVersion
	info, err := databases.Lookup(ctx, d.DB.R, service)
	if err != nil {
		return p, live, errors.New("the database no longer exists")
	}
	p.info = info
	// The target is the one the row already names: from then on it cannot be moved.
	// (backup 0: a restore, which writes no copy and only needs to know there is one.)
	var t target
	var tid sql.NullInt64
	if backup > 0 {
		if err := d.DB.R.QueryRowContext(ctx, `SELECT target_id FROM backups WHERE id = ?`, backup).Scan(&tid); err != nil {
			return p, live, err
		}
	}
	switch {
	case tid.Valid:
		t, err = d.targetByID(ctx, tid.Int64)
	case backup == 0:
		t, err = d.targetFor(ctx, service)
	default:
		if _, err = d.targetFor(ctx, service); err == nil {
			err = errors.New("the backup target changed while the backup started: run it again")
		}
	}
	if err != nil {
		return p, live, err
	}
	if err := d.ensurePlaced(ctx, &t); err != nil {
		return p, live, errors.New(d.clean(err, t.secret()))
	}
	if err := d.checkRoom(ctx, t, service); err != nil {
		return p, live, err
	}
	p.target = t
	live, err = deploy.Live(ctx, d.DB, d.Box, service)
	if errors.Is(err, deploy.ErrNotLive) {
		return p, live, errors.New("the database has no live version: deploy it first")
	}
	if err != nil {
		return p, live, errors.New("the database's variables cannot be read")
	}
	p.env = live.Env
	secrets := []string{t.secret()}
	for _, v := range live.Env {
		if len(v) >= 8 {
			secrets = append(secrets, v)
		}
	}
	p.rd = redact.New(secrets...)
	return p, live, nil
}

// The scripts of MongoDB and ClickHouse (plan 0042). They are constants: what differs comes
// from the arguments and the exec environment, and no password is ever in an argument list.
const (
	// mongoConfig runs a MongoDB tool ($0 and its arguments) with the password in a config
	// file that only exists as a pipe, quoted as JSON and written by a bash builtin.
	mongoConfig = `p=${MONGO_INITDB_ROOT_PASSWORD//\\/\\\\}; p=${p//\"/\\\"}
exec "$0" --config <(printf 'password: "%s"\n' "$p") "$@"`
	// mongoDrop drops the database before a restore. It must not read the archive on stdin.
	mongoDrop = `mongosh --quiet --nodb --eval 'const c = connect("mongodb://127.0.0.1:27017/admin"); c.auth(process.env.SD_USER, process.env.MONGO_INITDB_ROOT_PASSWORD); c.getSiblingDB(process.env.SD_DB).dropDatabase()' </dev/null >/dev/null || exit 1`
	// clickhouseDump backs the database up into a file, streams it and deletes it. The file
	// takes about the size of the data, which is checked first.
	clickhouseDump = `set -e
f=/var/lib/clickhouse/backups/sd-backup.tar
# ClickHouse's lock file too: a server killed during a BACKUP leaves it, and refuses the
# name from then on.
rm -f "$f" "$f.lock"
trap 'rm -f "$f" "$f.lock"' EXIT
need=$(du -sk /var/lib/clickhouse/store 2>/dev/null | cut -f1)
free=$(df -Pk /var/lib/clickhouse | awk 'NR==2 {print $4}')
if [ "${need:-0}" -gt "${free:-0}" ]; then
	echo "not enough free disk space: the backup needs about $((need / 1024)) MB and $((free / 1024)) MB are free" >&2
	exit 1
fi
# Before a restore only: one that was cut after the drop left no database to back up.
[ -z "${SD_CREATE:-}" ] || clickhouse-client -q "CREATE DATABASE IF NOT EXISTS $SD_DB"
clickhouse-client -q "BACKUP DATABASE $SD_DB TO File('sd-backup.tar')" >/dev/null
cat "$f"`
	clickhouseRestore = `set -e
clickhouse-client -q "DROP DATABASE IF EXISTS $SD_DB SYNC"
clickhouse-client -q "RESTORE DATABASE $SD_DB FROM File('sd-restore.tar')" >/dev/null`
)

// The raw size of the two, so that it is known before the first copy.
const (
	mongoSize      = `const c = connect("mongodb://127.0.0.1:27017/admin"); c.auth(process.env.SD_USER, process.env.MONGO_INITDB_ROOT_PASSWORD); print(Number(c.getSiblingDB(process.env.SD_DB).stats().dataSize))`
	clickhouseSize = `clickhouse-client -q "SELECT sum(bytes_on_disk) FROM system.parts WHERE active AND database = '$SD_DB'"`
)

// lockWait is how long a dump waits for one locked table before it gives up (plan 0067). A
// variable for tests.
var lockWait = 30 * time.Minute

// What asks a database which tables are locked, after a dump gave up: one JSON array of
// schema, name and how many tables there are, or nothing. A table counts when it is held or
// waited for: a dump queues behind a waiting ALTER TABLE too. Constants: nothing from the app
// is in them.
const (
	postgresLocks = `SELECT pg_catalog.json_build_array(s, t, n) FROM (SELECT s, t, pg_catalog.count(*) OVER () AS n FROM (
SELECT DISTINCT ns.nspname AS s, c.relname AS t FROM pg_catalog.pg_locks l JOIN pg_catalog.pg_class c ON c.oid = l.relation JOIN pg_catalog.pg_namespace ns ON ns.oid = c.relnamespace
WHERE l.locktype = 'relation' AND l.mode = 'AccessExclusiveLock' AND l.database = (SELECT oid FROM pg_catalog.pg_database WHERE datname = pg_catalog.current_database())
AND c.relkind IN ('r', 'p') AND ns.nspname <> 'information_schema' AND ns.nspname !~ '^pg_') x) y ORDER BY s, t LIMIT 1`
	mysqlLocks = `SELECT JSON_ARRAY(s, t, n) FROM (SELECT s, t, COUNT(*) OVER () AS n FROM (
SELECT DISTINCT object_schema AS s, object_name AS t FROM performance_schema.metadata_locks
WHERE object_type = 'TABLE' AND lock_type IN ('EXCLUSIVE', 'SHARED_NO_READ_WRITE') AND object_schema = DATABASE() AND object_name NOT LIKE '#sql%') x) y ORDER BY s, t LIMIT 1`
)

// dumpSpec is the argv and environment of a dump (restore false) or a restore.
func dumpSpec(p prepared, restore bool) (agentops.DumpSpec, error) {
	t, _ := databases.TemplateFor(p.info.Engine)
	s := agentops.DumpSpec{Engine: p.info.Engine}
	switch p.info.Engine {
	case databases.Postgres:
		if pw := p.env[t.PassVar]; pw != "" {
			s.Env = []string{"PGPASSWORD=" + pw}
		}
		// A time limit a person set for the role would cut even the SET with which pg_dump and
		// pg_restore begin, and the size query.
		options := "PGOPTIONS=-c statement_timeout=0"
		if !restore {
			// The questions about the database are asked as a superuser, so every name in
			// them is looked up among Postgres' own only.
			options += " -c search_path=pg_catalog"
		}
		s.Env = append(s.Env, options)
		if restore {
			// The dump arrives on stdin; one transaction, stopped at the first error, so
			// a failed or cut-short restore commits nothing.
			s.Cmd = []string{"pg_restore", "--clean", "--if-exists", "--no-owner", "--single-transaction", "--exit-on-error", "-U", p.info.User, "-d", p.info.DBName}
		} else {
			s.Cmd = []string{"pg_dump", "-Fc", "--lock-wait-timeout=" + strconv.FormatInt(lockWait.Milliseconds(), 10), "-U", p.info.User, "-d", p.info.DBName}
			s.LockWaitS = int(lockWait.Seconds())
			s.LockCmd = []string{"psql", "-XAt", "-U", p.info.User, "-d", p.info.DBName, "-c", postgresLocks}
			s.SizeCmd = []string{"psql", "-XAt", "-U", p.info.User, "-d", p.info.DBName, "-c", "SELECT pg_catalog.pg_database_size(pg_catalog.current_database())"}
		}
	case databases.MySQL:
		root := p.env[t.RootVar]
		if root == "" {
			return s, errors.New("the database's root password variable is missing")
		}
		s.Env = []string{"MYSQL_PWD=" + root}
		if restore {
			// The dump arrives on stdin (mysqldump output is not one transaction: a
			// failure leaves it part-restored, and the service is flagged).
			s.Cmd = []string{"mysql", "-uroot", p.info.DBName}
		} else {
			s.SizeCmd = []string{"mysql", "-uroot", "-N", "-B", "-e", "SELECT SUM(data_length + index_length) FROM information_schema.tables WHERE table_schema = DATABASE()", p.info.DBName}
			s.LockWaitS = int(lockWait.Seconds())
			// --raw: without it mysql escapes backslashes and damages the JSON.
			s.LockCmd = []string{"mysql", "-uroot", "-N", "-B", "--raw", "-e", mysqlLocks, p.info.DBName}
			// --loose-: an image without the option keeps making backups.
			// Without the server's transaction ids (MySQL 9 has them on): a dump that sets
			// them cannot be loaded back into the server it came from.
			s.Cmd = []string{"mysqldump", "--loose-set-gtid-purged=OFF", "--loose-init-command=SET SESSION lock_wait_timeout=" + strconv.Itoa(s.LockWaitS), "--single-transaction", "--routines", "--triggers", "--events", "--no-tablespaces", "-uroot", "--databases", p.info.DBName}
		}
	case databases.Redis:
		if pw := p.env[t.PassVar]; pw != "" {
			s.Env = []string{"REDISCLI_AUTH=" + pw}
		}
		if !restore {
			s.Cmd = []string{"redis-cli", "--no-auth-warning", "--rdb", "-"}
			s.SizeCmd = []string{"redis-cli", "--no-auth-warning", "INFO", "memory"}
		}
	case databases.MongoDB:
		pw := p.env[t.PassVar]
		if pw == "" {
			return s, errors.New("the database's password variable is missing")
		}
		s.Env = []string{"MONGO_INITDB_ROOT_PASSWORD=" + pw, "SD_USER=" + p.info.User, "SD_DB=" + p.info.DBName}
		if restore {
			// The database is dropped first: a restore over it would keep what was made
			// since the backup. The archive arrives on stdin.
			s.Cmd = []string{"bash", "-c", mongoDrop + "\n" + mongoConfig, "mongorestore", "--username", p.info.User, "--authenticationDatabase", "admin",
				"--archive", "--nsInclude", p.info.DBName + ".*"}
		} else {
			s.Cmd = []string{"bash", "-c", mongoConfig, "mongodump", "--username", p.info.User, "--authenticationDatabase", "admin",
				"--archive", "--db", p.info.DBName}
			s.SizeCmd = []string{"mongosh", "--quiet", "--nodb", "--eval", mongoSize}
		}
	case databases.ClickHouse:
		pw := p.env[t.PassVar]
		if pw == "" {
			return s, errors.New("the database's password variable is missing")
		}
		s.Env = []string{"CLICKHOUSE_USER=" + p.info.User, "CLICKHOUSE_PASSWORD=" + pw, "SD_DB=" + p.info.DBName}
		if restore {
			// The agent puts the file in place first, and only a whole one gets here.
			s.Cmd = []string{"bash", "-c", clickhouseRestore}
		} else {
			s.Cmd = []string{"bash", "-c", clickhouseDump}
			s.SizeCmd = []string{"bash", "-c", clickhouseSize}
		}
	default:
		return s, errors.New("unknown engine")
	}
	return s, nil
}

func objectKey(p prepared, kind string, now time.Time) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	ref := strings.ReplaceAll(p.info.Ref, "/", "-")
	return fmt.Sprintf("%sserverdock/%s/%s-%s-%s.sdbk", p.target.Prefix, ref, now.UTC().Format("20060102T150405Z"), kind, hex.EncodeToString(b[:]))
}

// backup takes one verified backup and records it. A failure leaves the row failed
// with a cleaned, redacted reason, and deletes a partial object.
func (r *Runner) backup(ctx context.Context, service int64, kind string, job int64) (int64, error) {
	d := r.d
	now := d.Now()
	ref, engine := "unknown/unknown", "postgres"
	if i, err := databases.Lookup(ctx, d.DB.R, service); err == nil {
		ref, engine = i.Ref, i.Engine
	}
	// The key without the target's prefix, which is added once the target is known.
	key := objectKey(prepared{info: databases.Info{Ref: ref}}, kind, now)
	// Rows of failed and retention-deleted backups have no object; they are kept 90 days
	// as history (a schedule that keeps failing must not grow the table without end).
	// A row a restore points at is kept.
	// A copy marked missing is dated by when it was found missing, so it stays visible 90 days.
	_, _ = d.DB.W.ExecContext(ctx, `DELETE FROM backups WHERE service_id = ? AND state IN ('failed', 'deleted') AND COALESCE(missing_at, started_at) < ?
		AND id NOT IN (SELECT backup_id FROM restores) AND id NOT IN (SELECT pre_backup_id FROM restores WHERE pre_backup_id IS NOT NULL)`,
		service, now.Add(-90*24*time.Hour).UTC().Format(timeLayout))
	var jobID any // a backup taken inside another system job (PreUpdate) has no job row of its own
	if job > 0 {
		jobID = job
	}
	version, err := d.engineVersion(ctx, service)
	if err != nil {
		return 0, err
	}
	id, err := d.insertBackup(ctx, service, ref, engine, kind, key, version, jobID, now)
	if err != nil {
		return 0, err
	}
	fail := d.failBackup(ctx, id)
	// Plan 0052: a stopped database is not dumped. It is recorded as skipped, never as a
	// success. There is no alert about old backups: the question before a Stop says so.
	if jobs.RefuseStopped(ctx, d.DB.R, service) != nil {
		id, _ = fail(errSkippedStopped.Error())
		return id, errSkippedStopped
	}
	p, perr := r.prepare(ctx, service, id)
	if perr != nil {
		return fail(perr.Error())
	}
	if p.target.Prefix != "" {
		key = p.target.Prefix + key
		if _, err := d.DB.W.ExecContext(ctx, `UPDATE backups SET object_key = ? WHERE id = ?`, key, id); err != nil {
			return fail("the backup could not be recorded")
		}
	}
	spec, err := dumpSpec(p, false)
	if err != nil {
		return fail(err.Error())
	}
	if kind == "pre_restore" && p.info.Engine == databases.ClickHouse {
		spec.Env = append(spec.Env, "SD_CREATE=1")
	}
	dataKey, wrapped, err := d.newDataKey(key)
	if err != nil {
		return fail(err.Error())
	}
	args := agentops.BackupArgs{Container: p.container, Service: service, Target: p.target.Args, Key: key, Estimate: d.lastSize(ctx, service),
		DataKey: dataKey, Wrapped: wrapped, Dump: spec}
	out, err := d.Ops.BackupRun(ctx, args)
	if agentops.IsCode(err, agent.CodeLocked) {
		// The alert knows this case by these first words, which no database's text can take.
		return fail("the backup failed: " + store.LockWaitNote + " " + r.clean(p, err))
	}
	if err != nil {
		return fail("the backup failed: " + r.clean(p, err))
	}
	args.DumpBytes, args.DumpSHA256, args.RawBytes = out.DumpBytes, out.DumpSHA256, out.RawBytes
	args.Wrapped, args.Dump = "", agentops.DumpSpec{Engine: spec.Engine}
	if _, err := d.Ops.BackupVerify(ctx, args); err != nil {
		r.deleteObject(context.WithoutCancel(ctx), p.target, key)
		return fail("the backup was uploaded but did not verify, so it was deleted: " + r.clean(p, err))
	}
	return id, d.verifiedBackup(ctx, id, out)
}

// insertBackup records a copy that is about to be made. The row comes first and names its
// target in the same statement, so that a target that is removed or moved now sees this copy.
func (d *Deps) insertBackup(ctx context.Context, service int64, ref, engine, kind, key, version string, job any, now time.Time) (int64, error) {
	res, err := d.DB.W.ExecContext(ctx, `INSERT INTO backups(service_id, service_ref, engine, kind, state, object_key, job_id, started_at, target_id, engine_version) VALUES (?, ?, ?, ?, 'running', ?, ?, ?,
		COALESCE((SELECT target_id FROM databases WHERE service_id = ?), (SELECT id FROM backup_targets WHERE is_default = 1)), NULLIF(?, ''))`,
		service, ref, engine, kind, key, job, now.UTC().Format(timeLayout), service, version)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// failBackup marks the row failed and returns it with the reason as the error.
func (d *Deps) failBackup(ctx context.Context, id int64) func(string) (int64, error) {
	return func(msg string) (int64, error) {
		_, _ = d.DB.W.ExecContext(context.WithoutCancel(ctx), `UPDATE backups SET state = 'failed', error = ?, finished_at = ? WHERE id = ?`, agent.CleanText(msg, 500), d.Now().UTC().Format(timeLayout), id)
		return id, errors.New(msg)
	}
}

// newDataKey is a fresh data key and the same key sealed by the master key, both base64.
func (d *Deps) newDataKey(key string) (dataKey, wrapped string, err error) {
	var k [32]byte
	if _, err := rand.Read(k[:]); err != nil {
		return "", "", errors.New("no randomness for the data key")
	}
	if d.Box == nil {
		return "", "", errors.New("the master key is not loaded")
	}
	w, err := d.Box.Seal("backups/"+key, k[:])
	if err != nil {
		return "", "", errors.New("the data key could not be sealed")
	}
	return base64.StdEncoding.EncodeToString(k[:]), base64.StdEncoding.EncodeToString(w), nil
}

func (d *Deps) verifiedBackup(ctx context.Context, id int64, out agentops.BackupResult) error {
	_, err := d.DB.W.ExecContext(ctx, `UPDATE backups SET state = 'verified', dump_bytes = ?, dump_sha256 = ?, raw_bytes = ?, stored_bytes = ?, finished_at = ? WHERE id = ?`,
		out.DumpBytes, out.DumpSHA256, out.RawBytes, out.StoredBytes, d.Now().UTC().Format(timeLayout), id)
	return err
}
