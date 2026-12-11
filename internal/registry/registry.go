// Package registry lists the tags of an image repository with the Distribution API
// (GET /v2/<name>/tags/list). Docker's Engine API cannot do it, so the control plane
// asks the registry itself (plan 0021 D5, ADR 0024). It uses the standard library only
// and runs only inside the daily update check.
//
// It is a new outbound surface, so it is narrow:
//
//   - every connection is address-checked at dial time (rule 10, with this host's own
//     addresses), and each host, including a token realm's, is judged by its own
//     allow_private setting (default false);
//   - HTTPS with verification (plain HTTP only for a loopback registry under
//     --allow-loopback-registry), no redirect is followed and no environment proxy is
//     used;
//   - the stored credential goes only to the registry's own host, or from Docker Hub
//     to its fixed token service;
//   - every body, page, tag count and time is capped.
package registry

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// The caps of plan 0021 D5.
const (
	MaxBody         = 1 << 20 // one response body
	MaxTokenBody    = 64 << 10
	MaxPages        = 20
	MaxTags         = 20000
	PageSize        = 1000
	RequestTimeout  = 30 * time.Second
	ServiceTimeout  = 2 * time.Minute
	hubRegistryHost = "registry-1.docker.io"
	hubTokenHost    = "auth.docker.io"
)

// Error is a fixed-text failure (cleaned, capped); it never carries a credential.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func fail(format string, args ...any) error {
	return &Error{Msg: agent.CleanText(fmt.Sprintf(format, args...), 160)}
}

// Cred is what is stored for one registry key.
type Cred struct {
	Username, Password string
	AllowPrivate       bool
}

// Creds reads the registries row of a key (policy.RegistryKey form). A key with no
// row returns the zero Cred and a nil error.
type Creds interface {
	Credential(ctx context.Context, key string) (Cred, error)
}

// Client lists tags.
type Client struct {
	Creds Creds
	// AllowLoopback is --allow-loopback-registry.
	AllowLoopback bool
	// HostAddrs lists this host's own interface addresses; nil means
	// policy.HostInterfaceAddrs.
	HostAddrs func() ([]netip.Addr, error)
	// Transport overrides how a connection is made, for tests (the address check is
	// then not in play). It receives the host's allow_private.
	Transport func(host string, allowPrivate bool) http.RoundTripper
}

// ListOpts say which tags to keep and where to stop.
type ListOpts struct {
	// Last starts the listing after this tag (a registry lists in lexical order).
	Last string
	// Keep filters the tags that are stored (nil keeps every valid tag).
	Keep func(tag string) bool
	// Past reports that a tag in lexical order is beyond everything wanted: the listing
	// stops after it (nil never stops early).
	Past func(tag string) bool
}

// Result of a listing.
type Result struct {
	Tags   []string
	Pages  int
	Capped string // why the listing is incomplete ("" when it is complete)
}

type hostRef struct {
	key   string // credential key (policy.RegistryKey form)
	host  string // "host" or "host:port" to connect to
	path  string // repository path
	https bool
}

func resolveRef(ref string, allowLoopback bool) (hostRef, error) {
	r, err := policy.ParseRef(ref)
	if err != nil {
		return hostRef{}, fail("the image reference is not valid")
	}
	h := hostRef{key: policy.RegistryKeyOfRef(r), path: r.Path, https: true}
	if h.key == policy.HubKey {
		h.host = hubRegistryHost
		if !strings.Contains(r.Path, "/") {
			h.path = "library/" + r.Path
		}
		return h, nil
	}
	h.host = h.key
	if name, ok := policy.RegistryHostName(h.key); ok && allowLoopback && isLoopbackName(name) {
		h.https = false
	}
	return h, nil
}

func isLoopbackName(name string) bool {
	if name == "localhost" {
		return true
	}
	a, err := netip.ParseAddr(strings.Trim(name, "[]"))
	return err == nil && a.IsLoopback()
}

