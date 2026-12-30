package api

import (
	"context"
	"net/http"
	"net/netip"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/limits"
)

// PanelGuard is what the control plane knows of the panel domain (plan 0006 D14).
type PanelGuard interface {
	// PanelDomain is the panel domain of the last successfully loaded proxy
	// configuration, or "". The Host allowlist follows it, for a set and for a clear.
	PanelDomain() string
	// RefuseSignIn reports whether the panel domain is trusted for redirects (a trusted
	// certificate, no newer failure, keep-IP off). Evaluating it raises the re-secure
	// checklist (D14), so it is called only for a request the refusal may apply to.
	RefuseSignIn(ctx context.Context) (domain string, refuse bool)
}

// SignInRefusedCode is the error code of the refused sign-in.
const SignInRefusedCode = "sign_in_elsewhere"

// refusedActions are the account actions refused on an affected address (D14). Logout
// and auth.sessions_revoke are not here: removing access always works.
var refusedActions = map[string]bool{
	"auth.password_change":       true,
	"auth.totp_reenroll_begin":   true,
	"auth.totp_reenroll_confirm": true,
	"auth.recovery_regenerate":   true,
}

// refusedRoutes are the sign-in routes refused on an affected address, by the
// pattern the route table matched (so the check is on the route after the mux's own
// path cleaning, never a prefix match).
var refusedRoutes = map[string]bool{
	"POST /api/v1/setup/enroll":   true,
	"POST /api/v1/setup/complete": true,
	"POST /api/v1/join/begin":     true,
	"POST /api/v1/join/complete":  true,
	"POST /api/v1/reset/begin":    true,
	"POST /api/v1/reset/complete": true,
	"POST /api/v1/auth/login":     true,
	"POST /api/v1/auth/2fa":       true,
	"POST /api/v1/auth/reauth":    true,
	// Passkeys (plan 0013) are refused off the panel domain anyway; listing them
	// here gives the same "sign in at" answer as the other sign-in routes.
	"POST /api/v1/auth/2fa/passkey/begin": true,
	"POST /api/v1/auth/passkey/begin":     true,
	"POST /api/v1/auth/passkey/login":     true,
}

// isSignInRoute: the matched route is one of the refused routes, or the action route
// with one of the refused action names (the name is the same path value runAction uses).
func isSignInRoute(r *http.Request, rt Route) bool {
	key := rt.Method + " " + rt.Pattern
	if refusedRoutes[key] {
		return true
	}
	return key == "POST /api/v1/actions/{name}" && refusedActions[r.PathValue("name")]
}

// affectedHost: the request came to a panel host that is not the panel domain and
// not a loopback address. The loopback exemption needs BOTH a loopback Host and a
// loopback TCP peer: a remote client that sends "Host: localhost" is not exempt. The
// peer is the single X-Forwarded-For value Caddy always overwrites.
func affectedHost(r *http.Request, panelDomain string) bool {
	key, ok := domains.NormaliseHost(r.Host)
	if !ok {
		return true
	}
	if key == panelDomain {
		return false
	}
	loopbackHost := key == "localhost"
	if !loopbackHost {
		lit := strings.TrimSuffix(strings.TrimPrefix(key, "["), "]")
		if a, err := netip.ParseAddr(lit); err == nil {
			loopbackHost = a.Unmap().IsLoopback()
		}
	}
	if loopbackHost {
		if peer, ok := limits.PeerAddr(r); ok && peer.IsLoopback() {
			return false
		}
	}
	return true
}

// refuseIPSignIn answers 403 and returns true when the request must be refused.
func (s *Server) refuseIPSignIn(w http.ResponseWriter, r *http.Request, rt Route) bool {
	g := s.cfg.Panel
	if g == nil || !isSignInRoute(r, rt) {
		return false
	}
	pd := g.PanelDomain()
	if pd == "" || !affectedHost(r, pd) {
		return false
	}
	domain, refuse := g.RefuseSignIn(r.Context())
	if !refuse {
		return false
	}
	WriteErrorFields(w, http.StatusForbidden, SignInRefusedCode, "Sign in at https://"+domain, map[string]any{"sign_in_url": "https://" + domain})
	return true
}
