package proxy

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/Docker-Hunterpedia/serverdock/internal/cfranges"
	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/guard"
	"github.com/Docker-Hunterpedia/serverdock/internal/netdata"
)

// Rules, limits, probe pack and bans (plan 0040, track 40-C): internal/guard decides, this
// file asks it and writes the answers.

// The guard's memory: one per process, like the tables, made with the first policy.
var guardMemory atomic.Pointer[guard.State]

func guardNow() *guard.State {
	if s := guardMemory.Load(); s != nil {
		return s
	}
	guardMemory.CompareAndSwap(nil, guard.New())
	return guardMemory.Load()
}

// useNetData says where this agent keeps the network data.
func useNetData(data string) {
	if data != "" {
		guardNow().SetData(netdata.Shared(netdata.Dir(data)))
	}
}

// compileGuard makes what guard() needs of one policy, once, so that no request and no table
// entry does it: SetPolicy calls it when the policy of a service (0: all apps) is set, and
// with nil when it goes away, where tables of the service are released. It runs under
// tableMu. The result is appPolicy.ownState, or allState for service 0.
var compileGuard = func(service int64, p *edgepolicy.Policy) any {
	set := guard.Compile(p)
	s := guardNow()
	s.Changed(service, set)
	if set == nil {
		return nil
	}
	country, tor, hosting := set.Needs()
	s.Warm(country, tor, hosting, hosting || p.Bans != nil || p.BrowserCheck || p.AttackUntil != 0)
	return set
}

// guards reports whether the policy asks the guard for anything: request IDs and the log
// alone do not.
func guards(p *edgepolicy.Policy) bool {
	return p != nil && (p.CloudflareOnly || len(p.Rules) > 0 || p.VisitorPerMin > 0 || p.AppPerMin > 0 || p.Probes != nil ||
		p.Bans != nil || p.Sensitive != nil || p.SigninDetect || p.BrowserCheck || p.AttackUntil != 0 || p.Log != nil && p.Log.Country)
}

// guardRequest is what the guard is told of r.
func (p *appPolicy) guardRequest(r *http.Request, v Visit, now time.Time) guard.Request {
	q := guard.Request{
		Service: p.service, Method: r.Method, Path: r.URL.Path, RawPath: r.URL.EscapedPath(), Agent: r.UserAgent(),
		FetchSite: r.Header.Get("Sec-Fetch-Site"), FetchDest: r.Header.Get("Sec-Fetch-Dest"),
		Addr: v.Addr, Local: v.Local, Now: now, Class: guard.NoAddr,
		FromCF: !v.Peer.IsValid() || cfranges.Contains(v.Peer), Tunnel: v.Via == ViaTunnel, Port: !secure(r, v),
	}
	switch v.Via {
	case ViaDirect, ViaProxy:
		q.Class = guard.Proven
	case ViaCloudflare, ViaTunnel:
		q.Class = guard.Claimed
	}
	if !q.Port {
		q.Domain, _ = configuredName(r, p.service)
	}
	if p.service == 0 { // apps with only the rules for all apps: keep them apart
		if host, port := configuredName(r, 0); port != 0 {
			q.Name = ":" + strconv.Itoa(port)
		} else {
			q.Name = host
		}
	}
	return q
}

// guard applies the rules in the plan's order and reports whether it wrote the response. The
// browser check is one step of that order. A panic of this code is counted and follows the
// app: one that restricts who may visit stays shut.
func (p *appPolicy) guard(w http.ResponseWriter, r *http.Request, visit Visit) (done bool) {
	own, _ := p.ownState.(*guard.Set)
	all, _ := p.allState.(*guard.Set)
	if !guards(p.own) && (p.all == nil || len(p.all.Rules) == 0) {
		return p.check(w, r, visit)
	}
	s := guardNow()
	defer func() {
		e := recover()
		if e == nil {
			return
		}
		if e == http.ErrAbortHandler {
			panic(e)
		}
		s.Refused(p.service, edgepolicy.ReasonError)
		if done = p.own.Restricts(); done {
			noteDecision(w, edgepolicy.ReasonError, 0, true)
			refusal(w, r, http.StatusServiceUnavailable, 30*time.Second)
		}
	}()
	q := p.guardRequest(r, visit, time.Now())
	if p.own != nil || p.all != nil {
		if h, ok := p.passHolder(r, visit); ok {
			q.Passed, q.Pass, q.ByPass = true, h.number, h.byNumber
		}
	}
	v := s.Before(all, own, &q)
	if o := p.own; o != nil && o.Log != nil && o.Log.Country {
		noteLookedUpCountry(w, s.Country(&q))
	}
	if v.Status != 0 {
		noteDecision(w, v.Reason, v.Rule, true)
		refusal(w, r, v.Status, v.Retry)
		return true
	}
	switch {
	case r.URL.Path == challengePath:
		if p.check(w, r, visit) {
			noteDecision(w, edgepolicy.ReasonCheck, 0, true)
			return true
		}
	case v.Allowed || q.Passed:
		stripPass(r)
	default:
		if v.Check && p.checkRule(w, r, visit, v.Every) || p.check(w, r, visit) {
			noteDecision(w, edgepolicy.ReasonCheck, v.Rule, true)
			return true
		}
	}
	if a := s.AppLimit(own, &q, v); a.Status != 0 {
		noteDecision(w, a.Reason, 0, true)
		refusal(w, r, a.Status, a.Retry)
		return true
	}
	return false
}

