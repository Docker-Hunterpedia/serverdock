package deploy

// How an app's name reaches its server, and the move between the two ways (plan 0041, step
// 41-E4). A move goes through the stored state "moving", in which the proxy serves the name
// both ways and keeps its certificate. The order is always: the route first, then one batch
// call that replaces the record (a short gap is possible: a batch does not reach every resolver
// at once), and only once DNS answers the new way is the old way closed.
// Every step is read from the database and can be run again, so a crash stops nothing.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare"
	"github.com/Docker-Hunterpedia/serverdock/internal/domaincheck"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

const (
	viaDirect = "direct" // the column's value; the proxy knows it as ""

	// moveSettle is how long after the record changed a move waits before it closes the old
	// way by itself: the time a resolver may keep the old answer. Finish does not wait.
	moveSettle = 5 * time.Minute
	// moveTimeout bounds one look at a move that nobody waits for.
	moveTimeout = time.Minute
)

// tunnelTarget is what the CNAME of a name in a tunnel points at.
func tunnelTarget(t domainstore.Tunnel) string { return t.CFTunnelID + ".cfargotunnel.com" }

// tunnelOn is the tunnel of a server that is wanted running.
func (s *DNS) tunnelOn(ctx context.Context, server string) (domainstore.Tunnel, bool, error) {
	rows, err := domainstore.Tunnels(ctx, s.DB.R, server)
	if err != nil {
		return domainstore.Tunnel{}, false, err
	}
	for _, t := range rows {
		if t.State == domainstore.TunnelOn {
			return t, true, nil
		}
	}
	return domainstore.Tunnel{}, false, nil
}

// viaAddIn is the way-in part of domains.add.
type viaAddIn struct {
	Via string `json:"via,omitempty" doc:"direct (default) or tunnel: through the server's Cloudflare tunnel (needs a signed-in session with fresh two-factor confirmation)"`
}

func (in viaAddIn) validateVia() error {
	switch in.Via {
	case "", viaDirect, proxyspec.ViaTunnel:
		return nil
	}
	return errors.New("via must be direct or tunnel")
}

const viaGateMessage = "changing how visitors reach a domain needs a signed-in session with fresh two-factor confirmation; API tokens cannot do it"

func (d *svcDeps) viaGate(c actions.Call) error {
	if c.Actor.Kind() != actions.KindUser {
		return &actions.DeniedError{Reason: viaGateMessage}
	}
	if !c.Actor.MFAFreshUntil().After(d.Now()) {
		return &actions.DeniedError{Reason: "fresh two-factor confirmation required: " + viaGateMessage, Code: "mfa_required"}
	}
	return nil
}

// tunnelFor is the tunnel a name of a server can go through and the zone its CNAME goes in,
// or why it cannot, before anything is written.
func (d *svcDeps) tunnelFor(ctx context.Context, s *DNS, name, server string, acceptDeep bool) (t domainstore.Tunnel, z domainstore.Zone, err error) {
	if err := s.RefuseUnderHold(ctx); err != nil {
		return t, z, err
	}
	if server != "" {
		if err := d.serverHasTunnelCap(ctx, server); err != nil {
			return t, z, err
		}
	}
	t, ok, err := s.tunnelOn(ctx, server)
	if err != nil {
		return t, z, err
	}
	if !ok {
		return t, z, actions.Conflict("this server has no Cloudflare tunnel: create it first")
	}
	z, ok, err = s.ZoneFor(ctx, name)
	if err != nil {
		return t, z, err
	}
	if !ok {
		return t, z, actions.Conflict("no stored Cloudflare zone holds %s: add the zone in Settings > DNS first", name)
	}
	if z.AccountID != t.AccountID {
		return t, z, actions.Conflict("the zone %s is in another Cloudflare account than the tunnel, and Cloudflare refuses a record across accounts", z.Name)
	}
	if _, err := s.Client(z); err != nil {
		return t, z, err
	}
	if deepName(name, z.Name) && !acceptDeep {
		return t, z, actions.Conflict("Cloudflare's free certificate does not cover a name this deep: set accept_deep_name if your Cloudflare plan has a certificate for it")
	}
	if err := s.clearOthers(ctx, name, server); err != nil {
		return t, z, err
	}
	return t, z, nil
}

