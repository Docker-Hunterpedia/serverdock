package deploy

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// DNS is the DNS provider side of the domain actions (plan 0041, track 41-A and 41-B): the
// zones, their sealed tokens and the records. A nil DNS does nothing, as before the plan.
// Nothing here runs by itself: no goroutine and no timer.
type DNS struct {
	DB  *store.Store
	Box *secretbox.Box
	Log *slog.Logger
	Now func() time.Time

	// API is the Cloudflare side (nil: the real one).
	API *cloudflare.API
	// Install is the install id; its first 8 characters mark ServerDock's records.
	Install string
	// Notice and Resolve raise and clear alerts; nil does nothing.
	Notice  func(alerts.Alert)
	Resolve func(key string)
	// Moves invokes domains.finish_moves for one name as the system (nil: only the daily run).
	Moves func(ctx context.Context, name string) error

	// dbTimeout bounds the database work a client does on its own (0: 5 seconds).
	dbTimeout time.Duration

	once sync.Once

	// Servers reaches the server a tunnel runs on (plan 0041, E; tunnel.go); nil: no tunnels.
	Servers tunnelResolver
	// Life ends the work a tunnel does after its caller returned (nil: never).
	Life        context.Context
	tunnelLocks sync.Map // server name, lower case -> *sync.Mutex
}

// deadline is ctx with that bound: a caller without a deadline is never left waiting, also not
// one that calls Cloudflare inside a write transaction.
func (s *DNS) deadline(ctx context.Context) (context.Context, context.CancelFunc) {
	d := s.dbTimeout
	if d == 0 {
		d = 5 * time.Second
	}
	return context.WithTimeout(ctx, d)
}

// TokenClient is the one way a client is made: its writes are always refused under the hold.
// Client is the one for a stored zone's token.
func (s *DNS) TokenClient(token string) (*cloudflare.Client, error) {
	c, err := s.api().Client(token)
	if err != nil {
		return nil, actions.InvalidInput("%s", err)
	}
	c.Guard = func(ctx context.Context) error {
		ctx, cancel := s.deadline(ctx)
		defer cancel()
		return s.RefuseUnderHold(ctx)
	}
	return c, nil
}

func (s *DNS) api() *cloudflare.API {
	s.once.Do(func() {
		if s.API == nil {
			s.API = &cloudflare.API{}
		}
	})
	return s.API
}

func (s *DNS) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *DNS) notice(a alerts.Alert) {
	if s.Notice != nil {
		s.Notice(a)
	}
}

func (s *DNS) resolve(key string) {
	if s.Resolve != nil {
		s.Resolve(key)
	}
}

// OwnerTag starts the comment of every record ServerDock writes.
func (s *DNS) OwnerTag() string {
	id := s.Install
	return "serverdock:" + id[:min(8, len(id))]
}

// RecordComment is the whole comment of a record.
func (s *DNS) RecordComment() string { return s.OwnerTag() + " managed, do not edit" }

// ZoneFor is the stored zone a domain name belongs to.
func (s *DNS) ZoneFor(ctx context.Context, name string) (domainstore.Zone, bool, error) {
	return domainstore.ZoneHolding(ctx, s.DB.R, name)
}

// noTokenMessage is about a zone whose token `admin reset` removed.
const noTokenMessage = "the token of this zone was removed by `admin reset`: replace it in Settings > DNS"

// Client is a client with the zone's token. Its writes are refused under the hold and once the
// zone has another token or is gone, and how its calls end is recorded on the zone.
func (s *DNS) Client(z domainstore.Zone) (*cloudflare.Client, error) {
	if z.Token == nil || s.Box == nil {
		return nil, actions.Conflict(noTokenMessage)
	}
	tok, err := s.Box.Open(domainstore.ZoneTokenAAD(z.ID), z.Token)
	if err != nil {
		return nil, actions.Conflict("the token of %s cannot be opened: replace it in Settings > DNS", z.Name)
	}
	c, err := s.TokenClient(string(tok))
	if err != nil {
		return nil, actions.Conflict("the token of %s cannot be used: replace it in Settings > DNS", z.Name)
	}
	held := c.Guard
	c.Guard = func(ctx context.Context) error {
		if err := held(ctx); err != nil {
			return err
		}
		ctx, cancel := s.deadline(ctx)
		defer cancel()
		ok, err := domainstore.ZoneHasToken(ctx, s.DB.R, z.ID, z.Token)
		if err == nil && !ok {
			err = actions.Conflict("the zone %s was removed or its token replaced; try again", z.Name)
		}
		return err
	}
	c.Observe = func(ctx context.Context, err error) {
		ctx, cancel := s.deadline(context.WithoutCancel(ctx))
		defer cancel()
		s.observe(ctx, z, err)
	}
	return c, nil
}

