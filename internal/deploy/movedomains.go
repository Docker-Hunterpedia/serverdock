package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plan 0046 A, "Domains". The domain rows change hands in the commit; around it:
//
//   - the server an app is going to answers its names with the maintenance page (arriving);
//   - the server it left goes on answering them that way (leaving) until DNS is seen to have
//     changed, or after 48 hours for a name whose record is not ServerDock's;
//   - ServerDock's own records are changed only after the new server's route list is applied.
//
// Everything is read from the rows of app_moves and the records, so a start at any point ends
// in the same place. No timer: it is looked at when routes are made and after a resync.

// leavingFor is how long a server answers a name it no longer has, when nothing says earlier
// that DNS has changed.
const leavingFor = 48 * time.Hour

// MoveDomain is one domain of a move.
type MoveDomain struct {
	Name        string   `json:"name"`
	Certificate string   `json:"certificate" doc:"how the new server comes to have one"`
	Record      string   `json:"record" doc:"what happens to its DNS record"`
	site        bool     // it is served there with the certificate that server holds
	caps        []string // what the agent there needs to serve it
}

// judgeDomains says for each domain of service what moving it to the server to takes, and why
// it cannot go. A name is refused by name: nothing is left behind silently.
func (d *svcDeps) judgeDomains(ctx context.Context, q moveQuerier, service int64, from, to string, back bool) (out []MoveDomain, blocks []string, err error) {
	now := time.Now()
	if d.Now != nil {
		now = d.Now()
	}
	// held is a certificate that the server the app goes to can serve the name with: present,
	// not ended, installed since that server was enrolled, and of the authority that signs now
	// if the panel signed it.
	const held = `SELECT 1 FROM site_certificates c LEFT JOIN internal_ca a ON a.id = c.ca_id
		WHERE c.domain_id = dm.id AND ifnull(c.server_name, '') = ?2 COLLATE NOCASE AND c.chain_pem IS NOT NULL AND c.not_after > ?4
			AND substr(c.installed_at, 1, 19) > substr(ifnull((SELECT enrolled_at FROM servers WHERE name = ?2), ''), 1, 19)
			AND (c.source = 'own' OR a.state = 'active')`
	// waits: that authority waits for a confirmation after a restore.
	const waits = `c.source = 'internal' AND EXISTS (SELECT 1 FROM meta WHERE key = ?5 AND value = CAST(a.id AS TEXT))`
	rows, err := q.QueryContext(ctx, `SELECT dm.name, dm.cert_source, dm.challenge, dm.via, dm.proxied, EXISTS (SELECT 1 FROM dns_records r WHERE r.name = dm.name AND r.kind IN ('address', 'tunnel') AND r.state <> 'delete_pending'),
		EXISTS (SELECT 1 FROM app_moves p, json_each(p.choices_json, '$.unpointed') u WHERE p.state IN ('switched', 'returned') AND u.value = dm.name
			AND CASE p.state WHEN 'switched' THEN p.to_service_id ELSE p.from_service_id END = dm.service_id),
		dm.certificate_id IS NOT NULL OR EXISTS (SELECT 1 FROM domain_certificates c WHERE c.domain_id = dm.id),
		EXISTS (`+held+` AND NOT (`+waits+`)), EXISTS (`+held+` AND `+waits+`),
		EXISTS (SELECT 1 FROM site_certificates c WHERE c.domain_id = dm.id AND ifnull(c.server_name, '') = ?3 COLLATE NOCASE)
		FROM domains dm WHERE dm.service_id = ?1 ORDER BY dm.name`, service, to, from, now.UTC().Format(domainstore.TimeLayout), domainstore.CAUnconfirmedKey)
	if err != nil {
		return nil, nil, err
	}
	type row struct {
		name, source, challenge, via                             string
		proxied, managed, unfinished, stored, site, wait, signed bool
	}
	var all []row
	for rows.Next() {
		var x row
		if err := rows.Scan(&x.name, &x.source, &x.challenge, &x.via, &x.proxied, &x.managed, &x.unfinished, &x.stored, &x.site, &x.wait, &x.signed); err != nil {
			_ = rows.Close()
			return nil, nil, err
		}
		all = append(all, x)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, nil, err
	}
	where := serverShown(to)
	for _, x := range all {
		m := MoveDomain{Name: x.name, caps: []string{agent.CapProxy}}
		if x.challenge == "dns" || x.proxied {
			m.caps = append(m.caps, agent.CapDNS01)
		}
		if x.via != "direct" {
			m.caps = append(m.caps, agent.CapTunnel)
		}
		block := func(why string) { blocks = append(blocks, x.name+": "+why) }
		switch {
		case domains.IsWildcard(x.name):
			block("a wildcard cannot be moved yet: remove it and add it again after the move")
		case x.unfinished && !back:
			block("its DNS record does not point here yet: finish that first")
		case x.via == proxyspec.ViaMoving:
			block("it is changing between tunnel and direct: finish that first")
		}
		switch {
		case x.via == proxyspec.ViaTunnel:
			m.Certificate = "none needed on " + where + ": the name is reached through the tunnel"
		case x.source != domainstore.SourceUpload && x.challenge == "dns":
			m.Certificate = "proved over DNS: it can be ordered before the record changes"
		case x.source != domainstore.SourceUpload:
			m.Certificate = "ordered once the record points to " + where + "; until then visitors get an error"
		case x.stored && to == "":
			m.Certificate = "the stored certificate"
		case !x.stored && x.site:
			m.Certificate, m.site = "the certificate made on "+where, true
		default:
			m.Certificate = "none"
			step := "move the app"
			if back {
				step = "go back"
			}
			switch {
			case !x.stored && x.wait:
				block("the internal CA waits for a confirmation after a restore: confirm it under Settings > Certificates first")
			case domains.Private(x.name):
				block("a private name is signed on the server its app is on, and nothing is signed on " + where + " in advance: remove the name, " + step + ", add it again and sign it there")
			case !x.stored && x.signed:
				block("its certificate's key was made on " + serverShown(from) + " and does not leave it: remove the name, " + step + ", add it again and sign it there")
			default:
				block("its certificate's key does not leave the server it is on: switch it to an automatic certificate first, or remove the name, " + step + " and add it again")
			}
		}
		switch {
		case x.via == proxyspec.ViaTunnel:
			if why := d.tunnelBlock(ctx, from, to); why != "" {
				block(why)
			}
			m.Record = "changed by ServerDock to the tunnel of " + where
		case x.managed:
			if _, err := serverAddressFor(ctx, d.DB.R, to); err != nil {
				var ue *actions.UserError
				if !errors.As(err, &ue) {
					return nil, nil, err
				}
				block(ue.Msg)
			}
			address, err := addressShown(ctx, d.DB.R, to)
			if err != nil {
				return nil, nil, err
			}
			m.Record = "changed by ServerDock after the switch" + address
		default:
			address, err := addressShown(ctx, d.DB.R, to)
			if err != nil {
				return nil, nil, err
			}
			m.Record = "change it yourself after the switch" + address
		}
		out = append(out, m)
	}
	return out, blocks, nil
}

