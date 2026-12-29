package auth

import (
	"bytes"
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
	info, err := e.s.RegisterPasskey(ctx, 1, pkRP, pkOrigin, "key", reg(k.Register(opts.Challenge, pkGood)))
	if err != nil {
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
