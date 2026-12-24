// Package cftest is a fake Cloudflare API for tests (plan 0041): zones, records with comments,
// zone settings, token checks and tunnels, with the failures a test injects. It is written from
// Cloudflare's documentation and was never compared with a real account. Only tests import it.
package cftest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare"
)

// Zone is one zone of the fake.
type Zone struct {
	ID, Name, Account, Status, SSL string
}

// Token is what a token may do.
type Token struct {
	// Zones are the ids of the zones it sees.
	Zones []string
	// NoDNSEdit refuses every record write (a missing permission, or an address limit).
	NoDNSEdit bool
	// NoSettings refuses the zone settings.
	NoSettings bool
	// ExpiresOn is what verify reports ("" none).
	ExpiresOn string
	// AccountOwned answers only the account's verify endpoint.
	AccountOwned bool
	// NoTunnelEdit refuses the tunnel calls.
	NoTunnelEdit bool
}

// Failure answers matching requests instead of the fake.
type Failure struct {
	Method, Path string // "" matches all; Path is a substring
	Status       int
	Code         int
	RetryAfter   string
	Body         string // sent as it is when not empty
	Location     string
	Hang         bool
	Once         bool
	// After lets the fake do what was asked first: done, and the answer lost.
	After bool
}

// Server is the fake.
type Server struct {
	HTTP *httptest.Server

	mu      sync.Mutex
	zones   []Zone
	tokens  map[string]Token
	records map[string][]cloudflare.Record // by zone id
	tunnels map[string]string              // id -> name
	fails   []*Failure
	next    int
	log     []string
	hosts   []string
}

// New starts a fake that stops with the test.
func New(t testing.TB) *Server {
	s := &Server{tokens: map[string]Token{}, records: map[string][]cloudflare.Record{}, tunnels: map[string]string{}}
	s.HTTP = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(func() {
		s.HTTP.CloseClientConnections()
		s.HTTP.Close()
	})
	return s
}

// API is a client side that reaches only this fake.
func (s *Server) API() *cloudflare.API { return &cloudflare.API{Transport: s.Transport()} }

type transport struct{ s *Server }

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) {
	target, err := url.Parse(t.s.HTTP.URL)
	if err != nil {
		return nil, err
	}
	t.s.mu.Lock()
	t.s.hosts = append(t.s.hosts, r.URL.Scheme+"://"+r.URL.Host)
	t.s.mu.Unlock()
	out := r.Clone(r.Context())
	out.URL.Scheme, out.URL.Host = target.Scheme, target.Host
	tr := &http.Transport{DisableKeepAlives: true}
	return tr.RoundTrip(out)
}

// Transport sends requests for the real host to the fake.
func (s *Server) Transport() http.RoundTripper { return transport{s} }

// AddZone adds a zone.
func (s *Server) AddZone(z Zone) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if z.Status == "" {
		z.Status = "active"
	}
	if z.Account == "" {
		z.Account = "acc1"
	}
	if z.SSL == "" {
		z.SSL = cloudflare.SSLStrict
	}
	s.zones = append(s.zones, z)
}

// SetSSL changes a zone's encryption mode.
func (s *Server) SetSSL(zoneID, mode string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.zones {
		if s.zones[i].ID == zoneID {
			s.zones[i].SSL = mode
		}
	}
}

// SetToken makes or changes a token.
func (s *Server) SetToken(value string, t Token) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens[value] = t
}

// Revoke removes a token.
func (s *Server) Revoke(value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tokens, value)
}

// Fail adds a failure.
func (s *Server) Fail(f Failure) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fails = append(s.fails, &f)
}

// Heal removes every failure.
func (s *Server) Heal() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fails = nil
}

// Put adds a record as somebody else would (a foreign record), and returns its id.
func (s *Server) Put(zoneID string, r cloudflare.Record) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.ID == "" {
		r.ID = s.id("rec")
	}
	s.records[zoneID] = append(s.records[zoneID], r)
	return r.ID
}

// Records are a zone's records.
func (s *Server) Records(zoneID string) []cloudflare.Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.records[zoneID])
}

// Tunnels are the tunnels, id to name.
func (s *Server) Tunnels() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for k, v := range s.tunnels {
		out[k] = v
	}
	return out
}

// Log lists the requests as "METHOD /path".
func (s *Server) Log() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.log)
}

// Writes counts the requests that were not reads.
func (s *Server) Writes() int {
	n := 0
	for _, l := range s.Log() {
		if !strings.HasPrefix(l, "GET ") {
			n++
		}
	}
	return n
}

// Hosts lists scheme://host of every request the transport saw.
func (s *Server) Hosts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.hosts)
}

func (s *Server) id(prefix string) string {
	s.next++
	return prefix + strconv.Itoa(s.next)
}

