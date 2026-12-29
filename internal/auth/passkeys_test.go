package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth/webauthntest"
)

const (
	pkRP     = "panel.example.com"
	pkOrigin = "https://panel.example.com"
)

func reg(r webauthntest.Registration) PasskeyRegistration {
	return PasskeyRegistration{CredentialID: r.CredentialID, ClientDataJSON: r.ClientDataJSON, AuthenticatorData: r.AuthenticatorData,
		PublicKey: r.PublicKey, Algorithm: r.Algorithm, Transports: r.Transports, AttestationObject: r.AttestationObject}
}

func asr(a webauthntest.Assertion) PasskeyAssertion {
	return PasskeyAssertion{CredentialID: a.CredentialID, ClientDataJSON: a.ClientDataJSON, AuthenticatorData: a.AuthenticatorData, Signature: a.Signature, UserHandle: a.UserHandle}
}

// enrolPasskey registers k for user 1 on pkRP and returns the stored info.
func (e *env) enrolPasskey(k *webauthntest.Key) PasskeyInfo {
	e.t.Helper()
	opts, err := e.s.PasskeyBeginRegister(ctx, 1, pkRP)
	if err != nil {
		e.t.Fatal(err)
	}
	info, err := e.s.RegisterPasskey(ctx, 1, e.sessionOf(1), pkRP, pkOrigin, "laptop", reg(k.Register(opts.Challenge, webauthntest.Opts{Origin: pkOrigin, RPID: pkRP})))
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.st.W.Exec(`DELETE FROM sessions WHERE public_id LIKE 'test-session-%'`); err != nil {
		e.t.Fatal(err)
	}
	keep(k, opts)
	return info
}

// keep gives the key the user handle the browser was sent, as a real authenticator does:
// it never sees what the server stores.
func keep(k *webauthntest.Key, opts PasskeyCreation) {
	h, err := b64(opts.UserHandle, maxUserHandle)
	if err != nil || len(h) == 0 {
		panic("no user handle in the options")
	}
	k.UserHandle = h
}

func (e *env) loginChallenge() string {
	e.t.Helper()
	r, err := e.s.PasskeyBeginLogin(pkRP, "1.2.3.4")
	if err != nil {
		e.t.Fatal(err)
	}
	return r.Challenge
}

func TestPasskeyOriginOnlyOnThePanelDomain(t *testing.T) {
	for _, c := range []struct {
		host, panel, rp, origin string
		ok                      bool
	}{
		{"panel.example.com", "panel.example.com", pkRP, pkOrigin, true},
		{"Panel.Example.com.", "panel.example.com", pkRP, pkOrigin, true},
		{"panel.example.com:443", "panel.example.com", pkRP, pkOrigin, true},
		{"panel.example.com:8443", "panel.example.com", pkRP, "https://panel.example.com:8443", true},
		{"panel.example.com:x", "panel.example.com", "", "", false},
		{"203.0.113.7", "panel.example.com", "", "", false},
		{"[2001:db8::1]", "panel.example.com", "", "", false},
		{"localhost", "panel.example.com", "", "", false},
		{"other.example.com", "panel.example.com", "", "", false},
		{"panel.example.com", "", "", "", false},
	} {
		rp, origin, ok := PasskeyOrigin(c.host, c.panel)
		if rp != c.rp || origin != c.origin || ok != c.ok {
			t.Errorf("PasskeyOrigin(%q, %q) = %q %q %v", c.host, c.panel, rp, origin, ok)
		}
	}
}

func TestPasskeyRegisterAndSignInBothAlgorithms(t *testing.T) {
	for _, k := range []*webauthntest.Key{webauthntest.NewES256(), webauthntest.NewEd25519()} {
		e := newEnv(t)
		e.user(1)
		info := e.enrolPasskey(k)
		if !info.UsableHere || info.Name != "laptop" || len(info.Transports) != 1 || info.Transports[0] != "internal" {
			t.Fatalf("info %+v (unknown transports must be dropped)", info)
		}
		res, err := e.s.PasskeyLogin(ctx, asr(k.Assert(e.loginChallenge(), webauthntest.Opts{Origin: pkOrigin, RPID: pkRP})), pkRP, pkOrigin, "", "1.2.3.4", "ua")
		if err != nil || res.SessionSecret == "" || res.Session.UserID != 1 {
			t.Fatalf("alg %d: %+v %v", k.Alg, res, err)
		}
		if n := e.count(`SELECT count(*) FROM passkeys WHERE last_used_at IS NOT NULL AND sign_count = ?`, k.Counter); n != 1 {
			t.Errorf("counter and last use not recorded: %d", n)
		}
		list, _ := e.s.ListPasskeys(ctx, 1, "other.example.com")
		if len(list) != 1 || list[0].UsableHere || list[0].LastUsedAt == nil {
			t.Errorf("listed for another panel domain: %+v", list)
		}
	}
}

