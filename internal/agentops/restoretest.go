package agentops

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Restore tests (plan 0038 G): a backup is restored into a throwaway container of the
// database's own image and read back. The container has no network, no mount, no log and a
// password of its own, and carries serverdock.restore_test instead of the labels of a
// service. The agent builds its create body itself: a caller names the engine and the image,
// never a label, a mount or a command. What a command of the test prints is only counted or
// compared, never returned or logged: a restore error can quote rows.

// LabelRestoreTest marks the container of a restore test.
const LabelRestoreTest = policy.LabelRestoreTest

const (
	// RestoreTestDiskFactor times the dump's raw size, and policy.MinFreeBytes on top, is the
	// free disk space a test needs. A Postgres dump is compressed and holds no index data, so
	// its database can be far larger than it; that is an estimate, and restoreTestLoad watches
	// the disk as well.
	RestoreTestDiskFactor         = 3
	RestoreTestDiskFactorPostgres = 8
	// restoreTestDiskEvery is how often a load looks at the free space, and
	// restoreTestDiskMisses how many looks in a row may fail before it stops.
	restoreTestDiskEvery  = 2 * time.Second
	restoreTestDiskMisses = 3
	// restoreTestReadyTimeout bounds the start of an empty database.
	restoreTestReadyTimeout = 10 * time.Minute
	// maxTableNames bounds the list of table names a MySQL check keeps in memory.
	maxTableNames = 4 << 20
)

var (
	restoreTestNameRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z][a-z0-9_]{0,30}$`) })
	restoreTestPassRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9_-]{24,64}$`) })
)

// RestoreTestDB is the throwaway database of a test.
type RestoreTestDB struct {
	Test     int64  `json:"test"`   // the id of the restore_tests row
	Engine   string `json:"engine"` // postgres | mysql | redis | mongodb | clickhouse
	User     string `json:"user"`
	DBName   string `json:"db_name"`
	Password string `json:"password"` // secret; made for this test, never the live one
}

// RestoreTestStartArgs is the restore_test_start request.
type RestoreTestStartArgs struct {
	DB       RestoreTestDB `json:"db"`
	ImageID  string        `json:"image_id"`
	MemoryMB int           `json:"memory_mb"`
	RawBytes int64         `json:"raw_bytes"` // the dump's size before compression
}

// RestoreTestLoadArgs is the restore_test_load request; Backup.Container is the test's.
type RestoreTestLoadArgs struct {
	DB     RestoreTestDB `json:"db"`
	Backup BackupArgs    `json:"backup"`
}

// wire writes the target's secret, as BackupArgs does.
func (a RestoreTestLoadArgs) wire() any {
	type plain RestoreTestLoadArgs
	return struct {
		plain
		Backup any `json:"backup"`
	}{plain(a), a.Backup.wire()}
}

// RestoreTestCheckArgs is the restore_test_check request.
type RestoreTestCheckArgs struct {
	DB RestoreTestDB `json:"db"`
	ID string        `json:"id"`
}

// RestoreTestCheckResult is how many tables (collections for MongoDB) or keys (Redis) were read back.
type RestoreTestCheckResult struct {
	Count int64 `json:"count"`
}

// RestoreTestEndArgs is the restore_test_end request: one test, or every one with Test 0.
type RestoreTestEndArgs struct {
	Test int64 `json:"test"`
}

// RestoreTestEndResult is how many containers were removed.
type RestoreTestEndResult struct {
	Removed int `json:"removed"`
}

// String, GoString and Format keep the password out of anything that prints the args.
func (d RestoreTestDB) String() string             { return fmt.Sprintf("restore test %d, %s", d.Test, d.Engine) }
func (d RestoreTestDB) GoString() string           { return d.String() }
func (d RestoreTestDB) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, d.String()) }

func (d RestoreTestDB) check() error {
	if d.Test < 1 || d.Test >= 1e18 {
		return opErr(agent.CodeInvalid, "test must be a positive id")
	}
	if !restoreTestPassRe().MatchString(d.Password) {
		return opErr(agent.CodeInvalid, "bad password")
	}
	switch d.Engine {
	case "postgres", "mysql", "mongodb", "clickhouse":
		if !restoreTestNameRe().MatchString(d.User) || !restoreTestNameRe().MatchString(d.DBName) {
			return opErr(agent.CodeInvalid, "bad user or database name")
		}
	case "redis":
	default:
		return opErr(agent.CodeInvalid, "bad engine")
	}
	return nil
}

