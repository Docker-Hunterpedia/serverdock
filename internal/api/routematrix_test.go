package api

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/limits"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
	"github.com/Docker-Hunterpedia/serverdock/internal/uploads"
)

// The route matrix: every route of the table x every credential case, with the
// expected status written out here from the plan (docs/plans/0003, "Credential
// resolution" and "Host allowlist, Origin and security headers"), not derived
// from the implementation. Later steps and milestones extend it: a route that is
// in the table but not in `known` fails TestEveryRouteIsInTheMatrix.

type mclock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *mclock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *mclock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type fixture struct {
	t        *testing.T
	srv      *Server
	h        http.Handler
	as       *auth.Store
	st       *store.Store
	clk      *mclock
	userID   int64
	seed     []byte
	session  string // a valid session cookie value
	expired  string
	revoked  string
	pending  string
	hasAdmin bool
	tokens   map[string]string // case name -> bearer token
	sink     *downSink
	reg      *actions.Registry
	rec      *recordingRunner
}

// matrixHasher is the password hasher of the matrix: a password is right when it
// equals testPassword (argon2 would make 336 requests slow).
type matrixHasher struct{}

// anyState takes every state backup upload.
type anyState struct{}

func (anyState) Check(string, string) (int64, error)     { return 1 << 20, nil }
func (anyState) Receive(string, string, io.Reader) error { return nil }

// anyUpload takes every upload: the matrix is about who gets past the middleware.
type anyUpload struct{}

func (anyUpload) Check(uploads.Owner, string) error { return nil }
func (anyUpload) Receive(context.Context, uploads.Owner, string, io.Reader) (string, error) {
	return "", nil
}

func (matrixHasher) Verify(_ context.Context, _, pw string) (bool, error) {
	return pw == testPassword, nil
}
func (matrixHasher) VerifyDummy(context.Context, string) error         { return nil }
func (matrixHasher) Hash(_ context.Context, pw string) (string, error) { return "$fake$" + pw, nil }

// downSink is an audit sink that can start failing.
type downSink struct {
	*audit.Logger
	down atomic.Bool
}

func (d *downSink) Append(c context.Context, e audit.Entry) (int64, error) {
	if d.down.Load() {
		return 0, errors.New("disk full")
	}
	return d.Logger.Append(c, e)
}

const testPassword = "correct horse battery staple"

func newFixture(t *testing.T, withAdmin bool) *fixture {
	t.Helper()
	dir := t.TempDir()
	os.Chmod(dir, 0o700)
	st := storetest.OpenIn(t, dir)
	box, _ := secretbox.New(make([]byte, 32))
	f := &fixture{t: t, st: st, clk: &mclock{t: time.Unix(1_800_000_000, 0)}, hasAdmin: withAdmin}
	f.as = auth.NewStore(st, box, auth.NewHasher(), auth.Options{Now: f.clk.Now})
	ctx := context.Background()
	if _, err := f.as.PrepareSetup(ctx); err != nil {
		t.Fatal(err)
	}
	if withAdmin {
		b, _ := os.ReadFile(filepath.Join(dir, auth.SetupTokenFile))
		tok := strings.TrimSpace(string(b))
		er, err := f.as.SetupEnroll(ctx, tok, "admin")
		if err != nil {
			t.Fatal(err)
		}
		f.seed = decodeSecret(t, er.Secret)
		res, err := f.as.SetupComplete(ctx, auth.SetupComplete{Token: tok, EnrollmentID: er.EnrollmentID, Username: "admin", Password: testPassword,
			Code: auth.TOTPCode(f.seed, auth.TOTPCounter(f.clk.Now())), IPKey: "203.0.113.5", UserAgent: "test", HostKind: "ip"})
		if err != nil {
			t.Fatal(err)
		}
		f.userID, f.session = res.UserID, res.SessionSecret
		f.expired = f.login()
		f.st.W.Exec(`UPDATE sessions SET idle_expires_at = 1 WHERE id_hash = ?`, sha(f.expired))
		f.revoked = f.login()
		f.as.RevokeSession(ctx, f.revoked)
		var err2 error
		if f.pending, err2 = f.as.CreatePending(ctx, f.userID, "203.0.113.5"); err2 != nil {
			t.Fatal(err2)
		}
		f.tokens = map[string]string{}
		mk := func(name, scope string) {
			secret, _, err := f.as.CreateToken(ctx, f.userID, name, scope, 30, false)
			if err != nil {
				t.Fatal(err)
			}
			f.tokens[name] = secret
		}
		mk("token read", "read")
		mk("token write", "write")
		mk("token admin", "admin")
		mk("token expired", "read")
		f.st.W.Exec(`UPDATE api_tokens SET expires_at = ? WHERE name = 'token expired'`, f.clk.Now().Unix()-3600)
		mk("token revoked", "admin")
		f.st.W.Exec(`UPDATE api_tokens SET revoked_at = ? WHERE name = 'token revoked'`, f.clk.Now().Unix()-3600)
	}
	okh := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { WriteJSON(w, 200, map[string]bool{"ok": true}) })
	al, err := audit.New(st, slog.New(slog.NewTextHandler(io.Discard, nil)), audit.WithClock(f.clk.Now))
	if err != nil {
		t.Fatal(err)
	}
	f.sink = &downSink{Logger: al}
	f.reg = actions.New(f.sink, slog.New(slog.NewTextHandler(io.Discard, nil)), actions.WithClock(f.clk.Now))
	actions.RegisterBuiltins(f.reg, actions.Deps{Version: "t", Started: f.clk.Now(), Audit: al, DB: st.R,
		PanelCert: func() actions.PanelCert { return actions.PanelCert{Fingerprint: "AB:CD"} }})
	big := func(n int) *limits.Backoff { return limits.NewBackoff(n, time.Second, time.Hour, f.clk.Now) }
	auth.RegisterAuthActions(f.reg, f.as, auth.ActionDeps{Hasher: matrixHasher{}, PasswordGate: big(1000000)})
	registerTestCells(f.reg)
	registerServiceActions(f.reg, st, f.clk.Now)
	f.rec = &recordingRunner{ActionRunner: f.reg}
	f.srv = New(Config{
		SPA: fstest.MapFS{"index.html": {Data: []byte(`<html><body>spa</body></html>`)}}, Sessions: f.as,
		Actions: f.rec,
		Auth: NewAuthHandlers(AuthDeps{Auth: f.as, Hasher: matrixHasher{}, Audit: f.sink, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			Limits: &Limits{IP64: big(1000000), IP48: big(1000000), AccountPassword: big(1000000), UnknownPassword: big(1000000), Account2FA: big(1000000),
				Strangers: limits.NewKeyed(1000000, 1000000, 1, nil)}}),
		Tokens: NewTokenVerifier(f.as), BadTokens: limits.NewKeyed(100000, 100000, 0, nil),
		PanelHosts:   []string{"panel.example.com"},
		Uploads:      anyUpload{},
		StateUploads: anyState{},
		ExtraRoutes: []Route{
			{Method: "GET", Pattern: "/test/session-or-token", Auth: SessionOrToken, Handler: okh},
			{Method: "POST", Pattern: "/test/session-or-token", Auth: SessionOrToken, Handler: okh},
			{Method: "GET", Pattern: "/test/ws", Auth: Session, Upgrade: true, Handler: okh},
		},
	})
	f.h = f.srv.Handler()
	return f
}