func (d *svcDeps) serverHasTunnelCap(ctx context.Context, server string) error {
	var raw sql.NullString
	if err := d.DB.R.QueryRowContext(ctx, `SELECT info_json FROM servers WHERE name = ?`, server).Scan(&raw); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var info agent.ServerInfoResult
	if raw.Valid {
		_ = json.Unmarshal([]byte(raw.String), &info)
	}
	if !info.HasCap(agent.CapTunnel) {
		return actions.Conflict("the agent of %s is too old for a tunnel: update it first", agent.CleanText(server, 64))
	}
	return nil
}

// tunnelConnected refuses to send visitors into a tunnel that is not up.
func (d *svcDeps) tunnelConnected(ctx context.Context, s *DNS, server string) error {
	if s.Servers == nil {
		return actions.Unavailable("the tunnel cannot be asked here")
	}
	st, err := s.tunnelStatus(ctx, server)
	if err != nil {
		return actions.Conflict("the server could not be asked whether its tunnel is connected")
	}
	if st.State != agentops.TunnelConnected {
		return actions.Conflict("the tunnel is not connected%s: nothing is changed until it is", reasonSuffix(st.Reason))
	}
	return nil
}

func reasonSuffix(reason string) string {
	if reason == "" {
		return ""
	}
	return " (" + strings.TrimSuffix(reason, ".") + ")"
}

// foreignFree refuses when somebody else's address record is at the name: a CNAME cannot
// stand beside it.
// own is the content of a CNAME of this install that may be there without a row: the tunnel's,
// after a restore from a backup made before the move.
func (s *DNS) foreignFree(ctx context.Context, z domainstore.Zone, name, own string) error {
	c, err := s.Client(z)
	if err != nil {
		return err
	}
	list, err := c.Records(ctx, z.CFZoneID, cloudflare.RecordFilter{Name: name})
	if err != nil {
		return cfError(err)
	}
	rows, err := domainstore.DNSRecords(ctx, s.DB.R, `zone_id = ? AND name = ?`, z.ID, name)
	if err != nil {
		return err
	}
	for _, rec := range list {
		if own != "" && s.matches(rec, "CNAME", name, own) {
			continue
		}
		if !isAddressType(rec.Type) || slices.ContainsFunc(rows, func(row domainstore.DNSRecord) bool { return s.owns(rec, row) }) {
			continue
		}
		return foreignError{name, rec.Content}
	}
	return nil
}

// checkTunnelAdd refuses a domains.add into the tunnel that cannot be done, before anything is
// written.
func (d *svcDeps) checkTunnelAdd(ctx context.Context, c actions.Call, in DomainAddIn) error {
	if err := d.viaGate(c); err != nil {
		return err
	}
	s, err := d.dnsSide()
	if err != nil {
		return err
	}
	name, err := recordName(in.Name)
	if err != nil {
		return err
	}
	server := domainServerOf(ctx)
	t, z, err := d.tunnelFor(ctx, s, name, server, in.dns().AcceptDeepName)
	if err != nil {
		return err
	}
	if err := s.foreignFree(ctx, z, name, tunnelTarget(t)); err != nil {
		return actions.Conflict("%s", err)
	}
	return nil
}

