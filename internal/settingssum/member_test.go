package settingssum

import (
	"context"
	"testing"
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
