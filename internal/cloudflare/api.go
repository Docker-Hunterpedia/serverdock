package cloudflare

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Zone is one zone the token sees.
type Zone struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Status  string `json:"status"`
	Account struct {
		ID string `json:"id"`
	} `json:"account"`
}

// Zones lists the zones the token sees, of that name only when name is not empty, and says how
// many there are in all. Only the first page is read.
func (c *Client) Zones(ctx context.Context, name string) ([]Zone, int, error) {
	q := url.Values{"per_page": {"20"}}
	if name != "" {
		q.Set("name", name)
	}
	var out []Zone
	env, err := c.do(ctx, call{method: http.MethodGet, path: "/zones", query: q}, &out)
	if err != nil {
		return nil, 0, err
	}
	for i := range out {
		out[i].Name = strings.ToLower(out[i].Name)
		if !validID(out[i].ID) || out[i].Name == "" || len(out[i].Name) > 255 || !validID(out[i].Account.ID) {
			return nil, 0, bad()
		}
	}
	return out, max(env.Info.TotalCount, len(out)), nil
}

// Record is a DNS record as Cloudflare has it. Name, Content and Comment are untrusted text,
// bounded in length.
type Record struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	Proxied bool   `json:"proxied"`
	Comment string `json:"comment"`
}

func (r *Record) check() error {
	r.Name = strings.ToLower(r.Name)
	if !validID(r.ID) || r.Type == "" || len(r.Type) > 16 || r.Name == "" || len(r.Name) > 255 || len(r.Content) > 8192 || len(r.Comment) > 2000 {
		return bad()
	}
	return nil
}

// RecordSpec is a record to write. TTL 0 is Cloudflare's "automatic". TXT content is quoted
// (QuoteTXT).
type RecordSpec struct {
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	Proxied bool   `json:"proxied"`
	TTL     int    `json:"ttl"`
	Comment string `json:"comment,omitempty"`
}

func (s RecordSpec) wire() RecordSpec {
	if s.TTL == 0 {
		s.TTL = 1
	}
	return s
}