// spec is the environment and the argv the container starts with.
func (d RestoreTestDB) spec() (env, cmd []string) {
	switch d.Engine {
	case "postgres":
		return []string{"POSTGRES_USER=" + d.User, "POSTGRES_PASSWORD=" + d.Password, "POSTGRES_DB=" + d.DBName}, nil
	case "mysql":
		return []string{"MYSQL_ROOT_PASSWORD=" + d.Password, "MYSQL_USER=" + d.User, "MYSQL_PASSWORD=" + d.Password, "MYSQL_DATABASE=" + d.DBName}, nil
	case "mongodb":
		return []string{"MONGO_INITDB_ROOT_USERNAME=" + d.User, "MONGO_INITDB_ROOT_PASSWORD=" + d.Password},
			[]string{"mongod", "--auth", "--wiredTigerCacheSizeGB", "0.25"}
	case "clickhouse":
		return []string{"CLICKHOUSE_USER=" + d.User, "CLICKHOUSE_PASSWORD=" + d.Password}, nil
	}
	return nil, []string{"redis-server", "--requirepass", d.Password, "--appendonly", "no", "--save", ""}
}

// clientEnv lets the client programs in the container sign in.
func (d RestoreTestDB) clientEnv() []string {
	switch d.Engine {
	case "postgres":
		return []string{"PGPASSWORD=" + d.Password}
	case "mysql":
		return []string{"MYSQL_PWD=" + d.Password}
	case "mongodb":
		return []string{"MONGO_INITDB_ROOT_PASSWORD=" + d.Password, "SD_DB=" + d.DBName}
	case "clickhouse":
		return []string{"CLICKHOUSE_USER=" + d.User, "CLICKHOUSE_PASSWORD=" + d.Password, "SD_DB=" + d.DBName}
	}
	return []string{"REDISCLI_AUTH=" + d.Password}
}

// restoreTestLabels is the ownership rule of a test's container: exactly our three labels.
func restoreTestLabels(labels map[string]string, dropped bool, instance string) bool {
	return !dropped && len(labels) == 3 && labels[LabelManaged] == "1" && labels[LabelInstance] == instance && labelValueRe().MatchString(labels[LabelRestoreTest])
}

// ownRestoreTest inspects a container by full id and returns it only if it is this test's.
func (h *handlers) ownRestoreTest(ctx context.Context, op, id string, test int64) (dockerapi.ContainerInfo, error) {
	if !dockerapi.ValidFullID(id) {
		return dockerapi.ContainerInfo{}, opErr(agent.CodeInvalid, "id must be a full 64-character hex container id")
	}
	info, err := h.Docker.ContainerInspect(ctx, id)
	if err != nil {
		return info, h.testFail(ctx, op, "the test container could not be read", err)
	}
	if info.ID != id || !restoreTestLabels(info.Labels, info.LabelsDropped, h.Instance) || info.Labels[LabelRestoreTest] != strconv.FormatInt(test, 10) {
		return info, opErr(agent.CodeRefusedUnowned, "this container is not that restore test's")
	}
	return info, nil
}

// testFail is fail with ServerDock's own words in place of Docker's, which go to the log.
// (No exec output reaches err: it is discarded where the exec runs.)
func (h *handlers) testFail(ctx context.Context, op, msg string, err error) error {
	var oe *agent.OpError
	switch {
	case errors.As(err, &oe):
		return oe
	case errors.Is(err, dockerapi.ErrDiskFull):
		return opErr(agent.CodeDiskFull, "no space left on device")
	case errors.Is(err, context.DeadlineExceeded):
		return opErr(agent.CodeTimeout, "timed out")
	case errors.Is(err, context.Canceled):
		return opErr(agent.CodeCancelled, "stopped")
	}
	h.Log.Warn("a Docker call of a restore test failed", "op", op, "err", opLogText(ctx, err))
	return opErr(agent.CodeDocker, "%s", msg)
}

