package adopt

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// What a power loss must not take back is written the durable way, before the container is
// touched: the marks, and "adopted".
func TestAdoptMarksAreDurable(t *testing.T) {
	g := newStarter(t)
	g.apps = &fakeApps{g: g, step: succeed}
	g.register()
	g.queued()
	var durable []string // what the durable commits have made safe, read after each
	commit := g.run.commit
	g.run.commit = func(ctx context.Context, fn func(*sql.Tx) error) error {
		if err := commit(ctx, func(tx *sql.Tx) error {
			var sync int
			if err := tx.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&sync); err != nil || sync != 2 {
				t.Errorf("synchronous %d in a commit that must be durable (%v)", sync, err)
			}
			return fn(tx)
		}); err != nil {
			return err
		}
		durable = append(durable, g.text(`SELECT group_concat(substr(container_name, 6, 1) || policy_touched || stop_touched, ' ') || ' ' || (SELECT state FROM adoptions) FROM adoption_containers`))
		return nil
	}
	g.w.on = func(_ context.Context, call string) error {
		kind, c, _ := strings.Cut(call, " ")
		if kind != "policy" && kind != "stop" {
			return nil
		}
		// What the database holds now is what the last durable commit left.
		col := map[string]string{"policy": "policy_touched", "stop": "stop_touched"}[kind]
		name := map[string]string{"a": "shop-web-1", "b": "shop-db-1"}[c[:1]]
		now := g.text(`SELECT `+col+` FROM adoption_containers WHERE container_name = ?`, name)
		if len(durable) == 0 || now != "1" {
			t.Errorf("%q before a durable mark", call)
		}
		return nil
	}
	if err := g.run.Run(context.Background(), g.job()); err != nil || g.state() != jobs.AdoptionAdopted {
		t.Fatal(err, g.state())
	}
	// Two marks of two containers, and "adopted".
	if len(durable) != 5 || !strings.HasSuffix(durable[4], " adopted") {
		t.Errorf("durable commits %q", durable)
	}
}

// One read that fails is tried again, and an actor that cannot be read does not keep the old
// app down.
func TestAdoptReturnSurvivesAFailedReadAndABadActor(t *testing.T) {
	g, j := returned(t)
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if err := g.run.Run(gone, j); err == nil || !jobs.IsRetryable(err) {
		t.Errorf("a failed read: %v", err)
	}
	g.register()
	j.Actor.Kind, j.Actor.Blob = "user", "not an actor"
	if err := g.run.Run(context.Background(), j); err != nil || g.state() != jobs.AdoptionReturned {
		t.Fatal(err, g.state())
	}
	if g.count("audit_log WHERE action = 'adopt.start_old' AND actor_kind = 'system'") == 0 {
		t.Error("no row names the system")
	}
}

type noAudit struct {
	audit.Appender
	full *bool
}

func (n noAudit) Append(ctx context.Context, e audit.Entry) (int64, error) {
	if *n.full {
		return 0, errors.New("disk full")
	}
	return n.Appender.Append(ctx, e)
}