// addedViaTunnelTx is domains.add's part for a name that starts in the tunnel: its way, and
// the CNAME's row, written before the call.
func (s *DNS) addedViaTunnelTx(ctx context.Context, tx *sql.Tx, row domainstore.Domain, server string) error {
	var t domainstore.Tunnel
	rows, err := domainstore.Tunnels(ctx, tx, server)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.State == domainstore.TunnelOn {
			t = r
		}
	}
	zone, ok, err := domainstore.ZoneHolding(ctx, tx, row.Name)
	if err != nil {
		return err
	}
	if t.CFTunnelID == "" || !ok || zone.AccountID != t.AccountID {
		return actions.Conflict("the tunnel or the zone changed: try again")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE domains SET via = 'tunnel', zone_id = ? WHERE id = ?`, zone.ID, row.ID); err != nil {
		return err
	}
	have, err := domainstore.DNSRecords(ctx, tx, `zone_id = ? AND name = ? AND type = 'CNAME'`, zone.ID, row.Name)
	if err != nil {
		return err
	}
	r := domainstore.DNSRecord{ZoneID: zone.ID, Kind: domainstore.RecordTunnel, Type: "CNAME", Name: row.Name, Content: tunnelTarget(t)}
	if len(have) > 0 {
		r = have[0]
	}
	r.DomainID, r.Server, r.State, r.Proxied, r.Detail = row.ID, server, domainstore.RecordCreating, true, ""
	return domainstore.SaveDNSRecordTx(ctx, tx, &r, s.now())
}

// DomainViaIn is the input of domains.set_via.
type DomainViaIn struct {
	Name           string `json:"name"`
	Via            string `json:"via" doc:"tunnel or direct: where the name is to go. The same target again continues a move that waits"`
	Now            bool   `json:"switch_now,omitempty" doc:"direct: change the record without waiting for a certificate; visitors see a certificate error until there is one"`
	Finish         bool   `json:"finish,omitempty" doc:"close the old way now, without waiting for DNS to answer the new one"`
	AcceptDeepName bool   `json:"accept_deep_name,omitempty" doc:"tunnel: accept that Cloudflare's free certificate does not cover a name this deep"`
}

// Validate implements actions.Validator.
func (in DomainViaIn) Validate() error {
	if in.Via != viaDirect && in.Via != proxyspec.ViaTunnel {
		return errors.New("via must be direct or tunnel")
	}
	if _, err := domains.ParseDomainName(in.Name); err != nil {
		return errors.New("the domain name isn't valid")
	}
	return nil
}

// moveOpts is what a caller of one step of a move allows.
type moveOpts struct{ now, finish bool }

func (d *svcDeps) setVia(ctx context.Context, c actions.Call, in DomainViaIn) (DomainChangeOut, error) {
	var out DomainChangeOut
	if err := d.needDomains(); err != nil {
		return out, err
	}
	if err := d.viaGate(c); err != nil {
		return out, err
	}
	s, err := d.dnsSide()
	if err != nil {
		return out, err
	}
	if err := s.RefuseUnderHold(ctx); err != nil {
		return out, err
	}
	row, err := d.DomainStore.Get(ctx, in.Name)
	if err != nil {
		return out, mapDomainErr(err)
	}
	if row.Kind != domainstore.KindApp {
		return out, actions.Conflict("the panel's own domain cannot go through a tunnel")
	}
	name := row.Name
	server, err := d.serverOfDomain(ctx, name)
	if err != nil {
		return out, err
	}
	if server != "" {
		if err := d.proxyGate(ctx, server); err != nil {
			s.replaceMoveProblem(ctx, name, err)
			return out, err
		}
		ctx = withDomainServer(ctx, server)
	}
	way, _, err := domainstore.Way(ctx, s.DB.R, name)
	if err != nil {
		return out, err
	}
	// A name that is in the tunnel, or on its way there, and no tunnel: say so.
	if in.Via == proxyspec.ViaTunnel && (way.Via == proxyspec.ViaTunnel || way.ViaTo == proxyspec.ViaTunnel) {
		if _, ok, err := s.tunnelOn(ctx, server); err != nil {
			return out, err
		} else if !ok {
			if way.Via != proxyspec.ViaTunnel {
				return out, actions.Conflict("this server's Cloudflare tunnel is gone, so %s cannot move into it: create a new tunnel first, or move the name to direct", name)
			}
			gone := "This server's Cloudflare tunnel is gone: " + name + " is not reachable until a new tunnel is created, or it is moved to direct."
			out.Applied, out.RecordResult, out.Warnings = true, &DNSResultOut{Message: gone}, []string{gone}
			out.Domain, err = d.oneDomainOut(ctx, name)
			return out, err
		}
	}
	if way.Via == in.Via {
		// A name in the tunnel whose record still names an older one is put right.
		if way.Via == proxyspec.ViaTunnel {
			stale, err := s.staleTunnelNames(ctx, server)
			if err != nil {
				return out, err
			}
			if slices.Contains(stale, name) {
				res := &DNSResultOut{Done: true, Message: "The record now names this server's tunnel."}
				rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordBudget)
				defer cancel()
				if err := d.repoint(rctx, s, name, server); err != nil {
					res.Done, res.Message = false, "The record still names an old tunnel: "+agent.CleanText(err.Error(), 300)
				}
				out.RecordResult = res
			}
		}
		out.Domain, err = d.oneDomainOut(ctx, name)
		out.Applied = true
		return out, err
	}
	// A new move, or one that turns round. The same target again only continues it.
	var write func() error
	if way.ViaTo != in.Via {
		var zoneID sql.NullInt64
		challenge := false
		wildcard := domains.IsWildcard(name) && row.CertSource != domainstore.SourceUpload && way.Challenge != proxyspec.ChallengeDNS
		if wildcard {
			// This move would give another server a DNS check without the rules that adding
			// the name asks (checkTrustTx): refused. There a wildcard has its check already.
			if server != "" {
				return out, actions.Conflict("a wildcard can only move with a certificate by DNS check, which is not available here")
			}
			challenge = true
		}
		if in.Via == proxyspec.ViaTunnel {
			t, z, err := d.tunnelFor(ctx, s, name, server, in.AcceptDeepName)
			if err != nil {
				return out, err
			}
			if err := s.foreignFree(ctx, z, name, tunnelTarget(t)); err != nil {
				return out, actions.Conflict("%s", err)
			}
			if err := d.tunnelConnected(ctx, s, server); err != nil {
				return out, err
			}
			zoneID = sql.NullInt64{Int64: z.ID, Valid: true}
		} else {
			if _, err := serverAddressFor(ctx, s.DB.R, server); err != nil {
				return out, err
			}
			z, ok, err := s.ZoneFor(ctx, name)
			if err != nil {
				return out, err
			}
			if !ok {
				return out, actions.Conflict("no stored Cloudflare zone holds %s", name)
			}
			zoneID = sql.NullInt64{Int64: z.ID, Valid: true}
		}
		write = func() error {
			return d.DomainStore.DB.WriteTx(ctx, func(tx *sql.Tx) error {
				var service int64
				var proxied bool
				if err := tx.QueryRowContext(ctx, `SELECT service_id, proxied FROM domains WHERE name = ? AND kind = 'app'`, name).Scan(&service, &proxied); err != nil {
					return err
				}
				// How visitors are seen changes with the way: rules that rely on it are asked first.
				switch {
				case in.Via == proxyspec.ViaTunnel:
					err = CheckEdgeChange(ctx, tx, service, name, EdgeTunnel)
				case proxied:
					err = CheckEdgeChange(ctx, tx, service, name, EdgeProxied)
				}
				if err != nil {
					return err
				}
				q := `UPDATE domains SET via = 'moving', via_to = ?, zone_id = coalesce(zone_id, ?) WHERE name = ?`
				if challenge {
					q = `UPDATE domains SET via = 'moving', via_to = ?, challenge = 'dns', zone_id = coalesce(zone_id, ?) WHERE name = ?`
				}
				_, err := tx.ExecContext(ctx, q, in.Via, zoneID, name)
				return err
			})
		}
	}
	return d.stepMove(ctx, s, name, server, write, moveOpts{now: in.Now, finish: in.Finish})
}

// stepMove takes a moving name as far as it can go now: the route, the record, and the end.
// write stores a new move inside the route change. A name that stays moving says why in
// RecordResult.
func (d *svcDeps) stepMove(ctx context.Context, s *DNS, name, server string, write func() error, o moveOpts) (DomainChangeOut, error) {
	var out DomainChangeOut
	var err error
	out.Applied, out.Notice, err = d.applyDomainChange(ctx, write, "")
	if err != nil {
		s.replaceMoveProblem(ctx, name, err)
		return out, err
	}
	res := &DNSResultOut{}
	out.RecordResult = res
	done := func() (DomainChangeOut, error) {
		// Why a move waits is kept: domains.check says it later.
		why := res.Message
		if res.Done {
			why = ""
		}
		if err := s.keepMoveProblem(context.WithoutCancel(ctx), name, why); err != nil && d.Log != nil {
			d.Log.Warn("why a move waits could not be kept", "err", agent.CleanText(err.Error(), 300))
		}
		if rows, err := domainstore.DNSRecords(ctx, s.DB.R, `name = ?`, name); err == nil {
			res.Records = domainRecordOuts(rows)
		}
		var err error
		out.Domain, err = d.oneDomainOut(ctx, name)
		return out, err
	}
	way, _, err := domainstore.Way(ctx, s.DB.R, name)
	if err != nil {
		return out, err
	}
	if way.Via != proxyspec.ViaMoving {
		res.Done, res.Message = true, "The move is finished."
		return done()
	}
	if !out.Applied {
		res.Message = "The record is not changed, because the proxy does not serve both ways yet. Once it does, try again."
		return done()
	}
	// From here the change is saved, and a caller who goes away must not cut it in half.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordBudget)
	defer cancel()
	changed, err := s.pointed(ctx, name, server)
	if err != nil {
		return out, err
	}
	if !changed {
		if msg := d.holdsRecord(ctx, s, name, server, way.ViaTo, o.now); msg != "" {
			res.Message = msg
			return done()
		}
		if err := s.point(ctx, name, server); err != nil {
			msg := agent.CleanText(err.Error(), 300)
			if d.Log != nil {
				d.Log.Warn("the record of a moving domain was not changed", "domain", name, "err", msg)
			}
			res.Message = "The record is not changed: " + msg + ". ServerDock tries again daily; domains.set_via tries now."
			return done()
		}
		if changed, err = s.pointed(ctx, name, server); err != nil {
			return out, err
		} else if !changed {
			res.Message = "The record could not be confirmed. Try again."
			return done()
		}
	}
	if !o.finish && !d.moveSeen(ctx, s, name, server, way) {
		res.Message = "The record is changed. The old way stays open until DNS answers the new one; Finish closes it now."
		return done()
	}
	// The direct way is not closed while the tunnel is down, unless a person says so twice.
	if way.ViaTo == proxyspec.ViaTunnel && (!o.finish || !o.now) {
		if err := d.tunnelConnected(ctx, s, server); err != nil {
			res.Message = "The direct way stays open: " + agent.CleanText(err.Error(), 300) + ". Closing it now would take the name down; finish with switch_now closes it anyway."
			return done()
		}
	}
	applied, notice, err := d.applyDomainChange(ctx, func() error {
		return d.DomainStore.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE domains SET via = via_to, via_to = NULL WHERE name = ? AND via = 'moving' AND via_to = ?`, name, way.ViaTo)
			return err
		})
	}, "")
	if err != nil {
		return out, err
	}
	out.Applied, out.Notice = applied, notice
	res.Done, res.Message = true, "The move is finished."
	return done()
}