// ListTags lists the tags of ref's repository, applying o. It makes at most MaxPages
// requests of at most MaxBody bytes each, and stops at MaxTags tags or ServiceTimeout.
func (c *Client) ListTags(ctx context.Context, ref string, o ListOpts) (Result, error) {
	h, err := resolveRef(ref, c.AllowLoopback)
	if err != nil {
		return Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, ServiceTimeout)
	defer cancel()
	s := &session{c: c, h: h}
	var res Result
	next := "/v2/" + h.path + "/tags/list?n=" + fmt.Sprint(PageSize)
	if o.Last != "" {
		next += "&last=" + url.QueryEscape(o.Last)
	}
	for next != "" {
		if res.Pages >= MaxPages {
			res.Capped = "the registry has more tag pages than the limit"
			return res, nil
		}
		if len(res.Tags) >= MaxTags {
			res.Capped = "the registry has more tags than the limit"
			return res, nil
		}
		rctx, rcancel := context.WithTimeout(ctx, RequestTimeout)
		tags, link, stop, err := s.page(rctx, next, o, MaxTags-len(res.Tags))
		rcancel()
		if err != nil {
			// The service's time ran out after some pages: the tags so far are kept and the
			// result says it is incomplete (the caller names it); any other failure is one.
			if len(res.Tags) > 0 && errors.Is(ctx.Err(), context.DeadlineExceeded) {
				res.Capped = "the registry took longer than the time limit"
				return res, nil
			}
			return Result{}, err
		}
		res.Pages++
		res.Tags = append(res.Tags, tags...)
		if stop {
			return res, nil
		}
		next = link
	}
	return res, nil
}

// session holds the token of one listing.
type session struct {
	c     *Client
	h     hostRef
	token string
	basic string // the Authorization value for a Basic challenge
}

func (c *Client) hostAddrs() ([]netip.Addr, error) {
	if c.HostAddrs != nil {
		return c.HostAddrs()
	}
	return policy.HostInterfaceAddrs()
}

// httpClient builds a client for one host: its own address rule, no redirects, no proxy.
func (c *Client) httpClient(host string, allowPrivate bool) *http.Client {
	var rt http.RoundTripper
	if c.Transport != nil {
		rt = c.Transport(host, allowPrivate)
	} else {
		own, ownErr := c.hostAddrs()
		d := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
			if ownErr != nil {
				return errors.New("this host's own addresses could not be read")
			}
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return errors.New("the address could not be checked")
			}
			return policy.CheckRegistryAddrs(host, []netip.Addr{ap.Addr()}, policy.RegistryAddrOptions{AllowPrivate: allowPrivate, AllowLoopback: c.AllowLoopback, HostAddrs: own})
		}}
		rt = &http.Transport{Proxy: nil, DialContext: d.DialContext, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: RequestTimeout,
			DisableKeepAlives: true, MaxResponseHeaderBytes: 32 << 10}
	}
	return &http.Client{Transport: rt, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (c *Client) cred(ctx context.Context, key string) Cred {
	if c.Creds == nil {
		return Cred{}
	}
	cr, err := c.Creds.Credential(ctx, key)
	if err != nil {
		return Cred{}
	}
	return cr
}

// page fetches one page. It returns the kept tags, the next link (a path and query on
// the same host) and whether the listing is finished.
func (s *session) page(ctx context.Context, pathQuery string, o ListOpts, room int) (tags []string, link string, stop bool, err error) {
	reg := s.c.cred(ctx, s.h.key)
	cl := s.c.httpClient(s.h.host, reg.AllowPrivate)
	scheme := "https"
	if !s.h.https {
		scheme = "http"
	}
	u := scheme + "://" + s.h.host + pathQuery
	resp, err := s.get(ctx, cl, u, reg)
	if err != nil {
		return nil, "", false, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, "", false, fail("the registry does not list tags for this repository")
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, "", false, fail("the registry refused to list tags (credentials needed or not allowed)")
	case resp.StatusCode != http.StatusOK:
		return nil, "", false, fail("the registry answered %d", resp.StatusCode)
	}
	tags, stop, err = decodeTags(io.LimitReader(resp.Body, MaxBody+1), o, room)
	if err != nil {
		return nil, "", false, err
	}
	if stop {
		return tags, "", true, nil
	}
	link, ok := nextLink(resp.Header.Get("Link"), s.h)
	if !ok {
		return tags, "", true, nil
	}
	return tags, link, false, nil
}

// get makes the request, answering a 401 challenge once.
func (s *session) get(ctx context.Context, cl *http.Client, u string, reg Cred) (*http.Response, error) {
	resp, err := s.do(ctx, cl, u)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusUnauthorized || s.token != "" || s.basic != "" {
		return resp, nil
	}
	ch := resp.Header.Get("Www-Authenticate")
	resp.Body.Close()
	scheme, params := parseChallenge(ch)
	switch strings.ToLower(scheme) {
	case "bearer":
		tok, err := s.fetchToken(ctx, params, reg)
		if err != nil {
			return nil, err
		}
		s.token = tok
	case "basic":
		// A Basic challenge gets the credential only on the registry's own host: the
		// request already goes there.
		if reg.Username == "" {
			return s.do(ctx, cl, u)
		}
		s.basic = "Basic " + base64.StdEncoding.EncodeToString([]byte(reg.Username+":"+reg.Password))
	default:
		return nil, fail("the registry asked for a sign-in this client does not know")
	}
	return s.do(ctx, cl, u)
}

func (s *session) do(ctx context.Context, cl *http.Client, u string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fail("the request could not be made")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "serverdock")
	switch {
	case s.token != "":
		req.Header.Set("Authorization", "Bearer "+s.token)
	case s.basic != "":
		req.Header.Set("Authorization", s.basic)
	}
	resp, err := cl.Do(req)
	if err != nil {
		return nil, fail("the registry did not answer: %s", cleanErr(err))
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		resp.Body.Close()
		return nil, fail("the registry redirected the request, which is not followed")
	}
	return resp, nil
}

