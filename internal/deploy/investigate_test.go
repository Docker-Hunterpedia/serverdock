package deploy

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestInvestigate(t *testing.T) {
	g := newDeployRig(t)
	g.create("shop", "web", m{"container_port": 80})
	g.create("shop", "api", m{"container_port": 80})
	var web int64
	g.st.R.QueryRow(`SELECT id FROM services WHERE name = 'web'`).Scan(&web)
	const snap = `{"v":2,"image_ref":"nginx:%d","container_port":80,"health":{"kind":"tcp","timeout_s":60,"passes":3},"strategy":"blue_green","drain_s":10,"stop_grace_s":10%s}`
	at := func(ago time.Duration) string { return g.clk.Now().Add(-ago).Format(timeLayout) }
	mustExec(t, g.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, committed_at, actor_kind, actor_id, created_at) VALUES (1, ?, 1, 'deploy', ?, 'succeeded', 'x', 'user', '1', ?)`,
		web, fmt.Sprintf(snap, 1, ""), at(48*time.Hour))
	mustExec(t, g.st, `INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, stage, reason_code, reason, app_safe, actor_kind, actor_id, created_at, finished_at)
		VALUES (2, ?, 2, 'auto_update', ?, 'failed', 'health', 'health_failed', 'it did not answer', 'yes', 'system', 'x', ?, ?)`,
		web, fmt.Sprintf(snap, 2, `,"memory_mb":64,"command":["serve","--key=correct-horse"]`), at(time.Hour), at(time.Hour))
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = 1 WHERE id = ?`, web)
	mustExec(t, g.st, `INSERT INTO alerts(key, kind, service_id, title, detail, first_at, last_at) VALUES ('a', 'disk_low', NULL, 'The disk is almost full', '', 5, 6), ('b', 'cert_expiring', NULL, 'old', '', 5, 6)`)
	mustExec(t, g.st, `UPDATE alerts SET resolved_at = 7 WHERE key = 'b'`)
	mustExec(t, g.st, `INSERT INTO builds(id, service_id, number, status, trigger, ref, actor_kind, actor_id, created_at) VALUES (1, ?, 1, 'succeeded', 'user', 'main', 'user', '1', ?)`, web, at(30*time.Minute))

	o, err := callAs[InvestigateOverviewOut](g, readTok, "investigate.overview", m{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]ProblemOut{}
	for _, p := range o.Problems {
		got[p.Service+" "+p.Problem] = p
	}
	if o.Services != 2 || got["shop/web last_deploy_failed"].Detail != "health_failed" || got["shop/web last_deploy_failed"].Since == "" ||
		got[" alert"].Detail != "The disk is almost full" || got[" alert"].Since != "1970-01-01T00:00:05Z" || strings.Contains(fmt.Sprint(o), "shop/api") {
		t.Errorf("%+v", o)
	}

	for _, in := range []m{{"service": "shop/web"}, {"service": "shop/web", "number": 2}} {
		d, err := callAs[InvestigateDeployOut](g, readTok, "investigate.deploy", in)
		if err != nil {
			t.Fatal(err)
		}
		if d.Number != 2 || d.FailedStage != "health" || d.Reason != "it did not answer" || d.LastGood != 1 || !d.Compared || strings.Join(d.Differs, ",") != "image,memory,command" {
			t.Errorf("%+v", d)
		}
		if b, _ := json.Marshal(d); strings.Contains(string(b), "correct-horse") {
			t.Errorf("a value is shown: %s", b)
		}
	}
	if d, err := callAs[InvestigateDeployOut](g, readTok, "investigate.deploy", m{"service": "shop/web", "number": 1}); err != nil || d.LastGood != 0 || d.Compared || d.FailedStage != "" {
		t.Errorf("%+v %v", d, err)
	}
	if _, err := callAs[InvestigateDeployOut](g, readTok, "investigate.deploy", m{"service": "shop/api"}); err == nil || !strings.Contains(err.Error(), "no failed deploy") {
		t.Error(err)
	}

	list := func(in m) string {
		t.Helper()
		c, err := callAs[InvestigateChangesOut](g, readTok, "investigate.changes", in)
		if err != nil {
			t.Fatal(err)
		}
		var s []string
		for _, x := range c.Changes {
			s = append(s, fmt.Sprintf("%s %s#%d %s", x.Service, x.Action, x.Number, x.Outcome))
		}
		return strings.Join(s, "; ")
	}
	if s := list(m{}); s != "shop/web build#1 succeeded; shop/web auto_update#2 failed" {
		t.Error(s)
	}
	if s := list(m{"service": "shop/web", "hours": 72}); !strings.HasSuffix(s, "shop/web deploy#1 succeeded") {
		t.Error(s)
	}
	if s := list(m{"service": "shop/api"}); s != "" {
		t.Error(s)
	}
	if _, err := callAs[any](g, readTok, "investigate.changes", m{"hours": 169}); err == nil {
		t.Error("too many hours")
	}
}
