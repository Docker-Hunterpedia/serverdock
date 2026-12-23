package cfanalytics

import (
	"bytes"
	"encoding/json"
	"net/netip"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare"
)

// Everything read here is a stranger's text: the visitor wrote the path, the user agent and
// the host, and the rest is Cloudflare's. All of it is cleaned and bounded, and of the error
// texts only the kind is kept.

// The query texts are fixed; what a person typed is only ever a variable. The field with the
// query string (clientRequestQuery) is never asked for.
//
// Settings node and its fields: developers.cloudflare.com/analytics/graphql-api/features/discovery/settings/
const settingsQuery = `query Limits($zoneTag: string) { viewer { zones(filter: { zoneTag: $zoneTag }) { settings { firewallEventsAdaptive { enabled maxDuration maxNumberOfFields maxPageSize notOlderThan availableFields } } } } }`

// Query shape, variable types and order:
// developers.cloudflare.com/analytics/graphql-api/tutorials/querying-firewall-events/
const (
	eventsHead = `query Events($zoneTag: string, $filter: FirewallEventsAdaptiveFilter_InputObject) { viewer { zones(filter: { zoneTag: $zoneTag }) { firewallEventsAdaptive(filter: $filter, limit: %d, orderBy: [datetime_DESC]) { `
	eventsTail = ` } } } }`
)

// baseFields are on the tutorial page above; clientRequestHTTPHost is on
// developers.cloudflare.com/analytics/graphql-api/getting-started/querying-basics/.
var baseFields = []string{"action", "clientAsn", "clientCountryName", "clientIP", "clientRequestHTTPHost", "clientRequestPath", "datetime", "source", "userAgent"}

// The names of these fields are on no page read for this code (NOT CONFIRMED), so each is
// asked for only when the zone's own settings node lists it in availableFields: a wrong name
// is then left out and does not break the query.
const (
	fieldRay    = "rayName"
	fieldRule   = "ruleId"
	fieldMethod = "clientRequestHTTPMethodName"
)

// Event is one security event: one per rule that matched, so one request can have several.
// Empty strings are what Cloudflare did not say.
type Event struct {
	Time      time.Time `json:"time"`
	Action    string    `json:"action"`
	Source    string    `json:"source"`
	RuleID    string    `json:"rule_id,omitempty"`
	Address   string    `json:"address"`
	Country   string    `json:"country"`
	ASN       string    `json:"asn"`
	Method    string    `json:"method,omitempty"`
	Host      string    `json:"host"`
	Path      string    `json:"path"`
	UserAgent string    `json:"user_agent"`
	Ray       string    `json:"ray,omitempty"`
}

// wireEvent is an event as it arrives.
type wireEvent struct {
	Action    string `json:"action"`
	ASN       string `json:"clientAsn"`
	Country   string `json:"clientCountryName"`
	Address   string `json:"clientIP"`
	Host      string `json:"clientRequestHTTPHost"`
	Method    string `json:"clientRequestHTTPMethodName"`
	Path      string `json:"clientRequestPath"`
	Time      string `json:"datetime"`
	Ray       string `json:"rayName"`
	RuleID    string `json:"ruleId"`
	Source    string `json:"source"`
	UserAgent string `json:"userAgent"`
}