func reply(w http.ResponseWriter, status int, result any, info map[string]int, code int) {
	body := map[string]any{"success": status < 300, "errors": []any{}, "messages": []any{}, "result": result}
	if code != 0 {
		// The message is what a real answer might carry: no error of the client may show it.
		body["errors"] = []any{map[string]any{"code": code, "message": Message}}
	}
	if info != nil {
		body["result_info"] = info
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// Message is the text of every error the fake sends; a test looks for it where it must not be.
const Message = "CLOUDFLARE-SAYS-SOMETHING-SECRET"

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/client/v4")
	s.mu.Lock()
	s.log = append(s.log, r.Method+" "+path)
	var f *Failure
	for i, x := range s.fails {
		if (x.Method == "" || x.Method == r.Method) && strings.Contains(path, x.Path) {
			f = x
			if x.Once {
				s.fails = slices.Delete(s.fails, i, i+1)
			}
			break
		}
	}
	s.mu.Unlock()
	if f != nil {
		if f.After {
			s.handle(httptest.NewRecorder(), r, path)
		}
		if f.Hang {
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case <-r.Context().Done():
			case <-time.After(30 * time.Second):
			}
			return
		}
		if f.RetryAfter != "" {
			w.Header().Set("Retry-After", f.RetryAfter)
		}
		if f.Location != "" {
			w.Header().Set("Location", f.Location)
		}
		if f.Body != "" {
			w.WriteHeader(f.Status)
			_, _ = io.WriteString(w, f.Body)
			return
		}
		code := f.Code
		if code == 0 {
			code = 1000
		}
		reply(w, f.Status, nil, nil, code)
		return
	}
	s.handle(w, r, path)
}

// handle answers as the fake does when nothing fails.
func (s *Server) handle(w http.ResponseWriter, r *http.Request, path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tok, ok := s.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
	if !ok {
		reply(w, http.StatusUnauthorized, nil, nil, 10000)
		return
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case path == "/user/tokens/verify" || len(parts) == 4 && parts[0] == "accounts" && parts[2] == "tokens":
		if tok.AccountOwned != (parts[0] == "accounts") {
			reply(w, http.StatusUnauthorized, nil, nil, 1000)
			return
		}
		out := map[string]string{"id": "tok", "status": "active"}
		if tok.ExpiresOn != "" {
			out["expires_on"] = tok.ExpiresOn
		}
		reply(w, http.StatusOK, out, nil, 0)
	case len(parts) >= 3 && parts[0] == "accounts" && parts[2] == "cfd_tunnel":
		if tok.NoTunnelEdit {
			reply(w, http.StatusForbidden, nil, nil, 10000)
			return
		}
		s.serveTunnel(w, r, parts)
	case path == "/zones":
		var out []map[string]any
		for _, z := range s.zones {
			if n := r.URL.Query().Get("name"); (n == "" || n == z.Name) && slices.Contains(tok.Zones, z.ID) {
				out = append(out, map[string]any{"id": z.ID, "name": z.Name, "status": z.Status, "account": map[string]string{"id": z.Account}})
			}
		}
		if out == nil {
			out = []map[string]any{}
		}
		reply(w, http.StatusOK, out, map[string]int{"page": 1, "total_pages": 1, "total_count": len(out)}, 0)
	case len(parts) >= 3 && parts[0] == "zones":
		zid := parts[1]
		i := slices.IndexFunc(s.zones, func(z Zone) bool { return z.ID == zid })
		if i < 0 || !slices.Contains(tok.Zones, zid) {
			reply(w, http.StatusForbidden, nil, nil, 9109)
			return
		}
		switch {
		case parts[2] == "settings" && len(parts) == 4 && parts[3] == "ssl":
			if tok.NoSettings {
				reply(w, http.StatusForbidden, nil, nil, 9109)
				return
			}
			reply(w, http.StatusOK, map[string]string{"id": "ssl", "value": s.zones[i].SSL}, nil, 0)
		case parts[2] == "dns_records":
			s.serveRecords(w, r, tok, zid, parts[3:])
		default:
			reply(w, http.StatusNotFound, nil, nil, 7003)
		}
	default:
		reply(w, http.StatusNotFound, nil, nil, 7003)
	}
}

func (s *Server) serveTunnel(w http.ResponseWriter, r *http.Request, parts []string) {
	switch {
	case r.Method == http.MethodPost && len(parts) == 3:
		var in map[string]string
		if json.NewDecoder(r.Body).Decode(&in) != nil || in["config_src"] != "local" || len(in["tunnel_secret"]) < 43 {
			reply(w, http.StatusBadRequest, nil, nil, 1003)
			return
		}
		s.next++
		id := fmt.Sprintf("00000000-0000-4000-8000-%012x", s.next) // the shape of Cloudflare's
		s.tunnels[id] = in["name"]
		reply(w, http.StatusOK, map[string]string{"id": id, "name": in["name"]}, nil, 0)
	case r.Method == http.MethodGet && len(parts) == 3:
		list := []map[string]string{}
		for id, name := range s.tunnels {
			list = append(list, map[string]string{"id": id, "name": name})
		}
		reply(w, http.StatusOK, list, nil, 0)
	case r.Method == http.MethodDelete && len(parts) == 4:
		if _, ok := s.tunnels[parts[3]]; !ok {
			reply(w, http.StatusNotFound, nil, nil, 1003)
			return
		}
		// Every tunnel here has a connector, as one in use has: only a cascading delete ends it.
		if r.URL.Query().Get("cascade") != "true" {
			reply(w, http.StatusBadRequest, nil, nil, 1022)
			return
		}
		delete(s.tunnels, parts[3])
		reply(w, http.StatusOK, map[string]string{"id": parts[3]}, nil, 0)
	default:
		reply(w, http.StatusNotFound, nil, nil, 7003)
	}
}

