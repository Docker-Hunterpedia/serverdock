package api

import (
	"context"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"runtime/pprof"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/limits"
	"github.com/Docker-Hunterpedia/serverdock/internal/mcp"
	"github.com/Docker-Hunterpedia/serverdock/internal/memstat"
)

// AuthKind says which credential a route reads (docs/plans/0003, "Credential
// resolution"). Only that credential is read; everything else on the request is
// ignored for authentication.
type AuthKind int

const (
	// Public: no credential. A session or pending cookie is not used to authenticate.
	Public AuthKind = iota
	// SetupOpen: no credential; the setup token travels in the POST body, and the
	// route answers 404 once an admin exists.
	SetupOpen
	// JoinOpen: no credential; an invitation's token travels in the POST body (plan 0039).
	JoinOpen
	// Pending2FA: only the __Host-sd_pending cookie.
	Pending2FA
	// Session: only the __Host-sd_session cookie (an Authorization header is a 400).
	Session
	// SessionOrToken: Authorization if present (cookies then ignored entirely),
	// otherwise the session cookie.
	SessionOrToken
	// DebugSocket: no credential (filesystem permissions); mounted only on the
	// debug listener, never on the control plane.
	DebugSocket
	// Signature: the credential is the delivery's signature, checked by the handler
	// before the body is parsed (the webhook routes, plan 0007). No cookie or token
	// is read.
	Signature
)

func (k AuthKind) String() string {
	return [...]string{"Public", "SetupOpen", "JoinOpen", "Pending2FA", "Session", "SessionOrToken", "DebugSocket", "Signature"}[k]
}

// Route is one entry of the route table. Every route of the control plane and of
// the debug socket is declared here, and the muxes are built only from this
// table (a test fails on any other mux registration in this package or in the
// command).
type Route struct {
	Method, Pattern string
	Auth            AuthKind
	// Upgrade marks a WebSocket route: it requires a session and an exact Origin.
	Upgrade bool
	Handler http.Handler
}

// Sessions resolves session cookies (auth.Store implements it).
type Sessions interface {
	LookupSession(ctx context.Context, secret string) (*auth.Session, error)
	PendingUser(ctx context.Context, secret string) (int64, error)
}

// Config is what New needs.
type Config struct {
	// SPA is the embedded single-page app.
	SPA fs.FS
	// Sessions resolves cookies; nil means every cookie is "no credential".
	Sessions Sessions
	// Tokens verifies API tokens (M2 step 8); nil means every bearer token is refused.
	Tokens TokenVerifier
	// Actions is the action registry behind POST /api/v1/actions/{name} and the
	// OpenAPI document; nil means those two routes do not exist. The api package
	// never receives the one-time system invoker.
	Actions ActionRunner
	// BadTokens limits failed bearer-token lookups per client IP (5 a minute, burst
	// 10, like the hub's agent token); nil means that default.
	BadTokens *limits.Keyed
	// Auth holds the setup and sign-in handlers (M2 step 6b); nil means stubs.
	Auth *AuthHandlers
	// PanelHosts are the extra names the Host allowlist accepts (--panel-host).
	PanelHosts []string
	// Panel follows the committed panel domain and decides the IP sign-in refusal
	// (plan 0006 D14). Nil means no panel domain exists (tests, --proxy=false).
	Panel PanelGuard
	// Access is the ShieldDock panel IP allowlist (plan 0015 D9): it wraps every control
	// plane route after the Host check. Nil means no allowlist (tests, agent mode). The
	// agent listener never goes through it: it is the hub's own TLS listener.
	Access AccessGate
	// DebugExtra registers further debug routes (the hub's /debug/agents...).
	DebugExtra []func(*http.ServeMux)
	// Hooks verifies webhook deliveries (plan 0007); nil makes the webhook routes 404.
	Hooks Hooks
	// RefusedPush records a delivery's call that was refused on its app, with the commit it
	// named (deploy.NoteRefusedPush decides whether there is something to record); nil records nothing.
	RefusedPush func(ctx context.Context, service, commit string) error
	// MCP is the read-only MCP endpoint (plan 0012); nil means POST /mcp answers 404.
	MCP *mcp.Server
	// LiveLogs opens a service's live output for the WebSocket route (plan 0011); nil
	// means the route does not exist.
	LiveLogs LiveLogOpener
	// TerminalAttach is the terminal's WebSocket (plan 0047); nil means the route does not
	// exist.
	TerminalAttach http.HandlerFunc
	// Uploads receives the archives of "serverdock up" (plan 0044); nil means the route
	// does not exist.
	Uploads UploadReceiver
	// Loads receives the files of "Load data" (plan 0057); nil means no such route.
	Loads LoadReceiver
	// StateUploads receives state backups to restore (plan 0054); nil means no route.
	StateUploads StateReceiver
	// UploadStall and UploadTotal bound a transfer; 0 is uploads.Stall and uploads.Total.
	UploadStall, UploadTotal time.Duration
	// TemplateLogo is the picture of a template of the catalog, by its id; nil means there
	// is none.
	TemplateLogo func(id string) (webp []byte, ok bool, err error)
	// ExtraRoutes are added to the table (tests: a SessionOrToken route and a
	// WebSocket route, until the real ones exist).
	ExtraRoutes []Route
	Log         *slog.Logger
	// WritesClosed, when set and true, answers 503 to every unsafe request except the
	// actions route (the registry refuses non-read actions itself, so reads keep
	// working): the M7b update closes writes before its rollback snapshot.
	WritesClosed func() bool
}