// With a full disk the old containers are started all the same, and their rows come later.
// Nothing else is changed without its row.
func TestAdoptReturnStartsWithoutAnAuditLog(t *testing.T) {
	g, j := returned(t)
	full := true
	g.d.Audit = noAudit{g.log, &full}
	g.d.Log = slog.New(slog.NewTextHandler(g.logs, nil))
	g.register()
	removed := func() int {
		return len(slices.DeleteFunc(slices.Clone(g.w.calls), func(c string) bool { return !strings.HasPrefix(c, "remove ") }))
	}
	// Not over while rows wait, and no volume goes without its row written first.
	if err := g.run.Run(context.Background(), j); err == nil || g.state() != jobs.AdoptionReturning || removed() != 0 {
		t.Fatalf("%v, %s, %q", err, g.state(), g.w.calls)
	}
	starts := slices.DeleteFunc(slices.Clone(g.w.calls), func(c string) bool { return !strings.HasPrefix(c, "start ") })
	if len(starts) != 2 || slices.ContainsFunc(g.w.calls, func(c string) bool { return strings.HasPrefix(c, "policy ") }) {
		t.Fatalf("calls %q", g.w.calls)
	}
	before := g.count("audit_log WHERE action = 'adopt.start_old'")
	full = false
	if err := g.run.Run(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	if n := g.count("audit_log WHERE action = 'adopt.start_old' AND phase = 'outcome' AND args_json LIKE '%done_at%'"); n != 2 || before != 0 {
		t.Errorf("%d late rows, %d before", n, before)
	}
	if !strings.Contains(g.logs.b.String(), "the audit log cannot be written") {
		t.Error("the server log does not say it")
	}
	if g.state() != jobs.AdoptionReturned || removed() == 0 || g.count("audit_log WHERE action = 'adopt.volume_remove' AND phase = 'outcome'") != removed() {
		t.Errorf("%s, %d volumes removed", g.state(), removed())
	}
}

// After a failed way back, after a docker restart say, success does not carry the failure's
// text, also when there was no reason before.
func TestAdoptReturnedDropsTheFailedTrysReason(t *testing.T) {
	g, err := ran(t, succeed)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.goBack(); err != nil {
		t.Fatal(err)
	}
	j := g.returnJob()
	g.apps.clear = errors.New("WHY")
	if err := g.run.Run(context.Background(), j); err == nil || !strings.Contains(g.text(`SELECT reason FROM adoptions`), "WHY") {
		t.Fatal(err)
	}
	g.apps.clear = nil
	if err := g.run.Run(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	if got := g.text(`SELECT coalesce(reason, '') FROM adoptions`); strings.Contains(got, "WHY") || strings.HasPrefix(got, ";") {
		t.Errorf("reason %q", got)
	}
}

// A second way back that fails says so again, and a domain that now leads nowhere is named.
func TestAdoptGoBackClearsTheAlertAndNamesDomains(t *testing.T) {
	g, err := ran(t, succeed)
	if err != nil {
		t.Fatal(err)
	}
	g.exec(`UPDATE adoptions SET state = 'attention'`)
	g.exec(`INSERT INTO alerts(key, kind, title, detail, first_at, last_at, count, quiet, send_state) VALUES (?, 'adoption_attention', 't', 'd', 1, 1, 1, 0, 'sent')`, jobs.AdoptionAlertKey(1))
	g.exec(`INSERT INTO domains(name, kind, service_id, created_at) SELECT 'shop.example.com', 'app', min(service_id), 'x' FROM adoption_containers`)
	// Another adoption's app and its domain: not this way back's to name.
	for _, q := range []string{
		`INSERT INTO adoptions(id, project_name, source_name, digest, choices_json, state, created_at) SELECT -2, 'other', 'other', digest, '{}', 'closed', created_at FROM adoptions`,
		`CREATE TEMP TABLE s AS SELECT * FROM services LIMIT 1`, `UPDATE s SET id = 999, name = 'else', env_version_id = NULL, active_deploy_id = NULL`, `INSERT INTO services SELECT * FROM s`,
		`CREATE TEMP TABLE c AS SELECT * FROM adoption_containers LIMIT 1`, `UPDATE c SET adoption_id = -2, service_id = 999`, `INSERT INTO adoption_containers SELECT * FROM c`,
		`INSERT INTO domains(name, kind, service_id, created_at) VALUES ('else.example.com', 'app', 999, 'x')`,
	} {
		g.exec(q)
	}
	if _, err := g.reg.Invoke(context.Background(), fresh(), "adopt.go_back", []byte(`{"project":"shop"}`), actions.Options{Confirm: "shop"}); err != nil {
		t.Fatal(err)
	}
	if n := g.count("alerts"); n != 0 {
		t.Errorf("%d alerts left", n)
	}
	if err := g.run.Run(context.Background(), g.returnJob()); err != nil {
		t.Fatal(err)
	}
	if got := g.text(`SELECT reason FROM adoptions`); !strings.Contains(got, "shop.example.com") || strings.Contains(got, "else.example.com") {
		t.Errorf("reason %q", got)
	}
}

// A change that record() writes afterwards (the new containers) waits too, and is not lost.
func TestAdoptRecordKeepsItsRowForLater(t *testing.T) {
	g, _ := returned(t)
	full := true
	g.d.Audit = noAudit{g.log, &full}
	g.register()
	a := &adoption{Deps: g.run.d, x: g.run, id: 1}
	a.record(context.Background(), "adopt.remove_new", "shop/db", nil, nil)
	full = false
	g.run.writeLate(context.Background())
	if g.run.lateRows() != 0 || g.count("audit_log WHERE action = 'adopt.remove_new' AND phase = 'outcome' AND args_json LIKE '%done_at%'") != 1 {
		t.Error("the row is lost")
	}
}

// A full disk: that one old container is gone cannot be written, and the others are started
// all the same.
func TestAdoptReturnStartsWhenGoneCannotBeWritten(t *testing.T) {
	g, j := returned(t)
	g.exec(`CREATE TRIGGER disk_full BEFORE UPDATE OF gone ON adoption_containers BEGIN SELECT RAISE(FAIL, 'database or disk is full'); END`)
	g.w.on = func(_ context.Context, call string) error {
		if call == "read" {
			g.w.edit("a", func(c *agentops.AdoptContainer) { c.ImageID, c.Gone = "", true })
		}
		return nil
	}
	if err := g.run.Run(context.Background(), j); err == nil || !slices.Contains(g.w.calls, "start b") {
		t.Errorf("%v, %q", err, g.w.calls)
	}
}

// A start that fails while the audit log cannot be written is not recorded as done.
func TestAdoptLateRowSaysThatTheStartFailed(t *testing.T) {
	g, j := returned(t)
	full := true
	g.d.Audit = noAudit{g.log, &full}
	g.register()
	g.w.on = func(_ context.Context, call string) error {
		if call == "start b" {
			return errors.New("no")
		}
		return nil
	}
	if err := g.run.Run(context.Background(), j); err == nil || !strings.Contains(err.Error(), "could not be started") {
		t.Fatal(err)
	}
	full = false
	g.run.writeLate(context.Background())
	if g.count("audit_log WHERE action = 'adopt.start_old' AND phase = 'outcome' AND result = 'error'") != 1 {
		t.Error("the failure is lost")
	}
}

// Someone goes back just before a durable write: the old job writes nothing and stops
// nothing, and does not overwrite "returning" with "adopted".
func TestAdoptDurableWritesAreTheJobsOwn(t *testing.T) {
	for name, at := range map[string]int{"the first mark": 1, "adopted": 5} {
		t.Run(name, func(t *testing.T) {
			g := newStarter(t)
			g.apps = &fakeApps{g: g, step: succeed}
			g.register()
			g.queued()
			commit, n := g.run.commit, 0
			g.run.commit = func(ctx context.Context, fn func(*sql.Tx) error) error {
				if n++; n == at {
					g.exec(`UPDATE adoptions SET state = 'returning'`)
					g.w.calls = nil
				}
				return commit(ctx, fn)
			}
			err := g.run.Run(context.Background(), g.job())
			if !errors.Is(err, errNotOurs) || g.state() != jobs.AdoptionReturning {
				t.Fatalf("%v, state %s", err, g.state())
			}
			if slices.ContainsFunc(g.w.calls, func(c string) bool { return strings.HasPrefix(c, "stop ") || strings.HasPrefix(c, "policy ") }) {
				t.Errorf("touched: %q", g.w.calls)
			}
		})
	}
}

// With no restart policy to set back nothing but the audit log is in the way: still no end
// while rows wait and no volume without its row; one row waits for each change.
func TestAdoptReturnWaitsForItsRows(t *testing.T) {
	g, j := returned(t)
	g.exec(`UPDATE adoption_containers SET policy_touched = 0`)
	full := true
	g.d.Audit = noAudit{g.log, &full}
	g.register()
	var waiting []int
	for range 3 {
		g.w.calls = nil
		err := g.run.Run(context.Background(), j)
		if err == nil || g.state() != jobs.AdoptionReturning || slices.ContainsFunc(g.w.calls, func(c string) bool { return strings.HasPrefix(c, "remove ") }) {
			t.Fatalf("%v, %s, %q", err, g.state(), g.w.calls)
		}
		waiting = append(waiting, g.run.lateRows())
	}
	if waiting[0] == 0 || waiting[2] != waiting[0] {
		t.Errorf("rows waiting after each try: %v", waiting)
	}
	full = false
	if err := g.run.Run(context.Background(), j); err != nil || g.state() != jobs.AdoptionReturned {
		t.Fatal(err, g.state())
	}
}

// The one that is gone comes first in start order: the other is started all the same.
func TestAdoptReturnStartsTheNextWhenGoneCannotBeWritten(t *testing.T) {
	g, j := returned(t)
	g.exec(`CREATE TRIGGER disk_full BEFORE UPDATE OF gone ON adoption_containers BEGIN SELECT RAISE(FAIL, 'database or disk is full'); END`)
	g.w.on = func(_ context.Context, call string) error {
		if call == "read" {
			g.w.edit("b", func(c *agentops.AdoptContainer) { c.ImageID, c.Gone = "", true })
		}
		return nil
	}
	if err := g.run.Run(context.Background(), j); err == nil || !slices.Contains(g.w.calls, "start a") {
		t.Errorf("%v, %q", err, g.w.calls)
	}
}

// Going back is written the durable way, the job with it.
func TestAdoptGoBackIsDurable(t *testing.T) {
	g, err := ran(t, succeed)
	if err != nil {
		t.Fatal(err)
	}
	commit, sync := g.run.commit, 0
	g.run.commit = func(ctx context.Context, fn func(*sql.Tx) error) error {
		return commit(ctx, func(tx *sql.Tx) error {
			if err := tx.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&sync); err != nil {
				return err
			}
			return fn(tx)
		})
	}
	if err := g.goBack(); err != nil || sync != 2 {
		t.Errorf("%v, synchronous %d", err, sync)
	}
}

// A row that an earlier way back could not write is written when the next adoption starts.
func TestAdoptStartWritesTheRowsThatWait(t *testing.T) {
	g := newStarter(t)
	full := true
	g.d.Audit = noAudit{g.log, &full}
	g.apps = &fakeApps{g: g, step: succeed}
	g.register()
	(&adoption{Deps: g.run.d, x: g.run, id: 7}).record(context.Background(), "adopt.remove_new", "old/web", nil, nil)
	full = false
	g.queued()
	if err := g.run.Run(context.Background(), g.job()); err != nil {
		t.Fatal(err)
	}
	if g.run.lateRows() != 0 || g.count("audit_log WHERE action = 'adopt.remove_new' AND target = 'old/web' AND phase = 'outcome'") != 1 {
		t.Error("the row still waits")
	}
}
