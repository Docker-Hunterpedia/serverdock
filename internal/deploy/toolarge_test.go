package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// A request the agent could not take loaded nothing, so no restarts are counted for it beyond
// the one the budget recorded before the send; an unknown outcome still counts the worst case.
func TestARequestTooLargeCountsNoExtraRestarts(t *testing.T) {
	rows := map[bool]int{}
	for _, tooLarge := range []bool{false, true} {
		g := newDomRig(t)
		g.px.failWith = errors.New("the reply was lost")
		if tooLarge {
			g.px.failWith = serr("web1", errRequestTooLarge)
		}
		_, _ = g.invoke(domAdmin, "domains.add", DomainAddIn{Service: "p/web", Name: "app.example.com"})
		rows[tooLarge] = g.rowsOf(`SELECT count(*) FROM acme_restart_log`)
	}
	if rows[true] == 0 || rows[false] <= rows[true] {
		t.Errorf("restart rows: %d for an unknown outcome, %d for a refused request", rows[false], rows[true])
	}
}

// The sync of a server whose agent cannot take the route list says what to do.
func TestSyncSaysUpdateTheAgentForARouteListTooLarge(t *testing.T) {
	g := newSyncRig(t)
	svc := g.service(t, "web1", "shop", "api")
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	g.ss.cfg.Domains = domainstore.New(g.DB, box)
	mustExec(t, g.DB, `INSERT INTO domains(name, kind, service_id, created_at) VALUES ('app.example.com', 'app', ?, 'x')`, svc)
	g.box.extra = map[string]agent.Handler{agent.OpProxyApply: func(context.Context, json.RawMessage, *agent.Out) (any, error) {
		return nil, &agent.OpError{Code: agent.CodeInvalid, Msg: "request line too long"}
	}}
	g.start(t, "web1")
	st, ok := g.ss.Status("web1")
	if !ok || st.Applied || !strings.Contains(st.Reason, "update the agent of this server") {
		t.Errorf("%+v", st)
	}
}