// cleanErr is an error's text without a URL or credential: the dial refusals of
// policy.CheckRegistryAddrs say only an address, anything else is generic.
func cleanErr(err error) string {
	var op *net.OpError
	if errors.As(err, &op) && op.Err != nil {
		return agent.CleanText(op.Err.Error(), 120)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timed out"
	}
	return "connection failed"
}

// fetchToken asks the realm of a Bearer challenge for a token. The realm must be HTTPS
// (plain HTTP only for a loopback registry that itself is plain HTTP), is dialled under
// its own host's allow_private setting, and gets the stored credential only when it is
// the registry's own host or Docker Hub's fixed token service.
func (s *session) fetchToken(ctx context.Context, p map[string]string, reg Cred) (string, error) {
	realm := p["realm"]
	ru, err := url.Parse(realm)
	if err != nil || ru.Host == "" || ru.User != nil || ru.Fragment != "" {
		return "", fail("the registry's sign-in address is not valid")
	}
	if ru.Scheme != "https" && !(ru.Scheme == "http" && !s.h.https && isLoopbackName(ru.Hostname())) {
		return "", fail("the registry's sign-in address is not HTTPS")
	}
	realmHost := strings.ToLower(ru.Host)
	var realmCred Cred
	if key, err := policy.RegistryKey(realmHost); err == nil {
		realmCred = s.c.cred(ctx, key) // its own row: allow_private defaults to false
	}
	sameHost := realmHost == strings.ToLower(s.h.host)
	hub := s.h.key == policy.HubKey && realmHost == hubTokenHost
	q := ru.Query()
	if v := p["service"]; v != "" {
		q.Set("service", v)
	}
	if v := p["scope"]; v != "" {
		q.Set("scope", v)
	}
	ru.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ru.String(), nil)
	if err != nil {
		return "", fail("the sign-in request could not be made")
	}
	req.Header.Set("User-Agent", "serverdock")
	if (sameHost || hub) && reg.Username != "" {
		req.SetBasicAuth(reg.Username, reg.Password)
	}
	resp, err := s.c.httpClient(realmHost, realmCred.AllowPrivate).Do(req)
	if err != nil {
		return "", fail("the registry's sign-in did not answer: %s", cleanErr(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fail("the registry's sign-in answered %d", resp.StatusCode)
	}
	var body struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, MaxTokenBody)).Decode(&body); err != nil {
		return "", fail("the registry's sign-in answer could not be read")
	}
	tok := body.Token
	if tok == "" {
		tok = body.AccessToken
	}
	if tok == "" || len(tok) > MaxTokenBody || strings.ContainsAny(tok, "\r\n") {
		return "", fail("the registry's sign-in gave no usable token")
	}
	return tok, nil
}