// observe records a zone's state when it changes, with its alert.
func (s *DNS) observe(ctx context.Context, z domainstore.Zone, callErr error) {
	state, detail := domainstore.ZoneOK, ""
	switch {
	case errors.Is(callErr, cloudflare.ErrRefused):
		state, detail = domainstore.ZoneRefused, cloudflare.ErrRefused.Error()
	case errors.Is(callErr, cloudflare.ErrUnreachable):
		state, detail = domainstore.ZoneUnreachable, cloudflare.ErrUnreachable.Error()
	case errors.Is(callErr, cloudflare.ErrRateLimited), errors.Is(callErr, cloudflare.ErrBadAnswer):
		return // says nothing about the token
	}
	changed := false
	err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var err error
		changed, err = domainstore.SetZoneStateTx(ctx, tx, z.ID, z.Token, state, detail, s.now())
		return err
	})
	if err != nil {
		if s.Log != nil {
			s.Log.Warn("the state of a DNS zone was not recorded", "zone", z.Name, "err", err.Error())
		}
		return
	}
	switch {
	case !changed:
	case state == domainstore.ZoneRefused:
		s.notice(alerts.DNSTokenFailed(z.Name))
	case state == domainstore.ZoneOK:
		s.resolve(alerts.DNSTokenFailedKey(z.Name))
	}
}

// RefreshSSLMode reads the zone's encryption mode again and records it ("": not readable).
func (s *DNS) RefreshSSLMode(ctx context.Context, z domainstore.Zone) (string, error) {
	c, err := s.Client(z)
	if err != nil {
		return "", err
	}
	mode, err := c.SSLMode(ctx, z.CFZoneID)
	if err != nil && !errors.Is(err, cloudflare.ErrRefused) {
		return z.SSLMode, err // not reached: what was read before stands
	}
	return mode, s.DB.WriteTx(ctx, func(tx *sql.Tx) error { return domainstore.SetZoneSSLTx(ctx, tx, z.ID, mode, s.now()) })
}

// DailyAlerts is the zones' part of the daily expiry check.
func (s *DNS) DailyAlerts(ctx context.Context) error {
	if s == nil {
		return nil
	}
	zones, err := domainstore.Zones(ctx, s.DB.R, "")
	if err != nil {
		return err
	}
	for _, z := range zones {
		if z.State == domainstore.ZoneRefused {
			s.notice(alerts.DNSTokenFailed(z.Name))
		} else {
			s.resolve(alerts.DNSTokenFailedKey(z.Name))
		}
		ends, err := time.Parse(time.RFC3339, z.TokenExpiresAt)
		if z.Token != nil && err == nil && ends.Sub(s.now()) < alerts.CertDays*24*time.Hour {
			s.notice(alerts.DNSTokenExpiring(z.Name, ends, s.now()))
		} else {
			s.resolve(alerts.DNSTokenExpiringKey(z.Name))
		}
	}
	held, err := s.Held(ctx)
	if held {
		s.notice(alerts.DNSRestoreHold())
	}
	return err
}

// ZoneOut is one zone as it is shown. It never holds the token.
type ZoneOut struct {
	Zone           string   `json:"zone"`
	State          string   `json:"state" doc:"ok, refused (Cloudflare refuses the token, or it was removed) or unreachable (the last call got no answer)"`
	StateDetail    string   `json:"state_detail,omitempty"`
	TokenSet       bool     `json:"token_set"`
	TokenHint      string   `json:"token_hint,omitempty" doc:"the token's last 4 characters"`
	TokenExpiresAt string   `json:"token_expires_at,omitempty" doc:"absent: not known, or it has no end date"`
	SSLMode        string   `json:"ssl_mode,omitempty" doc:"off, flexible, full, strict or origin_pull as last read; absent: not checked"`
	CheckedAt      string   `json:"checked_at,omitempty"`
	Records        int      `json:"records" doc:"ServerDock's records in the zone"`
	DNS01Domains   []string `json:"dns01_domains" doc:"domains that get their certificate by a DNS check in this zone"`
}