// pointed reports that the records of name hold what wantFor says they should, confirmed: an
// older tunnel or address is not the new way.
func (s *DNS) pointed(ctx context.Context, name, server string) (bool, error) {
	rows, err := domainstore.DNSRecords(ctx, s.DB.R, `name = ? AND state <> 'delete_pending'`, name)
	if err != nil {
		return false, err
	}
	want, proxied, err := s.wantFor(ctx, name, server)
	var refused *actions.UserError
	if errors.As(err, &refused) {
		return false, nil // no tunnel or address to point at: point says which
	}
	if err != nil {
		return false, err
	}
	return len(rows) == len(want) && !slices.ContainsFunc(want, func(w wantRecord) bool {
		return !slices.ContainsFunc(rows, func(r domainstore.DNSRecord) bool {
			return r.Type == w.Type && r.State == domainstore.RecordOK && r.Proxied == proxied && sameContent(r.Type, r.Content, w.Content)
		})
	}), nil
}

// staleTunnelNames are the names of a server with a CNAME of ours that does not name its tunnel.
func (s *DNS) staleTunnelNames(ctx context.Context, server string) ([]string, error) {
	rows, err := domainstore.DNSRecords(ctx, s.DB.R, `kind = 'tunnel' AND state <> 'delete_pending' AND ifnull(server_name, '') = ? COLLATE NOCASE`, server)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	t, ok, err := s.tunnelOn(ctx, server)
	if err != nil || !ok {
		return nil, err
	}
	var out []string
	for _, r := range rows {
		if !sameContent(r.Type, r.Content, tunnelTarget(t)) {
			out = append(out, r.Name)
		}
	}
	return out, nil
}