// AccessGate is the panel IP allowlist as the control plane sees it.
type AccessGate interface {
	Wrap(next http.Handler) http.Handler
}

// AuthHandlers are the pre-session endpoints.
type AuthHandlers struct {
	SetupStatus, SetupEnroll, SetupComplete, Login, TwoFA, SessionInfo, Reauth, Logout http.Handler
	JoinBegin, JoinComplete                                                            http.Handler
	// A new login with a reset code (plan 0055).
	ResetBegin, ResetComplete http.Handler
	// Passkey sign-in (plan 0013).
	PasskeyBegin, PasskeyLogin, TwoFAPasskeyBegin http.Handler
	// CodeTry puts an action that takes a one-time code of its own under the limiters of
	// auth/reauth. ok false: it has answered 429. report is told how the action ended.
	CodeTry func(w http.ResponseWriter, r *http.Request, user int64) (report func(error), ok bool)
}

// Server is the control-plane handler plus the debug handler.
type Server struct {
	cfg    Config
	routes []Route
	hosts  map[string]bool
	log    *slog.Logger
	// badTokens is the failed-token limiter.
	badTokens *limits.Keyed
	// verifyLimiter is audit.verify's hard-coded REST limit (2 a minute per actor).
	verifyLimiter *limits.Keyed
	// liveSlots bounds the live log streams open at once (MaxLiveStreams).
	liveSlots chan struct{}
	// bodyTime is how long a request body may take (a test shortens it).
	bodyTime time.Duration
	// openBodies and largeDeliveries bound what clients without a credential occupy (body.go).
	openBodies, largeDeliveries *places
	deliveryLogged              atomic.Int64 // when a lost delivery was last logged
}

// New builds the route table and the servers' muxes from it.
func New(cfg Config) *Server {
	s := &Server{cfg: cfg, hosts: map[string]bool{}, log: cfg.Log, badTokens: cfg.BadTokens, liveSlots: make(chan struct{}, MaxLiveStreams), bodyTime: bodyTime,
		openBodies: newPlaces(openBodies, openBodiesPerClient), largeDeliveries: newPlaces(largeDeliveries, largeDeliveriesPerClient)}
	if s.badTokens == nil {
		s.badTokens = limits.NewKeyed(5, 10, 0, nil)
	}
	s.verifyLimiter = limits.NewKeyed(verifyLimitPerMinute, verifyLimitPerMinute, 0, nil)
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	for _, h := range cfg.PanelHosts {
		s.hosts[strings.ToLower(strings.TrimSuffix(h, "."))] = true
	}
	s.routes = s.table()
	return s
}