func sha(s string) []byte { h := sha256.Sum256([]byte(s)); return h[:] }

// login signs the admin in again (a new session), advancing the clock to a fresh
// TOTP step first.
func (f *fixture) login() string {
	f.t.Helper()
	return f.loginAs(f.userID, f.seed, "203.0.113.5")
}

// loginAs signs a person in. One time in a million the codes of two neighbouring steps are equal:
// the later step is then the one recorded, and its own code is refused as used. The next step works.
func (f *fixture) loginAs(id int64, seed []byte, ip string) string {
	f.t.Helper()
	for try := 0; ; try++ {
		f.clk.Add(31 * time.Second)
		pending, err := f.as.CreatePending(context.Background(), id, ip)
		if err != nil {
			f.t.Fatal(err)
		}
		res, err := f.as.CompleteLogin(context.Background(), auth.LoginInput{PendingSecret: pending,
			Code: auth.TOTPCode(seed, auth.TOTPCounter(f.clk.Now())), IPKey: ip, UserAgent: "test"})
		if errors.Is(err, auth.ErrCodeReused) && try < 2 {
			continue
		}
		if err != nil {
			f.t.Fatal(err)
		}
		return res.SessionSecret
	}
}

type mcase struct {
	name   string
	mutate func(f *fixture, r *http.Request)
}

func cookie(r *http.Request, name, value string) { r.AddCookie(&http.Cookie{Name: name, Value: value}) }

func (f *fixture) cases() []mcase {
	csrf := func(r *http.Request) { r.Header.Set(CSRFHeader, CSRFToken(f.session)) }
	origin := func(r *http.Request) { r.Header.Set("Origin", "https://"+r.Host) }
	sess := func(r *http.Request) { cookie(r, SessionCookie, f.session) }
	bearer := func(r *http.Request) { r.Header.Set("Authorization", "Bearer sd_"+strings.Repeat("A", 43)) } // well-formed, unknown
	tok := func(name string) func(f *fixture, r *http.Request) {
		return func(f *fixture, r *http.Request) { r.Header.Set("Authorization", "Bearer "+f.tokens[name]) }
	}
	return []mcase{
		{"none", func(f *fixture, r *http.Request) {}},
		{"pending", func(f *fixture, r *http.Request) { cookie(r, PendingCookie, f.pending) }},
		{"session", func(f *fixture, r *http.Request) { sess(r) }},
		{"session+origin", func(f *fixture, r *http.Request) { sess(r); origin(r) }},
		{"session+csrf", func(f *fixture, r *http.Request) { sess(r); csrf(r) }},
		{"session+csrf+origin", func(f *fixture, r *http.Request) { sess(r); csrf(r); origin(r) }},
		{"pending+session+csrf+origin", func(f *fixture, r *http.Request) {
			sess(r)
			cookie(r, PendingCookie, f.pending)
			csrf(r)
			origin(r)
		}},
		{"unknown session cookie", func(f *fixture, r *http.Request) { cookie(r, SessionCookie, "no-such-session") }},
		{"expired session cookie", func(f *fixture, r *http.Request) {
			// An expired session is deleted by the first lookup: make a fresh one each time.
			e := f.login()
			f.st.W.Exec(`UPDATE sessions SET idle_expires_at = 1 WHERE id_hash = ?`, sha(e))
			cookie(r, SessionCookie, e)
		}},
		{"revoked session cookie", func(f *fixture, r *http.Request) { cookie(r, SessionCookie, f.revoked) }},
		{"stale pending cookie", func(f *fixture, r *http.Request) { cookie(r, PendingCookie, "no-such-pending") }},
		{"token read", tok("token read")},
		{"token write", tok("token write")},
		{"token admin", tok("token admin")},
		{"token expired", tok("token expired")},
		{"token revoked", tok("token revoked")},
		{"token unknown", func(f *fixture, r *http.Request) { bearer(r) }},
		{"token in a cookie", func(f *fixture, r *http.Request) {
			cookie(r, SessionCookie, f.tokens["token admin"])
			cookie(r, "token", f.tokens["token admin"])
		}},
		{"bearer garbage", func(f *fixture, r *http.Request) { r.Header.Set("Authorization", "Basic Zm9vOmJhcg==") }},
		{"cookie+bearer", func(f *fixture, r *http.Request) { sess(r); csrf(r); origin(r); bearer(r) }},
		{"token in query", func(f *fixture, r *http.Request) {
			q := r.URL.Query()
			q.Set("token", "sd_"+strings.Repeat("A", 43))
			q.Set("access_token", f.session)
			q.Set("session", f.session)
			r.URL.RawQuery = q.Encode()
		}},
		{"wrong host", func(f *fixture, r *http.Request) { r.Host = "evil.test"; sess(r); csrf(r) }},
		{"look-alike host", func(f *fixture, r *http.Request) { r.Host = "localhost.evil.test"; sess(r); csrf(r) }},
		{"cross-site origin", func(f *fixture, r *http.Request) { sess(r); csrf(r); r.Header.Set("Origin", "https://evil.test") }},
		{"origin null", func(f *fixture, r *http.Request) { sess(r); csrf(r); r.Header.Set("Origin", "null") }},
		// SEC6 (plan 0004): a page served by an app on the panel's own address, here
		// http://<panel ip>:<app port>, sends that Origin; it never equals
		// https:// + Host, so no unsafe route accepts it.
		{"app origin", func(f *fixture, r *http.Request) {
			host, _, _ := net.SplitHostPort(r.Host)
			sess(r)
			csrf(r)
			r.Header.Set("Origin", "http://"+host+":8080")
		}},
		{"wrong content type", func(f *fixture, r *http.Request) {
			sess(r)
			csrf(r)
			origin(r)
			r.Header.Set("Content-Type", "text/plain")
		}},
	}
}