// checkTestDisk refuses a test that could fill Docker's disk. Unknown is not enough: a pull
// goes on without the figure, but nothing here is worth a full disk.
func (h *handlers) checkTestDisk(ctx context.Context, engine string, raw int64) error {
	root, err := h.Docker.DataRoot(ctx)
	if err != nil {
		return h.testFail(ctx, agent.OpRestoreTestStart, "Docker's data directory could not be read", err)
	}
	free, ferr := uint64(0), errors.New("no data root")
	if root != "" {
		free, ferr = h.freeBytes(root)
	}
	if ferr != nil {
		return opErr(agent.CodeDiskFull, "the free disk space cannot be read, so nothing was restored")
	}
	factor := uint64(RestoreTestDiskFactor)
	if engine == "postgres" {
		factor = RestoreTestDiskFactorPostgres
	}
	if need := uint64(raw)*factor + policy.MinFreeBytes; free < need {
		return opErr(agent.CodeDiskFull, "not enough free disk space: the test needs %d MB and %d MB are free", (need+1<<20-1)>>20, free>>20)
	}
	return nil
}

// DiskFactor is how many times a dump's raw size its load needs on Docker's disk.
func DiskFactor(engine string) int64 {
	if engine == "postgres" {
		return RestoreTestDiskFactorPostgres
	}
	return RestoreTestDiskFactor
}