// AddressOut is this server's entered public address.
type AddressOut struct {
	IPv4 string `json:"ipv4,omitempty"`
	IPv6 string `json:"ipv6,omitempty"`
}

// ServerAddressOut is the entered public address of an enrolled server.
type ServerAddressOut struct {
	Server string `json:"server"`
	AddressOut
}

// ZonesOut is the answer of dns.zones_list.
type ZonesOut struct {
	Zones   []ZoneOut  `json:"zones"`
	Address AddressOut `json:"address" doc:"this server's public address as entered"`
	Hold    *HoldOut   `json:"hold,omitempty" doc:"set after a restore: ServerDock changes nothing at Cloudflare"`
	// ServerAddresses and PendingDeletions are what the pages show beside the zones.
	ServerAddresses  []ServerAddressOut `json:"server_addresses" doc:"the entered public addresses of enrolled servers"`
	PendingDeletions []RecordOut        `json:"pending_deletions" doc:"records that are still at Cloudflare and wait to be deleted (domains.dns_fix on the name deletes them now)"`
}

func (d *svcDeps) zoneOut(ctx context.Context, z domainstore.Zone) (ZoneOut, error) {
	o := ZoneOut{Zone: z.Name, State: z.State, StateDetail: z.StateDetail, TokenSet: z.Token != nil, TokenExpiresAt: z.TokenExpiresAt, SSLMode: z.SSLMode, CheckedAt: z.CheckedAt, DNS01Domains: []string{}}
	if z.Token != nil {
		o.TokenHint = z.TokenHint
	} else {
		o.StateDetail = "the token was removed by `admin reset`: replace it"
	}
	if err := d.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM dns_records WHERE zone_id = ?`, z.ID).Scan(&o.Records); err != nil {
		return o, err
	}
	names, err := dns01Domains(ctx, d.DB.R, z.ID)
	o.DNS01Domains = append(o.DNS01Domains, names...)
	return o, err
}

func dns01Domains(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, zone int64) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT name FROM domains WHERE zone_id = ? AND challenge = 'dns' ORDER BY name`, zone)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (d *svcDeps) zonesList(ctx context.Context) (ZonesOut, error) {
	out := ZonesOut{Zones: []ZoneOut{}, ServerAddresses: []ServerAddressOut{}}
	waiting, err := domainstore.ZoneRecords(ctx, d.DB.R, `r.state = 'delete_pending' AND r.kind <> 'challenge'`)
	if err != nil {
		return out, err
	}
	out.PendingDeletions = recordOuts(waiting)
	rows, err := d.DB.R.QueryContext(ctx, `SELECT server_name, coalesce(ipv4, ''), coalesce(ipv6, '') FROM server_addresses WHERE server_name IS NOT NULL ORDER BY server_name`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var a ServerAddressOut
		if err := rows.Scan(&a.Server, &a.IPv4, &a.IPv6); err != nil {
			return out, err
		}
		out.ServerAddresses = append(out.ServerAddresses, a)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	zones, err := domainstore.Zones(ctx, d.DB.R, "")
	if err != nil {
		return out, err
	}
	for _, z := range zones {
		o, err := d.zoneOut(ctx, z)
		if err != nil {
			return out, err
		}
		out.Zones = append(out.Zones, o)
	}
	if out.Address.IPv4, out.Address.IPv6, err = domainstore.ServerAddress(ctx, d.DB.R, ""); err != nil {
		return out, err
	}
	since, held, err := domainstore.Hold(ctx, d.DB.R)
	if err != nil || !held {
		return out, err
	}
	pending, err := domainstore.ZoneRecords(ctx, d.DB.R, `r.state = 'delete_pending'`)
	out.Hold = &HoldOut{Since: since, PendingDeletions: recordOuts(pending)}
	return out, err
}

// zoneName reads the name of a zone as it is stored: ASCII, lower case.
func zoneName(raw string) (string, error) {
	n, err := domains.ParseName(raw)
	if err != nil {
		return "", actions.InvalidInput("the zone name isn't valid")
	}
	return n.ASCII, nil
}

// ZoneSetIn is the input of dns.zone_set.
type ZoneSetIn struct {
	Zone  string `json:"zone" doc:"the zone, for example example.com"`
	Token string `json:"token" sd:"secret" doc:"a Cloudflare API token for this zone only: Zone DNS Edit, Zone Read, and Zone Settings Read for the SSL mode warning; sealed, never returned"`
}

// Validate implements actions.Validator.
func (in ZoneSetIn) Validate() error {
	if _, err := zoneName(in.Zone); err != nil {
		return err
	}
	if !cloudflare.ValidToken(in.Token) {
		return actions.InvalidInput("%s", cloudflare.ErrBadToken)
	}
	return nil
}

// Format keeps the token out of every formatted value.
func (in ZoneSetIn) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "zone_set "+in.Zone) }

