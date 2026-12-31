package deploy

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
)

type auditShape struct{ kind, id, executor, action, risk, phase, result string }

func shapesSince(t *testing.T, g *recRig, after int64) ([]auditShape, []string) {
	t.Helper()
	rows, err := g.st.R.Query(`SELECT actor_kind, actor_id, COALESCE(executor, ''), action, risk, phase, result, target FROM audit_log WHERE id > ? ORDER BY id`, after)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var shapes []auditShape
	var targets []string
	for rows.Next() {
		var s auditShape
		var target string
		if err := rows.Scan(&s.kind, &s.id, &s.executor, &s.action, &s.risk, &s.phase, &s.result, &target); err != nil {
			t.Fatal(err)
		}
		shapes, targets = append(shapes, s), append(targets, target)
	}
	return shapes, targets
}

// TestServerActsAuditRowsMatchTheRegistrys (Y-11): the two rows a remote sync writes for a
// reconciler action have the shape of the rows the registry writes for the same action on this
// server: the system actor, the action's risk, an intent then an outcome. Only the target
// differs: it names the server.
func TestServerActsAuditRowsMatchTheRegistrys(t *testing.T) {
	g := newRecRig(t, nil)
	var head int64
	_ = g.st.R.QueryRow(`SELECT COALESCE(max(id), 0) FROM audit_log`).Scan(&head)
	cases := map[string]json.RawMessage{
		ActionRemoveContainer: json.RawMessage(`{"container":"` + strings.Repeat("ab", 32) + `","service":4242,"deploy":4243,"grace":1}`),
		ActionFinishDeploy:    json.RawMessage(`{"service":4242,"deploy":4243}`),
		ActionStartOutside:    json.RawMessage(`{"service":4242}`),
	}
	for action, raw := range cases {
		if _, err := g.rec.cfg.Act.Invoke(context.Background(), action, raw, actions.Options{}); err != nil {
			t.Logf("%s: %v", action, err)
		}
	}
	local, localTargets := shapesSince(t, g, head)
	var mid int64
	_ = g.st.R.QueryRow(`SELECT COALESCE(max(id), 0) FROM audit_log`).Scan(&mid)

	al, err := audit.New(g.st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	acts := &serverActs{rc: g.rec, server: "web1", audit: al, log: slog.New(slog.DiscardHandler)}
	for action, raw := range cases {
		_, _ = acts.Invoke(context.Background(), action, raw, actions.Options{})
	}
	remote, remoteTargets := shapesSince(t, g, mid)
	if len(local) != 6 || len(remote) != len(local) {
		t.Fatalf("rows: %d on this server, %d on a remote one", len(local), len(remote))
	}
	byAction := func(s []auditShape) map[string][]auditShape {
		m := map[string][]auditShape{}
		for _, x := range s {
			m[x.action] = append(m[x.action], x)
		}
		return m
	}
	l, r := byAction(local), byAction(remote)
	for action := range cases {
		if len(l[action]) != 2 || len(r[action]) != 2 {
			t.Fatalf("%s: %d and %d rows", action, len(l[action]), len(r[action]))
		}
		for i := range l[action] {
			if l[action][i] != r[action][i] {
				t.Errorf("%s row %d: %+v here, %+v there", action, i, l[action][i], r[action][i])
			}
		}
	}
	for i, tg := range remoteTargets {
		if !strings.HasPrefix(tg, "web1/") {
			t.Errorf("a remote target does not name the server: %q", tg)
		}
		if strings.HasPrefix(localTargets[i%len(localTargets)], "web1/") {
			t.Errorf("a local target names a server: %q", localTargets[i%len(localTargets)])
		}
	}
}