// parseChallenge reads `Bearer realm="...",service="...",scope="..."`.
func parseChallenge(h string) (scheme string, params map[string]string) {
	params = map[string]string{}
	h = strings.TrimSpace(h)
	i := strings.IndexByte(h, ' ')
	if i < 0 {
		return h, params
	}
	scheme, rest := h[:i], h[i+1:]
	for len(rest) > 0 {
		rest = strings.TrimLeft(rest, ", ")
		eq := strings.IndexByte(rest, '=')
		if eq < 0 {
			break
		}
		key := strings.ToLower(strings.TrimSpace(rest[:eq]))
		rest = rest[eq+1:]
		var val string
		if strings.HasPrefix(rest, `"`) {
			end := strings.IndexByte(rest[1:], '"')
			if end < 0 {
				break
			}
			val, rest = rest[1:1+end], rest[end+2:]
		} else {
			end := strings.IndexByte(rest, ',')
			if end < 0 {
				end = len(rest)
			}
			val, rest = strings.TrimSpace(rest[:end]), rest[end:]
		}
		if len(params) < 16 {
			params[key] = val
		}
	}
	return scheme, params
}

// nextLink reads `<url>; rel="next"` and returns a path and query on the same host and
// the same repository path; anything else ends the listing.
func nextLink(h string, ref hostRef) (string, bool) {
	if h == "" {
		return "", false
	}
	for _, part := range strings.Split(h, ",") {
		part = strings.TrimSpace(part)
		if !strings.HasPrefix(part, "<") {
			continue
		}
		end := strings.IndexByte(part, '>')
		if end < 0 || !strings.Contains(strings.ToLower(part[end:]), `rel="next"`) && !strings.Contains(strings.ToLower(part[end:]), "rel=next") {
			continue
		}
		u, err := url.Parse(part[1:end])
		if err != nil || u.User != nil {
			return "", false
		}
		if u.Host != "" && !strings.EqualFold(u.Host, ref.host) {
			return "", false // another host: never followed
		}
		if u.Scheme != "" && u.Scheme != "https" && !(u.Scheme == "http" && !ref.https) {
			return "", false
		}
		if u.Path != "/v2/"+ref.path+"/tags/list" {
			return "", false
		}
		return u.Path + "?" + u.RawQuery, true
	}
	return "", false
}

// decodeTags stream-decodes {"name": ..., "tags": [...]}, keeping the valid tags that
// pass o.Keep, at most room of them. A malformed body fails the whole listing. stop is
// true when o.Past said so, or the body was cut at the limit.
func decodeTags(r io.Reader, o ListOpts, room int) (kept []string, stop bool, err error) {
	dec := json.NewDecoder(r)
	bad := func() ([]string, bool, error) { return nil, false, fail("the registry's tag list could not be read") }
	if t, e := dec.Token(); e != nil || t != json.Delim('{') {
		return bad()
	}
	for dec.More() {
		k, e := dec.Token()
		key, ok := k.(string)
		if e != nil || !ok {
			return bad()
		}
		if key != "tags" {
			var skip json.RawMessage
			if e := dec.Decode(&skip); e != nil {
				return bad()
			}
			continue
		}
		t, e := dec.Token()
		if e != nil {
			return bad()
		}
		if t == nil {
			continue // "tags": null: a repository with none
		}
		if t != json.Delim('[') {
			return bad()
		}
		for dec.More() {
			var tag string
			if e := dec.Decode(&tag); e != nil {
				return bad()
			}
			if !validTag(tag) {
				continue
			}
			if o.Past != nil && o.Past(tag) {
				stop = true
				continue
			}
			if o.Keep != nil && !o.Keep(tag) {
				continue
			}
			if len(kept) >= room {
				return kept, true, nil
			}
			kept = append(kept, tag)
		}
		if t, e := dec.Token(); e != nil || t != json.Delim(']') {
			return bad()
		}
	}
	if t, e := dec.Token(); e != nil || t != json.Delim('}') {
		return bad()
	}
	return kept, stop, nil
}

func validTag(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_':
		case (c == '.' || c == '-') && i > 0:
		default:
			return false
		}
	}
	return true
}