// repoint makes the record of a name in the tunnel name the server's tunnel, within ctx.
func (d *svcDeps) repoint(ctx context.Context, s *DNS, name, server string) error {
	if err := s.point(ctx, name, server); err != nil {
		return err
	}
	ok, err := s.pointed(ctx, name, server)
	if err == nil && !ok {
		err = errors.New("the record could not be confirmed")
	}
	return err
}

// repointTunnels is what a new tunnel, and then the daily run, does about the CNAMEs that
// still name an old one, whose secret a machine may still hold. It returns what it could not
// change: a name moving to direct keeps its record until it changes to the address. The calls
// end with a budget and at the first answer that says Cloudflare is away or asks to wait.
func (d *svcDeps) repointTunnels(ctx context.Context, s *DNS, servers ...string) (left []string, err error) {
	calls, cancel := context.WithTimeout(context.WithoutCancel(ctx), sweepBudget)
	defer cancel()
	stopped := false
	for _, server := range servers {
		names, err := s.staleTunnelNames(ctx, server)
		if err != nil {
			return left, err
		}
		for _, name := range names {
			way, _, err := domainstore.Way(ctx, s.DB.R, name)
			if err != nil {
				return left, err
			}
			if way.ViaTo == viaDirect || stopped || calls.Err() != nil {
				left = append(left, name)
				continue
			}
			if err := d.repoint(calls, s, name, server); err != nil {
				stopped = errors.Is(err, actions.ErrUnavailable) || calls.Err() != nil
				if d.Log != nil {
					d.Log.Warn("a record still names an old tunnel", "domain", name, "err", agent.CleanText(err.Error(), 300))
				}
				left = append(left, name)
			}
		}
	}
	return left, nil
}

