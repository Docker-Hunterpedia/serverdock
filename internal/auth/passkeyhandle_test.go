package auth

import (
	"bytes"
	"database/sql"
	"errors"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/auth/webauthntest"
)

var pkGood = webauthntest.Opts{Origin: pkOrigin, RPID: pkRP}

// begin starts a registration for user 1 and gives k the handle the browser is sent.
func (e *env) begin(k *webauthntest.Key) PasskeyCreation {
	e.t.Helper()
	opts, err := e.s.PasskeyBeginRegister(ctx, 1, pkRP)
	if err != nil {
		e.t.Fatal(err)
	}
	keep(k, opts)
	return opts
}

func (e *env) finish(k *webauthntest.Key, opts PasskeyCreation) PasskeyInfo {
	e.t.Helper()
	info, err := e.s.RegisterPasskey(ctx, 1, e.sessionOf(1), pkRP, pkOrigin, "key", reg(k.Register(opts.Challenge, pkGood)))
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.st.W.Exec(`DELETE FROM sessions WHERE public_id LIKE 'test-session-%'`); err != nil {
		e.t.Fatal(err)
	}
	return info
}

func (e *env) signInWith(k *webauthntest.Key) error {
	e.t.Helper()
	_, err := e.s.PasskeyLogin(ctx, asr(k.Assert(e.loginChallenge(), pkGood)), pkRP, pkOrigin, "", "1.2.3.4", "ua")
	return err
}

func (e *env) secondFactorWith(k *webauthntest.Key) error {
	e.t.Helper()
	pending, err := e.s.CreatePending(ctx, 1, "1.2.3.4")
	if err != nil {
		e.t.Fatal(err)
	}
	req, err := e.s.PasskeyBeginSecondFactor(ctx, 1, pkRP)
	if err != nil {
		e.t.Fatal(err)
	}
	_, err = e.s.CompleteLogin(ctx, LoginInput{PendingSecret: pending, Passkey: ptr(asr(k.Assert(req.Challenge, pkGood))), PasskeyRPID: pkRP, PasskeyOrigin: pkOrigin, IPKey: "1.2.3.4"})
	return err
}

func (e *env) works(what string, k *webauthntest.Key) {
	e.t.Helper()
	if err := e.signInWith(k); err != nil {
		e.t.Errorf("%s: passkey-only sign-in: %v", what, err)
	}
	if err := e.secondFactorWith(k); err != nil {
		e.t.Errorf("%s: second factor: %v", what, err)
	}
}

func (e *env) stored(id int64) []byte {
	e.t.Helper()
	var h []byte
	if err := e.st.R.QueryRowContext(ctx, `SELECT user_handle FROM passkeys WHERE id = ?`, id).Scan(&h); err != nil {
		e.t.Fatal(err)
	}
	return h
}

// The authenticator keeps the handle it was sent and returns it at every sign-in, so exactly
// that one must be stored: for the first passkey, the next ones, and the first after all were removed.
func TestPasskeyHandleIsTheOneThatWasSent(t *testing.T) {
	e := newEnv(t)
	e.userWithSeed(1)
	first, second := webauthntest.NewES256(), webauthntest.NewES256()
	a := e.finish(first, e.begin(first))
	e.works("first", first)
	b := e.finish(second, e.begin(second))
	e.works("second", second)
	e.works("first, after the second", first)
	if !bytes.Equal(first.UserHandle, second.UserHandle) || !bytes.Equal(e.stored(b.ID), second.UserHandle) {
		t.Error("the second passkey has another handle than the first")
	}
	for _, id := range []int64{a.ID, b.ID} {
		if _, err := e.s.RemovePasskey(ctx, 1, id); err != nil {
			t.Fatal(err)
		}
	}
	again := webauthntest.NewES256()
	e.finish(again, e.begin(again))
	e.works("first after all were removed", again)
}

// Registrations that overlap each store the handle that went out with their own challenge.
func TestPasskeyOverlappingRegistrations(t *testing.T) {
	e := newEnv(t)
	e.userWithSeed(1)
	a, b := webauthntest.NewES256(), webauthntest.NewES256()
	oa, ob := e.begin(a), e.begin(b)
	if bytes.Equal(a.UserHandle, b.UserHandle) {
		t.Error("two first registrations got one handle: a password manager would replace the first passkey")
	}
	ib := e.finish(b, ob) // the later one is saved first
	ia := e.finish(a, oa)
	if !bytes.Equal(e.stored(ia.ID), a.UserHandle) || !bytes.Equal(e.stored(ib.ID), b.UserHandle) {
		t.Error("a row holds the handle of another registration")
	}
	e.works("begun first", a)
	e.works("begun second", b)
	c, d := webauthntest.NewES256(), webauthntest.NewES256() // now with passkeys there
	oc, od := e.begin(c), e.begin(d)
	e.finish(c, oc)
	e.finish(d, od)
	e.works("third", c)
	e.works("fourth", d)
}

