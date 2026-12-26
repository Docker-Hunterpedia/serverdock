// Package cloudflare is ServerDock's own small client for Cloudflare's API (plan 0041, section
// A): the zones, DNS records, zone settings, token checks and tunnels it needs, on the standard
// library.
//
// Requests go only to https://api.cloudflare.com, through a dialer that reaches public
// addresses only, without following a redirect, each within CallTimeout and MaxAnswer. At most
// two run at a time and at most MaxCalls in RateWindow, and a Retry-After is obeyed.
//
// Nothing Cloudflare writes is put into an error: an error says in ServerDock's words what
// happened, with Cloudflare's numeric code where the number has no words. The token is in no
// error and in no formatted value. Values in answers (record content, comments) are untrusted
// text.
//
// Nothing here runs at package load and nothing stays running between calls.
package cloudflare

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// The fixed limits.
const (
	Base        = "https://api.cloudflare.com/client/v4"
	CallTimeout = 10 * time.Second
	MaxAnswer   = 1 << 20
	Concurrent  = 2
	// MaxCalls in RateWindow is well under Cloudflare's 1,200, which one user's dashboard and
	// every token share.
	MaxCalls   = 200
	RateWindow = 5 * time.Minute
	// MaxPages bounds a record list; a list that is longer counts as not read.
	MaxPages = 50
	perPage  = 100
)

// The kinds of failure. errors.Is on a call's error matches one of them.
var (
	ErrRefused     = errors.New("Cloudflare refused the token: it was revoked, has ended, lacks a permission or is limited to another address")
	ErrRateLimited = errors.New("too many calls to Cloudflare; try again in a few minutes")
	ErrUnreachable = errors.New("Cloudflare did not answer")
	ErrNotFound    = errors.New("Cloudflare does not know this")
	ErrBadAnswer   = errors.New("Cloudflare gave an answer ServerDock cannot read")
	ErrRejected    = errors.New("Cloudflare refused the request")
	ErrBadToken    = errors.New("that is not a Cloudflare API token: it has 20 to 200 letters, digits, - and _")
)

// Error is a failed call. Code is Cloudflare's numeric code (0: none), Status the HTTP status.
type Error struct {
	Status, Code int
	kind         error
}

// codeWords are ServerDock's words for the codes it knows. Any other code is shown as a number.
var codeWords = map[int]string{
	81053: "an A, AAAA or CNAME record with that name already exists",
	81057: "that record already exists",
	81058: "an identical record already exists",
	81044: "the record does not exist",
}

func (e *Error) Error() string {
	msg := e.kind.Error()
	if e.kind == ErrRejected || e.kind == ErrNotFound {
		if w, ok := codeWords[e.Code]; ok {
			return msg + ": " + w
		}
		if e.Code != 0 {
			return msg + " (error " + strconv.Itoa(e.Code) + ")"
		}
		return msg + " (HTTP " + strconv.Itoa(e.Status) + ")"
	}
	return msg
}

// Unwrap gives the kind.
func (e *Error) Unwrap() error { return e.kind }

// API holds what every client of this process shares: the two slots, the call budget and the
// pause Cloudflare asked for. The zero value is ready and uses the pinned transport.
type API struct {
	// Transport replaces the pinned transport. Only tests set it (cftest), to answer in the
	// process; requests are still built for Base.
	Transport http.RoundTripper
	// Now is the clock of the limits (nil: time.Now).
	Now func() time.Time

	once  sync.Once
	rt    http.RoundTripper
	slots chan struct{}

	mu     sync.Mutex
	calls  []time.Time
	paused time.Time
}

func (a *API) init() {
	a.once.Do(func() {
		a.slots = make(chan struct{}, Concurrent)
		a.rt = a.Transport
		if a.rt == nil {
			a.rt = pinnedTransport()
		}
	})
}

// pinnedTransport dials public addresses only, uses no proxy from the environment and keeps no
// connection open between calls.
func pinnedTransport() http.RoundTripper {
	d := &net.Dialer{Timeout: CallTimeout, Control: netpolicy.Policy{}.Control}
	return &http.Transport{DialContext: d.DialContext, DisableKeepAlives: true, TLSHandshakeTimeout: CallTimeout, ResponseHeaderTimeout: CallTimeout}
}

func (a *API) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// admit counts one call, or refuses it without sending anything.
func (a *API) admit() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if now.Before(a.paused) {
		return &Error{Status: http.StatusTooManyRequests, kind: ErrRateLimited}
	}
	i := 0
	for i < len(a.calls) && now.Sub(a.calls[i]) >= RateWindow {
		i++
	}
	a.calls = a.calls[i:]
	if len(a.calls) >= MaxCalls {
		return &Error{kind: ErrRateLimited}
	}
	a.calls = append(a.calls, now)
	return nil
}

func (a *API) pause(retryAfter string) {
	d := RateWindow
	if s, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && s >= 0 {
		d = time.Duration(min(s, 3600)) * time.Second
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if until := a.now().Add(d); until.After(a.paused) {
		a.paused = until
	}
}

// ValidToken reports whether s can be a token: only these characters go into a header.
func ValidToken(s string) bool {
	if len(s) < 20 || len(s) > 200 {
		return false
	}
	for _, c := range []byte(s) {
		if !idChar(c) {
			return false
		}
	}
	return true
}

func idChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_'
}

