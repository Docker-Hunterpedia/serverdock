package adopt

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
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
		if err := commit(ctx, fn); err != nil {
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
	j.Actor.Blob = "not an actor"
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
	g.register()
	_ = g.run.Run(context.Background(), j)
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
	if _, err := g.reg.Invoke(context.Background(), fresh(), "adopt.go_back", []byte(`{"project":"shop"}`), actions.Options{Confirm: "shop"}); err != nil {
		t.Fatal(err)
	}
	if n := g.count("alerts"); n != 0 {
		t.Errorf("%d alerts left", n)
	}
	if err := g.run.Run(context.Background(), g.returnJob()); err != nil {
		t.Fatal(err)
	}
	if got := g.text(`SELECT reason FROM adoptions`); !strings.Contains(got, "shop.example.com") {
		t.Errorf("reason %q", got)
	}
}
