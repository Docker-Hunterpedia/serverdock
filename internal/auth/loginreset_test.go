package auth

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth/webauthntest"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Plan 0055 D8. A reset kills the old login at once, also against a request that had passed
// its checks before the reset committed. Each call below gets what such a request holds (the
// session's id, the password hash it verified) after the reset is done.

func (e *env) request(name string) LoginResetArgs {
	e.t.Helper()
	_, hash, err := NewResetCode()
	if err != nil {
		e.t.Fatal(err)
	}
	return LoginResetArgs{Username: name, CodeHash: hash, RequestedAt: e.clk.Now().UnixNano()}
}

func (e *env) reset(name string) (code string) {
	e.t.Helper()
	code, hash, err := NewResetCode()
	if err != nil {
		e.t.Fatal(err)
	}
	res, err := e.s.ResetLogin(ctx, LoginResetArgs{Username: name, CodeHash: hash, RequestedAt: e.clk.Now().UnixNano()}, LoginResetHooks{})
	if err != nil || !res.Applied {
		e.t.Fatal(res, err)
	}
	return code
}

// newLogin is the number of things that could sign somebody in as the user.
func (e *env) newLogin(uid int64) (passkeys, recovery, pending int) {
	return e.count(`SELECT count(*) FROM passkeys WHERE user_id = ?`, uid), e.count(`SELECT count(*) FROM recovery_codes WHERE user_id = ?`, uid),
		e.count(`SELECT count(*) FROM users WHERE id = ? AND totp_pending_seed IS NOT NULL`, uid)
}

func TestResetBeatsPasswordChangeInFlight(t *testing.T) {
	a := newAEnv(t)
	verified := a.phcOf(a.uid)
	a.reset("admin")
	after := a.phcOf(a.uid)
	if _, _, err := a.s.ChangePassword(ctx, a.uid, verified, "$fake$thief", true); err == nil {
		t.Error("a password change that had verified the old password succeeded after the reset")
	}
	if a.phcOf(a.uid) != after {
		t.Error("the thief's password is back")
	}
}

func TestResetBeatsPasskeyRegistrationInFlight(t *testing.T) {
	a := newAEnv(t)
	opts, err := a.s.PasskeyBeginRegister(ctx, a.uid, pkRP)
	if err != nil {
		t.Fatal(err)
	}
	k := webauthntest.NewES256()
	a.reset("admin")
	if _, err := a.s.RegisterPasskey(ctx, a.uid, a.public, pkRP, pkOrigin, "thief", reg(k.Register(opts.Challenge, webauthntest.Opts{Origin: pkOrigin, RPID: pkRP}))); err == nil {
		t.Error("a passkey was added after the reset")
	}
	if n, _, _ := a.newLogin(a.uid); n != 0 {
		t.Error("passkeys:", n)
	}
}

func TestResetBeatsReenrolBeginInFlight(t *testing.T) {
	a := newAEnv(t)
	a.reset("admin")
	if _, err := a.s.ReenrollBegin(ctx, a.uid, a.public, "admin"); err == nil {
		t.Error("a new authenticator was started after the reset")
	}
	if _, _, pending := a.newLogin(a.uid); pending != 0 {
		t.Error("a pending seed is stored")
	}
}

func TestResetBeatsReenrolConfirmInFlight(t *testing.T) {
	a := newAEnv(t)
	en, err := a.s.ReenrollBegin(ctx, a.uid, a.public, "admin")
	if err != nil {
		t.Fatal(err)
	}
	seed := seedOf(t, en.Secret)
	a.reset("admin")
	if _, _, pending := a.newLogin(a.uid); pending != 0 {
		t.Error("the reset kept the half-done authenticator")
	}
	a.clk.Add(31e9)
	if _, _, err := a.s.ReenrollConfirm(ctx, a.uid, a.public, en.EnrollmentID, TOTPCode(seed, TOTPCounter(a.clk.Now())), "name", true); err == nil {
		t.Error("the thief's authenticator was put in place after the reset")
	}
}