// The check of the handle stays, in both ways to sign in. An authenticator that sends none is
// accepted: the credential id already names the account.
func TestPasskeyWrongHandleRefusedNoneAccepted(t *testing.T) {
	e := newEnv(t)
	e.userWithSeed(1)
	k := webauthntest.NewES256()
	e.finish(k, e.begin(k))
	right := k.UserHandle
	k.UserHandle = []byte("someone-else-123")
	if err := e.signInWith(k); !errors.Is(err, ErrPasskeyInvalid) {
		t.Errorf("passkey-only with a wrong handle: %v", err)
	}
	if err := e.secondFactorWith(k); !errors.Is(err, ErrBadCode) {
		t.Errorf("second factor with a wrong handle: %v", err)
	}
	k.UserHandle = nil
	e.works("no handle", k)
	k.UserHandle = right
	e.works("the right handle again", k)
}

// old makes the row of a passkey what it was before ADR 0057: a wrong handle, marked by the migration.
func (e *env) old(id int64, handle string) {
	e.t.Helper()
	if _, err := e.st.W.ExecContext(ctx, `UPDATE passkeys SET user_handle = ?, handle_unsure = 1 WHERE id = ?`, []byte(handle), id); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) unsure(id int64) int {
	e.t.Helper()
	return e.count(`SELECT handle_unsure FROM passkeys WHERE id = ?`, id)
}

// A passkey saved before the fix signs in: its handle is settled once, in both ways to sign in.
func TestPasskeySavedBeforeTheFixIsSettledOnce(t *testing.T) {
	for name, signIn := range map[string]func(*env, *webauthntest.Key) error{"passkey-only": (*env).signInWith, "second factor": (*env).secondFactorWith} {
		e := newEnv(t)
		e.userWithSeed(1)
		k := webauthntest.NewES256()
		info := e.finish(k, e.begin(k))
		if e.unsure(info.ID) != 0 {
			t.Errorf("%s: a new passkey is marked", name)
		}
		e.old(info.ID, "a-wrong-one-0123")
		right := k.UserHandle
		k.UserHandle = nil // no handle: nothing is learned, so the mark stays
		if err := signIn(e, k); err != nil || e.unsure(info.ID) != 1 {
			t.Errorf("%s without a handle: %v, mark %d", name, err, e.unsure(info.ID))
		}
		k.UserHandle = right
		if err := signIn(e, k); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if !bytes.Equal(e.stored(info.ID), right) || e.unsure(info.ID) != 0 {
			t.Errorf("%s: the handle was not settled", name)
		}
		k.UserHandle = []byte("another-one-0123")
		if err := signIn(e, k); err == nil || !bytes.Equal(e.stored(info.ID), right) {
			t.Errorf("%s: settled a second time: %v", name, err)
		}
		k.UserHandle = right
		e.works(name+", afterwards", k)
	}
}

