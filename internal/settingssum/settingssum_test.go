package settingssum

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

func rig(t *testing.T) (Deps, time.Time) {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	return Deps{DB: st, Now: func() time.Time { return now }}, now
}

func exec(t *testing.T, d Deps, q string, args ...any) {
	t.Helper()
	if _, err := d.DB.W.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

type sink struct{}

func (sink) Append(context.Context, audit.Entry) (int64, error) { return 1, nil }
func (sink) Denied(context.Context, audit.Entry) (bool, error)  { return false, nil }

func call() actions.Call {
	return actions.Call{Actor: actions.UserSessionActor("1", "pub", actions.RoleAdmin, actions.ScopeAdmin, time.Time{})}
}

func TestEmptyServerIsAllZeroAndAvailable(t *testing.T) {
	d, _ := rig(t)
	d.Maintenance = func(context.Context) (housekeeping.MaintenanceOut, error) {
		return housekeeping.MaintenanceOut{Update: housekeeping.UpdateStatusOut{Current: "v0.1.0"}}, nil
	}
	o := d.summary(context.Background(), call())
	b, _ := json.Marshal(o)
	if strings.Contains(string(b), "unavailable") {
		t.Fatalf("a section was unavailable on an empty server: %s", b)
	}
	if o.Updates.Running != "v0.1.0" || o.Sessions.Count != 0 || o.Certificates.Count != 0 {
		t.Fatalf("%+v", o)
	}
}

func TestCountsAndDates(t *testing.T) {
	d, now := rig(t)
	d.Disk = func() (uint64, uint64, bool) { return 1000, 390, true }
	d.Maintenance = func(context.Context) (housekeeping.MaintenanceOut, error) {
		var m housekeeping.MaintenanceOut
		m.Backup.PassphraseSet = true
		m.Update.Current, m.Update.Latest, m.Update.Newer = "v0.1.0", "v0.1.1", true
		return m, nil
	}
	exec(t, d, `INSERT INTO users (id, username, created_at, totp_confirmed_at) VALUES (1, 'admin', 1, 5)`)
	exec(t, d, `INSERT INTO sessions (id_hash, public_id, user_id, created_at, last_seen_at, idle_expires_at, abs_expires_at, mfa_fresh_until, ip_key, user_agent)
		VALUES (x'01','p1',1,1,1,?,?,0,'','' ), (x'02','p2',1,1,1,?,?,0,'',''), (x'03','p3',1,1,1,1,1,0,'','')`,
		now.Add(time.Hour).Unix(), now.Add(time.Hour).Unix(), now.Add(time.Hour).Unix(), now.Add(time.Hour).Unix())
	exec(t, d, `INSERT INTO api_tokens (id, user_id, name, prefix, hash, scope, created_at, expires_at)
		VALUES (1,1,'a','p1',x'01','read',1,?), (2,1,'b','p2',x'02','read',1,?), (3,1,'old','p3',x'03','read',1,1)`,
		now.Add(6*24*time.Hour).Unix(), now.Add(90*24*time.Hour).Unix())
	o := d.summary(context.Background(), call())
	if !o.Security.TOTPOn || o.Sessions.Count != 2 || o.Sessions.Others != 1 {
		t.Fatalf("security/sessions %+v %+v", o.Security, o.Sessions)
	}
	if o.Tokens.Active != 2 || o.Tokens.ExpiringSoon != 1 || o.Tokens.SoonestDays != 6 {
		t.Fatalf("tokens %+v", o.Tokens)
	}
	if o.Housekeeping.DiskPct != 61 || !o.Backups.PassphraseSet || !o.Updates.Newer {
		t.Fatalf("%+v %+v %+v", o.Housekeeping, o.Backups, o.Updates)
	}
}

func TestOneFailingSectionDoesNotSpoilTheRest(t *testing.T) {
	d, _ := rig(t)
	exec(t, d, `DROP TABLE registries`)
	o := d.summary(context.Background(), call())
	if !o.Registries.Unavailable {
		t.Fatal("registries should be unavailable")
	}
	if o.Sessions.Unavailable || o.Tokens.Unavailable || o.Builds.Unavailable {
		t.Fatalf("others must answer: %+v", o)
	}
	if !o.Backups.Unavailable || !o.Updates.Unavailable {
		t.Fatal("no maintenance source: backups and updates are unavailable")
	}
}

func TestRegisteredSessionOnlyRead(t *testing.T) {
	d, _ := rig(t)
	reg := actions.New(sink{}, nil)
	Register(reg, d)
	def, ok := reg.Lookup("settings.summary")
	if !ok || !def.SessionOnly || def.Risk != actions.RiskRead {
		t.Fatalf("%+v", def)
	}
}