// addressShown is ", to <addresses>" of the server a record has to point at, "" while none
// is entered.
func addressShown(ctx context.Context, q moveQuerier, server string) (string, error) {
	v4, v6, err := domainstore.ServerAddress(ctx, q, server)
	a := strings.TrimSpace(v4 + " " + v6)
	if err != nil || a == "" {
		return "", err
	}
	return ", to " + a, nil
}

// tunnelBlock is why a name behind a tunnel cannot go from one server to the other, or "".
func (d *svcDeps) tunnelBlock(ctx context.Context, from, to string) string {
	// The tunnels are rows: the job of a move judges with the database alone.
	rows := &DNS{DB: d.DB}
	a, okA, errA := rows.tunnelOn(ctx, from)
	b, okB, errB := rows.tunnelOn(ctx, to)
	switch {
	case errA != nil || errB != nil:
		return "the tunnels could not be read"
	case !okB:
		return serverShown(to) + " has no tunnel: create one there first"
	case okA && a.AccountID != b.AccountID:
		return "the tunnel of " + serverShown(to) + " is in another Cloudflare account"
	}
	return ""
}

// coveredByMove is plan 0041's rule for a move: a DNS check on an enrolled server lets it get
// certificates for every name below, so the person sends back the list of the names on other
// servers that this covers. The names that move together are not others.
func (d *svcDeps) coveredByMove(ctx context.Context, q moveQuerier, service int64, to string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT name, challenge = 'dns' FROM domains WHERE service_id = ?`, service)
	if err != nil {
		return nil, err
	}
	moving := map[string]bool{}
	for rows.Next() {
		var name string
		var dns bool
		if err := rows.Scan(&name, &dns); err != nil {
			_ = rows.Close()
			return nil, err
		}
		moving[name] = dns
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil || len(moving) == 0 {
		return nil, err
	}
	all, err := domainstore.TrustByServer(ctx, q)
	if err != nil {
		return nil, err
	}
	all = slices.DeleteFunc(all, func(n domainstore.NameOn) bool { _, ours := moving[n.Name]; return ours })
	var hosts []string
	if d.Routes != nil && d.Routes.dom != nil {
		hosts = d.Routes.dom.cfg.PanelHosts()
	}
	var list []string
	for name, dns := range moving {
		if dns && to != "" {
			panel, err := panelNames(ctx, q, hosts)
			if err != nil {
				return nil, err
			}
			if p := coveredPanelName(dnsBase(name), panel); p != "" {
				return nil, actions.Conflict("a DNS check for %s on %s would let that server get a certificate for the panel's name %s", name, agent.CleanText(to, 64), agent.CleanText(p, 253))
			}
		}
		list = append(list, trustNames(all, name, to, dns)...)
	}
	slices.Sort(list)
	return slices.Compact(list), nil
}

// moveTrust refuses a move until the list of coveredByMove was sent back.
func (d *svcDeps) moveTrust(ctx context.Context, q moveQuerier, service int64, to string, accepted []string) error {
	list, err := d.coveredByMove(ctx, q, service, to)
	if err != nil {
		return err
	}
	sent := slices.Clone(accepted)
	slices.Sort(sent)
	if !slices.Equal(list, slices.Compact(sent)) {
		return &actions.UserError{Kind: actions.ErrConflict, Code: "names_covered", Names: list,
			Msg: NamesCoveredMessage + ": " + agent.CleanText(strings.Join(list, ", "), 4000) + ". Confirm by sending exactly this list in accept_names"}
	}
	return nil
}

// domainNames are the domains of a service, for the move's row.
func domainNames(ctx context.Context, q moveQuerier, service int64) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT name FROM domains WHERE service_id = ? ORDER BY name`, service)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// handDomains gives the domains of one app of a move to the other, in the commit, after 0040's
// rule for who answers a name is asked for each.
func handDomains(ctx context.Context, tx *sql.Tx, move, from, to int64) error {
	names, err := domainNames(ctx, tx, from)
	if err != nil || len(names) == 0 {
		return err
	}
	if err := keptShut(ctx, tx, to); err != nil {
		return err
	}
	server := ""
	if err := tx.QueryRowContext(ctx, `SELECT ifnull(p.server_name, '') FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, to).Scan(&server); err != nil {
		return err
	}
	if err := certsHeld(ctx, tx, from, server); err != nil {
		return err
	}
	for _, n := range names {
		if err := checkEdgeTx(ctx, tx, n, to); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE domains SET service_id = ? WHERE service_id = ?`, to, from); err != nil {
		return err
	}
	raw, err := json.Marshal(names)
	if err != nil {
		return err
	}
	// The names that went, none of them seen at the new address yet, and of those the ones
	// whose record ServerDock has to change (also one that an earlier try left unchanged).
	_, err = tx.ExecContext(ctx, `UPDATE app_moves SET choices_json = json_set(choices_json, '$.domains', json(?1), '$.left', json('[]'),
		'$.unpointed', json((SELECT json_group_array(e.value) FROM json_each(?1) e WHERE
			EXISTS (SELECT 1 FROM dns_records r WHERE r.name = e.value AND r.kind IN ('address', 'tunnel') AND r.state <> 'delete_pending')
			OR e.value IN (SELECT value FROM json_each(app_moves.choices_json, '$.unpointed'))))) WHERE id = ?2`, string(raw), move)
	return err
}