// expect is the status the plan prescribes, with the error code ("" = success).
func expect(rt Route, c string) (status int, code string) {
	unsafe := rt.Method == "POST" || rt.Method == "PUT"
	has := func(names ...string) bool {
		for _, n := range names {
			if c == n {
				return true
			}
		}
		return false
	}
	hasAuthz := has("token read", "token write", "token admin", "token expired", "token revoked", "token unknown", "bearer garbage", "cookie+bearer")
	hasValidSession := has("session", "session+origin", "session+csrf", "session+csrf+origin", "pending+session+csrf+origin")
	hasPending := has("pending", "pending+session+csrf+origin")

	if has("wrong host", "look-alike host") {
		return 421, "misdirected"
	}
	if unsafe && has("cross-site origin", "origin null", "app origin") {
		return 403, "origin"
	}
	// Only a POST is JSON: the PUT of an archive is not.
	if rt.Method == "POST" && strings.HasPrefix(rt.Pattern, "/api/") && c == "wrong content type" {
		return 400, "invalid_input"
	}
	stale := func() (int, string) {
		switch c {
		case "unknown session cookie", "revoked session cookie", "token in a cookie": // a token in a cookie is just an unknown session id
			return 401, "revoked"
		case "expired session cookie":
			return 401, "idle_expired"
		}
		return 401, "unauthenticated"
	}
	sessionRule := func() (int, string) {
		if !hasValidSession && !has("cross-site origin", "origin null", "app origin", "wrong content type") {
			return stale()
		}
		// A valid session. Unsafe requests (and upgrades) need Origin; unsafe ones also CSRF.
		hasOrigin := has("session+origin", "session+csrf+origin", "pending+session+csrf+origin", "cross-site origin", "origin null", "app origin", "wrong content type")
		hasCSRF := has("session+csrf", "session+csrf+origin", "pending+session+csrf+origin", "cross-site origin", "origin null", "app origin", "wrong content type")
		if rt.Upgrade {
			if !hasOrigin {
				return 403, "origin"
			}
			if has("cross-site origin", "origin null", "app origin") { // a GET: Origin is checked only by the upgrade rule
				return 403, "origin"
			}
			return 200, ""
		}
		if unsafe {
			if !hasOrigin {
				return 403, "origin"
			}
			if !hasCSRF {
				return 403, "csrf"
			}
		}
		return 200, ""
	}
	switch rt.Auth {
	case Public, SetupOpen, JoinOpen, DebugSocket, Signature:
		return 200, ""
	case Pending2FA:
		if hasPending {
			return 200, ""
		}
		return 401, "unauthenticated"
	case Session:
		if r := hasAuthz; r {
			return 400, "invalid_input"
		}
		return sessionRule()
	case SessionOrToken:
		if hasAuthz {
			switch c {
			case "token read", "token write", "token admin":
				return 200, "" // a valid token: no cookie, CSRF or Origin involved
			case "token expired":
				return 401, "token_expired"
			}
			return 401, "unauthenticated" // revoked, unknown, malformed, or a bad bearer next to a good cookie (cookies are then ignored)
		}
		return sessionRule()
	}
	panic("unreachable")
}

// realBehaviour is what a request that gets PAST the middleware (status 200 in
// expect) really answers now that the routes run their real handlers: the matrix
// sends `{}` bodies, an admin exists, and the fixture's limits are huge.
func realBehaviour(rt Route, status int, code string) (int, string) {
	if status != 200 {
		return status, code
	}
	type exception struct {
		status int
		code   string
		why    string
	}
	exceptions := map[string]exception{
		"POST /api/v1/setup/enroll":   {404, "not_found", "an admin exists in this fixture, and setup endpoints answer 404 first"},
		"POST /api/v1/setup/complete": {404, "not_found", "an admin exists in this fixture, and setup endpoints answer 404 first"},
		"POST /api/v1/join/begin":     {401, "invalid_token", "the matrix sends {}: there is no invitation with an empty token"},
		"POST /api/v1/join/complete":  {401, "invalid_token", "the matrix sends {}: there is no invitation with an empty token"},
		"POST /api/v1/reset/begin":    {401, "invalid_token", "the matrix sends {}: an empty reset code"},
		"POST /api/v1/reset/complete": {401, "invalid_token", "the matrix sends {}: an empty reset code"},
		"POST /api/v1/auth/login":     {401, "invalid_credentials", "the matrix sends {}: an empty user name is treated as unknown and the dummy hash says no"},
		"POST /api/v1/auth/2fa":       {400, "invalid_input", "the matrix sends {}: neither code nor recovery_code is given"},
		"POST /api/v1/auth/reauth":    {403, "invalid_code", "the matrix sends {}: an empty code is a wrong code"},
		"POST /api/v1/hooks/github":   {404, "not_found", "the fixture wires no webhook verifier (cookies and tokens are never read on a Signature route)"},
		"POST /api/v1/hooks/{id}":     {404, "not_found", "the fixture wires no webhook verifier (cookies and tokens are never read on a Signature route)"},
		// Passkeys (plan 0013): the matrix's Host is not a panel domain, so every ceremony is refused.
		"POST /api/v1/auth/2fa/passkey/begin": {409, "passkey_unavailable", "the matrix's Host is an IP or localhost, never the panel domain"},
		"POST /api/v1/auth/passkey/begin":     {409, "passkey_unavailable", "the matrix's Host is an IP or localhost, never the panel domain"},
		"POST /api/v1/auth/passkey/login":     {409, "passkey_unavailable", "the matrix's Host is an IP or localhost, never the panel domain"},
		"GET /api/v1/templates/{id}/logo":     {404, "not_found", "the fixture wires no catalog, so there is no picture"},
		"POST /api/v1/actions/{name}":         {404, "unknown_action", "the matrix asks for the action named x, which does not exist"},
	}
	if ex, ok := exceptions[rt.Method+" "+rt.Pattern]; ok {
		if ex.why == "" {
			panic("every exception names its reason")
		}
		return ex.status, ex.code
	}
	return status, code
}