func stub(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"stub":true}` + "\n"))
}

// table is THE route table.
func (s *Server) table() []Route {
	a := s.cfg.Auth
	if a == nil {
		a = &AuthHandlers{}
	}
	or := func(h http.Handler) http.Handler {
		if h == nil {
			return http.HandlerFunc(stub)
		}
		return h
	}
	debugMux := http.NewServeMux()
	for _, f := range s.cfg.DebugExtra {
		f(debugMux)
	}
	rs := []Route{
		{Method: "GET", Pattern: "/healthz", Auth: Public, Handler: http.HandlerFunc(healthz)},
		{Method: "GET", Pattern: "/", Auth: Public, Handler: spaHandler(s.cfg.SPA)},
		// Remote agents connect to the hub's own TLS listener, never here: without
		// this the SPA fallback would answer for /agent/connect.
		{Method: "GET", Pattern: "/agent/", Auth: Public, Handler: http.NotFoundHandler()},
		{Method: "GET", Pattern: "/api/v1/setup/status", Auth: Public, Handler: or(a.SetupStatus)},
		{Method: "POST", Pattern: "/api/v1/setup/enroll", Auth: SetupOpen, Handler: or(a.SetupEnroll)},
		{Method: "POST", Pattern: "/api/v1/setup/complete", Auth: SetupOpen, Handler: or(a.SetupComplete)},
		{Method: "POST", Pattern: "/api/v1/join/begin", Auth: JoinOpen, Handler: or(a.JoinBegin)},
		{Method: "POST", Pattern: "/api/v1/join/complete", Auth: JoinOpen, Handler: or(a.JoinComplete)},
		{Method: "POST", Pattern: "/api/v1/reset/begin", Auth: JoinOpen, Handler: or(a.ResetBegin)},
		{Method: "POST", Pattern: "/api/v1/reset/complete", Auth: JoinOpen, Handler: or(a.ResetComplete)},
		{Method: "POST", Pattern: "/api/v1/auth/login", Auth: Public, Handler: or(a.Login)},
		{Method: "POST", Pattern: "/api/v1/auth/2fa", Auth: Pending2FA, Handler: or(a.TwoFA)},
		{Method: "POST", Pattern: "/api/v1/auth/2fa/passkey/begin", Auth: Pending2FA, Handler: or(a.TwoFAPasskeyBegin)},
		{Method: "POST", Pattern: "/api/v1/auth/passkey/begin", Auth: Public, Handler: or(a.PasskeyBegin)},
		{Method: "POST", Pattern: "/api/v1/auth/passkey/login", Auth: Public, Handler: or(a.PasskeyLogin)},
		{Method: "GET", Pattern: "/api/v1/auth/session", Auth: Session, Handler: or(a.SessionInfo)},
		{Method: "POST", Pattern: "/api/v1/auth/reauth", Auth: Session, Handler: or(a.Reauth)},
		{Method: "POST", Pattern: "/api/v1/auth/logout", Auth: Session, Handler: or(a.Logout)},
		{Method: "GET", Pattern: templateLogoPattern, Auth: Session, Handler: http.HandlerFunc(s.templateLogo)},
		// Webhooks (plan 0007): the signature is the credential.
		{Method: "POST", Pattern: "/api/v1/hooks/github", Auth: Signature, Handler: s.hookHandler(true)},
		{Method: "POST", Pattern: "/api/v1/hooks/{id}", Auth: Signature, Handler: s.hookHandler(false)},
		// MCP (plan 0012): a read-scope bearer token only (the handler refuses sessions
		// and higher scopes); no SSE stream and no sessions, so GET and DELETE are 405.
		{Method: "POST", Pattern: "/mcp", Auth: SessionOrToken, Handler: http.HandlerFunc(s.mcpPost)},
		{Method: "GET", Pattern: "/mcp", Auth: Public, Handler: http.HandlerFunc(mcpMethod)},
		{Method: "DELETE", Pattern: "/mcp", Auth: Public, Handler: http.HandlerFunc(mcpMethod)},
		// Debug socket only.
		{Method: "GET", Pattern: "/debug/mem", Auth: DebugSocket, Handler: http.HandlerFunc(debugMem)},
		{Method: "GET", Pattern: "/debug/goroutines", Auth: DebugSocket, Handler: http.HandlerFunc(debugGoroutines)},
		{Method: "GET", Pattern: "/debug/agents", Auth: DebugSocket, Handler: debugMux},
		{Method: "GET", Pattern: "/debug/agents/{id}/logs/{container}", Auth: DebugSocket, Handler: debugMux},
	}
	rs = append(rs, s.restRoutes()...)
	rs = append(rs, s.liveRoutes()...)
	rs = append(rs, s.uploadRoutes()...)
	rs = append(rs, s.loadRoutes()...)
	if s.cfg.TerminalAttach != nil {
		rs = append(rs, Route{Method: "GET", Pattern: "/api/v1/terminals/{id}/attach", Auth: Session, Upgrade: true, Handler: s.cfg.TerminalAttach})
	}
	return append(rs, s.cfg.ExtraRoutes...)
}

// debugGoroutines writes a full goroutine dump (the same text a SIGQUIT prints, with
// each goroutine's wait state, e.g. "sleep" or "select, 3 minutes"). The idle-memory
// check reads it to confirm every timer-parked goroutine has a Background work row.
// Debug socket only, so it carries stack traces to the service user and nobody else.
func debugGoroutines(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_ = pprof.Lookup("goroutine").WriteTo(w, 2)
}

func debugMem(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(memstat.Read())
}

// Routes returns the table (tests, and the OpenAPI document later).
func (s *Server) Routes() []Route { return append([]Route(nil), s.routes...) }

// Handler serves the control plane: every route except the DebugSocket ones.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, rt := range s.routes {
		if rt.Auth == DebugSocket {
			continue
		}
		mux.Handle(rt.Method+" "+rt.Pattern, s.wrap(rt))
	}
	return s.outer(mux)
}

// DebugHandler serves only the DebugSocket routes, on the debug unix socket.
func (s *Server) DebugHandler() http.Handler {
	mux := http.NewServeMux()
	for _, rt := range s.routes {
		if rt.Auth == DebugSocket {
			mux.Handle(rt.Method+" "+rt.Pattern, rt.Handler)
		}
	}
	return headers(mux)
}

func mcpMethod(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Allow", "POST")
	WriteError(w, http.StatusMethodNotAllowed, "method_not_allowed", "this MCP endpoint has no event stream and no sessions: send each JSON-RPC message with POST")
}

// mcpPost is POST /mcp: only a bearer API token whose scope is exactly read (plan 0012 D2).
func (s *Server) mcpPost(w http.ResponseWriter, r *http.Request) {
	p := PrincipalFrom(r.Context())
	if p.Kind != TokenPrincipal {
		w.Header().Set("WWW-Authenticate", `Bearer realm="serverdock-mcp"`)
		WriteError(w, http.StatusUnauthorized, "mcp_token_required", "MCP needs an API token with read scope in the Authorization header (Settings › Security › API tokens)")
		return
	}
	if p.Token.Scope != "read" {
		WriteError(w, http.StatusForbidden, "mcp_read_token_only", "MCP accepts only tokens with read scope; this one has "+p.Token.Scope+" scope. Create a read token for your AI client.")
		return
	}
	if s.cfg.MCP == nil {
		WriteError(w, http.StatusNotFound, "not_found", "no such route")
		return
	}
	s.cfg.MCP.ServeHTTP(w, r, p.Token.ID, p.Token.Role)
}