// The server an app left and the one it went to, of a switched or returned row.
const (
	leftServer = `CASE m.state WHEN 'switched' THEN ifnull(m.from_server, '') ELSE ifnull(m.to_server, '') END`
	wentServer = `CASE m.state WHEN 'switched' THEN ifnull(m.to_server, '') ELSE ifnull(m.from_server, '') END`
	wentApp    = `CASE m.state WHEN 'switched' THEN m.to_service_id ELSE m.from_service_id END`
)

// unpointed: ServerDock's record of the name still has to be changed.
const unpointed = `dm.name IN (SELECT value FROM json_each(m.choices_json, '$.unpointed'))`

// moveNames adds to a server's domain part the names it serves only because of a move: the
// maintenance page, on a server that does not have the app.
func (r *Routes) moveNames(ctx context.Context, p *domainPart) error {
	// The certificates made on this server, also of names whose app is elsewhere (which
	// siteCertNames does not list). An agent without the ability would refuse the whole list.
	own := map[string]bool{}
	if l, _ := ctx.Value(leaseKey{}).(*Lease); r.server == "" || l == nil || l.HasCap(agent.CapSiteCerts) {
		held, err := r.db.R.QueryContext(ctx, `SELECT dm.name FROM site_certificates c JOIN domains dm ON dm.id = c.domain_id
			WHERE c.chain_pem IS NOT NULL AND dm.cert_source = 'upload' AND ifnull(c.server_name, '') = ? COLLATE NOCASE`, r.server)
		if err != nil {
			return err
		}
		for held.Next() {
			var n string
			if err := held.Scan(&n); err != nil {
				_ = held.Close()
				return err
			}
			own[n] = true
		}
		if err := errors.Join(held.Err(), held.Close()); err != nil {
			return err
		}
	}
	cut := time.Now().Add(-leavingFor).UTC().Format("2006-01-02T15:04:05.000Z")
	rows, err := r.db.R.QueryContext(ctx, `
		SELECT dm.name, dm.cert_source, dm.test_certs, dm.via, dm.proxied, dm.challenge, 1 FROM app_moves m JOIN domains dm ON dm.service_id = m.from_service_id
			WHERE m.mode = 'move' AND m.state IN ('preparing', 'running') AND ifnull(m.to_server, '') = ?1 COLLATE NOCASE
		-- On the way back a name that this server still answers is leaving, not arriving.
		UNION SELECT dm.name, dm.cert_source, dm.test_certs, dm.via, dm.proxied, dm.challenge,
			dm.name NOT IN (SELECT value FROM json_each(m.choices_json, '$.domains'))
			OR dm.name IN (SELECT value FROM json_each(m.choices_json, '$.left'))
			OR NOT (m.finished_at > ?2 OR `+unpointed+`)
			FROM app_moves m JOIN domains dm ON dm.service_id = m.to_service_id
			WHERE m.mode = 'move' AND m.state = 'returning' AND ifnull(m.from_server, '') = ?1 COLLATE NOCASE
		UNION SELECT dm.name, dm.cert_source, dm.test_certs, dm.via, dm.proxied, dm.challenge, 0 FROM app_moves m JOIN domains dm ON dm.service_id = `+wentApp+`
			WHERE m.mode = 'move' AND m.state IN ('switched', 'returned') AND `+leftServer+` = ?1 COLLATE NOCASE
			AND dm.name IN (SELECT value FROM json_each(m.choices_json, '$.domains'))
			AND dm.name NOT IN (SELECT value FROM json_each(m.choices_json, '$.left'))
			AND (m.finished_at > ?2 OR `+unpointed+`)
		ORDER BY 1`, r.server, cut)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var name, source, via, challenge string
		var test, proxied, arriving bool
		if err := rows.Scan(&name, &source, &test, &via, &proxied, &challenge, &arriving); err != nil {
			return err
		}
		if slices.ContainsFunc(p.specs, func(s agentops.DomainSpec) bool { return s.Host == name }) {
			continue
		}
		upload := source == domainstore.SourceUpload
		if upload && r.server != "" && !own[name] {
			continue // nothing to present a certificate with, and a stored key is never sent there
		}
		// Paused: an arriving name proved over HTTP cannot be ordered while DNS sends it to the
		// old server. A leaving name is not paused: its certificate is what answers it.
		spec := agentops.DomainSpec{Host: name, Page: agentops.PageMaintenance, Test: test, Proxied: proxied,
			Paused: arriving && !upload && challenge != "dns"}
		if challenge == "dns" {
			spec.Challenge = proxyspec.ChallengeDNS
		}
		if via != "direct" {
			spec.Via = via
		}
		p.specs = append(p.specs, spec) // no p.source: the certificate budget is its app's
		if upload {
			p.uploaded = append(p.uploaded, name)
		}
	}
	slices.Sort(p.uploaded)
	return rows.Err()
}