// validID is the check of every id that goes into a path.
func validID(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range []byte(s) {
		if !idChar(c) {
			return false
		}
	}
	return true
}

// Client makes calls with one token. It is made by API.Client.
type Client struct {
	api   *API
	token string
	// Guard, if set, is asked before every call that changes something; its error stops the
	// call (the hold after a restore).
	Guard func(context.Context) error
	// Observe, if set, hears how each call about a zone's records ended (nil: it worked).
	Observe func(context.Context, error)
}

// Client returns a client for token.
func (a *API) Client(token string) (*Client, error) {
	if !ValidToken(token) {
		return nil, ErrBadToken
	}
	a.init()
	return &Client{api: a, token: token}, nil
}

// Format keeps the token out of every formatted value.
func (c Client) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "cloudflare.Client") }

// envelope is the frame of every answer.
type envelope struct {
	Success bool            `json:"success"`
	Result  json.RawMessage `json:"result"`
	Errors  []struct {
		Code int `json:"code"`
	} `json:"errors"`
	Info struct {
		Page       int `json:"page"`
		TotalPages int `json:"total_pages"`
		TotalCount int `json:"total_count"`
	} `json:"result_info"`
}

// call describes one request.
type call struct {
	method, path string
	query        url.Values
	body         any
	// quiet calls (settings and token checks) may lack a permission without saying anything
	// about the token, so Observe does not hear them.
	quiet bool
}

// do runs one call and decodes its result into out (nil: ignored).
func (c *Client) do(ctx context.Context, q call, out any) (env envelope, err error) {
	if q.method != http.MethodGet && c.Guard != nil {
		if err := c.Guard(ctx); err != nil {
			return env, err
		}
	}
	env, err = c.send(ctx, q, out)
	// A call the caller gave up says nothing about Cloudflare.
	if !q.quiet && c.Observe != nil && ctx.Err() == nil {
		c.Observe(ctx, err)
	}
	return env, err
}

// exchange sends one request and reads at most MaxAnswer (and one byte, to tell) of the
// answer. err is set when there is no answer to look at: nothing sent, nothing received, or
// a 429. readErr is what broke off the reading of an answer.
func (c *Client) exchange(ctx context.Context, q call) (status int, raw []byte, readErr, err error) {
	select {
	case c.api.slots <- struct{}{}:
		defer func() { <-c.api.slots }()
	case <-ctx.Done():
		return 0, nil, nil, &Error{kind: ErrUnreachable}
	}
	if err := c.api.admit(); err != nil {
		return 0, nil, nil, err
	}
	var body io.Reader
	if q.body != nil {
		b, err := json.Marshal(q.body)
		if err != nil {
			return 0, nil, nil, &Error{kind: ErrRejected}
		}
		body = bytes.NewReader(b)
	}
	u := Base + q.path
	if len(q.query) > 0 {
		u += "?" + q.query.Encode()
	}
	cctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, q.method, u, body)
	if err != nil {
		return 0, nil, nil, &Error{kind: ErrRejected}
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := &http.Client{Transport: c.api.rt, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := hc.Do(req)
	if err != nil {
		return 0, nil, nil, &Error{kind: ErrUnreachable} // the underlying error is dropped on purpose
	}
	defer res.Body.Close()
	st := res.StatusCode
	if st == http.StatusTooManyRequests {
		c.api.pause(res.Header.Get("Retry-After"))
		return 0, nil, nil, &Error{Status: st, kind: ErrRateLimited}
	}
	raw, readErr = io.ReadAll(io.LimitReader(res.Body, MaxAnswer+1))
	return st, raw, readErr, nil
}

func (c *Client) send(ctx context.Context, q call, out any) (envelope, error) {
	var env envelope
	st, raw, rerr, err := c.exchange(ctx, q)
	if err != nil {
		return env, err
	}
	decodeErr := rerr
	if rerr == nil && len(raw) <= MaxAnswer {
		decodeErr = json.Unmarshal(raw, &env)
	}
	code := 0
	if decodeErr == nil && len(env.Errors) > 0 {
		code = env.Errors[0].Code
	}
	fail := func(kind error) (envelope, error) { return envelope{}, &Error{Status: st, Code: code, kind: kind} }
	switch {
	case st == http.StatusUnauthorized || st == http.StatusForbidden || st >= 400 && st < 500 && (code == 10000 || code == 9109 || code == 6003):
		return fail(ErrRefused)
	case st >= 500:
		return fail(ErrUnreachable)
	case st == http.StatusNotFound:
		return fail(ErrNotFound)
	case st >= 400:
		return fail(ErrRejected)
	case st < 200 || st >= 300:
		return fail(ErrBadAnswer)
	case rerr != nil:
		return fail(ErrUnreachable)
	case len(raw) > MaxAnswer || decodeErr != nil:
		return fail(ErrBadAnswer)
	case !env.Success:
		return fail(ErrRejected)
	}
	if out != nil && json.Unmarshal(env.Result, out) != nil {
		return fail(ErrBadAnswer)
	}
	return env, nil
}

// bad is the error for a decoded answer whose fields make no sense.
func bad() error { return &Error{Status: http.StatusOK, kind: ErrBadAnswer} }