// watchDisk runs load (of a restore test or a volume restore) and stops it when the free space
// of Docker's disk falls below policy.MinFreeBytes, its free inodes below minFreeInodes, or the
// space cannot be read several times in a row: how large the data gets is only
// known once it is restored, and the live databases write to the same disk. It returns after
// the watcher has ended; full is set when the disk, not the load, decided.
func (h *handlers) watchDisk(ctx context.Context, load func(ctx context.Context) error) (full bool, err error) {
	root, err := h.Docker.DataRoot(ctx)
	if err != nil {
		return false, h.testFail(ctx, agent.OpRestoreTestLoad, "Docker's data directory could not be read", err)
	}
	lctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop, ended := make(chan struct{}), make(chan struct{})
	var low error // written by the watcher, read after ended
	go func() {
		defer close(ended)
		tick := time.NewTicker(h.diskEvery)
		defer tick.Stop()
		for misses := 0; ; {
			free, ferr := h.freeBytes(root)
			switch {
			case ferr != nil:
				if misses++; misses >= restoreTestDiskMisses {
					low = opErr(agent.CodeDiskFull, "the free disk space cannot be read, so the restore was stopped")
				}
			case free < policy.MinFreeBytes:
				low = opErr(agent.CodeDiskFull, "not enough free disk space: the restore was stopped when only %d MB were free", free>>20)
			default:
				misses = 0
				if inodes, ok := h.freeInodes(root); ok && inodes < minFreeInodes {
					low = opErr(agent.CodeDiskFull, "not enough free disk space: the restore was stopped when only %d inodes were free", inodes)
				}
			}
			if low != nil {
				cancel()
				return
			}
			select {
			case <-stop:
				return
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	err = load(lctx)
	close(stop)
	<-ended
	if low != nil {
		return true, low
	}
	return false, err
}

func (h *handlers) restoreTestStart(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a RestoreTestStartArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := a.DB.check(); err != nil {
		return nil, err
	}
	if !imageIDRe().MatchString(a.ImageID) {
		return nil, opErr(agent.CodeInvalid, "the image must be a sha256:<64 hex> image id")
	}
	if policy.ValidateMemoryMB(a.MemoryMB) != nil || a.MemoryMB > 1<<30 || a.RawBytes < 1 || a.RawBytes > 1<<50 {
		return nil, opErr(agent.CodeInvalid, "bad memory limit or size")
	}
	if err := h.checkTestDisk(ctx, a.DB.Engine, a.RawBytes); err != nil {
		return nil, err
	}
	img, err := h.Docker.ImageInspect(ctx, a.ImageID)
	if errors.Is(err, dockerapi.ErrNotFound) {
		return nil, opErr(agent.CodeNotFound, "the database's image is not on this server")
	}
	if err != nil {
		return nil, h.testFail(ctx, agent.OpRestoreTestStart, "the database's image could not be read", err)
	}
	if img.ID != a.ImageID || img.HasReservedLabel {
		return nil, opErr(agent.CodePolicy, "the image is not the expected one, or carries serverdock.* labels")
	}
	test, mem := strconv.FormatInt(a.DB.Test, 10), int64(a.MemoryMB)<<20
	env, cmd := a.DB.spec()
	spec := dockerapi.CreateSpec{
		Image: a.ImageID, Env: env, Cmd: cmd,
		Labels: map[string]string{LabelManaged: "1", LabelInstance: h.Instance, LabelRestoreTest: test},
		HostConfig: dockerapi.HostConfig{
			RestartPolicy: dockerapi.RestartPolicy{Name: "no"},
			LogConfig:     dockerapi.LogConfig{Type: "none", Config: map[string]string{}},
			NetworkMode:   "none", PidsLimit: policy.PidsLimit, Memory: mem, MemorySwap: mem,
			SecurityOpt: []string{"no-new-privileges:true"},
			CapDrop:     []string{policy.NetRaw},
			CPUShares:   policy.RestoreTestCPUShares, OomScoreAdj: policy.RestoreTestOomScoreAdj,
		},
		NetworkingConfig: dockerapi.NetworkingConfig{EndpointsConfig: map[string]dockerapi.EndpointConfig{}},
	}
	exp := policy.RestoreTestExpect{Instance: h.Instance, Test: test, ImageID: a.ImageID, MemoryBytes: mem, Env: env, Cmd: cmd}
	// The name holds the install id: two installs on one Docker both have a test 1.
	id, err := h.Docker.ContainerCreate(ctx, "sd-"+h.Instance[:8]+"-restore-test-"+test, spec, func(body []byte) error {
		return policy.CheckRestoreTest(body, exp)
	})
	if err != nil {
		return nil, h.testFail(ctx, agent.OpRestoreTestStart, "the test container could not be created", err)
	}
	ok := false
	defer func() {
		if !ok {
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer cancel()
			if err := h.dropRestoreTest(cctx, id); err != nil {
				h.Log.Warn("a restore test's container could not be removed; it is removed before the next test", "id", id[:12], "err", opLogText(cctx, err))
			}
		}
	}()
	if err := h.Docker.ContainerStart(ctx, id); err != nil {
		return nil, h.testFail(ctx, agent.OpRestoreTestStart, "the test container could not be started", err)
	}
	rctx, cancel := context.WithTimeout(ctx, restoreTestReadyTimeout)
	defer cancel()
	if err := h.restoreTestReady(rctx, agent.OpRestoreTestStart, id, a.DB); err != nil {
		if rctx.Err() != nil && ctx.Err() == nil {
			return nil, opErr(agent.CodeTimeout, "the empty test database did not get ready within %d minutes", int(restoreTestReadyTimeout.Minutes()))
		}
		return nil, err
	}
	ok = true
	return TaskStartResult{ID: id}, nil
}

// restoreTestReady waits until the database in the container answers, or has ended.
func (h *handlers) restoreTestReady(ctx context.Context, op, id string, d RestoreTestDB) error {
	// The first start of Postgres and MySQL runs a temporary server that listens on the Unix
	// socket only, and then restarts: asked over TCP, only the real one answers.
	argv := []string{"pg_isready", "-q", "-h", "127.0.0.1", "-U", d.User, "-d", d.DBName}
	want := ""
	switch d.Engine {
	case "mysql":
		argv = []string{"mysqladmin", "-h127.0.0.1", "--protocol=tcp", "--silent", "-uroot", "ping"}
	case "redis":
		argv, want = []string{"redis-cli", "--no-auth-warning", "ping"}, "PONG" // it exits 0 while it is still loading, too
	case "mongodb":
		// The image first runs a temporary server beside its shell script; the real one is
		// the container's first process.
		argv, want = []string{"bash", "-c", mongoReady}, "1"
	case "clickhouse":
		argv, want = []string{"clickhouse-client", "-q", "SELECT 1"}, "1"
	}
	for {
		info, err := h.ownRestoreTest(ctx, op, id, d.Test)
		if err != nil {
			return err
		}
		if !info.State.Running {
			if info.State.OOMKilled {
				return opErr(agent.CodeOutOfMemory, "the test database ran out of memory")
			}
			return opErr(agent.CodeDocker, "the test database stopped (exit %d)", info.State.ExitCode)
		}
		out := &firstBytes{max: 64}
		code, err := h.testExec(ctx, id, argv, d.clientEnv(), nil, out)
		if ctx.Err() != nil {
			return h.testFail(ctx, op, "", ctx.Err())
		}
		// Any other error is a container that is only just starting, or has just ended.
		if err == nil && code == 0 && (want == "" || strings.TrimSpace(string(out.b)) == want) {
			return nil
		}
		select {
		case <-ctx.Done():
			return h.testFail(ctx, op, "", ctx.Err())
		case <-time.After(time.Second):
		}
	}
}

// PostgresEmptyLoadCmd loads a dump into an empty server: the restore test, and an upgrade's
// try and convert. Such a server has only the database's own user, so a GRANT to another role
// would fail a load that is whole: grants do not come along.
func PostgresEmptyLoadCmd(user, db string) []string {
	return []string{"pg_restore", "--no-privileges", "--clean", "--if-exists", "--no-owner", "--single-transaction", "--exit-on-error", "-U", user, "-d", db}
}

// testExec runs argv in a test's container. Its stderr is thrown away, always.
func (h *handlers) testExec(ctx context.Context, id string, argv, env []string, stdin io.Reader, stdout io.Writer) (int, error) {
	if stdin == nil {
		x, err := h.Docker.ExecCreate(ctx, id, argv, env)
		if err != nil {
			return -1, err
		}
		return h.Docker.ExecStart(ctx, x, stdout, io.Discard)
	}
	x, err := h.Docker.ExecCreateStdin(ctx, id, argv, env)
	if err != nil {
		return -1, err
	}
	if err := h.Docker.ExecStdin(ctx, x, stdin, stdout, io.Discard); err != nil {
		return -1, err
	}
	return h.Docker.ExecExitCode(ctx, x)
}

// firstBytes keeps the first max bytes written to it.
type firstBytes struct {
	b   []byte
	max int
	cut bool
}

func (c *firstBytes) Write(p []byte) (int, error) {
	room := min(c.max-len(c.b), len(p))
	c.b, c.cut = append(c.b, p[:room]...), c.cut || room < len(p)
	return len(p), nil
}

func (h *handlers) restoreTestLoad(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a RestoreTestLoadArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := a.DB.check(); err != nil {
		return nil, err
	}
	key, err := a.Backup.checkRestore()
	if err != nil {
		return nil, err
	}
	if a.Backup.Dump.Engine != a.DB.Engine {
		return nil, opErr(agent.CodeInvalid, "the dump is of another engine")
	}
	if _, err := h.ownRestoreTest(ctx, agent.OpRestoreTestLoad, a.Backup.Container, a.DB.Test); err != nil {
		return nil, err
	}
	full, err := h.watchDisk(ctx, func(ctx context.Context) error {
		if _, err := h.restoreInto(ctx, a.Backup, key, false); err != nil {
			return h.testLoadErr(ctx, a, err)
		}
		if a.DB.Engine == "redis" {
			// Redis reads the file while it starts, and stops when it cannot.
			return h.restoreTestReady(ctx, agent.OpRestoreTestLoad, a.Backup.Container, a.DB)
		}
		return nil
	})
	if full {
		// The restore command goes on inside the container without its input, and an index it
		// is building still grows: the container and its volume go now, not when the hub asks.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if derr := h.dropRestoreTest(cctx, a.Backup.Container); derr != nil {
			h.Log.Warn("a restore test's container could not be removed while the disk is low; the hub asks again", "err", opLogText(cctx, derr))
		}
	}
	if err != nil {
		return nil, err
	}
	return Empty{}, nil
}

// testLoadErr adds what the container says about a failed restore: the memory limit ends the
// server, and the client then only sees its connection drop.
func (h *handlers) testLoadErr(ctx context.Context, a RestoreTestLoadArgs, err error) error {
	if ctx.Err() == nil {
		if info, ierr := h.ownRestoreTest(ctx, agent.OpRestoreTestLoad, a.Backup.Container, a.DB.Test); ierr == nil && info.State.OOMKilled {
			return opErr(agent.CodeOutOfMemory, "the test database ran out of memory")
		}
	}
	return err
}

// The queries of a check. Postgres reads a whole row of each table inside the server, as
// text, so a value that cannot be read back is an error; MySQL's rows are thrown away here.
const (
	pgReadRows = `DO $sd$ DECLARE r record; x text; BEGIN
FOR r IN SELECT schemaname, tablename FROM pg_catalog.pg_tables WHERE schemaname NOT IN ('pg_catalog', 'information_schema') LOOP
EXECUTE pg_catalog.format('SELECT sd_row::text FROM %I.%I AS sd_row LIMIT 1', r.schemaname, r.tablename) INTO x;
END LOOP; END $sd$`
	pgCountTables = `SELECT count(*) FROM pg_catalog.pg_tables WHERE schemaname NOT IN ('pg_catalog', 'information_schema')`
	myTableNames  = `SELECT HEX(CONVERT(table_name USING utf8mb4)) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_type = 'BASE TABLE'`
)

// MongoDB and ClickHouse: ready, and one row of every collection or table read inside the
// container. Only a count comes out. Names go as values, never as part of a statement.
const (
	mongoSignIn        = `const c = connect("mongodb://127.0.0.1:27017/admin"); c.auth(process.env.MONGO_INITDB_ROOT_USERNAME, process.env.MONGO_INITDB_ROOT_PASSWORD); `
	mongoReady         = `[ "$(cat /proc/1/comm)" = mongod ] && mongosh --quiet --nodb --eval '` + mongoSignIn + `print(c.runCommand({ping: 1}).ok)'`
	mongoReadBack      = mongoSignIn + `const d = c.getSiblingDB(process.env.SD_DB); let n = 0; for (const i of d.getCollectionInfos({type: "collection"})) { if (i.name.startsWith("system.")) continue; d.getCollection(i.name).findOne(); n++ } print(n)`
	clickhouseReadBack = `set -e
list=$(clickhouse-client --param_db="$SD_DB" -q "SELECT name, engine LIKE '%MergeTree' OR engine LIKE '%Log' FROM system.tables WHERE database = {db:String} FORMAT TSV")
n=0
while IFS=$'\t' read -r t readable; do
	[ -n "$t" ] || continue
	n=$((n + 1))
	if [ "$readable" = 1 ]; then
		clickhouse-client --param_db="$SD_DB" --param_t="$t" -q 'SELECT * FROM {db:Identifier}.{t:Identifier} LIMIT 1' </dev/null >/dev/null
	fi
done <<<"$list"
echo "$n"`
)

var errReadBack = "the restored database could not be read back"

func (h *handlers) restoreTestCheck(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a RestoreTestCheckArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := a.DB.check(); err != nil {
		return nil, err
	}
	if _, err := h.ownRestoreTest(ctx, agent.OpRestoreTestCheck, a.ID, a.DB.Test); err != nil {
		return nil, err
	}
	run := func(stdin io.Reader, out io.Writer, argv ...string) error {
		code, err := h.testExec(ctx, a.ID, argv, a.DB.clientEnv(), stdin, out)
		if err != nil {
			return h.testFail(ctx, agent.OpRestoreTestCheck, errReadBack, err)
		}
		if code != 0 {
			return opErr(agent.CodeDocker, "%s (exit %d)", errReadBack, code)
		}
		return nil
	}
	if a.DB.Engine == "mysql" {
		mysql := []string{"mysql", "-uroot", "--default-character-set=utf8mb4", "--binary-mode", "-N", "-B"}
		names := &firstBytes{max: maxTableNames}
		if err := run(nil, names, append(mysql, "-e", myTableNames, a.DB.DBName)...); err != nil {
			return nil, err
		}
		list := bytes.Fields(names.b)
		if names.cut {
			return nil, opErr(agent.CodeDocker, "the restored database has more tables than a test can read")
		}
		var q strings.Builder
		for _, x := range list {
			name, err := hex.DecodeString(string(x))
			if err != nil {
				return nil, opErr(agent.CodeDocker, "%s", errReadBack)
			}
			q.WriteString("SELECT * FROM `" + strings.ReplaceAll(string(name), "`", "``") + "` LIMIT 1;\n")
		}
		if len(list) > 0 {
			if err := run(strings.NewReader(q.String()), io.Discard, append(mysql, a.DB.DBName)...); err != nil {
				return nil, err
			}
		}
		return RestoreTestCheckResult{Count: int64(len(list))}, nil
	}
	argv := []string{"redis-cli", "--no-auth-warning", "dbsize"}
	switch a.DB.Engine {
	case "mongodb":
		argv = []string{"mongosh", "--quiet", "--nodb", "--eval", mongoReadBack}
	case "clickhouse":
		argv = []string{"bash", "-c", clickhouseReadBack}
	}
	if a.DB.Engine == "postgres" {
		argv = []string{"psql", "-X", "-q", "-A", "-t", "-v", "ON_ERROR_STOP=1", "-U", a.DB.User, "-d", a.DB.DBName, "-c", pgReadRows, "-c", pgCountTables}
	}
	out := &firstBytes{max: 64}
	if err := run(nil, out, argv...); err != nil {
		return nil, err
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(out.b)), 10, 64)
	if err != nil || n < 0 {
		return nil, opErr(agent.CodeDocker, "%s", errReadBack)
	}
	return RestoreTestCheckResult{Count: n}, nil
}

// dropRestoreTest stops a test's container and removes it with its anonymous volumes.
func (h *handlers) dropRestoreTest(ctx context.Context, id string) error {
	_ = h.Docker.Stop(ctx, id, 0)
	if err := h.Docker.ContainerRemove(ctx, id); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
		return err
	}
	return nil
}

