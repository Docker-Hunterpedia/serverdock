package proxy

import (
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

// The host table (plan 0006 D2): what each app domain answers on :443 and :80,
// swapped as one immutable value beside the port table (app.go), so a deploy
// switch, a move or the keep-IP toggle never loads a Caddy config. Server mode
// only; the remote agent never stores one.

// hostEntry is one domain's answer: a static page (upstream == "") or an upstream.
type hostEntry struct {
	status     int
	body       []byte
	retryAfter string
	upstream   string // "ip:port"
	test       bool   // the domain asks for test certificates
}

// hostTable is never modified after it is stored.
type hostTable struct {
	apps map[string]hostEntry // key: the domain's ASCII name
	// panelDomain is the panel's own name ("" = none) and keepIP is the break-glass
	// switch (D14). Neither is a config input of its own: the panel domain also
	// sits in the TLS part (certificate, HSTS), keepIP is table-only.
	panelDomain string
	keepIP      bool
	// failedAt is the control plane's record of the newest cert_failed of kind
	// unauthorized, dns or connection for the panel domain (zero: none).
	failedAt time.Time
}

// hosts is the table the host handlers read. nil means "no domains".
var hosts atomic.Pointer[hostTable]

func newHostTable(ds []Domain, panelDomain string, keepIP bool) *hostTable {
	t := &hostTable{apps: make(map[string]hostEntry, len(ds)), panelDomain: panelDomain, keepIP: keepIP}
	for _, d := range ds {
		e := hostEntry{test: d.Test}
		switch {
		case d.Upstream != "":
			e.upstream = d.Upstream
		case d.Static != nil:
			e.status, e.body = d.Static.Status, []byte(d.Static.Body)
			if d.Static.RetryAfter > 0 {
				e.retryAfter = strconv.Itoa(d.Static.RetryAfter)
			}
		default:
			s := NotRunning()
			e.status, e.body = s.Status, []byte(s.Body)
		}
		t.apps[d.Host] = e
	}
	return t
}

// serveHost is the serverdock_app handler in host mode (route B on :443): a
// known name gets its upstream or page, anything else gets 421 and never reaches
// the control plane.
func serveHost(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	key, ok := domains.NormaliseHost(r.Host)
	var e hostEntry
	found := false
	if t := hosts.Load(); ok && t != nil {
		e, found = t.apps[key]
	}
	if !found {
		misdirected(w)
		return nil
	}
	if e.upstream == "" {
		writePage(w, e.status, e.body, e.retryAfter)
		return nil
	}
	caddyhttp.SetVar(r.Context(), upstreamVar, e.upstream)
	return next.ServeHTTP(w, r)
}

func writePage(w http.ResponseWriter, status int, body []byte, retryAfter string) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	if retryAfter != "" {
		h.Set("Retry-After", retryAfter)
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func misdirected(w http.ResponseWriter) {
	writePage(w, http.StatusMisdirectedRequest, []byte("misdirected request\n"), "")
}