// staleReason says that the record of name still names an old tunnel, or "".
func (s *DNS) staleReason(ctx context.Context, name string) string {
	rows, err := domainstore.DNSRecords(ctx, s.DB.R, `name = ? AND kind = 'tunnel' AND state <> 'delete_pending'`, name)
	if err != nil || len(rows) == 0 {
		return ""
	}
	t, ok, err := s.tunnelOn(ctx, rows[0].Server)
	if err != nil || !ok || sameContent(rows[0].Type, rows[0].Content, tunnelTarget(t)) {
		return ""
	}
	return "The record of this name still names an old tunnel, which another machine may run. ServerDock repoints it daily; domains.set_via changes it now."
}

// forgetMoveProblems drops the kept reasons of names that are no domain any more.
func forgetMoveProblems(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key LIKE ? || '%' AND substr(key, ?) NOT IN (SELECT name FROM domains)`, moveProblemKey, len(moveProblemKey)+1)
	return err
}

const moveProblemKey = "dns.move_problem."

// keepMoveProblem stores why a name's move waits; "" forgets it.
func (s *DNS) keepMoveProblem(ctx context.Context, name, why string) error {
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if why == "" {
			_, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, moveProblemKey+name)
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO meta(key, value) VALUES (?, ?)`, moveProblemKey+name, why)
		return err
	})
}

// replaceMoveProblem puts the reason of now over the kept one of a moving name.
func (s *DNS) replaceMoveProblem(ctx context.Context, name string, why error) {
	way, _, err := domainstore.Way(ctx, s.DB.R, name)
	if err != nil || way.Via != proxyspec.ViaMoving {
		return
	}
	if err := s.keepMoveProblem(context.WithoutCancel(ctx), name, "The move waits: "+agent.CleanText(why.Error(), 300)); err != nil && s.Log != nil {
		s.Log.Warn("why a move waits could not be kept", "err", agent.CleanText(err.Error(), 300))
	}
}

// moveProblem is what is wrong with the way of name: why a move waits, or a record that names
// an old tunnel; "" for neither.
func (s *DNS) moveProblem(ctx context.Context, name string) string {
	var why string
	err := s.DB.R.QueryRowContext(ctx, `SELECT m.value FROM meta m JOIN domains d ON d.name = ? AND d.via = 'moving' WHERE m.key = ?`, name, moveProblemKey+name).Scan(&why)
	if err == nil && why != "" {
		return why
	}
	// A name moving to direct keeps its record until it names the address: no daily repair.
	if way, _, err := domainstore.Way(ctx, s.DB.R, name); err != nil || way.ViaTo == viaDirect {
		return ""
	}
	return s.staleReason(ctx, name)
}

// holdsRecord says why the record must not change yet, or "".
func (d *svcDeps) holdsRecord(ctx context.Context, s *DNS, name, server, to string, now bool) string {
	if to == proxyspec.ViaTunnel {
		if err := d.tunnelConnected(ctx, s, server); err != nil {
			return err.Error()
		}
		return ""
	}
	if now {
		return ""
	}
	// The gap is in leaving the tunnel: a record that is an address already only gets a new one.
	if rows, err := domainstore.DNSRecords(ctx, s.DB.R, `name = ? AND kind = 'tunnel' AND state <> 'delete_pending'`, name); err == nil && len(rows) == 0 {
		return ""
	}
	row, err := d.DomainStore.Get(ctx, name)
	if err != nil {
		return "The domain could not be read."
	}
	if row.CertSource == domainstore.SourceUpload {
		return ""
	}
	// A wildcard's certificate that serves the name is as good as its own.
	if st, ok := d.agentStatus(ctx, name); ok && (st.Present && st.Trusted || st.CoveredBy != "") {
		return ""
	}
	if way, _, err := domainstore.Way(ctx, s.DB.R, name); err == nil && way.Challenge == proxyspec.ChallengeDNS {
		return "Waiting for the certificate. The record changes once it is there; switch_now does not wait."
	}
	return "The certificate can only be ordered once the record points here, so there will be a gap with a certificate error. Set switch_now to change the record."
}