// ZoneSetOut is its answer.
type ZoneSetOut struct {
	Zone     ZoneOut  `json:"zone"`
	Warnings []string `json:"warnings"`
	Resumed  []string `json:"resumed" doc:"paused DNS check names of this zone that were resumed"`
	Notice   string   `json:"notice,omitempty"`
}

// ZoneRemoveIn is the input of dns.zone_remove.
type ZoneRemoveIn struct {
	Zone          string `json:"zone"`
	ForgetRecords bool   `json:"forget_records,omitempty" doc:"forget ServerDock's records of this zone and leave them at Cloudflare: for a zone that can no longer be reached"`
}

// Validate implements actions.Validator.
func (in ZoneRemoveIn) Validate() error {
	_, err := zoneName(in.Zone)
	return err
}

// ZoneRemoveOut is its answer.
type ZoneRemoveOut struct {
	Zone string      `json:"zone"`
	Left []RecordOut `json:"left" doc:"records that stay at Cloudflare and are no longer ServerDock's"`
}

// cfError turns a client's error into the action's: its words are ServerDock's own.
func cfError(err error) error {
	var ue *actions.UserError
	switch {
	case errors.As(err, &ue):
		return err
	case errors.Is(err, cloudflare.ErrUnreachable), errors.Is(err, cloudflare.ErrRateLimited):
		return actions.Unavailable("%s", err)
	}
	return actions.Conflict("%s", err)
}