// QuoteTXT writes a TXT value of printable characters as quoted strings of up to 255 bytes.
func QuoteTXT(v string) string {
	var b strings.Builder
	for {
		n := min(len(v), 255)
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(`"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v[:n]) + `"`)
		if v = v[n:]; v == "" {
			return b.String()
		}
	}
}

// UnquoteTXT joins the quoted strings of a TXT value; a value without quotes is returned as
// it is.
func UnquoteTXT(v string) string {
	if !strings.HasPrefix(v, `"`) {
		return v
	}
	var b strings.Builder
	in, esc := false, false
	for i := 0; i < len(v); i++ {
		switch ch := v[i]; {
		case esc:
			b.WriteByte(ch)
			esc = false
		case in && ch == '\\':
			esc = true
		case ch == '"':
			in = !in
		case in:
			b.WriteByte(ch)
		}
	}
	return b.String()
}

// RecordFilter narrows a record list; empty fields do not.
type RecordFilter struct{ Name, Type, CommentPrefix string }

// Records lists a zone's records. It returns all of them or an error: never a part.
func (c *Client) Records(ctx context.Context, zoneID string, f RecordFilter) ([]Record, error) {
	if !validID(zoneID) {
		return nil, bad()
	}
	var all []Record
	for page := 1; page <= MaxPages; page++ {
		q := url.Values{"per_page": {strconv.Itoa(perPage)}, "page": {strconv.Itoa(page)}}
		if f.Name != "" {
			q.Set("name", f.Name)
		}
		if f.Type != "" {
			q.Set("type", f.Type)
		}
		if f.CommentPrefix != "" {
			q.Set("comment.startswith", f.CommentPrefix)
		}
		var out []Record
		env, err := c.do(ctx, call{method: http.MethodGet, path: "/zones/" + zoneID + "/dns_records", query: q}, &out)
		if err != nil {
			return nil, err
		}
		for i := range out {
			if err := out[i].check(); err != nil {
				return nil, err
			}
		}
		all = append(all, out...)
		if page >= env.Info.TotalPages {
			return all, nil
		}
	}
	return nil, bad()
}

func (c *Client) oneRecord(ctx context.Context, q call) (Record, error) {
	var r Record
	if _, err := c.do(ctx, q, &r); err != nil {
		return Record{}, err
	}
	return r, r.check()
}

// Record reads one record by its id.
func (c *Client) Record(ctx context.Context, zoneID, id string) (Record, error) {
	if !validID(zoneID) || !validID(id) {
		return Record{}, bad()
	}
	return c.oneRecord(ctx, call{method: http.MethodGet, path: "/zones/" + zoneID + "/dns_records/" + id})
}

// CreateRecord makes a record; its id is set only when Cloudflare returned it.
func (c *Client) CreateRecord(ctx context.Context, zoneID string, spec RecordSpec) (Record, error) {
	if !validID(zoneID) {
		return Record{}, bad()
	}
	return c.oneRecord(ctx, call{method: http.MethodPost, path: "/zones/" + zoneID + "/dns_records", body: spec.wire()})
}

// UpdateRecord overwrites a record.
func (c *Client) UpdateRecord(ctx context.Context, zoneID, id string, spec RecordSpec) (Record, error) {
	if !validID(zoneID) || !validID(id) {
		return Record{}, bad()
	}
	return c.oneRecord(ctx, call{method: http.MethodPut, path: "/zones/" + zoneID + "/dns_records/" + id, body: spec.wire()})
}

// DeleteRecord removes a record. ErrNotFound: it is gone already.
func (c *Client) DeleteRecord(ctx context.Context, zoneID, id string) error {
	if !validID(zoneID) || !validID(id) {
		return bad()
	}
	_, err := c.do(ctx, call{method: http.MethodDelete, path: "/zones/" + zoneID + "/dns_records/" + id}, nil)
	return err
}

// Batch deletes records and then creates others, as one transaction at Cloudflare.
func (c *Client) Batch(ctx context.Context, zoneID string, deleteIDs []string, create []RecordSpec) ([]Record, error) {
	if !validID(zoneID) {
		return nil, bad()
	}
	type ref struct {
		ID string `json:"id"`
	}
	in := struct {
		Deletes []ref        `json:"deletes,omitempty"`
		Posts   []RecordSpec `json:"posts,omitempty"`
	}{}
	for _, id := range deleteIDs {
		if !validID(id) {
			return nil, bad()
		}
		in.Deletes = append(in.Deletes, ref{id})
	}
	for _, s := range create {
		in.Posts = append(in.Posts, s.wire())
	}
	var out struct {
		Posts []Record `json:"posts"`
	}
	if _, err := c.do(ctx, call{method: http.MethodPost, path: "/zones/" + zoneID + "/dns_records/batch", body: in}, &out); err != nil {
		return nil, err
	}
	if len(out.Posts) != len(create) {
		return nil, bad()
	}
	for i := range out.Posts {
		if err := out.Posts[i].check(); err != nil {
			return nil, err
		}
	}
	return out.Posts, nil
}

// The SSL modes of a zone.
const (
	SSLOff        = "off"
	SSLFlexible   = "flexible"
	SSLFull       = "full"
	SSLStrict     = "strict"
	SSLOriginPull = "origin_pull"
)

// SSLMode reads the zone's encryption mode. It needs Zone Settings Read.
func (c *Client) SSLMode(ctx context.Context, zoneID string) (string, error) {
	if !validID(zoneID) {
		return "", bad()
	}
	var out struct {
		Value string `json:"value"`
	}
	if _, err := c.do(ctx, call{method: http.MethodGet, path: "/zones/" + zoneID + "/settings/ssl", quiet: true}, &out); err != nil {
		return "", err
	}
	switch out.Value {
	case SSLOff, SSLFlexible, SSLFull, SSLStrict, SSLOriginPull:
		return out.Value, nil
	}
	return "", bad()
}

// TokenExpiry asks the verify endpoint when the token ends, first as a user's token and then as
// one the account owns. The zero time: not known, or it has no end date. known says that one of
// the two answered. The address limit of a token is not applied to these endpoints.
func (c *Client) TokenExpiry(ctx context.Context, accountID string) (ends time.Time, known bool) {
	paths := []string{"/user/tokens/verify"}
	if validID(accountID) {
		paths = append(paths, "/accounts/"+accountID+"/tokens/verify")
	}
	for _, p := range paths {
		var out struct {
			Status    string `json:"status"`
			ExpiresOn string `json:"expires_on"`
		}
		if _, err := c.do(ctx, call{method: http.MethodGet, path: p, quiet: true}, &out); err != nil || out.Status == "" {
			continue
		}
		if out.ExpiresOn == "" {
			return time.Time{}, true
		}
		t, err := time.Parse(time.RFC3339, out.ExpiresOn)
		if err != nil {
			return time.Time{}, false
		}
		return t.UTC(), true
	}
	return time.Time{}, false
}

// Tunnel is a locally managed tunnel.
type Tunnel struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// CreateTunnel makes a locally managed tunnel with a secret made here (base64 of at least 32
// bytes). It needs a token with Cloudflare Tunnel Edit on the account.
func (c *Client) CreateTunnel(ctx context.Context, accountID, name, secretBase64 string) (Tunnel, error) {
	if !validID(accountID) {
		return Tunnel{}, bad()
	}
	in := map[string]string{"name": name, "config_src": "local", "tunnel_secret": secretBase64}
	var out Tunnel
	if _, err := c.do(ctx, call{method: http.MethodPost, path: "/accounts/" + accountID + "/cfd_tunnel", body: in, quiet: true}, &out); err != nil {
		return Tunnel{}, err
	}
	if !validID(out.ID) || len(out.Name) > 255 {
		return Tunnel{}, bad()
	}
	return out, nil
}

// ListTunnels lists the account's tunnels that are not deleted and whose name starts with prefix
// (the first page only).
func (c *Client) ListTunnels(ctx context.Context, accountID, prefix string) ([]Tunnel, error) {
	if !validID(accountID) {
		return nil, bad()
	}
	q := url.Values{"is_deleted": {"false"}, "per_page": {"100"}, "include_prefix": {prefix}}
	var all []Tunnel
	if _, err := c.do(ctx, call{method: http.MethodGet, path: "/accounts/" + accountID + "/cfd_tunnel", query: q, quiet: true}, &all); err != nil {
		return nil, err
	}
	var out []Tunnel
	for _, t := range all {
		if validID(t.ID) && len(t.Name) <= 255 && strings.HasPrefix(t.Name, prefix) {
			out = append(out, t)
		}
	}
	return out, nil
}

// DeleteTunnel removes a tunnel, also one with active connections: cascade, as cloudflared's own
// forced delete sends it, ends them and removes what hangs on the tunnel, private routes included.
// Without it a tunnel that a revoked server still runs could never be ended.
func (c *Client) DeleteTunnel(ctx context.Context, accountID, id string) error {
	if !validID(accountID) || !validID(id) {
		return bad()
	}
	_, err := c.do(ctx, call{method: http.MethodDelete, path: "/accounts/" + accountID + "/cfd_tunnel/" + id, query: url.Values{"cascade": {"true"}}, quiet: true}, nil)
	return err
}