// arrivingDNS01 are the arriving names of an open move to server whose certificate is proved
// over DNS. domainstore.DNSNameZone answers for the same rows, at every request.
func (ss *ServerSync) arrivingDNS01(ctx context.Context, server string) ([]string, error) {
	rows, err := ss.cfg.DB.R.QueryContext(ctx, `SELECT dm.name FROM app_moves m JOIN domains dm
		ON dm.service_id = CASE m.state WHEN 'returning' THEN m.to_service_id ELSE m.from_service_id END
		WHERE m.mode = 'move' AND m.state IN ('preparing', 'running', 'returning') AND dm.challenge = 'dns' AND dm.cert_source <> 'upload'
		AND ifnull(CASE m.state WHEN 'returning' THEN m.from_server ELSE m.to_server END, '') = ? COLLATE NOCASE ORDER BY dm.name`, server)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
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

// moveDNS is what the records of a move need done: the route list of a server applied, one
// record pointed, and whether DNS is seen to answer the new way.
type moveDNS struct {
	serve func(ctx context.Context, server string) error
	// point changes ServerDock's record; managed is false when it has none to change.
	point   func(ctx context.Context, name, server string) (managed bool, err error)
	managed func(ctx context.Context, name string) bool
	seen    func(ctx context.Context, name, server string) bool
	// retry ends the pause of a name's certificate orders; true if there was one.
	retry func(ctx context.Context, name string) bool
}

// pointMoved changes ServerDock's records of the names that moved: only once the server they
// go to has applied its route list, so a record never points where nothing answers the name.
// A name seen to have changed is marked, and the server it left stops answering it. A record
// that could not be changed still points where it did, and that server goes on answering.
func pointMoved(ctx context.Context, db *store.Store, x moveDNS) error {
	rows, err := db.R.QueryContext(ctx, `SELECT m.id, m.state, `+wentServer+`, `+leftServer+`, dm.name, `+unpointed+`,
		max(m.finished_at, COALESCE(json_extract(m.choices_json, '$.pointed_at'), '')) <= ?, dm.proxied OR dm.via <> 'direct', m.finished_at <= ?
		FROM app_moves m JOIN domains dm ON dm.service_id = `+wentApp+`
		WHERE m.mode = 'move' AND m.state IN ('switched', 'returned')
			AND dm.name IN (SELECT value FROM json_each(m.choices_json, '$.domains'))
			AND dm.name NOT IN (SELECT value FROM json_each(m.choices_json, '$.left'))
		ORDER BY m.id, dm.name`, jobs.FormatTime(time.Now().Add(-moveSettle)), jobs.FormatTime(time.Now().Add(-leavingFor)))
	if err != nil {
		return err
	}
	type due struct {
		move                      int64
		state, went, left, name   string
		unpointed, settled, front bool
		ended                     bool // the 48 hours of the server it left are over
	}
	var all []due
	for rows.Next() {
		var u due
		if err := rows.Scan(&u.move, &u.state, &u.went, &u.left, &u.name, &u.unpointed, &u.settled, &u.front, &u.ended); err != nil {
			_ = rows.Close()
			return err
		}
		all = append(all, u)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	applied := map[string]error{}
	serve := func(server string) error {
		err, done := applied[server]
		if !done {
			err = x.serve(ctx, server)
			applied[server] = err
		}
		return err
	}
	// Only while the move is where it was read: going back meanwhile starts the lists again,
	// and no row changed says that it turned round.
	set := func(u due, query string, more ...any) (turned bool, err error) {
		err = db.WriteTx(ctx, func(tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, query+` AND state = ?3`, append([]any{u.name, u.move, u.state}, more...)...)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			turned = n == 0
			return err
		})
		return turned, err
	}
	// still reports that the move is where it was read and the app still has the name.
	still := func(u due) (yes bool, err error) {
		err = db.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_moves m JOIN domains dm ON dm.service_id = `+wentApp+`
			WHERE m.id = ? AND m.state = ? AND dm.name = ?)`, u.move, u.state, u.name).Scan(&yes)
		return yes, err
	}
	var errs error
	stopped := map[string]bool{}
	left := func(u due) {
		turned, err := set(u, `UPDATE app_moves SET choices_json = json_insert(choices_json, '$.left[#]', ?1) WHERE id = ?2`)
		errs = errors.Join(errs, err)
		if err == nil && !turned {
			stopped[u.left] = true
		}
	}
	// why is what keeps each move's names from being finished, "" for nothing.
	why := map[int64][]string{}
	read := map[int64]string{} // the state each was read in
	failed := func(u due, err error) {
		errs = errors.Join(errs, err)
		why[u.move] = append(why[u.move], u.name+": "+waitingWhy(err))
	}
	for _, u := range all {
		read[u.move] = u.state
		if _, ok := why[u.move]; !ok {
			why[u.move] = nil // looked at: its reason is written anew
		}
		if u.ended && !u.unpointed {
			left(u) // its page goes with the next list of the server it left
			continue
		}
		if err := serve(u.went); err != nil {
			failed(u, err)
			continue
		}
		pausePoint("move_dns:before") // the new server answers the name; no record is changed yet
		if u.unpointed {
			if yes, err := still(u); err != nil || !yes {
				errs = errors.Join(errs, err)
				continue
			}
			managed, err := x.point(ctx, u.name, u.went)
			turned := false
			if err == nil {
				// pointed_at: a resolver's old answer is as old as this. The record row's
				// own time moves with every read of it.
				turned, err = set(u, `UPDATE app_moves SET choices_json = json_set(choices_json, '$.pointed_at', ?4, '$.unpointed',
					json((SELECT json_group_array(value) FROM json_each(app_moves.choices_json, '$.unpointed') WHERE value <> ?1))) WHERE id = ?2`, jobs.FormatTime(time.Now()))
			}
			if err != nil {
				failed(u, err)
			}
			if err != nil || managed || turned {
				continue // a resolver holds the old answer for a while yet
			}
		}
		// A name behind Cloudflare that is not ServerDock's answers the same before and after:
		// nothing shows the change, and the old server keeps its 48 hours.
		behind := u.front && !u.unpointed && !x.managed(ctx, u.name)
		if !u.settled || behind || x.seen == nil || !x.seen(ctx, u.name, u.went) {
			continue
		}
		left(u)
		// An order over HTTP failed while the name led elsewhere: do not wait out its pause.
		if x.retry != nil && x.retry(ctx, u.name) {
			stopped[u.went] = true
		}
	}
	for move, names := range why {
		say := []rune(strings.Join(names, "; "))
		errs = errors.Join(errs, db.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE app_moves SET choices_json = CASE ?1 WHEN '' THEN json_remove(choices_json, '$.why')
				ELSE json_set(choices_json, '$.why', ?1) END WHERE id = ?2 AND state = ?3 AND COALESCE(json_extract(choices_json, '$.why'), '') <> ?1`,
				string(say[:min(len(say), 500)]), move, read[move])
			return err
		}))
	}
	for server := range stopped {
		delete(applied, server)
		errs = errors.Join(errs, serve(server))
	}
	return errs
}