// point changes the records of a moving name to where it goes. It reads where that is under
// the record slot, so a move that just turned round is not undone.
func (s *DNS) point(ctx context.Context, name, server string) error {
	unlock, err := lockRecords(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	row, err := s.liveDomain(ctx, name)
	if err != nil {
		return err
	}
	// The server too: a caller that read it before a way back must not point the name there.
	if _, at, live, err := domainstore.LiveDomain(ctx, s.DB.R, name); err != nil {
		return err
	} else if live && !strings.EqualFold(at, server) {
		return actions.Conflict("the app of %s is on another server by now", name)
	}
	z, ok, err := s.ZoneFor(ctx, name)
	if err != nil {
		return err
	}
	if !ok {
		return actions.Conflict("no stored Cloudflare zone holds %s", name)
	}
	want, proxied, err := s.wantFor(ctx, name, server)
	if err != nil {
		return err
	}
	return s.ensureLocked(ctx, ensureReq{Zone: z, Name: name, DomainID: row, Server: server, Want: want, Proxied: proxied})
}

func (s *DNS) liveDomain(ctx context.Context, name string) (int64, error) {
	var id int64
	err := s.DB.R.QueryRowContext(ctx, `SELECT id FROM domains WHERE name = ?`, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, actions.NotFound("that domain is gone")
	}
	return id, err
}

// moveSeen reports that DNS answers the new way and that a resolver's old answer has had time
// to run out. Without a checker it is false: Finish ends such a move.
func (d *svcDeps) moveSeen(ctx context.Context, s *DNS, name, server string, way domainstore.DomainWay) bool {
	if d.Check == nil {
		return false
	}
	rows, err := domainstore.DNSRecords(ctx, s.DB.R, `name = ? AND state <> 'delete_pending'`, name)
	if err != nil {
		return false
	}
	for _, r := range rows {
		at, err := time.Parse(time.RFC3339Nano, r.Created)
		if err != nil || s.now().Sub(at) < moveSettle {
			return false
		}
	}
	ask := name
	if base, ok := strings.CutPrefix(name, "*."); ok {
		ask = "serverdock-check." + base
	}
	res, err := d.Check.Check(ctx, domaincheck.Input{Name: ask, Remote: &domaincheck.Remote{}})
	if err != nil || len(res.Addrs) == 0 {
		return false
	}
	if way.ViaTo == proxyspec.ViaTunnel || way.Via == proxyspec.ViaTunnel || way.Proxied {
		return !slices.ContainsFunc(res.Addrs, func(a domaincheck.AddrResult) bool { return a.Verdict != domaincheck.VerdictCloudflare })
	}
	v4, v6, err := domainstore.ServerAddress(ctx, s.DB.R, server)
	if err != nil {
		return false
	}
	return !slices.ContainsFunc(res.Addrs, func(a domaincheck.AddrResult) bool {
		return !sameAddr(a.Addr, v4) && !sameAddr(a.Addr, v6)
	})
}

func sameAddr(a, b string) bool {
	x, err1 := netip.ParseAddr(a)
	y, err2 := netip.ParseAddr(b)
	return err1 == nil && err2 == nil && x == y
}

// MovesOut is the output of domains.finish_moves.
type MovesOut struct {
	Finished []string `json:"finished"`
	Waiting  []string `json:"waiting"`
}

// finishMoves takes every move, or the one of name, as far as it can go now. It never skips
// the wait for a certificate.
func (d *svcDeps) finishMoves(ctx context.Context, name string) (MovesOut, error) {
	out := MovesOut{Finished: []string{}, Waiting: []string{}}
	s, err := d.dnsSide()
	if err != nil {
		return out, err
	}
	if held, err := s.Held(ctx); err != nil || held {
		return out, err
	}
	if name == "" {
		// First what a new tunnel left naming the old one.
		servers, err := domainstore.TunnelServers(ctx, s.DB.R)
		if err != nil {
			return out, err
		}
		if _, err := d.repointTunnels(ctx, s, servers...); err != nil {
			return out, err
		}
	}
	d.settleDomains(ctx) // plan 0046: the names of a moved app
	ways, err := domainstore.Ways(ctx, s.DB.R)
	if err != nil {
		return out, err
	}
	for n, w := range ways {
		if w.Via != proxyspec.ViaMoving || name != "" && n != name {
			continue
		}
		server, err := d.serverOfDomain(ctx, n)
		if err != nil {
			return out, err
		}
		dctx := ctx
		if server != "" {
			dctx = withDomainServer(ctx, server)
		}
		res, err := d.stepMove(dctx, s, n, server, nil, moveOpts{})
		if err == nil && res.RecordResult != nil && res.RecordResult.Done {
			out.Finished = append(out.Finished, n)
		} else {
			out.Waiting = append(out.Waiting, n)
		}
	}
	slices.Sort(out.Finished)
	slices.Sort(out.Waiting)
	return out, nil
}

// MovesIn is the input of domains.finish_moves.
type MovesIn struct {
	Name string `json:"name,omitempty" doc:"only this domain's move"`
}

// Validate implements actions.Validator.
func (in MovesIn) Validate() error {
	if in.Name == "" {
		return nil
	}
	if _, err := domains.ParseDomainName(in.Name); err != nil {
		return errors.New("the domain name isn't valid")
	}
	return nil
}

// lookAtMove is what a user's domain check, or a certificate that arrived, does about a move: it
// asks for domains.finish_moves as the system, so that it is audited as the change it is and is
// refused while writes are closed.
func (d *svcDeps) lookAtMove(ctx context.Context, name string) {
	if d.DNS == nil || d.DNS.DB == nil || d.DNS.Moves == nil {
		return
	}
	way, _, err := domainstore.Way(ctx, d.DNS.DB.R, name)
	if err != nil {
		return
	}
	if moved, err := movedPending(ctx, d.DB.R, name); err != nil || way.Via != proxyspec.ViaMoving && !moved {
		return
	}
	if err := d.DNS.Moves(ctx, name); err != nil && d.Log != nil {
		d.Log.Warn("a move of a domain could not be looked at", "err", agent.CleanText(err.Error(), 300))
	}
}

func registerViaActions(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[DomainViaIn, DomainChangeOut]{
		Name: "domains.set_via", Summary: "Move an app's domain into the server's Cloudflare tunnel, or back to a direct record. The name is served both ways while it moves; its record is replaced in one call (a short gap is possible). Also continues or finishes a move. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in DomainViaIn) string { return in.Name },
		Execute: func(ctx context.Context, c actions.Call, in DomainViaIn) (DomainChangeOut, error) {
			if n, err := domains.ParseDomainName(in.Name); err == nil && domains.Private(n.ASCII) {
				return DomainChangeOut{}, actions.InvalidInput("a private name cannot go through a Cloudflare tunnel")
			}
			return d.setVia(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[MovesIn, MovesOut]{
		Name: "domains.finish_moves", Summary: "Take the domains that are moving into or out of a tunnel as far as they can go now. Run only by the system: daily, after a user's domain check and after a certificate event.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true,
		System: "finish the moves of domains between the tunnel and a direct record that were started by a signed-in user (plan 0041)",
		Target: func(in MovesIn) string {
			if in.Name == "" {
				return "domains"
			}
			return in.Name
		},
		Execute: func(ctx context.Context, _ actions.Call, in MovesIn) (MovesOut, error) {
			return d.finishMoves(ctx, in.Name)
		},
	})
}

// needsMoves reports whether domains.finish_moves has something to do: a name is moving, or a
// record still names an old tunnel.
func (s *DNS) needsMoves(ctx context.Context) (bool, error) {
	if moved, err := movedPending(ctx, s.DB.R, ""); err != nil || moved {
		return moved, err
	}
	ways, err := domainstore.Ways(ctx, s.DB.R)
	if err != nil {
		return false, err
	}
	for _, w := range ways {
		if w.Via == proxyspec.ViaMoving {
			return true, nil
		}
	}
	servers, err := domainstore.TunnelServers(ctx, s.DB.R)
	if err != nil {
		return false, err
	}
	for _, server := range servers {
		if stale, err := s.staleTunnelNames(ctx, server); err != nil || len(stale) > 0 {
			return len(stale) > 0, err
		}
	}
	return false, nil
}