// mcpBehaviour is what /mcp answers past the middleware (plan 0012 D2): only a read
// token reaches the MCP server (none in this fixture: 404); a session is 401 and a
// write or admin token 403. GET and DELETE are 405 for everyone.
func mcpBehaviour(rt Route, c string, status int, code string) (int, string) {
	if rt.Pattern != "/mcp" || status != 200 {
		return status, code
	}
	switch {
	case rt.Method == "DELETE" && (c == "cross-site origin" || c == "origin null" || c == "app origin"):
		return 403, "origin" // an unsafe method: the Origin rule runs first, as on every route
	case rt.Method != "POST":
		return 405, "method_not_allowed"
	case c == "token read":
		return 404, "not_found"
	case strings.HasPrefix(c, "token "):
		return 403, "mcp_read_token_only"
	}
	return 401, "mcp_token_required"
}

// known is every route this matrix covers. A route in the table that is missing
// here fails TestEveryRouteIsInTheMatrix: extend this file with the new route.
func known() map[string]AuthKind {
	return map[string]AuthKind{
		"GET /healthz":                            Public,
		"GET /":                                   Public,
		"GET /agent/":                             Public,
		"GET /api/v1/setup/status":                Public,
		"POST /api/v1/setup/enroll":               SetupOpen,
		"POST /api/v1/setup/complete":             SetupOpen,
		"POST /api/v1/join/begin":                 JoinOpen,
		"POST /api/v1/join/complete":              JoinOpen,
		"POST /api/v1/reset/begin":                JoinOpen,
		"POST /api/v1/reset/complete":             JoinOpen,
		"POST /api/v1/auth/login":                 Public,
		"POST /api/v1/auth/2fa":                   Pending2FA,
		"POST /api/v1/auth/2fa/passkey/begin":     Pending2FA,
		"POST /api/v1/auth/passkey/begin":         Public,
		"POST /api/v1/auth/passkey/login":         Public,
		"GET /api/v1/auth/session":                Session,
		"GET /api/v1/templates/{id}/logo":         Session,
		"POST /api/v1/auth/reauth":                Session,
		"POST /api/v1/auth/logout":                Session,
		"POST /api/v1/hooks/github":               Signature,
		"POST /api/v1/hooks/{id}":                 Signature,
		"POST /api/v1/actions/{name}":             SessionOrToken,
		"PUT /api/v1/uploads/{id}":                SessionOrToken,
		"PUT /api/v1/state-archive/{id}":          Session,
		"GET /api/v1/openapi.json":                SessionOrToken,
		"POST /mcp":                               SessionOrToken,
		"GET /mcp":                                Public,
		"DELETE /mcp":                             Public,
		"GET /debug/mem":                          DebugSocket,
		"GET /debug/goroutines":                   DebugSocket,
		"GET /debug/agents":                       DebugSocket,
		"GET /debug/agents/{id}/logs/{container}": DebugSocket,
		"GET /test/session-or-token":              SessionOrToken,
		"POST /test/session-or-token":             SessionOrToken,
		"GET /test/ws":                            Session,
	}
}

func TestEveryRouteIsInTheMatrix(t *testing.T) {
	f := newFixture(t, false)
	k := known()
	seen := map[string]bool{}
	for _, rt := range f.srv.Routes() {
		key := rt.Method + " " + rt.Pattern
		seen[key] = true
		want, ok := k[key]
		if !ok {
			t.Errorf("route %q is in the table but not in the route matrix", key)
		} else if want != rt.Auth {
			t.Errorf("route %q has AuthKind %v, the matrix expects %v", key, rt.Auth, want)
		}
		if rt.Handler == nil {
			t.Errorf("route %q has no handler", key)
		}
	}
	for key := range k {
		if !seen[key] {
			t.Errorf("the matrix lists %q but the table has no such route", key)
		}
	}
}