// The same with the pending columns as a begin that lost the race would leave them.
func TestReenrolConfirmNeedsItsSession(t *testing.T) {
	a := newAEnv(t)
	en, err := a.s.ReenrollBegin(ctx, a.uid, a.public, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.st.W.Exec(`DELETE FROM sessions`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.s.ReenrollConfirm(ctx, a.uid, a.public, en.EnrollmentID, TOTPCode(seedOf(t, en.Secret), TOTPCounter(a.clk.Now())), "name", true); err == nil {
		t.Error("confirmed without a session")
	}
}

func TestResetBeatsRecoveryCodesInFlight(t *testing.T) {
	a := newAEnv(t)
	a.reset("admin")
	if codes, err := a.s.RegenerateRecoveryCodes(ctx, a.uid, a.public); err == nil || len(codes) != 0 {
		t.Error("new recovery codes after the reset")
	}
	if _, n, _ := a.newLogin(a.uid); n != 0 {
		t.Error("recovery codes:", n)
	}
}

func TestResetRefusesUnknownPerson(t *testing.T) {
	a := newAEnv(t)
	if _, err := a.s.ResetLogin(ctx, a.request("nobody"), LoginResetHooks{}); !errors.Is(err, ErrResetRefused) {
		t.Fatal(err)
	}
}

// complete runs the whole new login with a code.
func (e *env) complete(code, password string) (ResetComplete, JoinResult, error) {
	e.t.Helper()
	_, en, err := e.s.ResetBegin(ctx, code)
	if err != nil {
		return ResetComplete{}, JoinResult{}, err
	}
	in := ResetComplete{Code: code, EnrollmentID: en.EnrollmentID, Password: password, TOTP: TOTPCode(seedOf(e.t, en.Secret), TOTPCounter(e.clk.Now())),
		IPKey: "198.51.100.7", UserAgent: "ua", HostKind: "name"}
	res, err := e.s.ResetComplete(ctx, in)
	return in, res, err
}

const newPassword = "another long battery staple"

func TestResetEndsEverythingOfOnePersonOnly(t *testing.T) {
	a := newAEnvJobs(t, nil)
	p, other := a.somebody("alice"), a.somebody("bob")
	a.exec(`INSERT INTO passkeys (user_id, credential_id, public_key, algorithm, sign_count, user_handle, name, rp_id, created_at, aaguid) VALUES (?, x'01', x'02', -7, 0, x'03', 'k', 'r', 1, x'00'), (?, x'04', x'05', -7, 0, x'06', 'k', 'r', 1, x'00')`, p.id, other.id)
	a.exec(`INSERT INTO recovery_codes (user_id, hash) VALUES (?, x'0a'), (?, x'0b')`, p.id, other.id)
	a.exec(`INSERT INTO auth_known_ips (user_id, ip_key, last_ok_at) VALUES (?, 'x', 1), (?, 'x', 1)`, p.id, other.id)
	a.exec(`INSERT INTO terminal_sessions (public_id, kind, user_id, session_ref, target, state, created_at) VALUES ('aaaaaaaaaaaaaaaaaaaaaaaa', 'host', ?, ?, 'ops', 'waiting', 1), ('bbbbbbbbbbbbbbbbbbbbbbbb', 'host', ?, ?, 'ops', 'waiting', 1)`, p.id, p.public, other.id, other.public)
	var revoked []Revoked
	a.s.OnRevoked(func(r Revoked) { revoked = append(revoked, r) })
	before := a.phcOf(p.id)
	recorded := 0
	in := a.request("alice")
	res, err := a.s.ResetLogin(ctx, in, LoginResetHooks{Jobs: personJobs{jobs.NewStore(a.st, a.clk.Now)}, Stopped: true,
		Record: func(context.Context, *sql.Tx, int64, string, int64) error { recorded++; return nil }})
	if err != nil || !res.Applied || res.Username != "alice" || res.TokensRevoked != 1 || res.PasskeysDeleted != 1 || res.SessionsDeleted < 1 {
		t.Fatalf("%+v %v", res, err)
	}
	for _, table := range []string{"sessions", "auth_pending", "passkeys", "recovery_codes", "auth_known_ips"} {
		if n := a.count(`SELECT count(*) FROM `+table+` WHERE user_id = ?`, p.id); n != 0 {
			t.Errorf("%s of alice: %d", table, n)
		}
		if n := a.count(`SELECT count(*) FROM `+table+` WHERE user_id = ?`, other.id); n == 0 {
			t.Errorf("%s of bob are gone", table)
		}
	}
	if a.count(`SELECT count(*) FROM api_tokens WHERE user_id = ? AND revoked_at IS NULL`, p.id) != 0 || a.count(`SELECT count(*) FROM api_tokens WHERE user_id = ? AND revoked_at IS NULL`, other.id) != 1 {
		t.Error("tokens")
	}
	if a.state(p.queued) != "cancelled" || a.state(p.byTok) != "cancelled" || a.state(p.running) != "stopping" || a.state(other.queued) != "queued" {
		t.Error("jobs")
	}
	if a.count(`SELECT count(*) FROM terminal_sessions WHERE state = 'ended' AND user_id = ?`, p.id) != 1 || a.count(`SELECT count(*) FROM terminal_sessions WHERE state = 'ended' AND user_id = ?`, other.id) != 0 {
		t.Error("terminals")
	}
	if a.phcOf(p.id) == before || a.phcOf(p.id) == "" || a.count(`SELECT count(*) FROM users WHERE id = ? AND totp_confirmed_at IS NOT NULL AND password_changed_at = ? AND scope = 'write'`, p.id, a.clk.Now().Unix()) != 1 {
		t.Error("the account row")
	}
	if ok, err := a.s.hasher.Verify(ctx, a.phcOf(p.id), goodPassword); ok || err != nil {
		t.Error("the old password, or a hash that is not well formed:", ok, err)
	}
	if len(revoked) != 1 || revoked[0].User != p.id || recorded != 1 {
		t.Error(revoked, recorded)
	}
}

func TestResetOfTheOnlyAdminKeepsSetupClosed(t *testing.T) {
	a := newAEnv(t)
	code := a.reset("admin")
	if ok, err := a.s.AdminExists(ctx); err != nil || !ok {
		t.Fatal("first-run setup opened:", ok, err)
	}
	if info, err := a.s.PrepareSetup(ctx); err != nil || info != nil {
		t.Fatal("a setup token was written:", info, err)
	}
	a.exec(`UPDATE users SET setup_ip = '203.0.113.9', setup_at = 1700000000`)
	a.clk.Add(time.Minute)
	_, res, err := a.complete(code, newPassword)
	if err != nil || res.Username != "admin" || len(res.RecoveryCodes) != 10 || res.SessionSecret == "" {
		t.Fatal(res, err)
	}
	if a.count(`SELECT count(*) FROM users WHERE id = ? AND scope = 'admin' AND setup_ip = '203.0.113.9' AND setup_at = 1700000000`, a.uid) != 1 {
		t.Error("role or setup columns changed")
	}
	if ok, err := a.s.hasher.Verify(ctx, a.phcOf(a.uid), newPassword); !ok || err != nil {
		t.Error(ok, err)
	}
	if _, _, err := a.s.ResetBegin(ctx, code); !errors.Is(err, ErrResetInvalid) {
		t.Error("a used code:", err)
	}
}

// What a request that was running during the reset added is gone when the new login is made.
func TestResetCompleteEndsAccessAgain(t *testing.T) {
	a := newAEnv(t)
	code := a.reset("admin")
	a.sessionOf(a.uid)
	a.exec(`INSERT INTO passkeys (user_id, credential_id, public_key, algorithm, sign_count, user_handle, name, rp_id, created_at, aaguid) VALUES (?, x'01', x'02', -7, 0, x'03', 'k', 'r', 1, x'00')`, a.uid)
	a.exec(`INSERT INTO api_tokens (user_id, name, prefix, hash, scope, created_at, expires_at) VALUES (?, 'late', 'abcdefgh', x'09', 'admin', 1, 9999999999)`, a.uid)
	if _, _, err := a.complete(code, newPassword); err != nil {
		t.Fatal(err)
	}
	if a.count(`SELECT count(*) FROM sessions`) != 1 || a.count(`SELECT count(*) FROM passkeys`) != 0 || a.count(`SELECT count(*) FROM api_tokens WHERE revoked_at IS NULL`) != 0 {
		t.Error("access that was added during the reset is left")
	}
}

func TestResetCodeExpiresAnHourAfterTheRequest(t *testing.T) {
	a := newAEnv(t)
	code, hash, _ := NewResetCode()
	asked := a.clk.Now()
	a.clk.Add(50 * time.Minute) // carried out late
	if res, err := a.s.ResetLogin(ctx, LoginResetArgs{Username: "admin", CodeHash: hash, RequestedAt: asked.UnixNano()}, LoginResetHooks{}); err != nil || !res.Applied {
		t.Fatal(res, err)
	}
	a.clk.Add(10 * time.Minute)
	if _, _, err := a.s.ResetBegin(ctx, code); !errors.Is(err, ErrResetInvalid) {
		t.Error("an expired code:", err)
	}
	if ok, _ := a.s.hasher.Verify(ctx, a.phcOf(a.uid), goodPassword); ok {
		t.Error("the old login came back")
	}
}

func TestResetRefusesOldFutureAndOlderRequests(t *testing.T) {
	a := newAEnv(t)
	for name, at := range map[string]time.Duration{"old": -61 * time.Minute, "future": 2 * time.Minute} {
		in := a.request("admin")
		in.RequestedAt = a.clk.Now().Add(at).UnixNano()
		if _, err := a.s.ResetLogin(ctx, in, LoginResetHooks{}); !errors.Is(err, ErrResetRefused) {
			t.Error(name, err)
		}
	}
	older := a.request("admin")
	a.clk.Add(time.Second)
	code := a.reset("admin")
	if res, err := a.s.ResetLogin(ctx, older, LoginResetHooks{}); err != nil || res.Applied {
		t.Error("an older request replaced a newer one:", res, err)
	}
	if _, _, err := a.s.ResetBegin(ctx, code); err != nil {
		t.Error(err)
	}
}

// A request file that could not be removed replays: it changes nothing, also after the code
// was used.
func TestResetReplayIsNothing(t *testing.T) {
	a := newAEnv(t)
	code, hash, _ := NewResetCode()
	in := LoginResetArgs{Username: "admin", CodeHash: hash, RequestedAt: a.clk.Now().UnixNano()}
	if _, err := a.s.ResetLogin(ctx, in, LoginResetHooks{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.complete(code, newPassword); err != nil {
		t.Fatal(err)
	}
	phc := a.phcOf(a.uid)
	if res, err := a.s.ResetLogin(ctx, in, LoginResetHooks{}); err != nil || res.Applied || a.phcOf(a.uid) != phc {
		t.Fatal("replayed:", res, err)
	}
	if _, _, err := a.s.ResetBegin(ctx, code); !errors.Is(err, ErrResetInvalid) {
		t.Fatal("the used code works again:", err)
	}
}

func TestResetOnlyOneCompletionWins(t *testing.T) {
	a := newAEnv(t)
	code := a.reset("admin")
	_, en, err := a.s.ResetBegin(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	in := ResetComplete{Code: code, EnrollmentID: en.EnrollmentID, Password: newPassword, TOTP: TOTPCode(seedOf(t, en.Secret), TOTPCounter(a.clk.Now()))}
	var wg sync.WaitGroup
	var won atomic.Int32
	for range 20 {
		wg.Go(func() {
			if _, err := a.s.ResetComplete(ctx, in); err == nil {
				won.Add(1)
			} else if !errors.Is(err, ErrResetInvalid) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Fatal(won.Load(), "completions")
	}
}

// An outstanding code ends with a sign-out, a role change and a removal; an admin reset
// deletes every one.
func TestResetCodeEndsWithWhatTakesAccessAway(t *testing.T) {
	for name, do := range map[string]func(a *aenv, id int64) error{
		"sign out": func(a *aenv, id int64) error { return a.s.SignOutPerson(ctx, a.uid, a.public, id, nil) },
		"role change": func(a *aenv, id int64) error {
			_, err := a.s.SetRole(ctx, a.uid, a.public, id, actions.RoleAdmin, nil)
			return err
		},
		"removal":     func(a *aenv, id int64) error { return a.s.Remove(ctx, a.uid, a.public, id, "alice", nil) },
		"admin reset": func(a *aenv, _ int64) error { _, err := a.s.AdminReset(ctx, false); return err },
	} {
		t.Run(name, func(t *testing.T) {
			a := newAEnv(t)
			a.t = t
			id, _ := a.member("alice")
			code := a.reset("alice")
			if err := do(a, id); err != nil {
				t.Fatal(err)
			}
			if _, _, err := a.s.ResetBegin(ctx, code); !errors.Is(err, ErrResetInvalid) {
				t.Error("the code still works:", err)
			}
		})
	}
}

// A reset made while the clock was wrong does not block the resets after it (plan 0055).
func TestResetAfterTheClockWasAheadStillWorks(t *testing.T) {
	a := newAEnv(t)
	a.clk.Add(72 * time.Hour)
	if res, err := a.s.ResetLogin(ctx, a.request("admin"), LoginResetHooks{}); err != nil || !res.Applied {
		t.Fatal(res, err)
	}
	a.clk.Add(-72 * time.Hour)
	code, hash, err := NewResetCode()
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.s.ResetLogin(ctx, LoginResetArgs{Username: "admin", CodeHash: hash, RequestedAt: a.clk.Now().UnixNano()}, LoginResetHooks{})
	if err != nil || !res.Applied {
		t.Fatal("blocked by the row of the wrong clock:", res, err)
	}
	if _, _, err := a.s.ResetBegin(ctx, code); err != nil {
		t.Fatal(err)
	}
}