// restoreTestEnd removes the container of one test, or of every test of this install. It
// finds them by their label, so nothing has to have remembered an id.
func (h *handlers) restoreTestEnd(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a RestoreTestEndArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if a.Test < 0 {
		return nil, opErr(agent.CodeInvalid, "test must be an id, or 0 for every test")
	}
	const msg = "a restore test's container could not be removed"
	all, err := h.Docker.ContainerList(ctx, dockerapi.ListOptions{All: true, Labels: append([]string{LabelRestoreTest}, h.labels...)})
	if err != nil {
		return nil, h.testFail(ctx, agent.OpRestoreTestEnd, "the containers of restore tests could not be listed", err)
	}
	var res RestoreTestEndResult
	var failed error
	for _, s := range all {
		if !restoreTestLabels(s.Labels, s.LabelsDropped, h.Instance) || (a.Test > 0 && s.Labels[LabelRestoreTest] != strconv.FormatInt(a.Test, 10)) {
			continue
		}
		if err := h.dropRestoreTest(ctx, s.ID); err != nil {
			failed = h.testFail(ctx, agent.OpRestoreTestEnd, msg, err)
			continue // the others still go
		}
		res.Removed++
	}
	if failed != nil {
		return nil, failed
	}
	return res, nil
}

// ---- the client side ----

