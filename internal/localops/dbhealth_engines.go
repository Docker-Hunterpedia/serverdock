package localops

// Database health of MySQL, Redis and MongoDB (plan 0064 A). See dbhealth.go.

import (
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

const myBounds = "SET SESSION max_execution_time = 5000, lock_wait_timeout = 2, innodb_lock_wait_timeout = 2;\n"

const myKind = `UPPER(TRIM(BOTH ' ' FROM REGEXP_SUBSTR(p.info, '^[[:space:]]*[A-Za-z]+')))`

const myClients = ` FROM information_schema.processlist p WHERE p.command = 'Query' AND p.id <> CONNECTION_ID()`

// The size is asked for by itself. It is MySQL's own figure, as old as its setting allows.
const mySize = `START TRANSACTION READ ONLY;
SELECT JSON_OBJECT('q', 'size', 'bytes', CAST(IFNULL(SUM(t.data_length + t.index_length), 0) AS SIGNED)) FROM information_schema.tables t;
`

const myNumbers = `START TRANSACTION READ ONLY;
SHOW GLOBAL STATUS WHERE variable_name IN ('Threads_connected', 'Innodb_buffer_pool_read_requests', 'Innodb_buffer_pool_reads');
SELECT JSON_OBJECT('q', 'conn', 'used', NULL, 'max', @@global.max_connections);
SELECT JSON_OBJECT('q', 'act',
	'longest', (SELECT IFNULL(MAX(p.time), 0)` + myClients + `),
	'idle', (SELECT IFNULL(MAX(p.time), 0) FROM information_schema.innodb_trx x JOIN information_schema.processlist p ON p.id = x.trx_mysql_thread_id WHERE p.command = 'Sleep'),
	'waits', (SELECT COUNT(*) FROM information_schema.innodb_trx x WHERE x.trx_state = 'LOCK WAIT') + (SELECT COUNT(*)` + myClients + ` AND p.state LIKE 'Waiting for % lock'));
SELECT JSON_OBJECT('q', 'run', 'kind', CASE WHEN ` + myKind + ` IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE', 'WITH') THEN ` + myKind + ` ELSE 'other' END, 's', p.time)` + myClients + ` ORDER BY p.time DESC LIMIT 5;
SELECT JSON_OBJECT('q', 'perf', 'on', @@global.performance_schema);
`

func mySlowRead(texts bool) string {
	text := ""
	if texts {
		// MySQL records failed statements too, where a value without quotes reads as a
		// name: a shape that never worked has no text.
		text = `, 'text', IF(s.count_star > s.sum_errors, LEFT(s.digest_text, 8000), NULL)`
	}
	return `START TRANSACTION READ ONLY;
SELECT JSON_OBJECT('q', 'slow', 'id', s.digest, 'calls', s.count_star, 'mean', s.avg_timer_wait / 1000000000, 'max', s.max_timer_wait / 1000000000` + text + `)
FROM performance_schema.events_statements_summary_by_digest s
WHERE s.digest IS NOT NULL AND s.schema_name IS NOT NULL AND s.schema_name NOT IN ('mysql', 'information_schema', 'performance_schema', 'sys')
ORDER BY s.avg_timer_wait DESC LIMIT 20;
`
}

func (h *handlers) myAdmin(ctx context.Context, container, password, script string) (clientRun, error) {
	run, err := h.mysql(ctx, container, "root", password, myBounds+script)
	if err != nil {
		return run, healthError(err)
	}
	switch {
	case run.code == 0:
		return run, nil
	case strings.Contains(run.errText, "ERROR 1045"):
		return run, opErr(agent.CodeConflict, healthRefused)
	case strings.Contains(run.errText, "ERROR 3024") || strings.Contains(run.errText, "ERROR 1205"):
		return run, opErr(agent.CodeTimeout, healthBusy)
	}
	return run, opErr(agent.CodeConflict, healthUnread)
}

func (h *handlers) myHealth(ctx context.Context, a agentops.DBHealthArgs, res *agentops.DBHealthResult) error {
	run, err := h.myAdmin(ctx, a.Container, a.Password.Get(), myNumbers)
	if err != nil {
		return err
	}
	rows, err := healthRows(run)
	if err != nil {
		return err
	}
	status := map[string]int64{}
	for _, line := range run.lines() {
		if name, value, ok := strings.Cut(line, "\t"); ok && !strings.HasPrefix(line, "{") {
			if n, ok := atoi(value); ok {
				status[name] = n
			}
		}
	}
	res.SlowState = agentops.SlowOff
	for _, r := range rows {
		switch r.Q {
		case "conn":
			// Less this reading's own.
			if n, ok := status["Threads_connected"]; ok {
				n = max(0, n-1)
				r.Used = &n
			}
		case "perf":
			res.SlowState = agentops.SlowUnavailable
			if bool(r.On) {
				res.SlowState = agentops.SlowOn
			}
		}
		r.add(res, true, a.Texts)
	}
	healthRow{Q: "cache", Hit: status["Innodb_buffer_pool_read_requests"], Miss: status["Innodb_buffer_pool_reads"]}.add(res, true, false)
	// Each by itself: one that fails or takes too long leaves only its own card out.
	more := func(script string) bool {
		run, err := h.myAdmin(ctx, a.Container, a.Password.Get(), script)
		if err != nil {
			return false
		}
		rows, err := healthRows(run)
		for _, r := range rows {
			r.add(res, true, a.Texts)
		}
		return err == nil
	}
	if res.SlowState == agentops.SlowOn {
		res.SlowFailed = !more(mySlowRead(a.Texts))
	}
	more(mySize)
	return nil
}

func (h *handlers) myReset(ctx context.Context, a agentops.DBSlowArgs) error {
	if _, err := h.myAdmin(ctx, a.Container, a.Password.Get(), "TRUNCATE TABLE performance_schema.events_statements_summary_by_digest;\n"); err != nil {
		if oe, ok := err.(*agent.OpError); ok && oe.Code == agent.CodeConflict {
			return opErr(agent.CodeConflict, healthNotReset)
		}
		return err
	}
	return nil
}

// redisSlowScript gives of each entry of the slow log its number, time, duration and the
// command's name, so that no argument leaves the database.
const redisSlowScript = `local r = {} for _, e in ipairs(redis.call('slowlog', 'get', 50)) do r[#r + 1] = e[1] .. ' ' .. e[2] .. ' ' .. e[3] .. ' ' .. string.sub(e[4][1], 1, 40) end return r`

var commandNameRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._|-]{0,30}$`) })

func (h *handlers) redisAdmin(ctx context.Context, container, password string, argv ...string) (string, error) {
	run, err := h.client(ctx, container, append([]string{"redis-cli", "--no-auth-warning"}, argv...), []string{"REDISCLI_AUTH=" + password})
	if err != nil {
		return "", healthError(err)
	}
	// Only where Redis puts a refusal: INFO itself names past errors (errorstat_NOAUTH).
	refusal := strings.TrimPrefix(run.out, "ERROR,\"")
	switch {
	case strings.Contains(run.errText, "AUTH failed") || strings.HasPrefix(refusal, "NOAUTH") || strings.HasPrefix(refusal, "WRONGPASS"):
		return "", opErr(agent.CodeConflict, healthRefused)
	case strings.HasPrefix(refusal, "LOADING"):
		return "", opErr(agent.CodeConflict, explorerLoading)
	case run.code != 0:
		return "", opErr(agent.CodeConflict, healthUnread)
	}
	return run.out, nil
}

func (h *handlers) redisHealth(ctx context.Context, a agentops.DBHealthArgs, res *agentops.DBHealthResult) error {
	out, err := h.redisAdmin(ctx, a.Container, a.Password.Get(), "INFO")
	if err != nil {
		return err
	}
	info := map[string]int64{}
	for _, line := range strings.Split(out, "\n") {
		if name, value, ok := strings.Cut(line, ":"); ok {
			if n, ok := atoi(value); ok {
				info[name] = n
			}
		}
	}
	number := func(name string, less int64) *int64 {
		n, ok := info[name]
		if !ok {
			return nil
		}
		n = max(0, n-less)
		return &n
	}
	res.Connections, res.MaxConnections = number("connected_clients", 1), number("maxclients", 0)
	res.MemoryBytes, res.MemoryMaxBytes = number("used_memory", 0), number("maxmemory", 0)
	res.Evicted = number("evicted_keys", 0)
	if res.Connections == nil && res.MemoryBytes == nil {
		return opErr(agent.CodeConflict, healthUnread)
	}
	if out, err = h.redisAdmin(ctx, a.Container, a.Password.Get(), "--csv", "EVAL", redisSlowScript, "0"); err != nil {
		res.SlowState, res.SlowFailed = agentops.SlowOn, true
		return nil
	}
	res.SlowState = agentops.SlowUnavailable
	line := strings.TrimSpace(out)
	if strings.HasPrefix(line, "ERROR,") {
		return nil
	}
	entries, ok := csvLine(line)
	if !ok {
		return nil
	}
	res.SlowState = agentops.SlowOn
	for _, e := range entries {
		parts := strings.SplitN(string(e), " ", 4)
		if len(parts) != 4 || len(res.Slow) == agentops.HealthSlowLog {
			continue
		}
		at, _ := atoi(parts[1])
		micros, _ := atoi(parts[2])
		name := "other"
		if commandNameRe().MatchString(parts[3]) {
			name = strings.ToUpper(parts[3])
		}
		id, ok := atoi(parts[0])
		if !ok {
			continue
		}
		res.Slow = append(res.Slow, agentops.DBSlow{ID: strconv.FormatInt(id, 10), Command: name, At: at, MaxMs: float64(micros) / 1000})
	}
	return nil
}

// mongoScript prints one line of numbers. The password is read from the environment.
const mongoScript = `const a = db.getSiblingDB('admin'); a.auth(process.env.SD_USER, process.env.SD_PW);
const s = a.runCommand({serverStatus: 1}); const l = a.runCommand({listDatabases: 1});
const c = (s.wiredTiger || {}).cache || {};
print(JSON.stringify({used: Number(s.connections.current), free: Number(s.connections.available), size: Number(l.totalSize),
mem: Number(c['bytes currently in the cache']), limit: Number(c['maximum bytes configured']),
asked: Number(c['pages requested from the cache']), missed: Number(c['pages read into cache'])}))`

func (h *handlers) mongoHealth(ctx context.Context, a agentops.DBHealthArgs, res *agentops.DBHealthResult) error {
	run, err := h.client(ctx, a.Container, []string{"mongosh", "--quiet", "--norc", "--eval", mongoScript}, []string{"SD_USER=" + a.Admin, "SD_PW=" + a.Password.Get()})
	if err != nil {
		return healthError(err)
	}
	switch {
	case strings.Contains(run.errText, "Authentication failed"):
		return opErr(agent.CodeConflict, healthRefused)
	case run.code != 0:
		return opErr(agent.CodeConflict, healthUnread)
	}
	var v struct {
		Used, Free, Size, Mem, Limit *int64
		Asked, Missed                *int64
	}
	lines := run.lines()
	if json.Unmarshal([]byte(lines[len(lines)-1]), &v) != nil {
		return unreadableAnswer()
	}
	if v.Used != nil && v.Free != nil {
		limit := *v.Used + *v.Free
		res.Connections, res.MaxConnections = v.Used, &limit
	}
	res.SizeBytes, res.MemoryBytes, res.MemoryMaxBytes = v.Size, v.Mem, v.Limit
	if v.Asked != nil && v.Missed != nil && *v.Asked > 0 {
		pct := 100 * float64(max(0, *v.Asked-*v.Missed)) / float64(*v.Asked)
		res.CacheHitPct, res.CacheReads = &pct, v.Asked
	}
	return nil
}