// waitingWhy is what a person is told about a name that could not be finished: a refusal's
// own words, and nothing of another error, which may hold more than they should see.
func waitingWhy(err error) string {
	var ue *actions.UserError
	if errors.As(err, &ue) {
		return agent.CleanText(ue.Msg, 200)
	}
	return "the server or Cloudflare could not be reached; it is tried again"
}

// movedPending reports whether a name that moved (any, or name) is still looked after: its
// record is to change, or the server it left was not yet told to stop answering it.
func movedPending(ctx context.Context, q jobs.RowQuerier, name string) (bool, error) {
	var open bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_moves m JOIN domains dm ON dm.service_id = `+wentApp+`
		WHERE m.mode = 'move' AND m.state IN ('switched', 'returned') AND (?1 = '' OR dm.name = ?1)
			AND dm.name IN (SELECT value FROM json_each(m.choices_json, '$.domains'))
			AND dm.name NOT IN (SELECT value FROM json_each(m.choices_json, '$.left')))`, name).Scan(&open)
	return open, err
}

// movedUnpointed refuses giving a name to another app while its record still has to follow a
// move: the record would be forgotten where it is.
func movedUnpointed(ctx context.Context, q jobs.RowQuerier, name string) error {
	var open bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_moves m JOIN domains dm ON dm.service_id = `+wentApp+`
		WHERE m.mode = 'move' AND m.state IN ('switched', 'returned') AND dm.name = ? AND `+unpointed+`)`, name).Scan(&open)
	if err == nil && open {
		err = actions.Conflict("the DNS record of %s does not point to the new server yet: finish that first (check the domain)", name)
	}
	return err
}