// RestoreTestStart makes a test's empty database and waits until it answers.
func (c *Client) RestoreTestStart(ctx context.Context, a RestoreTestStartArgs) (string, error) {
	var r TaskStartResult
	if err := c.call(ctx, agent.OpRestoreTestStart, a, &r, nil); err != nil {
		return "", err
	}
	if !okID(r.ID) {
		return "", bad(agent.OpRestoreTestStart, "container id")
	}
	return r.ID, nil
}

// RestoreTestLoad restores a backup into a test's container.
func (c *Client) RestoreTestLoad(ctx context.Context, a RestoreTestLoadArgs) error {
	return c.call(ctx, agent.OpRestoreTestLoad, a, &Empty{}, nil)
}

// RestoreTestCheck reads the restored database back and says how many tables or keys it has.
func (c *Client) RestoreTestCheck(ctx context.Context, a RestoreTestCheckArgs) (int64, error) {
	var r RestoreTestCheckResult
	if err := c.call(ctx, agent.OpRestoreTestCheck, a, &r, nil); err != nil {
		return 0, err
	}
	if r.Count < 0 {
		return 0, bad(agent.OpRestoreTestCheck, "count")
	}
	return r.Count, nil
}

// RestoreTestEnd removes the container of a test, or of every test with 0, and says how many
// there were.
func (c *Client) RestoreTestEnd(ctx context.Context, test int64) (int, error) {
	var r RestoreTestEndResult
	err := c.call(ctx, agent.OpRestoreTestEnd, RestoreTestEndArgs{Test: test}, &r, nil)
	return r.Removed, err
}
