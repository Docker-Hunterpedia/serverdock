package hub

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/limits"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
)

// Enrolled servers (plan 0028, ADR 0027): a one-time token buys a client
// certificate; the certificate is the server's identity from then on, and the
// registry decides whether it is still good.

// EnrollPath is the enrollment endpoint on the agent listener.
const EnrollPath = "/agent/enroll"

const (
	// MaxEnrollBody bounds the enrollment request.
	MaxEnrollBody = 8 << 10
	// enrollReadTimeout bounds reading that body (the listener has no ReadTimeout).
	enrollReadTimeout = 5 * time.Second
	// recheckTimeout bounds the registry read before an op.
	recheckTimeout = 2 * time.Second
)

// ErrRevoked is returned for an op on a session whose registration no longer
// holds (revoked, re-enrolled, or a shared-token session for a name that is now
// registered); the session is closed.
var ErrRevoked = errors.New("hub: this server's registration changed (revoked or re-enrolled); the session was closed")

// ErrRegistryUnavailable is returned when the server registry could not be read
// (a busy or failing database). It is not a refusal: the session stays open and
// nothing is counted against the agent's address.
var ErrRegistryUnavailable = errors.New("hub: the server registry could not be read; try again")

// errNotRegistered: a certificate this hub's CA signed, but not the one the
// registry holds now (revoked, replaced or the name was removed).
var errNotRegistered = errors.New("this certificate is revoked or was replaced: re-enroll this server")

// Registry is what the hub needs from internal/servers.
type Registry interface {
	Authenticate(ctx context.Context, name, serial, sha string) (string, bool, error)
	Known(ctx context.Context, name string) (bool, error)
	Enroll(ctx context.Context, token string, csrDER []byte, from string) (servers.Enrolled, error)
}

// credential is how a remote session authenticated: a certificate (serial and
// fingerprint), or the shared token (zero).
type credential struct{ serial, sha string }

// key is the session and slot map key: names are one server in any case.
func key(id string) string { return strings.ToLower(id) }

// WithRegistry enables enrolled servers: certificate sessions, the enrollment
// endpoint, and the per-op re-check. ca verifies client certificates.
func WithRegistry(reg Registry, ca *pki.Manager) Option {
	return func(h *Hub) { h.reg, h.ca = reg, ca }
}

// refuse answers a failed credential: counted on the per-IP limiter, one log line
// per IP per minute (never the credential).
func (h *Hub) refuse(w http.ResponseWriter, ip string, code int, msg string) {
	h.fails.Take(ip)
	if h.failLogs.Take(ip) {
		h.log.Warn("agent authentication failed", "client", ip, "reason", msg)
	}
	http.Error(w, msg, code)
}

func (h *Hub) authCert(ctx context.Context, chain []*x509.Certificate) (pki.AgentIdentity, error) {
	if h.reg == nil || h.ca == nil {
		return pki.AgentIdentity{}, errors.New("this hub does not accept server certificates")
	}
	ident, err := h.ca.VerifyAgent(chain)
	if err != nil {
		return pki.AgentIdentity{}, err
	}
	stored, ok, err := h.reg.Authenticate(ctx, ident.Name, ident.Serial, ident.SHA256)
	if err != nil {
		return pki.AgentIdentity{}, ErrRegistryUnavailable
	}
	if !ok {
		return pki.AgentIdentity{}, errNotRegistered
	}
	ident.Name = stored
	return ident, nil
}

// tokenNameFree refuses the shared token for a name the registry knows, or one
// held by a certificate session (in any case).
func (h *Hub) tokenNameFree(ctx context.Context, id string) error {
	if s, ok := h.Get(id); ok && s.cred.serial != "" {
		return errors.New("this name belongs to an enrolled server")
	}
	if h.reg == nil {
		return nil
	}
	known, err := h.reg.Known(ctx, id)
	if err != nil {
		return ErrRegistryUnavailable
	}
	if known {
		return errors.New("this name belongs to an enrolled server: it must connect with its certificate")
	}
	return nil
}

// stillValid re-reads the registry for a remote session.
func (h *Hub) stillValid(ctx context.Context, s *Session) error {
	if s.cred.serial != "" {
		_, ok, err := h.reg.Authenticate(ctx, s.ID, s.cred.serial, s.cred.sha)
		if err != nil {
			return ErrRegistryUnavailable
		}
		if !ok {
			return errors.New("certificate revoked or replaced")
		}
		return nil
	}
	known, err := h.reg.Known(ctx, s.ID)
	if err != nil {
		return ErrRegistryUnavailable
	}
	if known {
		return errors.New("the name is now a registered server")
	}
	return nil
}