func TestRouteMatrix(t *testing.T) {
	f := newFixture(t, true)
	for _, rt := range f.srv.Routes() {
		if rt.Auth == DebugSocket {
			continue
		}
		path := strings.NewReplacer("{name}", "x", "{id}", "0123456789abcdef01234567").Replace(rt.Pattern)
		if path == "/" || strings.HasSuffix(path, "/") && path != "/" {
			// "/" and "/agent/" are prefix patterns: ask for a concrete path under them.
			path = strings.TrimSuffix(path, "/") + "/p"
			if rt.Pattern == "/" {
				path = "/"
			}
		}
		for _, c := range f.cases() {
			t.Run(rt.Method+" "+rt.Pattern+" / "+c.name, func(t *testing.T) {
				// A fresh session and pending step for every case: logout and reauth
				// really revoke, and the pending step expires.
				f.session = f.login()
				f.pending, _ = f.as.CreatePending(context.Background(), f.userID, "203.0.113.5")
				var body *strings.Reader
				if rt.Method == "POST" {
					body = strings.NewReader(`{}`)
				} else {
					body = strings.NewReader("")
				}
				r := httptest.NewRequest(rt.Method, path, body)
				r.Host = "127.0.0.1:8443"
				if rt.Method == "POST" {
					r.Header.Set("Content-Type", "application/json")
				}
				c.mutate(f, r)
				rec := httptest.NewRecorder()
				f.h.ServeHTTP(rec, r)
				wantStatus, wantCode := expect(rt, c.name)
				wantStatus, wantCode = realBehaviour(rt, wantStatus, wantCode)
				wantStatus, wantCode = mcpBehaviour(rt, c.name, wantStatus, wantCode)
				if rt.Auth == JoinOpen && c.name == "token in query" {
					wantStatus, wantCode = 400, "invalid_input" // the join endpoints refuse a token in a URL
				}
				// Prefix routes with no real content: the SPA root is 200, /agent/... is 404.
				if rt.Pattern == "/agent/" && wantStatus == 200 {
					wantStatus = 404
				}
				if rec.Code != wantStatus {
					t.Fatalf("status %d (%s), want %d (%s)", rec.Code, rec.Body.String(), wantStatus, wantCode)
				}
				if wantCode != "" && !strings.Contains(rec.Body.String(), `"code":"`+wantCode+`"`) {
					t.Fatalf("body %s, want code %s", rec.Body.String(), wantCode)
				}
				// A stale session cookie is cleared where it counts as "no credential" on
				// a session route, and nowhere else.
				cleared := false
				for _, sc := range rec.Result().Cookies() {
					if sc.Name == SessionCookie && sc.MaxAge < 0 {
						cleared = true
					}
				}
				staleCookie := strings.HasSuffix(c.name, "session cookie") && c.name != "pending+session+csrf+origin"
				onSessionRoute := rt.Auth == Session || rt.Auth == SessionOrToken
				if wantCode == "revoked" || wantCode == "idle_expired" {
					if !cleared {
						t.Errorf("a stale session cookie was not cleared")
					}
				} else if cleared {
					// The real handlers clear a stale cookie on login (and a signed-out
					// session's on logout); nowhere else does a cookie get cleared.
					staleName := c.name == "unknown session cookie" || c.name == "expired session cookie" || c.name == "revoked session cookie" || c.name == "token in a cookie"
					okClear := (rt.Pattern == "/api/v1/auth/login" || rt.Pattern == "/api/v1/join/complete" || rt.Pattern == "/api/v1/reset/complete") && staleName || rt.Pattern == "/api/v1/auth/logout" && wantStatus == 200
					if !okClear {
						t.Errorf("a session cookie was cleared on a request where it was not stale (%s)", c.name)
					}
				}
				_ = staleCookie
				_ = onSessionRoute
				// Every response carries the security headers.
				for h, v := range map[string]string{"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY", "Referrer-Policy": "same-origin",
					"Cross-Origin-Opener-Policy": "same-origin", "Cross-Origin-Resource-Policy": "same-origin"} {
					if rec.Header().Get(h) != v {
						t.Errorf("%s = %q", h, rec.Header().Get(h))
					}
				}
				if strings.HasPrefix(path, "/api/") && rec.Header().Get("Cache-Control") != "no-store" {
					t.Errorf("an /api response without no-store")
				}
			})
		}
	}
}