// clash reports the code Cloudflare gives when rec cannot stand beside the others.
func clash(all []cloudflare.Record, rec cloudflare.Record) int {
	for _, o := range all {
		if o.ID == rec.ID || o.Name != rec.Name {
			continue
		}
		if o.Type == rec.Type && o.Content == rec.Content {
			return 81058
		}
		addr := func(t string) bool { return t == "A" || t == "AAAA" }
		if o.Type == "CNAME" && (addr(rec.Type) || rec.Type == "CNAME") || rec.Type == "CNAME" && addr(o.Type) {
			return 81053
		}
	}
	return 0
}

func (s *Server) serveRecords(w http.ResponseWriter, r *http.Request, tok Token, zid string, rest []string) {
	all := s.records[zid]
	if r.Method != http.MethodGet && tok.NoDNSEdit {
		reply(w, http.StatusForbidden, nil, nil, 10000)
		return
	}
	find := func(id string) int {
		return slices.IndexFunc(all, func(x cloudflare.Record) bool { return x.ID == id })
	}
	switch {
	case r.Method == http.MethodGet && len(rest) == 0:
		q := r.URL.Query()
		out := []cloudflare.Record{}
		for _, x := range all {
			if (q.Get("name") == "" || q.Get("name") == x.Name) && (q.Get("type") == "" || q.Get("type") == x.Type) &&
				strings.HasPrefix(x.Comment, q.Get("comment.startswith")) {
				out = append(out, x)
			}
		}
		per, _ := strconv.Atoi(q.Get("per_page"))
		page, _ := strconv.Atoi(q.Get("page"))
		per, page = max(per, 1), max(page, 1)
		total := len(out)
		lo := min((page-1)*per, total)
		reply(w, http.StatusOK, out[lo:min(lo+per, total)], map[string]int{"page": page, "total_pages": (total + per - 1) / per, "total_count": total}, 0)
	case r.Method == http.MethodPost && len(rest) == 0:
		var in cloudflare.Record
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			reply(w, http.StatusBadRequest, nil, nil, 1003)
			return
		}
		in.ID = ""
		if code := clash(all, in); code != 0 {
			reply(w, http.StatusBadRequest, nil, nil, code)
			return
		}
		in.ID = s.id("rec")
		s.records[zid] = append(all, in)
		reply(w, http.StatusOK, in, nil, 0)
	case r.Method == http.MethodPost && len(rest) == 1 && rest[0] == "batch":
		var in struct {
			Deletes []struct{ ID string }
			Posts   []cloudflare.Record
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			reply(w, http.StatusBadRequest, nil, nil, 1003)
			return
		}
		next := slices.Clone(all)
		for _, d := range in.Deletes {
			i := slices.IndexFunc(next, func(x cloudflare.Record) bool { return x.ID == d.ID })
			if i < 0 {
				reply(w, http.StatusBadRequest, nil, nil, 81044)
				return
			}
			next = slices.Delete(next, i, i+1)
		}
		posts := []cloudflare.Record{}
		for _, p := range in.Posts {
			if code := clash(next, p); code != 0 {
				reply(w, http.StatusBadRequest, nil, nil, code)
				return
			}
			p.ID = s.id("rec")
			next, posts = append(next, p), append(posts, p)
		}
		s.records[zid] = next
		reply(w, http.StatusOK, map[string]any{"posts": posts}, nil, 0)
	case len(rest) == 1:
		i := find(rest[0])
		if i < 0 {
			reply(w, http.StatusNotFound, nil, nil, 81044)
			return
		}
		switch r.Method {
		case http.MethodGet:
			reply(w, http.StatusOK, all[i], nil, 0)
		case http.MethodPut:
			var in cloudflare.Record
			if json.NewDecoder(r.Body).Decode(&in) != nil {
				reply(w, http.StatusBadRequest, nil, nil, 1003)
				return
			}
			in.ID = all[i].ID
			if code := clash(all, in); code != 0 {
				reply(w, http.StatusBadRequest, nil, nil, code)
				return
			}
			all[i] = in
			reply(w, http.StatusOK, in, nil, 0)
		case http.MethodDelete:
			id := all[i].ID
			s.records[zid] = slices.Delete(all, i, i+1)
			reply(w, http.StatusOK, map[string]string{"id": id}, nil, 0)
		default:
			reply(w, http.StatusNotFound, nil, nil, 7003)
		}
	default:
		reply(w, http.StatusNotFound, nil, nil, 7003)
	}
}