// Nothing is settled unless every other check passes, and never to somebody else's handle.
func TestPasskeyHandleIsNotSettledByARefusedSignIn(t *testing.T) {
	e := newEnv(t)
	e.userWithSeed(1)
	e.user(2)
	k := webauthntest.NewES256()
	info := e.finish(k, e.begin(k))
	const wrong = "a-wrong-one-0123"
	e.old(info.ID, wrong)
	right := k.UserHandle
	if _, err := e.st.W.ExecContext(ctx, `UPDATE passkeys SET sign_count = 5 WHERE id = ?`, info.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.W.ExecContext(ctx, `INSERT INTO passkeys(user_id, credential_id, public_key, algorithm, aaguid, user_handle, name, rp_id, created_at)
		SELECT 2, x'01', public_key, algorithm, aaguid, ?, 'bob', rp_id, 1 FROM passkeys WHERE id = ?`, []byte("the-handle-of-b0"), info.ID); err != nil {
		t.Fatal(err)
	}
	k.Counter = 10
	try := func(name string, h []byte, o webauthntest.Opts, change func(*PasskeyAssertion), reason string) {
		t.Helper()
		k.UserHandle = h
		a := asr(k.Assert(e.loginChallenge(), o))
		if change != nil {
			change(&a)
		}
		_, err := e.s.PasskeyLogin(ctx, a, pkRP, pkOrigin, "", "1.2.3.4", "ua")
		if err == nil || PasskeyRefusalReason(err) != reason {
			t.Errorf("%s: %v (%q), want %q", name, err, PasskeyRefusalReason(err), reason)
		}
		if string(e.stored(info.ID)) != wrong || e.unsure(info.ID) != 1 {
			t.Errorf("%s: the handle changed", name)
		}
	}
	try("bad signature", right, pkGood, func(a *PasskeyAssertion) { a.Signature = a.Signature[:len(a.Signature)-4] + "AAAA" }, "signature")
	try("no user verification", right, webauthntest.Opts{Origin: pkOrigin, RPID: pkRP, Flags: webauthntest.UP}, nil, "user_verification")
	try("no user presence", right, webauthntest.Opts{Origin: pkOrigin, RPID: pkRP, Flags: webauthntest.UV}, nil, "user_presence")
	try("wrong RP ID", right, webauthntest.Opts{Origin: pkOrigin, RPID: "example.com"}, nil, "rp_id")
	try("wrong origin", right, webauthntest.Opts{Origin: "https://evil.example.com", RPID: pkRP}, nil, "client_data")
	try("a short handle", []byte("short"), pkGood, nil, "user_handle")
	try("a long handle", bytes.Repeat([]byte("x"), 17), pkGood, nil, "user_handle")
	try("the handle of another account", []byte("the-handle-of-b0"), pkGood, nil, "user_handle")
	k.Counter = 1
	try("the counter went back", right, pkGood, nil, "counter")
	k.Counter = 10
	// The same as the second factor.
	used := ""
	for _, c := range []struct {
		name, reason string
		user         int64
		change       func(*PasskeyAssertion)
	}{
		{"bad signature", "signature", 1, func(a *PasskeyAssertion) { a.Signature = a.Signature[:len(a.Signature)-4] + "AAAA" }},
		{"somebody else's passkey", "other_user", 2, nil},
		{"a used challenge", "challenge", 1, nil},
	} {
		pending, err := e.s.CreatePending(ctx, c.user, "1.2.3.4")
		if err != nil {
			t.Fatal(err)
		}
		req, err := e.s.PasskeyBeginSecondFactor(ctx, c.user, pkRP)
		if err != nil {
			t.Fatal(err)
		}
		if c.reason == "challenge" {
			req.Challenge = used
		}
		used = req.Challenge
		k.UserHandle = right
		a := asr(k.Assert(req.Challenge, pkGood))
		if c.change != nil {
			c.change(&a)
		}
		_, err = e.s.CompleteLogin(ctx, LoginInput{PendingSecret: pending, Passkey: &a, PasskeyRPID: pkRP, PasskeyOrigin: pkOrigin, IPKey: "1.2.3.4"})
		if !errors.Is(err, ErrBadCode) || PasskeyRefusalReason(err) != c.reason {
			t.Errorf("second factor, %s: %v (%q)", c.name, err, PasskeyRefusalReason(err))
		}
		if string(e.stored(info.ID)) != wrong || e.unsure(info.ID) != 1 {
			t.Errorf("second factor, %s: the handle changed", c.name)
		}
	}
	if n := e.count(`SELECT count(*) FROM sessions`); n != 0 {
		t.Errorf("%d sessions from refused passkeys", n)
	}
	k.Counter = 10
	k.UserHandle = right
	if err := e.signInWith(k); err != nil || !bytes.Equal(e.stored(info.ID), right) {
		t.Errorf("after the refusals: %v", err)
	}
}

// Two sign-ins that were checked at the same moment: the second finds the handle settled.
func TestPasskeyHandleSettledBesideAnotherSignIn(t *testing.T) {
	e := newEnv(t)
	e.userWithSeed(1)
	k := webauthntest.NewES256()
	info := e.finish(k, e.begin(k))
	e.old(info.ID, "a-wrong-one-0123")
	record := func(h []byte) error {
		return e.s.write(ctx, func(tx *sql.Tx) error { return passkeyUse{id: info.ID, userID: 1, settle: h}.record(ctx, tx, 1) })
	}
	for range 2 {
		if err := record(k.UserHandle); err != nil {
			t.Fatal(err)
		}
	}
	if err := record([]byte("another-one-0123")); !errors.Is(err, ErrPasskeyInvalid) || !bytes.Equal(e.stored(info.ID), k.UserHandle) {
		t.Errorf("another handle beside it: %v", err)
	}
}

// Every refusal has the same text and is the same error, whatever the reason.
func TestPasskeyRefusalsLookTheSame(t *testing.T) {
	for _, r := range []passkeyRefusal{refusedMalformed, refusedClientData, refusedCredential, refusedOtherUser, refusedRPID, refusedPresence, refusedVerified, refusedSignature, refusedHandle, refusedAccount} {
		if !errors.Is(r, ErrPasskeyInvalid) || r.Error() != ErrPasskeyInvalid.Error() || PasskeyRefusalReason(&PasskeyLoginError{Err: r}) != string(r) {
			t.Errorf("%q", string(r))
		}
	}
}