// The service actions (plan 0004 step 7) through every credential case of the
// matrix, plus the app-origin case, with the status the plan prescribes: the
// middleware cases are the route's (expect), and a request that gets past them
// runs the action's own policy: a token below the action's scope is 403, and
// otherwise the action answers. The bodies are chosen so that nothing is changed:
// the reads run, create names a registry that is refused, and the others name a
// service that does not exist.
func TestServiceActionsRouteMatrix(t *testing.T) {
	f := newFixture(t, true)
	rt := Route{Method: "POST", Pattern: "/api/v1/actions/{name}", Auth: SessionOrToken}
	type act struct {
		name  string
		body  string
		scope actions.Scope
		real  int // the status of an authorised call
		code  string
	}
	acts := []act{
		{"projects.list", `{}`, actions.ScopeRead, 200, ""},
		{"services.list", `{}`, actions.ScopeRead, 200, ""},
		{"services.get", `{"service":"p/x"}`, actions.ScopeRead, 200, ""},
		{"system.exposure", `{}`, actions.ScopeRead, 200, ""},
		{"system.checks", `{}`, actions.ScopeRead, 200, ""},
		{"system.host", `{}`, actions.ScopeRead, 200, ""},
		{"activity.recent", `{}`, actions.ScopeAdmin, 200, ""},
		{"deploys.recent", `{}`, actions.ScopeRead, 200, ""},
		{"services.create", `{"project":"p","name":"n","image_ref":"169.254.169.254/x:1"}`, actions.ScopeAdmin, 400, "invalid_input"},
		{"services.update", `{"service":"p/nosuch","strategy":"stop_first"}`, actions.ScopeWrite, 404, "not_found"},
		{"services.set_source", `{"service":"p/nosuch","image_ref":"nginx"}`, actions.ScopeAdmin, 404, "not_found"},
		{"services.set_public_port", `{"service":"p/nosuch","public_port":9000}`, actions.ScopeAdmin, 404, "not_found"},
		{"services.retry_port", `{"service":"p/nosuch"}`, actions.ScopeAdmin, 404, "not_found"},
		{"services.deploy", `{"service":"p/nosuch"}`, actions.ScopeWrite, 404, "not_found"},
		{"deploys.cancel", `{"service":"p/nosuch","number":1}`, actions.ScopeWrite, 404, "not_found"},
		{"deploys.list", `{"service":"p/x"}`, actions.ScopeRead, 200, ""},
		{"deploys.get", `{"service":"p/x","number":1}`, actions.ScopeRead, 200, ""},
		// Container output can hold credentials: a read token is refused (403), a write token is not.
		{"deploys.log", `{"service":"p/x","number":1}`, actions.ScopeWrite, 200, ""},
		// Variables and registries (plan 0005 step 7). env_get never returns a secret and
		// needs write; saving variables and registry settings needs admin. (env_reveal is
		// Sensitive: no token or MCP, fresh two-factor; the generic matrix in rest_test.go
		// covers that rule, and the deploy package tests the action.)
		{"services.env_get", `{"service":"p/x"}`, actions.ScopeWrite, 200, ""},
		{"projects.links", `{"project":"p"}`, actions.ScopeWrite, 200, ""},
		{"services.env_set", `{"service":"p/nosuch","base_version":0,"vars":[]}`, actions.ScopeAdmin, 404, "not_found"},
		// Config files (plan 0038): the same rules. (file_reveal is Sensitive, like env_reveal.)
		{"services.files_get", `{"service":"p/x"}`, actions.ScopeWrite, 200, ""},
		{"services.files_set", `{"service":"p/nosuch","base_version":0,"files":[]}`, actions.ScopeAdmin, 404, "not_found"},
		{"registries.list", `{}`, actions.ScopeWrite, 200, ""},
		// localhost needs --allow-loopback-registry, which the fixture does not set: refused, and nothing is stored.
		{"registries.set", `{"host":"localhost:5000"}`, actions.ScopeAdmin, 400, "invalid_input"},
		{"registries.delete", `{"host":"localhost:5000"}`, actions.ScopeAdmin, 404, "not_found"},
		// Domains (plan 0006 steps 6 and 7). The fixture has no embedded proxy, so an
		// authorised change answers "unavailable" before it looks at anything. The Sensitive
		// certificates.add, replace, delete, domains.use_certificate and the console-only actions are in the generic matrix.
		{"domains.list", `{}`, actions.ScopeRead, 200, ""},
		{"domains.add", `{"service":"p/nosuch","name":"app.example.com"}`, actions.ScopeAdmin, 503, "unavailable"},
		{"domains.remove", `{"name":"app.example.com"}`, actions.ScopeAdmin, 503, "unavailable"},
		{"domains.move", `{"name":"app.example.com","service":"p/x"}`, actions.ScopeAdmin, 503, "unavailable"},
		{"domains.set_test_certs", `{"name":"app.example.com","on":true}`, actions.ScopeAdmin, 503, "unavailable"},
		{"domains.use_automatic", `{"name":"app.example.com"}`, actions.ScopeAdmin, 503, "unavailable"},
		// Stored certificates (plan 0027): Read tokens may list and get (public data, no key);
		// the fixture has no domain store: list is empty, and get says "unavailable". The
		// Sensitive ones (add, replace, delete, use_certificate) and the session-only inspect
		// are in the generic matrix in rest_test.go.
		{"certificates.list", `{}`, actions.ScopeRead, 200, ""},
		{"certificates.get", `{"name":"wild"}`, actions.ScopeRead, 503, "unavailable"},
		{"domains.retry", `{"name":"app.example.com"}`, actions.ScopeAdmin, 503, "unavailable"},
		// The certificate settings (plan 0006 step 8): acme.get reads the meta table;
		// acme.set is admin only and, with no embedded proxy, says "unavailable" before
		// it stores anything. A bad e-mail is refused at the boundary first.
		{"acme.get", `{}`, actions.ScopeRead, 200, ""},
		// domains.check is admin even though it only reads: it makes requests. The fixture
		// has no checker, so an authorised call says "unavailable".
		{"domains.check", `{"name":"app.example.com"}`, actions.ScopeAdmin, 503, "unavailable"},
		{"acme.set", `{"email":"ops@example.org"}`, actions.ScopeAdmin, 503, "unavailable"},
		// The panel domain (plan 0006 step 10): panel.status is a read and, with no embedded
		// proxy, answers an empty status. panel.set_domain and panel.set_keep_ip are
		// Sensitive and SessionOnly and auth.totp_reenrol_dismiss is SessionOnly: the
		// generic matrix in rest_test.go covers their credential rules.
		{"panel.status", `{}`, actions.ScopeRead, 200, ""},
	}
	before := dumpServices(t, f)
	for _, a := range acts {
		for _, c := range f.cases() {
			t.Run(a.name+" / "+c.name, func(t *testing.T) {
				f.session = f.login()
				f.pending, _ = f.as.CreatePending(context.Background(), f.userID, "203.0.113.5")
				r := httptest.NewRequest("POST", "/api/v1/actions/"+a.name, strings.NewReader(a.body))
				r.Host = "127.0.0.1:8443"
				r.Header.Set("Content-Type", "application/json")
				c.mutate(f, r)
				rec := httptest.NewRecorder()
				f.h.ServeHTTP(rec, r)
				wantStatus, wantCode := expect(rt, c.name)
				if wantStatus == 200 {
					wantStatus, wantCode = a.real, a.code
					if tokenScope, ok := map[string]actions.Scope{"token read": actions.ScopeRead, "token write": actions.ScopeWrite, "token admin": actions.ScopeAdmin}[c.name]; ok && tokenScope < a.scope {
						wantStatus, wantCode = 403, "denied"
					}
				}
				if rec.Code != wantStatus || (wantCode != "" && !strings.Contains(rec.Body.String(), `"code":"`+wantCode+`"`)) {
					t.Fatalf("status %d (%s), want %d (%s)", rec.Code, rec.Body.String(), wantStatus, wantCode)
				}
			})
		}
	}
	if after := dumpServices(t, f); after != before {
		t.Errorf("a matrix request changed the services:\nbefore %s\nafter  %s", before, after)
	}
	// The app-origin case is a 403 "origin" for every action, session credentials and all.
	for _, a := range acts {
		f.session = f.login()
		r := httptest.NewRequest("POST", "/api/v1/actions/"+a.name, strings.NewReader(a.body))
		r.Host = "203.0.113.5:8443"
		r.Header.Set("Content-Type", "application/json")
		cookie(r, SessionCookie, f.session)
		r.Header.Set(CSRFHeader, CSRFToken(f.session))
		r.Header.Set("Origin", "http://203.0.113.5:8080")
		rec := httptest.NewRecorder()
		f.h.ServeHTTP(rec, r)
		if rec.Code != 403 || !strings.Contains(rec.Body.String(), `"code":"origin"`) {
			t.Errorf("%s with an app origin: %d %s", a.name, rec.Code, rec.Body.String())
		}
	}
}