// movedDelete refuses deleting an app of a move that names still depend on: the moved app
// while it has them and the old one is kept, and either one while a record of ServerDock still
// points at the server that the other left.
func movedDelete(ctx context.Context, q jobs.RowQuerier, service int64) error {
	var holds, open bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_moves WHERE mode = 'move' AND state = 'switched' AND to_service_id = ?1
			AND EXISTS (SELECT 1 FROM domains WHERE service_id = ?1)),
		EXISTS (SELECT 1 FROM app_moves m JOIN domains dm ON dm.service_id = `+wentApp+`
			WHERE m.mode = 'move' AND m.state IN ('switched', 'returned') AND (m.from_service_id = ?1 OR m.to_service_id = ?1) AND `+unpointed+`)`,
		service).Scan(&holds, &open); err != nil {
		return err
	}
	switch {
	case holds:
		return actions.Conflict("this app has the domains of a move, and the one it was moved from is still kept: delete that one first, or go back")
	case open:
		return actions.Conflict("a DNS record of a moved domain does not point to the new server yet: finish that first (check the domain)")
	}
	return nil
}

// applied is err, or that the proxy kept its previous names: an apply is no error then.
func applied(r *Routes, err error) error {
	if err == nil && (!r.Ready() || r.DomainStatus().ConfigError != "") {
		return actions.Conflict("the proxy did not take the new list of names")
	}
	return err
}

// certsHeld refuses to hand names over to an enrolled server that holds no certificate for
// one of them any more: it may have said so since the names were judged. A name behind a
// tunnel needs none there.
func certsHeld(ctx context.Context, q jobs.RowQuerier, app int64, server string) error {
	var name string
	err := q.QueryRowContext(ctx, `SELECT dm.name FROM domains dm WHERE dm.service_id = ?1 AND dm.cert_source = 'upload' AND dm.via <> 'tunnel' AND ?2 <> '' AND NOT EXISTS
		(SELECT 1 FROM site_certificates c WHERE c.domain_id = dm.id AND c.server_name = ?2 COLLATE NOCASE AND c.chain_pem IS NOT NULL) LIMIT 1`, app, server).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return actions.Conflict("%s does not hold the certificate of %s any more", serverShown(server), name)
}

// moveDNS wires pointMoved to the panel: its route lists, its records and its DNS checker.
func (d *svcDeps) moveDNS() moveDNS {
	x := moveDNS{
		serve: func(ctx context.Context, server string) error {
			if server == "" {
				if d.Routes == nil {
					return errors.New("the proxy is not available")
				}
				return applied(d.Routes, d.Routes.ApplyRoutesNoRetry(ctx, nil))
			}
			if d.Servers == nil {
				return errors.New("domains on other servers are not available here")
			}
			r, lease, err := d.Servers.DomainRoutes(ctx, server)
			if err != nil {
				return err
			}
			defer lease.Release()
			return applied(r, r.ApplyRoutesNoRetry(WithLease(ctx, lease), nil))
		},
		point: func(ctx context.Context, name, server string) (bool, error) {
			if d.DNS == nil {
				return false, errors.New("DNS is not available")
			}
			// The record that was ServerDock's may be gone: what is there now is not its own.
			rows, err := domainstore.DNSRecords(ctx, d.DNS.DB.R, `name = ? AND state <> 'delete_pending'`, name)
			if err != nil || len(rows) == 0 {
				return false, err
			}
			if way, _, err := domainstore.Way(ctx, d.DNS.DB.R, name); err != nil {
				return true, err
			} else if way.Via == proxyspec.ViaTunnel {
				if err := d.tunnelConnected(ctx, d.DNS, server); err != nil {
					return true, err
				}
			}
			return true, d.repoint(ctx, d.DNS, name, server)
		},
		managed: func(ctx context.Context, name string) bool {
			if d.DNS == nil {
				return false
			}
			rows, err := domainstore.DNSRecords(ctx, d.DNS.DB.R, `name = ? AND state <> 'delete_pending'`, name)
			return err != nil || len(rows) > 0
		},
	}
	if d.DomainStore != nil {
		x.retry = func(ctx context.Context, name string) bool { return d.DomainStore.Retry(ctx, name) == nil }
	}
	if d.DNS != nil {
		x.seen = func(ctx context.Context, name, server string) bool {
			way, ok, err := domainstore.Way(ctx, d.DNS.DB.R, name)
			return err == nil && ok && d.moveSeen(ctx, d.DNS, name, server, way)
		}
	}
	return x
}

// afterMoveSync is run after a job of a move, a resync of this server and a sync of an
// enrolled one. A record that still has to change is changed by domains.finish_moves, so that
// it is audited as the change it is.
func (d *svcDeps) afterMoveSync(ctx context.Context) {
	if open, err := movedPending(ctx, d.DB.R, ""); err == nil && !open {
		return
	}
	if d.DNS != nil && d.DNS.Moves != nil {
		var due bool
		err := d.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_moves m JOIN domains dm ON dm.service_id = `+wentApp+`
			WHERE m.mode = 'move' AND m.state IN ('switched', 'returned') AND `+unpointed+`
				AND dm.name NOT IN (SELECT value FROM json_each(m.choices_json, '$.left')))`).Scan(&due)
		if err == nil && due {
			if err := d.DNS.Moves(ctx, ""); err != nil && d.Log != nil {
				d.Log.Warn("the DNS of a moved app's names could not be looked at", "err", agent.CleanText(err.Error(), 300))
			}
			return
		}
	}
	d.settleDomains(ctx)
}

// settleDomains takes the names of moved apps as far as they can go now.
func (d *svcDeps) settleDomains(ctx context.Context) {
	if err := pointMoved(ctx, d.DB, d.moveDNS()); err != nil && d.Log != nil {
		d.Log.Warn("the DNS of a moved app's names is not finished; it is tried again after the next resync", "err", err.Error())
	}
}

// serveArriving applies the route list of the server that the runner was picked for, so that
// it answers a move's arriving names, and starts the hub's DNS question to it. A failure does
// not stop the move: no record is changed before the list is applied (pointMoved).
func (r *Runner) serveArriving(ctx context.Context, server string) {
	routes, ok := r.cfg.Routes.(interface {
		ApplyRoutesNoRetry(context.Context, func() error) error
	})
	if !ok {
		return
	}
	if err := routes.ApplyRoutesNoRetry(r.leaseCtx(ctx), nil); err != nil && r.cfg.Log != nil {
		r.cfg.Log.Warn("the new server does not answer the names of a move yet", "server", server, "err", err.Error())
	}
	if asks, ok := r.cfg.Servers.(interface{ DNS01Changed(string) }); ok && server != "" {
		asks.DNS01Changed(server)
	}
}