// Disconnect closes the session of name (any case), if there is one. It reports
// whether one was closed. The local agent is never disconnected here.
func (h *Hub) Disconnect(name string) bool {
	if reservedID(name) {
		return false
	}
	h.mu.Lock()
	s, ok := h.sessions[key(name)]
	h.mu.Unlock()
	if ok {
		h.log.Info("agent session closed by the registry", "agent", s.ID)
		s.ys.Close()
	}
	return ok
}

type enrollRequest struct {
	Token string `json:"token"`
	CSR   string `json:"csr"`
}

// EnrollResponse is the answer to a successful enrollment.
type EnrollResponse struct {
	Name        string `json:"name"`
	Certificate string `json:"certificate"`
	CA          string `json:"ca"`
}

// EnrollHandler serves POST /agent/enroll (plan 0028 D3). Order of checks, each
// refusing before the next:
//  1. the per-IP failure limiter shared with /agent/connect (429);
//  2. a client certificate on the connection (400: enrollment is token-only);
//  3. a body of at most 8 KiB read within 5 s, one JSON object, no unknown fields (400);
//  4. the token's shape (401, counted) and the CSR: one PEM block, P-256, valid
//     signature (400, counted);
//  5. the registry's compare-and-update (401, counted).
//
// The token is never logged or echoed.
func (h *Hub) EnrollHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := limits.ClientIP(r)
		if blocked, retry := h.fails.Blocked(ip); blocked {
			w.Header().Set("Retry-After", strconv.Itoa(int(retry/time.Second)+1))
			http.Error(w, "too many failed attempts", http.StatusTooManyRequests)
			return
		}
		if h.reg == nil {
			http.Error(w, "enrollment is not available on this hub", http.StatusServiceUnavailable)
			return
		}
		if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 {
			http.Error(w, "enroll without a client certificate", http.StatusBadRequest)
			return
		}
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(enrollReadTimeout))
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxEnrollBody))
		if err != nil {
			http.Error(w, "request body too large or too slow", http.StatusBadRequest)
			return
		}
		var req enrollRequest
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil || dec.More() {
			http.Error(w, "bad request: one JSON object with token and csr", http.StatusBadRequest)
			return
		}
		if _, err := dec.Token(); !errors.Is(err, io.EOF) {
			http.Error(w, "bad request: one JSON object with token and csr", http.StatusBadRequest)
			return
		}
		if !servers.ValidTokenFormat(req.Token) {
			h.refuse(w, ip, http.StatusUnauthorized, "the enrollment token is wrong, expired or already used")
			return
		}
		blk, rest := pem.Decode([]byte(req.CSR))
		if blk == nil || blk.Type != "CERTIFICATE REQUEST" || len(bytes.TrimSpace(rest)) != 0 || len(blk.Headers) != 0 {
			h.refuse(w, ip, http.StatusBadRequest, "bad certificate request: one PEM CERTIFICATE REQUEST block")
			return
		}
		got, err := h.reg.Enroll(r.Context(), req.Token, blk.Bytes, ip)
		switch {
		case errors.Is(err, servers.ErrBadToken):
			h.refuse(w, ip, http.StatusUnauthorized, "the enrollment token is wrong, expired or already used")
			return
		case errors.Is(err, pki.ErrBadCSR):
			h.refuse(w, ip, http.StatusBadRequest, "bad certificate request: an ECDSA P-256 key with a valid signature")
			return
		case errors.Is(err, servers.ErrNoAuthority):
			http.Error(w, "enrollment is not available on this hub", http.StatusServiceUnavailable)
			return
		case err != nil:
			h.log.Error("server enrollment failed", "client", ip, "err", err.Error())
			http.Error(w, "enrollment failed on the hub", http.StatusInternalServerError)
			return
		}
		// A re-enrolled server's old certificate is dead: close its session now.
		h.Disconnect(got.Name)
		h.log.Info("server enrolled", "server", got.Name, "client", ip, "serial", got.Cert.Serial)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(EnrollResponse{Name: got.Name, Certificate: string(pki.PEMCert(got.Cert.DER)), CA: string(h.ca.CAPEM())})
	})
}
