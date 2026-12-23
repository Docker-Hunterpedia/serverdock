package settingssum

import (
	"context"
	"testing"
	"time"
)

// Plan 0039 C: the Security card is about the person who asks, not the first user or everyone.
func TestTheSecurityCardIsTheCallersOwn(t *testing.T) {
	d, _ := rig(t)
	exec(t, d, `INSERT INTO users (id, username, created_at) VALUES (1, 'old', 1)`)
	exec(t, d, `INSERT INTO users (id, username, created_at, totp_confirmed_at) VALUES (2, 'admin', 1, 5)`)
	exec(t, d, `INSERT INTO recovery_codes (user_id, hash) VALUES (1, x'01'), (2, x'02'), (2, x'03')`)
	c := call()
	for id, want := range map[string]int{"1": 1, "2": 2} {
		var o SecurityOut
		if err := d.security(context.Background(), id, &o); err != nil {
			t.Fatal(err)
		}
		if o.RecoveryCodesLeft != want || o.TOTPOn != (id == "2") {
			t.Errorf("user %s: %+v", id, o)
		}
	}
	if o := d.summary(context.Background(), c); o.Security.RecoveryCodesLeft != 1 {
		t.Errorf("%+v", o.Security)
	}
}

// Sessions and API tokens are counted for the caller only.
func TestSessionsAndTokensAreTheCallersOwn(t *testing.T) {
	d, now := rig(t)
	exec(t, d, `INSERT INTO users (id, username, created_at) VALUES (1, 'admin', 1), (2, 'mo', 1)`)
	exec(t, d, `INSERT INTO sessions (id_hash, public_id, user_id, created_at, last_seen_at, idle_expires_at, abs_expires_at, mfa_fresh_until, ip_key, user_agent)
		VALUES (x'01','pub',1,1,1,?1,?1,0,'',''), (x'02','p2',2,1,1,?1,?1,0,'',''), (x'03','p3',2,1,1,?1,?1,0,'','')`, now.Add(time.Hour).Unix())
	exec(t, d, `INSERT INTO api_tokens (id, user_id, name, prefix, hash, scope, created_at, expires_at)
		VALUES (1,1,'a','p1',x'01','read',1,?1), (2,2,'b','p2',x'02','read',1,?2), (3,2,'c','p3',x'03','read',1,?2)`,
		now.Add(90*24*time.Hour).Unix(), now.Add(24*time.Hour).Unix())
	o := d.summary(context.Background(), call())
	if o.Sessions.Count != 1 || o.Sessions.Others != 0 || o.Tokens.Active != 1 || o.Tokens.ExpiringSoon != 0 || o.Tokens.SoonestDays != 90 {
		t.Errorf("%+v %+v", o.Sessions, o.Tokens)
	}
}
