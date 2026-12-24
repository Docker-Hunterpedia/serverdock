package cfanalytics

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

// Only an administrator's session; adding a token asks for the second factor; the token is
// in no audit row and no answer.
func TestZoneActions(t *testing.T) {
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t)
	st := storetest.Open(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(al, log)
	register(reg, New(Deps{DB: st, Box: box, Log: log}, Options{API: r.fake.API(), Now: func() time.Time { return r.now }}))
	admin := func(until time.Time) actions.Actor {
		return actions.UserSessionActor("1", "pub", actions.RoleAdmin, actions.ScopeAdmin, until)
	}
	in, _ := json.Marshal(ZoneSetIn{Label: "shop", ZoneID: zoneID, Token: token})
	ctx := context.Background()
	if _, err := reg.Invoke(ctx, admin(time.Now().Add(-time.Minute)), "cf_analytics.zone_set", in, actions.Options{}); err == nil {
		t.Fatal("no second factor asked")
	}
	for _, a := range []actions.Actor{actions.TokenActor("2", actions.RoleAdmin, actions.ScopeAdmin),
		actions.UserSessionActor("3", "m", actions.RoleMember, actions.ScopeWrite, time.Now().Add(time.Minute))} {
		if _, err := reg.Invoke(ctx, a, "cf_analytics.list", json.RawMessage(`{}`), actions.Options{}); err == nil {
			t.Error("listed without an administrator's session")
		}
	}
	res, err := reg.Invoke(ctx, admin(time.Now().Add(time.Minute)), "cf_analytics.zone_set", in, actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(res.Out)
	noLeak(t, string(out))
	if err := al.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := st.R.Query(`SELECT COALESCE(args_json, '') FROM audit_log`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			t.Fatal(err)
		}
		n++
		noLeak(t, a)
	}
	if n == 0 {
		t.Fatal("nothing audited")
	}
}