func TestPasskeyRefusals(t *testing.T) {
	e := newEnv(t)
	e.user(1)
	k := webauthntest.NewES256()
	e.enrolPasskey(k)
	login := func(a webauthntest.Assertion, rp, origin string) error {
		_, err := e.s.PasskeyLogin(ctx, asr(a), rp, origin, "", "1.2.3.4", "ua")
		return err
	}
	good := webauthntest.Opts{Origin: pkOrigin, RPID: pkRP}
	cases := []struct {
		name string
		a    func() webauthntest.Assertion
		rp   string
		want error
	}{
		{"wrong origin", func() webauthntest.Assertion {
			return k.Assert(e.loginChallenge(), webauthntest.Opts{Origin: "https://evil.example.com", RPID: pkRP})
		}, pkRP, ErrPasskeyInvalid},
		{"wrong RP ID hash", func() webauthntest.Assertion {
			return k.Assert(e.loginChallenge(), webauthntest.Opts{Origin: pkOrigin, RPID: "example.com"})
		}, pkRP, ErrPasskeyInvalid},
		{"create type on get", func() webauthntest.Assertion {
			return k.Assert(e.loginChallenge(), webauthntest.Opts{Origin: pkOrigin, RPID: pkRP, Type: "webauthn.create"})
		}, pkRP, ErrPasskeyInvalid},
		{"no user verification", func() webauthntest.Assertion {
			return k.Assert(e.loginChallenge(), webauthntest.Opts{Origin: pkOrigin, RPID: pkRP, Flags: webauthntest.UP})
		}, pkRP, ErrPasskeyInvalid},
		{"unknown challenge", func() webauthntest.Assertion { return k.Assert("bm90LWEtY2hhbGxlbmdl", good) }, pkRP, ErrPasskeyChallenge},
		{"registered for another RP", func() webauthntest.Assertion {
			return k.Assert(e.loginChallenge(), good)
		}, "other.example.com", ErrPasskeyChallenge},
		{"unknown credential", func() webauthntest.Assertion { return webauthntest.NewES256().Assert(e.loginChallenge(), good) }, pkRP, ErrPasskeyInvalid},
		{"tampered signature", func() webauthntest.Assertion {
			a := k.Assert(e.loginChallenge(), good)
			a.Signature = a.Signature[:len(a.Signature)-4] + "AAAA"
			return a
		}, pkRP, ErrPasskeyInvalid},
		{"wrong user handle", func() webauthntest.Assertion {
			saved := k.UserHandle
			k.UserHandle = []byte("someone-else-123")
			defer func() { k.UserHandle = saved }()
			return k.Assert(e.loginChallenge(), good)
		}, pkRP, ErrPasskeyInvalid},
	}
	for _, c := range cases {
		if err := login(c.a(), c.rp, pkOrigin); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	// Off the panel domain nothing works at all.
	if _, err := e.s.PasskeyBeginLogin("", "1.2.3.4"); !errors.Is(err, ErrPasskeyUnavailable) {
		t.Errorf("no panel domain: %v", err)
	}
	if n := e.count(`SELECT count(*) FROM sessions`); n != 0 {
		t.Errorf("%d sessions minted by refused passkeys", n)
	}
}

func TestPasskeyChallengeIsSingleUseAndExpires(t *testing.T) {
	e := newEnv(t)
	e.user(1)
	k := webauthntest.NewES256()
	e.enrolPasskey(k)
	good := webauthntest.Opts{Origin: pkOrigin, RPID: pkRP}
	chal := e.loginChallenge()
	a := k.Assert(chal, good)
	if _, err := e.s.PasskeyLogin(ctx, asr(a), pkRP, pkOrigin, "", "1.2.3.4", "ua"); err != nil {
		t.Fatal(err)
	}
	// The same response again: the challenge is gone (a replay).
	if _, err := e.s.PasskeyLogin(ctx, asr(a), pkRP, pkOrigin, "", "1.2.3.4", "ua"); !errors.Is(err, ErrPasskeyChallenge) {
		t.Errorf("replay: %v", err)
	}
	// A failed attempt uses the challenge up too.
	chal = e.loginChallenge()
	bad := k.Assert(chal, webauthntest.Opts{Origin: pkOrigin, RPID: pkRP, Flags: webauthntest.UP})
	_, _ = e.s.PasskeyLogin(ctx, asr(bad), pkRP, pkOrigin, "", "1.2.3.4", "ua")
	if _, err := e.s.PasskeyLogin(ctx, asr(k.Assert(chal, good)), pkRP, pkOrigin, "", "1.2.3.4", "ua"); !errors.Is(err, ErrPasskeyChallenge) {
		t.Errorf("challenge reused after a failure: %v", err)
	}
	// Expiry.
	chal = e.loginChallenge()
	e.clk.Add(PasskeyChallengeTTL + time.Second)
	if _, err := e.s.PasskeyLogin(ctx, asr(k.Assert(chal, good)), pkRP, pkOrigin, "", "1.2.3.4", "ua"); !errors.Is(err, ErrPasskeyChallenge) {
		t.Errorf("expired challenge: %v", err)
	}
	// A registration challenge cannot be used to sign in, nor the reverse.
	opts, _ := e.s.PasskeyBeginRegister(ctx, 1, pkRP)
	if _, err := e.s.PasskeyLogin(ctx, asr(k.Assert(opts.Challenge, good)), pkRP, pkOrigin, "", "1.2.3.4", "ua"); !errors.Is(err, ErrPasskeyChallenge) {
		t.Errorf("register challenge used for sign-in: %v", err)
	}
}

func TestPasskeyChallengeCap(t *testing.T) {
	e := newEnv(t)
	// One client holds at most maxLoginPerClient live sign-in challenges.
	for i := 0; i < maxLoginPerClient; i++ {
		if _, err := e.s.PasskeyBeginLogin(pkRP, "9.9.9.9"); err != nil {
			t.Fatal(i, err)
		}
	}
	if _, err := e.s.PasskeyBeginLogin(pkRP, "9.9.9.9"); !errors.Is(err, ErrPasskeyBusy) {
		t.Fatalf("over the per-client cap: %v", err)
	}
	// Many clients fill the sign-in room, never the room of the other purposes (L2).
	for i := maxLoginPerClient; i < maxLiveChallenges; i++ {
		if _, err := e.s.PasskeyBeginLogin(pkRP, fmt.Sprintf("10.0.0.%d", i)); err != nil {
			t.Fatal(i, err)
		}
	}
	if _, err := e.s.PasskeyBeginLogin(pkRP, "10.1.1.1"); !errors.Is(err, ErrPasskeyBusy) {
		t.Fatalf("over the sign-in cap: %v", err)
	}
	if _, err := e.s.passkeyChallenges.issue(e.s.now(), PurposeRegister, 1, pkRP, "", nil); err != nil {
		t.Fatalf("a full sign-in room blocked a registration: %v", err)
	}
	e.clk.Add(PasskeyChallengeTTL)
	if _, err := e.s.PasskeyBeginLogin(pkRP, "9.9.9.9"); err != nil {
		t.Fatalf("expired entries are pruned on insert: %v", err)
	}
}

func TestPasskeyCounterRegressionRefused(t *testing.T) {
	e := newEnv(t)
	e.user(1)
	k := webauthntest.NewES256()
	e.enrolPasskey(k)
	good := webauthntest.Opts{Origin: pkOrigin, RPID: pkRP}
	for i := 0; i < 2; i++ {
		if _, err := e.s.PasskeyLogin(ctx, asr(k.Assert(e.loginChallenge(), good)), pkRP, pkOrigin, "", "1.2.3.4", "ua"); err != nil {
			t.Fatal(err)
		}
	}
	one := uint32(1)
	_, err := e.s.PasskeyLogin(ctx, asr(k.Assert(e.loginChallenge(), webauthntest.Opts{Origin: pkOrigin, RPID: pkRP, Counter: &one})), pkRP, pkOrigin, "", "1.2.3.4", "ua")
	var le *PasskeyLoginError
	if !errors.Is(err, ErrPasskeyCounter) || !errors.As(err, &le) || le.UserID != 1 {
		t.Fatalf("regression: %v", err)
	}
	// The passkey stays registered (plan 0013 D6) and a growing counter works again.
	if _, err := e.s.PasskeyLogin(ctx, asr(k.Assert(e.loginChallenge(), good)), pkRP, pkOrigin, "", "1.2.3.4", "ua"); err != nil {
		t.Fatalf("after the refusal: %v", err)
	}
	// Both zero is fine (synced passkeys that never count).
	z := webauthntest.NewEd25519()
	e.enrolPasskey(z)
	zero := uint32(0)
	for i := 0; i < 2; i++ {
		if _, err := e.s.PasskeyLogin(ctx, asr(z.Assert(e.loginChallenge(), webauthntest.Opts{Origin: pkOrigin, RPID: pkRP, Counter: &zero})), pkRP, pkOrigin, "", "1.2.3.4", "ua"); err != nil {
			t.Fatalf("zero counter %d: %v", i, err)
		}
	}
}

func TestPasskeyRegistrationRefusals(t *testing.T) {
	e := newEnv(t)
	e.user(1)
	try := func(mut func(k *webauthntest.Key, chal string) webauthntest.Registration) error {
		opts, err := e.s.PasskeyBeginRegister(ctx, 1, pkRP)
		if err != nil {
			t.Fatal(err)
		}
		k := webauthntest.NewES256()
		_, err = e.s.RegisterPasskey(ctx, 1, e.sessionOf(1), pkRP, pkOrigin, "key", reg(mut(k, opts.Challenge)))
		return err
	}
	good := webauthntest.Opts{Origin: pkOrigin, RPID: pkRP}
	for name, c := range map[string]struct {
		mut  func(k *webauthntest.Key, chal string) webauthntest.Registration
		want error
	}{
		"wrong origin": {func(k *webauthntest.Key, c string) webauthntest.Registration {
			return k.Register(c, webauthntest.Opts{Origin: "https://panel.example.com.evil.test", RPID: pkRP})
		}, ErrPasskeyInvalid},
		"wrong RP ID": {func(k *webauthntest.Key, c string) webauthntest.Registration {
			return k.Register(c, webauthntest.Opts{Origin: pkOrigin, RPID: "example.com"})
		}, ErrPasskeyInvalid},
		"no UV": {func(k *webauthntest.Key, c string) webauthntest.Registration {
			return k.Register(c, webauthntest.Opts{Origin: pkOrigin, RPID: pkRP, Flags: webauthntest.UP | webauthntest.AT})
		}, ErrPasskeyInvalid},
		"get type": {func(k *webauthntest.Key, c string) webauthntest.Registration {
			return k.Register(c, webauthntest.Opts{Origin: pkOrigin, RPID: pkRP, Type: "webauthn.get"})
		}, ErrPasskeyInvalid},
		"credential id mismatch": {func(k *webauthntest.Key, c string) webauthntest.Registration {
			r := k.Register(c, good)
			r.CredentialID = "AAAAAAAAAAAAAAAAAAAAAA"
			return r
		}, ErrPasskeyInvalid},
		"key does not fit the algorithm": {func(k *webauthntest.Key, c string) webauthntest.Registration {
			r := k.Register(c, good)
			r.Algorithm = AlgEdDSA
			return r
		}, ErrPasskeyInvalid},
		"unknown challenge": {func(k *webauthntest.Key, c string) webauthntest.Registration {
			return k.Register("Zm9v", good)
		}, ErrPasskeyChallenge},
	} {
		if err := try(c.mut); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	// A challenge issued for user 1 cannot register for user 2.
	e.user(2)
	opts, _ := e.s.PasskeyBeginRegister(ctx, 1, pkRP)
	if _, err := e.s.RegisterPasskey(ctx, 2, e.sessionOf(2), pkRP, pkOrigin, "key", reg(webauthntest.NewES256().Register(opts.Challenge, good))); !errors.Is(err, ErrPasskeyChallenge) {
		t.Errorf("cross-user challenge: %v", err)
	}
	// The same credential twice.
	k := webauthntest.NewES256()
	e.enrolPasskey(k)
	opts, _ = e.s.PasskeyBeginRegister(ctx, 1, pkRP)
	if len(opts.Exclude) != 1 {
		t.Errorf("exclude list %v", opts.Exclude)
	}
	if _, err := e.s.RegisterPasskey(ctx, 1, e.sessionOf(1), pkRP, pkOrigin, "again", reg(k.Register(opts.Challenge, good))); !errors.Is(err, ErrPasskeyDuplicate) {
		t.Errorf("duplicate: %v", err)
	}
	if err := ValidatePasskeyName(strings.Repeat("x", 65)); err == nil {
		t.Error("a 65-character name was accepted")
	}
	if err := ValidatePasskeyName("bad\x07name"); err == nil {
		t.Error("a control character was accepted")
	}
	if n := e.count(`SELECT count(*) FROM passkeys`); n != 1 {
		t.Errorf("%d passkeys stored, want 1", n)
	}
}

func TestPasskeyAsSecondFactorAndTOTPStillWorks(t *testing.T) {
	e := newEnv(t)
	seed := e.userWithSeed(1)
	k := webauthntest.NewES256()
	e.enrolPasskey(k)
	pending, err := e.s.CreatePending(ctx, 1, "1.2.3.4")
	if err != nil {
		t.Fatal(err)
	}
	req, err := e.s.PasskeyBeginSecondFactor(ctx, 1, pkRP)
	if err != nil || len(req.Allow) != 1 {
		t.Fatalf("%+v %v", req, err)
	}
	// Second factor needs UP only.
	a := k.Assert(req.Challenge, webauthntest.Opts{Origin: pkOrigin, RPID: pkRP, Flags: webauthntest.UP})
	res, err := e.s.CompleteLogin(ctx, LoginInput{PendingSecret: pending, Passkey: ptr(asr(a)), PasskeyRPID: pkRP, PasskeyOrigin: pkOrigin, IPKey: "1.2.3.4"})
	if err != nil || res.SessionSecret == "" {
		t.Fatalf("passkey second factor: %v", err)
	}
	// A challenge for user 1's second factor is useless as a passkey-only challenge.
	pending, _ = e.s.CreatePending(ctx, 1, "1.2.3.4")
	req, _ = e.s.PasskeyBeginSecondFactor(ctx, 1, pkRP)
	if _, err := e.s.PasskeyLogin(ctx, asr(k.Assert(req.Challenge, webauthntest.Opts{Origin: pkOrigin, RPID: pkRP})), pkRP, pkOrigin, "", "1.2.3.4", "ua"); !errors.Is(err, ErrPasskeyChallenge) {
		t.Errorf("second-factor challenge used for passkey-only: %v", err)
	}
	// TOTP is untouched by passkeys.
	if _, err := e.s.CompleteLogin(ctx, LoginInput{PendingSecret: pending, Code: e.nextCode(seed), IPKey: "1.2.3.4"}); err != nil {
		t.Fatalf("TOTP after passkeys: %v", err)
	}
	// A user with no passkey for this RP gets ErrNoSuchPasskey.
	if _, err := e.s.PasskeyBeginSecondFactor(ctx, 1, "other.example.com"); !errors.Is(err, ErrNoSuchPasskey) {
		t.Errorf("no passkey: %v", err)
	}
}

func ptr[T any](v T) *T { return &v }

func TestAdminResetClearsPasskeysAndNonAdminsCannotUseThem(t *testing.T) {
	e := newEnv(t)
	e.user(1)
	k := webauthntest.NewES256()
	e.enrolPasskey(k)
	// A user that is no longer an admin (no password) cannot sign in with its passkey.
	if _, err := e.st.W.Exec(`UPDATE users SET password_hash = NULL WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.PasskeyLogin(ctx, asr(k.Assert(e.loginChallenge(), webauthntest.Opts{Origin: pkOrigin, RPID: pkRP})), pkRP, pkOrigin, "", "1.2.3.4", "ua"); !errors.Is(err, ErrPasskeyInvalid) {
		t.Errorf("non-admin: %v", err)
	}
	res, err := e.s.AdminReset(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.PasskeysDeleted != 1 || e.count(`SELECT count(*) FROM passkeys`) != 0 {
		t.Errorf("reset left passkeys: %+v", res)
	}
}

func TestPasskeyRemove(t *testing.T) {
	e := newEnv(t)
	e.user(1)
	e.user(2)
	info := e.enrolPasskey(webauthntest.NewES256())
	if _, err := e.s.RemovePasskey(ctx, 2, info.ID); !errors.Is(err, ErrNoSuchPasskey) {
		t.Errorf("another user's passkey: %v", err)
	}
	if name, err := e.s.RemovePasskey(ctx, 1, info.ID); err != nil || name != "laptop" {
		t.Errorf("remove: %q %v", name, err)
	}
	if _, err := e.s.RemovePasskey(ctx, 1, info.ID); !errors.Is(err, ErrNoSuchPasskey) {
		t.Errorf("remove twice: %v", err)
	}
}

func FuzzParseAuthData(f *testing.F) {
	k := webauthntest.NewES256()
	r := k.Register("c", webauthntest.Opts{Origin: pkOrigin, RPID: pkRP})
	b, _ := b64(r.AuthenticatorData, maxAuthData)
	f.Add(b)
	f.Add(b[:37])
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		a, err := parseAuthData(data)
		if err == nil && a.flags&flagAT != 0 && (len(a.credID) == 0 || len(a.credID) > maxCredentialID) {
			t.Fatalf("bad credential id length %d accepted", len(a.credID))
		}
	})
}

func TestPasskeyActionsNeedFreshTwoFactorAndThePanelDomain(t *testing.T) {
	a := newAEnv(t)
	k := webauthntest.NewES256()
	onPanel := func(act actions.Actor) actions.Actor { return act.WithHost(pkRP).WithRequestHost(pkRP) }
	// Fresh: the session was just created.
	res, err := a.inv(onPanel(a.user()), "auth.passkey_register_begin", "")
	if err != nil {
		t.Fatal(err)
	}
	opts := res.Out.(PasskeyCreation)
	if opts.RPID != pkRP || opts.UserName != "admin" {
		t.Fatalf("%+v", opts)
	}
	body, _ := json.Marshal(map[string]any{"name": "phone", "response": k.Register(opts.Challenge, webauthntest.Opts{Origin: pkOrigin, RPID: pkRP})})
	res, err = a.inv(onPanel(a.user()), "auth.passkey_register", string(body))
	if err != nil {
		t.Fatal(err)
	}
	id := res.Out.(PasskeyInfo).ID
	// The audit row has the name, never the response.
	var args string
	if err := a.st.R.QueryRow(`SELECT args_json FROM audit_log WHERE action = 'auth.passkey_register' ORDER BY id LIMIT 1`).Scan(&args); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(args, "phone") || strings.Contains(args, "client_data_json\":\"") {
		t.Errorf("audit args %s", args)
	}
	// Off the panel domain: refused, even with a fresh session.
	if _, err := a.inv(a.user().WithHost("203.0.113.7").WithRequestHost("203.0.113.7"), "auth.passkey_register_begin", ""); !errors.Is(err, ErrPasskeyUnavailable) {
		t.Errorf("on the IP: %v", err)
	}
	list, err := a.inv(a.user().WithRequestHost("203.0.113.7"), "auth.passkeys_list", "")
	if err != nil || list.Out.(PasskeysOut).Available || len(list.Out.(PasskeysOut).Passkeys) != 1 {
		t.Errorf("list on the IP: %+v %v", list.Out, err)
	}
	// Stale two-factor: every change is refused with mfa_required.
	a.clk.Add(MFAFresh + time.Second)
	for _, c := range []struct{ name, in string }{{"auth.passkey_register_begin", ""}, {"auth.passkey_register", string(body)}, {"auth.passkey_remove", fmt.Sprintf(`{"id":%d}`, id)}} {
		var de *actions.DeniedError
		if _, err := a.inv(onPanel(a.user()), c.name, c.in); !errors.As(err, &de) || de.Code != "mfa_required" {
			t.Errorf("%s with stale 2FA: %v", c.name, err)
		}
	}
	// Tokens never.
	for _, name := range []string{"auth.passkeys_list", "auth.passkey_register_begin", "auth.passkey_remove"} {
		if _, err := a.inv(actions.TokenActor("1", actions.RoleAdmin, actions.ScopeAdmin), name, `{"id":1}`); err == nil {
			t.Errorf("%s ran as a token", name)
		}
	}
	// Removing works from any address once fresh, and revokes nothing else.
	sessions := a.count(`SELECT count(*) FROM sessions`)
	if _, err := a.s.Reauth(ctx, a.secret, a.nextCode(a.seed)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.inv(a.user().WithRequestHost("203.0.113.7"), "auth.passkey_remove", fmt.Sprintf(`{"id":%d}`, id)); err != nil {
		t.Fatal(err)
	}
	if a.count(`SELECT count(*) FROM sessions`) != sessions || a.count(`SELECT count(*) FROM passkeys`) != 0 {
		t.Error("removing a passkey changed something else")
	}
}

// A password-manager extension answers a registration with the attestation object
// only; the server must derive the key and algorithm from it and still sign-in works.
func TestPasskeyRegisterFromAttestationObjectOnly(t *testing.T) {
	for _, k := range []*webauthntest.Key{webauthntest.NewES256(), webauthntest.NewEd25519()} {
		e := newEnv(t)
		e.user(1)
		opts, err := e.s.PasskeyBeginRegister(ctx, 1, pkRP)
		if err != nil {
			t.Fatal(err)
		}
		good := webauthntest.Opts{Origin: pkOrigin, RPID: pkRP}
		info, err := e.s.RegisterPasskey(ctx, 1, e.sessionOf(1), pkRP, pkOrigin, "bitwarden", reg(k.RegisterAttestationOnly(opts.Challenge, good)))
		if err != nil {
			t.Fatalf("alg %d: %v", k.Alg, err)
		}
		if !info.BackupEligible {
			t.Error("backup eligible flag lost")
		}
		keep(k, opts)
		if _, err := e.s.PasskeyLogin(ctx, asr(k.Assert(e.loginChallenge(), good)), pkRP, pkOrigin, "", "1.2.3.4", "ua"); err != nil {
			t.Errorf("alg %d sign-in: %v", k.Alg, err)
		}
		// The checks still apply to this path.
		opts, _ = e.s.PasskeyBeginRegister(ctx, 1, pkRP)
		nk := webauthntest.NewES256()
		if _, err := e.s.RegisterPasskey(ctx, 1, e.sessionOf(1), pkRP, pkOrigin, "x", reg(nk.RegisterAttestationOnly(opts.Challenge, webauthntest.Opts{Origin: pkOrigin, RPID: "example.com"}))); !errors.Is(err, ErrPasskeyInvalid) {
			t.Errorf("wrong RP ID: %v", err)
		}
		opts, _ = e.s.PasskeyBeginRegister(ctx, 1, pkRP)
		if _, err := e.s.RegisterPasskey(ctx, 1, e.sessionOf(1), pkRP, pkOrigin, "x", reg(nk.RegisterAttestationOnly(opts.Challenge, webauthntest.Opts{Origin: pkOrigin, RPID: pkRP, Flags: webauthntest.UP | webauthntest.AT}))); !errors.Is(err, ErrPasskeyInvalid) {
			t.Errorf("no UV: %v", err)
		}
	}
}

func TestParseAttestationObjectRejectsGarbage(t *testing.T) {
	for _, in := range [][]byte{nil, {0xa0}, {0xbf, 0xff}, {0x9f, 0xff}, {0xa1, 0x68}, []byte("not cbor at all, really not"), {0xa1, 0x68, 'a', 'u', 't', 'h', 'D', 'a', 't', 'a', 0x40}} {
		if _, err := parseAttestationObject(in); err == nil {
			t.Errorf("%x accepted", in)
		}
	}
}