// verifyZone checks a token by using it (section A). Nothing is stored here.
func (s *DNS) verifyZone(ctx context.Context, name, token string) (domainstore.Zone, []string, error) {
	z := domainstore.Zone{Name: name}
	warnings := []string{}
	fail := func(err error) (domainstore.Zone, []string, error) { return z, nil, err }
	c, err := s.TokenClient(token)
	if err != nil {
		return fail(err)
	}
	found, _, err := c.Zones(ctx, name)
	if err != nil {
		return fail(cfError(err))
	}
	if len(found) != 1 || found[0].Name != name {
		return fail(actions.Conflict("the token cannot see a zone named %s: it needs Zone Read on exactly this zone", name))
	}
	if found[0].Status != "active" {
		return fail(actions.Conflict("%s is not active at Cloudflare yet: finish its setup there first", name))
	}
	z.CFZoneID, z.AccountID = found[0].ID, found[0].Account.ID
	if _, total, err := c.Zones(ctx, ""); err != nil {
		return fail(cfError(err))
	} else if total > 1 {
		return fail(actions.Conflict("This token can see %d zones. Make one for %s only. ServerDock cannot check for further rights it may have.", total, name))
	}
	// Creating and deleting a record proves the edit right and the address limit together.
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fail(err)
	}
	test := "_serverdock-check-" + hex.EncodeToString(b) + "." + name
	// From here on a caller who gives up does not leave the record behind.
	clean := context.WithoutCancel(ctx)
	rec, err := c.CreateRecord(clean, z.CFZoneID, cloudflare.RecordSpec{Type: "TXT", Name: test, Content: cloudflare.QuoteTXT(hex.EncodeToString(b)), TTL: 60, Comment: s.OwnerTag() + " token check, safe to delete"})
	switch {
	case errors.Is(err, cloudflare.ErrRefused):
		return fail(actions.Conflict("the token cannot write records in %s: it lacks Zone DNS Edit, or is limited to another address", name))
	case errors.Is(err, cloudflare.ErrUnreachable), errors.Is(err, cloudflare.ErrBadAnswer):
		return fail(actions.Unavailable("%s; if the test record %s was made, delete it in Cloudflare", err, test))
	case err != nil:
		return fail(cfError(err))
	}
	if err := c.DeleteRecord(clean, z.CFZoneID, rec.ID); err != nil && !errors.Is(err, cloudflare.ErrNotFound) {
		warnings = append(warnings, "The test record "+test+" could not be deleted: delete it in Cloudflare.")
	}
	switch mode, err := c.SSLMode(clean, z.CFZoneID); {
	case err == nil:
		z.SSLMode, z.CanReadSettings = mode, true
	case errors.Is(err, cloudflare.ErrRefused):
		warnings = append(warnings, "SSL mode not checked: the token needs Zone Settings Read for that.")
	default:
		warnings = append(warnings, "SSL mode not checked: "+err.Error()+".")
	}
	ends, known := c.TokenExpiry(clean, z.AccountID)
	switch {
	case !ends.IsZero():
		z.TokenExpiresAt = ends.Format(time.RFC3339)
	case known:
		warnings = append(warnings, "This token has no end date. Consider giving it one.")
	default:
		warnings = append(warnings, "The token's end date is unknown.")
	}
	z.TokenHint = token[len(token)-4:]
	return z, warnings, nil
}

// resumeZoneNames resumes the zone's paused DNS-01 names, one load for each server.
func (d *svcDeps) resumeZoneNames(ctx context.Context, zone int64) (resumed []string, notice string, err error) {
	paused, err := domainstore.PausedDNSNames(ctx, d.DB.R, zone)
	if err != nil || len(paused) == 0 || d.DomainStore == nil {
		return []string{}, "", err
	}
	byServer := map[string][]string{}
	var order []string
	for _, p := range paused {
		if _, ok := byServer[p.Server]; !ok {
			order = append(order, p.Server)
		}
		byServer[p.Server] = append(byServer[p.Server], p.Name)
		resumed = append(resumed, p.Name)
	}
	for _, server := range order {
		names := byServer[server]
		mutate := func() error { return d.DomainStore.ResumeNames(ctx, names) }
		applied := false
		if d.needDomains() == nil {
			cctx := ctx
			if server != "" {
				cctx = withDomainServer(ctx, server)
			}
			applied, _, err = d.applyDomainChange(cctx, mutate, "")
		}
		if !applied {
			// The server cannot be reached, or its proxy did not take the change: the names are
			// resumed all the same and go out with its next load.
			if err := mutate(); err != nil {
				return resumed, "", err
			}
			notice = "The names were resumed, but not every proxy has them yet."
		}
	}
	return resumed, notice, nil
}

func (d *svcDeps) zoneSet(ctx context.Context, in ZoneSetIn) (ZoneSetOut, error) {
	var out ZoneSetOut
	s, err := d.dnsSide()
	if err != nil {
		return out, err
	}
	name, err := zoneName(in.Zone)
	if err != nil {
		return out, err
	}
	// The check below writes a test record.
	if err := s.RefuseUnderHold(ctx); err != nil {
		return out, err
	}
	z, warnings, err := s.verifyZone(ctx, name, in.Token)
	if err != nil {
		return out, err
	}
	var id int64
	if err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		id, err = domainstore.SaveZoneTx(ctx, tx, z, func(aad string) ([]byte, error) { return s.Box.Seal(aad, []byte(in.Token)) }, s.now())
		return err
	}); err != nil {
		return out, err
	}
	s.resolve(alerts.DNSTokenFailedKey(name))
	s.resolve(alerts.DNSTokenExpiringKey(name))
	out.Warnings = warnings
	if out.Resumed, out.Notice, err = d.resumeZoneNames(ctx, id); err != nil {
		// The token is stored; only the resume is missing.
		d.Log.Warn("resuming the names of a zone failed", "zone", name, "err", err.Error())
		out.Notice = "The token is saved, but the paused names of this zone were not resumed. Use Try again on each."
	}
	rows, err := domainstore.Zones(ctx, s.DB.R, `id = ?`, id)
	if err != nil || len(rows) == 0 {
		return out, err
	}
	out.Zone, err = d.zoneOut(ctx, rows[0])
	return out, err
}