type answer struct {
	Data struct {
		Viewer struct {
			Zones wireZones `json:"zones"`
		} `json:"viewer"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
		Code    int    `json:"code"` // the rest of the API's shape
	} `json:"errors"`
}

type wireZone struct {
	Settings *struct {
		Events *Limits `json:"firewallEventsAdaptive"`
	} `json:"settings"`
	Events *wireEvents `json:"firewallEventsAdaptive"`
}

// The two lists stop decoding at what can be used, so that an answer full of "{}" does not
// become hundreds of megabytes of structs. One zone is asked for; a second tells of a fault.
type (
	wireZones  []wireZone
	wireEvents []wireEvent
)

func (z *wireZones) UnmarshalJSON(b []byte) (err error) {
	*z, err = first[wireZone](b, 2)
	return err
}

func (e *wireEvents) UnmarshalJSON(b []byte) (err error) {
	*e, err = first[wireEvent](b, MaxEvents)
	return err
}

// first decodes at most max elements of a JSON list (null: none).
func first[T any](b []byte, max int) ([]T, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	switch t, err := d.Token(); {
	case err != nil:
		return nil, err
	case t == nil:
		return nil, nil
	case t != json.Delim('['):
		return nil, cloudflare.ErrBadAnswer
	}
	out := []T{}
	for len(out) < max && d.More() {
		var v T
		if err := d.Decode(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// kinds maps words of Cloudflare's messages to what happened. The samples are on
// developers.cloudflare.com/analytics/graphql-api/errors/. The order matters.
var kinds = []struct {
	words string
	err   error
}{
	{"does not have access to the path", ErrNotEnabled},
	{"rate limiter budget", cloudflare.ErrRateLimited},
	{"too many nodes", cloudflare.ErrRateLimited},
	{"excessive resources", cloudflare.ErrRateLimited},
	{"older than", ErrRange},
	{"time range is too large", ErrRange},
	{"unable to execute query", cloudflare.ErrUnreachable},
	{"too many queries in progress", cloudflare.ErrUnreachable},
	{"not authorized", cloudflare.ErrRefused},
	{"unauthorized", cloudflare.ErrRefused},
	{"authentication", cloudflare.ErrRefused},
}

// parse reads an answer with its HTTP status. A 200 can hold errors, so they are always read
// (the errors page above), and data beside an error is not used.
func parse(status int, raw []byte) (answer, error) {
	var a answer
	decodeErr := json.Unmarshal(raw, &a)
	// An error list of another shape (the rest of the API has codes) still has its status.
	if len(a.Errors) > 0 {
		for _, e := range a.Errors {
			m := strings.ToLower(e.Message)
			for _, k := range kinds {
				if strings.Contains(m, k.words) {
					return answer{}, k.err
				}
			}
		}
	}
	// The codes by which internal/cloudflare knows a refused token.
	for _, e := range a.Errors {
		if status >= 400 && status < 500 && (e.Code == 10000 || e.Code == 9109 || e.Code == 6003) {
			return answer{}, cloudflare.ErrRefused
		}
	}
	switch {
	case status == 401 || status == 403:
		return answer{}, cloudflare.ErrRefused
	case status >= 500:
		return answer{}, cloudflare.ErrUnreachable
	case status >= 400 || len(a.Errors) > 0:
		return answer{}, cloudflare.ErrRejected
	case status != 200 || decodeErr != nil:
		return answer{}, cloudflare.ErrBadAnswer
	}
	return a, nil
}

// events cleans what arrived, newest first as asked, at most max of them.
func events(in []wireEvent, max int, hide func(string) string) []Event {
	if len(in) > max {
		in = in[:max]
	}
	out := make([]Event, 0, len(in))
	for _, w := range in {
		e := Event{
			Action: clean(w.Action, 64), Source: clean(w.Source, 64), RuleID: clean(w.RuleID, 64),
			Country: clean(w.Country, 8), ASN: clean(w.ASN, 16), Method: clean(w.Method, 16),
			Host: clean(w.Host, 253), UserAgent: clean(w.UserAgent, 200),
		}
		if t, err := time.Parse(time.RFC3339, w.Time); err == nil {
			e.Time = t.UTC()
		}
		if a, err := netip.ParseAddr(w.Address); err == nil {
			e.Address = a.WithZone("").Unmap().String()
		}
		e.Ray, _ = rayID(w.Ray)
		e.Path = path(w.Path, hide)
		out = append(out, e)
	}
	return out
}

// path never shows a path that was not through the hiding of secrets.
func path(p string, hide func(string) string) string {
	switch {
	case p == "":
		return ""
	case hide == nil:
		return hidden
	}
	p, _, _ = strings.Cut(p, "?") // the query string is never asked for; this is the belt
	return clean(hide(p), 1024)
}

func clean(s string, max int) string { return agent.CleanText(s, max) }

// rayID takes a Ray ID with or without the place of the data centre and gives the part before
// the dash, in lower case. The place can differ between what the server and the visitor saw
// (developers.cloudflare.com/fundamentals/reference/http-headers/#cf-ray), so only that part
// is compared.
func rayID(s string) (string, bool) {
	id, place, dash := strings.Cut(strings.TrimSpace(s), "-")
	if len(id) != 16 || dash && (len(place) != 3 || strings.Trim(strings.ToUpper(place), "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "") {
		return "", false
	}
	id = strings.ToLower(id)
	if strings.Trim(id, "0123456789abcdef") != "" {
		return "", false
	}
	return id, true
}