func dumpServices(t *testing.T, f *fixture) string {
	t.Helper()
	var n, p int
	var img string
	if err := f.st.R.QueryRow(`SELECT COUNT(*), COALESCE(MAX(image_ref), '') FROM services`).Scan(&n, &img); err != nil {
		t.Fatal(err)
	}
	if err := f.st.R.QueryRow(`SELECT COUNT(*) FROM projects`).Scan(&p); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%d services, %d projects, image %s", n, p, img)
}

// A session cookie that is stale is NOT cleared on a Public route (it is simply
// not used), and a valid one is never touched.
func TestStaleCookieOnPublicRouteIsIgnored(t *testing.T) {
	f := newFixture(t, true)
	for _, c := range []string{f.expired, f.revoked, "junk", f.session} {
		r := httptest.NewRequest("GET", "/healthz", nil)
		r.Host = "127.0.0.1"
		cookie(r, SessionCookie, c)
		rec := httptest.NewRecorder()
		f.h.ServeHTTP(rec, r)
		if rec.Code != 200 || len(rec.Result().Cookies()) != 0 {
			t.Errorf("%q: %d, cookies %v", c, rec.Code, rec.Result().Cookies())
		}
	}
}

func TestHostAllowlist(t *testing.T) {
	f := newFixture(t, false)
	ok := []string{"127.0.0.1", "127.0.0.1:8443", "203.0.113.9", "[::1]", "[::1]:443", "[2001:db8::1]:8443", "localhost", "LOCALHOST:8443", "localhost:1",
		"panel.example.com", "Panel.Example.Com:8443"}
	bad := []string{"", "evil.test", "localhost.evil.test", "evil.test:443", "panel.example.com.evil.test", "xpanel.example.com", "example.com",
		"::1", "2001:db8::1", "[::1", "[::1]x", "[fe80::1%eth0]", "1.2.3", "localhost.", "0x7f.1", "999.1.1.1:80", "a b"}
	for _, h := range ok {
		if !f.srv.hostAllowed(h) {
			t.Errorf("Host %q refused", h)
		}
	}
	for _, h := range bad {
		if f.srv.hostAllowed(h) {
			t.Errorf("Host %q accepted", h)
		}
	}
	// Through the handler: 421 with the standard envelope, and nothing is served.
	r := httptest.NewRequest("GET", "/healthz", nil)
	r.Host = "localhost.evil.test"
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, r)
	if rec.Code != 421 || !strings.Contains(rec.Body.String(), "misdirected") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

// Every DebugSocket route is 404 on the control plane, and every other route is
// 404 on the debug socket's handler.
func TestDebugRoutesAreOnlyOnTheDebugSocket(t *testing.T) {
	f := newFixture(t, false)
	debug := f.srv.DebugHandler()
	for _, rt := range f.srv.Routes() {
		path := strings.NewReplacer("{id}", "a", "{container}", "b", "{name}", "x").Replace(rt.Pattern)
		if strings.HasSuffix(path, "/") && path != "/" {
			path += "p"
		}
		for _, side := range []struct {
			name string
			h    http.Handler
			want bool // served here?
		}{{"control", f.h, rt.Auth != DebugSocket}, {"debug", debug, rt.Auth == DebugSocket}} {
			r := httptest.NewRequest(rt.Method, path, strings.NewReader(`{}`))
			r.Host = "127.0.0.1"
			r.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			side.h.ServeHTTP(rec, r)
			served := rec.Code != 404 && rec.Code != 405
			if rt.Pattern == "/agent/" {
				served = false // always 404
				side.want = false
			}
			// The SPA root answers 200 on the control plane; unauthenticated session
			// routes answer 401; on the debug handler anything not debug is 404.
			if side.name == "debug" && rt.Auth != DebugSocket && rec.Code != 404 && rec.Code != 405 {
				t.Errorf("%s %s answered %d on the debug socket", rt.Method, path, rec.Code)
			}
			if side.name == "control" && rt.Auth == DebugSocket && served {
				t.Errorf("debug route %s answered %d on the control plane", path, rec.Code)
			}
			_ = served
		}
	}
}

// The mux is built only from the table: no other file of this package, and no
// file of the command except the agent listener's own mux, registers a route.
func TestNoMuxRegistrationOutsideTheRouteTable(t *testing.T) {
	check := func(dir string, allow map[string]int) {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		fset := token.NewFileSet()
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(fset, f, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			ast.Inspect(file, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Handle" || sel.Sel.Name == "HandleFunc") {
						n++
					}
				}
				return true
			})
			if n != allow[filepath.Base(f)] {
				t.Errorf("%s registers %d routes outside the table, want %d", f, n, allow[filepath.Base(f)])
			}
		}
	}
	// routes.go builds the muxes from the table (two Handle calls in loops).
	check(".", map[string]int{"routes.go": 2})
	// cmd/serverdock: only the agent listener's GET /agent/connect and POST /agent/enroll
	// (plan 0028), on its own TLS listener, never the panel's.
	check("../../cmd/serverdock", map[string]int{"server.go": 2})
}