// listSome names up to ten of names.
func listSome(names []string) string {
	if len(names) <= 10 {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:10], ", "), len(names)-10)
}

func (d *svcDeps) zoneRemove(ctx context.Context, in ZoneRemoveIn) (ZoneRemoveOut, error) {
	out := ZoneRemoveOut{Left: []RecordOut{}}
	s, err := d.dnsSide()
	if err != nil {
		return out, err
	}
	name, err := zoneName(in.Zone)
	if err != nil {
		return out, err
	}
	out.Zone = name
	err = s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		rows, err := domainstore.Zones(ctx, tx, `name = ?`, name)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return actions.NotFound("there is no zone %s here", name)
		}
		id := rows[0].ID
		used, err := dns01Domains(ctx, tx, id)
		if err != nil {
			return err
		}
		if len(used) > 0 {
			return actions.Conflict("%s is used for the certificates of %s: remove those domains, or turn their DNS check off, first", name, listSome(used))
		}
		recs, err := domainstore.ZoneRecords(ctx, tx, `r.zone_id = ?`, id)
		if err != nil {
			return err
		}
		if len(recs) > 0 && !in.ForgetRecords {
			var list []string
			for _, r := range recs {
				list = append(list, r.Type+" "+r.Name)
			}
			return actions.Conflict("ServerDock still has records in %s: %s. Remove their domains first, or set forget_records to leave them at Cloudflare", name, listSome(list))
		}
		out.Left = recordOuts(recs)
		for _, q := range []string{
			`DELETE FROM dns_records WHERE zone_id = ?`,
			`UPDATE domains SET zone_id = NULL WHERE zone_id = ?`,
			`DELETE FROM dns_zones WHERE id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, q, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	s.resolve(alerts.DNSTokenFailedKey(name))
	s.resolve(alerts.DNSTokenExpiringKey(name))
	return out, nil
}

// dnsSide is the DNS provider side, or the refusal when this process has none.
func (d *svcDeps) dnsSide() (*DNS, error) {
	if d.DNS == nil || d.DNS.DB == nil || d.DNS.Box == nil {
		return nil, actions.Unavailable("Cloudflare is not available on this server")
	}
	return d.DNS, nil
}

// registerZoneActions adds the zone actions and the end of the restore hold.
func registerZoneActions(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[actions.None, ZonesOut]{
		Name: "dns.zones_list", Summary: "List the Cloudflare zones with their state, this server's public address and the hold after a restore. It never looks anything up on the network.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (ZonesOut, error) { return d.zonesList(ctx) },
	})
	actions.Register(r, actions.Def[ZoneSetIn, ZoneSetOut]{
		Name: "dns.zone_set", Summary: "Add a Cloudflare zone, or replace its token. The token is checked by using it (a test record is made and deleted) and stored encrypted. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target:  func(in ZoneSetIn) string { return in.Zone },
		Execute: func(ctx context.Context, _ actions.Call, in ZoneSetIn) (ZoneSetOut, error) { return d.zoneSet(ctx, in) },
	})
	actions.Register(r, actions.Def[ZoneRemoveIn, ZoneRemoveOut]{
		Name: "dns.zone_remove", Summary: "Remove a Cloudflare zone and its token. Refused while a domain uses it for its certificate or ServerDock's records are in it. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in ZoneRemoveIn) string { return in.Zone },
		Execute: func(ctx context.Context, _ actions.Call, in ZoneRemoveIn) (ZoneRemoveOut, error) {
			return d.zoneRemove(ctx, in)
		},
	})
	registerHoldActions(r, d)
}
