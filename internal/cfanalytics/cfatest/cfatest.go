// Package cfatest is a fake of Cloudflare's GraphQL Analytics API for tests (plan 0040,
// section F): one dataset, firewallEventsAdaptive, and its settings node. It is written from
// Cloudflare's documentation and was never compared with a real account. Only tests import it.
package cfatest

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare"
)

// Message is in every error the fake sends; nothing ServerDock says may hold it.
const Message = "CLOUDFLARE-SAYS-SOMETHING-SECRET"

// Request is one query the fake received.
type Request struct {
	Host, Path, Token, Query string
	Variables                map[string]any
}

// Reply answers the next query instead of the fake.
type Reply struct {
	Status     int
	Body       string // "": an error in GraphQL's shape, with Error and Message
	Error      string
	Location   string
	RetryAfter string
}

// Server is the fake. Set its fields before use; they are read under its lock.
type Server struct {
	mu sync.Mutex
	// Token is the one token that is accepted, Zone the one zone it sees.
	Token, Zone string
	Fields      []string // availableFields
	Disabled    bool
	MaxDuration int64
	NotOlder    int64
	MaxPageSize int
	// Events are returned as they are, whatever the filter says.
	Events  []map[string]any
	replies []Reply
	log     []Request
}

// New is a fake of a zone as Cloudflare's sample shows it, with all optional fields.
func New(token, zone string) *Server {
	return &Server{Token: token, Zone: zone, MaxDuration: 259200, NotOlder: 2678400, MaxPageSize: 10000,
		Fields: []string{"action", "clientIP", "rayName", "ruleId", "clientRequestHTTPMethodName"}}
}

// API is a client side that reaches only this fake.
func (s *Server) API() *cloudflare.API { return &cloudflare.API{Transport: s} }

// Next answers one coming query with r.
func (s *Server) Next(r Reply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.replies = append(s.replies, r)
}

// Set changes the fake under its lock.
func (s *Server) Set(f func(*Server)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(s)
}

// Requests are the queries received.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.log)
}

// RoundTrip answers in the process.
func (s *Server) RoundTrip(r *http.Request) (*http.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var q struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&q)
		_ = r.Body.Close()
	}
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	s.log = append(s.log, Request{Host: r.URL.Scheme + "://" + r.URL.Host, Path: r.URL.Path, Token: token, Query: q.Query, Variables: q.Variables})
	respond := func(status int, h http.Header, body string) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
	failure := func(words string) string {
		b, _ := json.Marshal(map[string]any{"data": nil, "errors": []map[string]any{{"message": words + " " + Message}}})
		return string(b)
	}
	if len(s.replies) > 0 {
		p := s.replies[0]
		s.replies = s.replies[1:]
		h := http.Header{}
		if p.Location != "" {
			h.Set("Location", p.Location)
		}
		if p.RetryAfter != "" {
			h.Set("Retry-After", p.RetryAfter)
		}
		if p.Body == "" {
			p.Body = failure(p.Error)
		}
		return respond(p.Status, h, p.Body)
	}
	if token != s.Token {
		return respond(401, http.Header{}, failure("Unauthorized"))
	}
	zones := []any{}
	if q.Variables["zoneTag"] == s.Zone {
		if strings.Contains(q.Query, "settings") {
			zones = append(zones, map[string]any{"settings": map[string]any{"firewallEventsAdaptive": map[string]any{
				"enabled": !s.Disabled, "maxDuration": s.MaxDuration, "maxNumberOfFields": 30, "maxPageSize": s.MaxPageSize,
				"notOlderThan": s.NotOlder, "availableFields": s.Fields}}})
		} else {
			events := s.Events
			if events == nil {
				events = []map[string]any{}
			}
			zones = append(zones, map[string]any{"firewallEventsAdaptive": events})
		}
	}
	b, _ := json.Marshal(map[string]any{"data": map[string]any{"viewer": map[string]any{"zones": zones}}, "errors": nil})
	return respond(200, http.Header{}, string(b))
}