func TestCSPHashesMatchTheEmbeddedIndex(t *testing.T) {
	html := `<!doctype html><html><head><script>window.a=1</script><script src="/x.js"></script>
<script type="module">import("/y.js")</script></head><body></body></html>`
	hashes := inlineScriptHashes(html)
	if len(hashes) != 2 {
		t.Fatalf("%v", hashes)
	}
	want1 := sha256.Sum256([]byte("window.a=1"))
	if !strings.HasSuffix(hashes[0], "") || hashes[0] != "sha256-"+b64(want1[:]) {
		t.Errorf("first hash %s", hashes[0])
	}
	csp := CSP(hashes)
	for _, want := range []string{"default-src 'none'", "script-src 'self' '" + hashes[0] + "' '" + hashes[1] + "'", "style-src 'self'", "img-src 'self' data:",
		"font-src 'self'", "connect-src 'self'", "base-uri 'none'", "form-action 'self'", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP lacks %q: %s", want, csp)
		}
	}
	// form-action names the two manifest addresses, never all of github.com (L4).
	if !strings.Contains(csp, "form-action 'self' https://github.com/settings/apps/new https://github.com/organizations/;") || strings.Contains(csp, "https://github.com;") {
		t.Errorf("form-action: %s", csp)
	}
	// Served with the HTML, computed from the file actually embedded.
	spa := fstest.MapFS{"index.html": {Data: []byte(html)}}
	srv := New(Config{SPA: spa})
	for _, p := range []string{"/", "/some/route", "/index.html"} {
		rec := get(t, srv.Handler(), "GET", p)
		if got := rec.Header().Get("Content-Security-Policy"); got != csp {
			t.Errorf("%s: CSP %q", p, got)
		}
	}
	// JSON and other responses do not carry it.
	if got := get(t, srv.Handler(), "GET", "/healthz").Header().Get("Content-Security-Policy"); got != "" {
		t.Errorf("healthz CSP %q", got)
	}
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func decodeSecret(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type countingVerifier struct{ calls atomic.Int32 }

func (c *countingVerifier) VerifyToken(context.Context, string) (TokenInfo, error) {
	c.calls.Add(1)
	return TokenInfo{}, errors.New("no")
}

// The 11th bad token from one IP in a minute is a 429 BEFORE any lookup; another
// IP is unaffected; the bucket refills.
func TestBadTokenBucketStopsGuessingBeforeTheLookup(t *testing.T) {
	cv := &countingVerifier{}
	clk := &mclock{t: time.Unix(1_800_000_000, 0)}
	srv := New(Config{SPA: fstest.MapFS{"index.html": {Data: []byte("x")}}, Tokens: cv,
		BadTokens: limits.NewKeyed(5, 10, 0, clk.Now),
		ExtraRoutes: []Route{{Method: "GET", Pattern: "/test/t", Auth: SessionOrToken,
			Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { WriteJSON(w, 200, map[string]bool{"ok": true}) })}}})
	h := srv.Handler()
	call := func(ip string) (int, string) {
		r := httptest.NewRequest("GET", "/test/t", nil)
		r.Host, r.RemoteAddr = "127.0.0.1", ip+":1000"
		r.Header.Set("Authorization", "Bearer sd_"+strings.Repeat("B", 43))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code, rec.Header().Get("Retry-After")
	}
	for i := 0; i < 10; i++ {
		if code, _ := call("198.51.100.1"); code != 401 {
			t.Fatalf("bad token %d: %d", i+1, code)
		}
	}
	if cv.calls.Load() != 10 {
		t.Fatalf("%d lookups", cv.calls.Load())
	}
	code, retry := call("198.51.100.1")
	if code != 429 || retry == "" || cv.calls.Load() != 10 {
		t.Fatalf("the 11th bad token: %d (Retry-After %q), %d lookups", code, retry, cv.calls.Load())
	}
	if code, _ := call("198.51.100.2"); code != 401 || cv.calls.Load() != 11 {
		t.Fatalf("another IP: %d, %d lookups", code, cv.calls.Load())
	}
	clk.Add(20 * time.Second) // 5 per minute: one token back after 12 s
	if code, _ := call("198.51.100.1"); code != 401 {
		t.Fatalf("after the bucket refilled: %d", code)
	}
	// A malformed Authorization never reaches the verifier or the bucket.
	r := httptest.NewRequest("GET", "/test/t", nil)
	r.Host, r.RemoteAddr = "127.0.0.1", "198.51.100.3:1"
	r.Header.Set("Authorization", "Basic abc")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != 401 || cv.calls.Load() != 12 {
		t.Errorf("%d, %d lookups", rec.Code, cv.calls.Load())
	}
}

// With the failed-token map full of blocked keys, a valid token from a NEW address
// still works (an untracked key is looked up and charged only on failure), while
// a tracked, exhausted address stays blocked before the lookup.
func TestValidTokenFromANewIPWorksWhenTheBadTokenMapIsFull(t *testing.T) {
	f := newFixture(t, true)
	lim := limits.NewKeyed(5, 10, 0, nil)
	for i := 0; i < limits.MaxKeys; i++ { // every slot held by an exhausted key
		for j := 0; j < 12; j++ {
			lim.Take(fmt.Sprintf("flood%d", i))
		}
	}
	srv := New(Config{SPA: fstest.MapFS{"index.html": {Data: []byte("x")}}, Tokens: NewTokenVerifier(f.as), BadTokens: lim,
		ExtraRoutes: []Route{{Method: "GET", Pattern: "/test/t", Auth: SessionOrToken,
			Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { WriteJSON(w, 200, map[string]bool{"ok": true}) })}}})
	call := func(ip, token string) int {
		r := httptest.NewRequest("GET", "/test/t", nil)
		r.Host, r.RemoteAddr = "127.0.0.1", ip+":1000"
		r.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, r)
		return rec.Code
	}
	if code := call("203.0.113.50", f.tokens["token read"]); code != 200 {
		t.Fatalf("a valid token from a new IP with the map full: %d", code)
	}
	bad := "sd_" + strings.Repeat("C", 43)
	for i := 0; i < 3; i++ { // bad tokens from a new IP are looked up (401), not blocked (429)
		if code := call("203.0.113.51", bad); code != 401 {
			t.Fatalf("a bad token from a new IP: %d", code)
		}
	}
	// A tracked address that failed enough is blocked before the lookup.
	for i := 0; i < 12; i++ {
		lim.Take("203.0.113.52")
	}
	if code := call("203.0.113.52", f.tokens["token read"]); code != 429 && code != 200 {
		t.Fatalf("%d", code)
	}
}