// observes reports whether the app's answers are looked at: strikes and sign-in abuse.
func (p *appPolicy) observes() bool { return p.own != nil && (p.own.Bans != nil || p.own.SigninDetect) }

// observe tells the guard what the app answered.
func (p *appPolicy) observe(r *http.Request, visit Visit, status int) {
	if status != 401 && status != 403 && status != 404 && status != 405 && status != 410 ||
		caddyhttp.GetVar(r.Context(), upstreamVar) == nil { // our own page, not the app
		return
	}
	own, _ := p.ownState.(*guard.Set)
	all, _ := p.allState.(*guard.Set)
	s := guardNow()
	defer func() {
		if recover() != nil { // the answer is on its way; only the strike is lost
			s.Refused(p.service, edgepolicy.ReasonError)
		}
	}()
	q := p.guardRequest(r, visit, time.Now())
	s.Observe(all, own, &q, status)
}

// ---- what a refused visitor sees ----

// The words say what happened and what the visitor can do, and nothing about the rule.
var refusals = map[int][2]string{
	http.StatusForbidden:          {"Access not allowed", "This page cannot be opened from your connection. If you think this is a mistake, contact the site's owner."},
	http.StatusNotFound:           {"Page not found", "There is no page at this address. Check the address, or go to the site's start page."},
	http.StatusTooManyRequests:    {"Too many requests", "Too many requests arrived. Wait a moment, then try again."},
	http.StatusServiceUnavailable: {"Temporarily unavailable", "Your connection could not be checked. Wait a moment, then try again."},
}

// refusal answers a request the guard does not let through: a small page for a browser,
// plain text otherwise.
func refusal(w http.ResponseWriter, r *http.Request, status int, retry time.Duration) {
	h := w.Header()
	if retry > 0 {
		h.Set("Retry-After", strconv.Itoa(int(math.Ceil(retry.Seconds()))))
	}
	text := refusals[status]
	smallPage(w, r, status, text[0], text[1], text[1]+"\n")
}

// smallPage is one heading and one sentence for a browser, plain text for other clients.
func smallPage(w http.ResponseWriter, r *http.Request, status int, title, sentence, plain string) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if !strings.Contains(r.Header.Get("Accept"), "text/html") {
		h.Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(plain))
		return
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	h.Set("X-Robots-Tag", "noindex")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="color-scheme" content="light dark"><title>` +
		title + `</title></head><body><main><h1>` + title + `</h1><p>` + sentence + `</p></main></body></html>`))
}

// ---- for guard_read and guard_unban ----

// GuardReport is what the guard says of the apps and one page of its bans; the apps and the
// suggestions come with the first page only. It also releases what has ended: it is asked
// every few minutes.
func (a *Applier) GuardReport(cursor edgepolicy.BanKey, first bool) (out edgepolicy.ReadResult) {
	now := time.Now()
	formQuota.release(now)
	postLimit.release(now)
	s := guardMemory.Load()
	if s == nil {
		return out
	}
	if first {
		out.Apps, out.Ranges = s.Apps(now), s.Ranges(now)
	}
	out.Bans, out.Next = s.Bans(cursor, now)
	s.Release(now)
	return out
}

// GuardUnban removes one ban.
func (a *Applier) GuardUnban(k edgepolicy.BanKey) {
	if s := guardMemory.Load(); s != nil {
		s.Unban(k)
	}
}
