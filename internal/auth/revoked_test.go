package auth

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/auth/webauthntest"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// Plan 0047: PeekSession is the look of an open terminal. It changes no time, so it keeps no
// session alive.
func TestPeekSessionChangesNoTime(t *testing.T) {
	e := newEnv(t)
	e.userWithSeed(1)
	_, sess := e.newSession(1)
	row := func() (v string) {
		t.Helper()
		if err := e.st.R.QueryRow(`SELECT last_seen_at || '/' || idle_expires_at || '/' || abs_expires_at || '/' || mfa_fresh_until || '/' || reauth_failures FROM sessions`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	before := row()
	e.clk.Add(SessionIdle - time.Minute)
	got, err := e.s.PeekSession(ctx, sess.PublicID)
	if err != nil || got.PublicID != sess.PublicID || got.UserID != 1 || got.Role == 0 {
		t.Fatalf("%+v %v", got, err)
	}
	if after := row(); after != before {
		t.Errorf("the row changed: %s, then %s", before, after)
	}
	e.clk.Add(2 * time.Minute)
	var se *SessionError
	if _, err := e.s.PeekSession(ctx, sess.PublicID); !errors.As(err, &se) || se.Reason != "idle_expired" {
		t.Errorf("an expired session: %v", err)
	}
	if after := row(); after != before {
		t.Errorf("an expired session was changed: %s", after)
	}
	if _, err := e.s.PeekSession(ctx, "nobody"); !errors.As(err, &se) || se.Reason != "revoked" {
		t.Errorf("no session: %v", err)
	}
}

// UseCode checks and uses up a code without opening or reading the 5-minute window; wrong
// codes count as they do at the step-up, and the fifth ends the session.
func TestUseCode(t *testing.T) {
	e := newEnv(t)
	seed := e.userWithSeed(1)
	secret, sess := e.newSession(1)
	var told []Revoked
	e.s.OnRevoked(func(r Revoked) { told = append(told, r) })
	window := func() (v int64) {
		t.Helper()
		if err := e.st.R.QueryRow(`SELECT mfa_fresh_until FROM sessions`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, open := range []bool{true, false} { // the new session's own window, then none
		if !open {
			e.clk.Add(MFAFresh + time.Minute)
		}
		before := window()
		code := e.nextCode(seed)
		if err := e.s.UseCode(ctx, sess.PublicID, code); err != nil {
			t.Fatalf("window open %v: %v", open, err)
		}
		if window() != before {
			t.Errorf("window open %v: it moved from %d to %d", open, before, window())
		}
		// The code is used up, here and at the step-up.
		if err := e.s.UseCode(ctx, sess.PublicID, code); !errors.Is(err, ErrCodeReused) {
			t.Errorf("a second use: %v", err)
		}
		if _, err := e.s.Reauth(ctx, secret, code); !errors.Is(err, ErrCodeReused) {
			t.Errorf("a step-up with a used code: %v", err)
		}
	}
	e.addDevice("aaa", 1, sess.PublicID)
	for i := 1; i <= MaxReauthFailures; i++ {
		err := e.s.UseCode(ctx, sess.PublicID, "000000x")
		var re *ReauthError
		if !errors.As(err, &re) {
			t.Fatalf("try %d: %v", i, err)
		}
		if i < MaxReauthFailures && (!errors.Is(err, ErrBadCode) || re.FailuresLeft != MaxReauthFailures-i) {
			t.Errorf("try %d: %v, %d left", i, err, re.FailuresLeft)
		}
		if i == MaxReauthFailures && !errors.Is(err, ErrSessionRevoked) {
			t.Errorf("the last try: %v", err)
		}
	}
	if n := e.count(`SELECT count(*) FROM sessions`) + e.count(`SELECT count(*) FROM push_subscriptions`); n != 0 {
		t.Errorf("%d rows left of the revoked session", n)
	}
	if !slices.Equal(told, []Revoked{{Session: sess.PublicID}}) {
		t.Errorf("told %+v", told)
	}
}

func (e *env) addDevice(name string, user int64, session string) {
	e.t.Helper()
	id := fmt.Sprintf("%-24s", name)
	if _, err := e.st.W.Exec(`INSERT INTO push_subscriptions(public_id, user_id, session_ref, endpoint_hash, sub_enc, provider, origin, label, created_at)
		VALUES (?, ?, ?, CAST(printf('%-32s', ?) AS BLOB), ?, 'google', 'https://panel.example.com', 'phone', 1)`, id, user, session, name, e.seal("push_subscriptions/"+id+"/sub_enc")); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) seal(aad string) []byte {
	e.t.Helper()
	ct, err := e.box.Seal(aad, []byte("x"))
	if err != nil {
		e.t.Fatal(err)
	}
	return ct
}

func (e *env) devices() (names []string) {
	e.t.Helper()
	rows, err := e.st.R.Query(`SELECT trim(public_id) FROM push_subscriptions ORDER BY 1`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			e.t.Fatal(err)
		}
		names = append(names, n)
	}
	return names
}

// What a session holds ends with it: its push subscription in the same transaction, and what
// is in memory is told. An expiry alone takes nothing.
func TestRevokedSessionsTakeTheirDevices(t *testing.T) {
	e := newEnv(t)
	e.userWithSeed(1)
	e.userWithSeed(2)
	var told []Revoked
	e.s.OnRevoked(func(r Revoked) { told = append(told, r) })
	secretA, a := e.newSession(1)
	_, b := e.newSession(1)
	_, c := e.newSession(1)
	_, other := e.newSession(2)
	e.addDevice("a", 1, a.PublicID)
	e.addDevice("b", 1, b.PublicID)
	e.addDevice("c", 1, c.PublicID)
	e.addDevice("gone", 1, "a session that expired long ago")
	e.addDevice("other", 2, other.PublicID)
	step := func(what string, err error, devices []string, want Revoked) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if got := e.devices(); !slices.Equal(got, devices) {
			t.Errorf("%s: devices %v, want %v", what, got, devices)
		}
		if len(told) != 1 || told[0] != want {
			t.Errorf("%s: told %+v, want %+v", what, told, want)
		}
		told = nil
	}
	step("signing out", e.s.RevokeSession(ctx, secretA), []string{"b", "c", "gone", "other"}, Revoked{Session: a.PublicID})
	step("revoking one", e.s.RevokeSessionByPublicID(ctx, 1, b.PublicID), []string{"c", "gone", "other"}, Revoked{Session: b.PublicID})
	_, err := e.s.RevokeOtherSessions(ctx, 1, c.PublicID)
	step("revoking the others", err, []string{"c", "other"}, Revoked{User: 1, Except: c.PublicID})
	_, _, err = e.s.ChangePassword(ctx, 1, e.phcOf(1), "y", false)
	step("a new password", err, []string{"other"}, Revoked{User: 1})
	_, err = e.s.RevokeUserSessions(ctx, 2)
	step("revoking all", err, nil, Revoked{User: 2})

	_, d := e.newSession(1)
	e.addDevice("d", 1, d.PublicID)
	e.clk.Add(SessionAbsolute + time.Hour)
	e.newSession(1) // prunes the expired one
	if got := e.devices(); !slices.Equal(got, []string{"d"}) {
		t.Errorf("after an expiry: %v", got)
	}
}

// admin reset ends the terminals and forgets every phone and the panel's push key.
func TestAdminResetEndsTerminalsAndDevices(t *testing.T) {
	e := newEnv(t)
	e.userWithSeed(1)
	e.addDevice("a", 1, "s")
	if _, err := e.st.W.Exec(`INSERT INTO push_keys(id, public_key, private_enc, created_at) VALUES (1, zeroblob(65), ?, 1)`, e.seal("push_keys/1/private_enc")); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO terminal_sessions(public_id, kind, user_id, session_ref, target, state, created_at, opened_at) VALUES ('tttttttttttttttttttttttt', 'container', 1, 's', 'shop/web', 'open', 1, 1)`,
		`INSERT INTO terminal_sessions(public_id, kind, user_id, session_ref, target, state, created_at) VALUES ('wwwwwwwwwwwwwwwwwwwwwwww', 'container', 1, 's', 'shop/web', 'waiting', 1)`,
		`INSERT INTO terminal_sessions(public_id, kind, user_id, session_ref, target, state, created_at, ended_at, end_reason) VALUES ('eeeeeeeeeeeeeeeeeeeeeeee', 'host', 1, 's', 'root', 'ended', 1, 2, 'closed')`,
	} {
		if _, err := e.st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	// The key that sealed them is the one on disk: nothing is at risk.
	if err := os.MkdirAll(filepath.Dir(secretbox.KeyPath(e.dir)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretbox.KeyPath(e.dir), bytes.Repeat([]byte{7}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := e.s.AdminReset(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.TerminalsEnded != 2 || res.PushDevicesDeleted != 1 || res.DatabaseReadersDeleted != 0 {
		t.Errorf("%+v", res)
	}
	for q, want := range map[string]int{
		`SELECT count(*) FROM push_keys`:                                                            0,
		`SELECT count(*) FROM push_subscriptions`:                                                   0,
		`SELECT count(*) FROM terminal_sessions WHERE end_reason = 'signed_out'`:                    2,
		`SELECT count(*) FROM terminal_sessions WHERE may_still_run = 1 AND public_id LIKE 't%'`:    1,
		`SELECT count(*) FROM terminal_sessions WHERE may_still_run = 0 AND end_reason IS NOT NULL`: 2,
		`SELECT count(*) FROM terminal_sessions WHERE end_reason = 'closed' AND ended_at = 2`:       1,
	} {
		if n := e.count(q); n != want {
			t.Errorf("%s = %d, want %d", q, n, want)
		}
	}
}

// A sign-in in a browser that still has a session ends that one, and says so (security S2).
func TestSignInOverASessionIsTold(t *testing.T) {
	e := newEnv(t)
	e.user(1)
	k := webauthntest.NewES256()
	e.enrolPasskey(k)
	var told []Revoked
	e.s.OnRevoked(func(r Revoked) { told = append(told, r) })
	login := func(old string) LoginResult {
		t.Helper()
		res, err := e.s.PasskeyLogin(ctx, asr(k.Assert(e.loginChallenge(), webauthntest.Opts{Origin: pkOrigin, RPID: pkRP})), pkRP, pkOrigin, old, "1.2.3.4", "ua")
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	first := login("")
	login("a cookie of no session")
	if len(told) != 0 {
		t.Fatalf("told %+v", told)
	}
	login(first.SessionSecret)
	if !slices.Equal(told, []Revoked{{Session: first.Session.PublicID}}) {
		t.Errorf("told %+v, want the replaced session %s", told, first.Session.PublicID)
	}
}

// ADR 0052: a session that ends with no action behind it takes its queued jobs with it: the
// fifth wrong code and the session cap. A cancel that fails does not keep the session.
func TestEndedSessionsCancelTheirJobs(t *testing.T) {
	for _, failing := range []bool{false, true} {
		e := newEnv(t)
		e.userWithSeed(1)
		var cancelled []string
		ran := 0
		e.s.CancelsJobs(jobCancellerFunc(func(_ context.Context, _ *sql.Tx, s []string, reason string) (func(), error) {
			if reason != SessionRevokedJobReason {
				t.Errorf("reason %q", reason)
			}
			if failing {
				return nil, errors.New("no")
			}
			cancelled = append(cancelled, s...)
			return func() { ran++ }, nil
		}))
		_, sess := e.newSession(1)
		for range MaxReauthFailures {
			_ = e.s.UseCode(ctx, sess.PublicID, "000000x")
		}
		if n := e.count(`SELECT count(*) FROM sessions`); n != 0 {
			t.Fatalf("failing %v: %d sessions left", failing, n)
		}
		if !failing && (!slices.Equal(cancelled, []string{sess.PublicID}) || ran != 1) {
			t.Errorf("fifth wrong code: cancelled %v, ran %d", cancelled, ran)
		}
		cancelled = nil
		var oldest Session
		for i := range MaxSessionsPerUser + 1 {
			e.clk.Add(time.Second)
			_, s := e.newSession(1)
			if i == 0 {
				oldest = s
			}
		}
		if n := e.count(`SELECT count(*) FROM sessions`); n != MaxSessionsPerUser {
			t.Fatalf("failing %v: %d sessions", failing, n)
		}
		if !failing && !slices.Equal(cancelled, []string{oldest.PublicID}) {
			t.Errorf("the cap: cancelled %v, want %s", cancelled, oldest.PublicID)
		}
	}
}
