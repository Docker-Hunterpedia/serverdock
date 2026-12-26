package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare"
	"github.com/Docker-Hunterpedia/serverdock/internal/domaincheck"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// The records ServerDock writes at Cloudflare (plan 0041, section B). The rules:
//
//   - a record is changed or deleted only when its id is in dns_records, its comment carries
//     this install's tag, and its type, name and content are what ServerDock last wrote, all
//     read again by id right before the call;
//   - a row is written before the call that makes its record, and says ok only after
//     Cloudflare returned the record's id;
//   - nothing is written under the hold after a restore.
//
// Nothing here runs by itself: the daily run and the actions call it.

// recordSlot lets one record operation run at a time, so an action and the daily run never
// work on one record together. It is never taken inside a database transaction.
var recordSlot struct {
	once sync.Once
	ch   chan struct{} // made at first use: nothing is allocated at load
}

// recordBudget bounds the record work of one action, which goes on when its caller gives up:
// the database change it belongs to is already committed.
const recordBudget = 90 * time.Second

// lockRecords takes the slot.
func lockRecords(ctx context.Context) (func(), error) {
	recordSlot.once.Do(func() { recordSlot.ch = make(chan struct{}, 1) })
	select {
	case recordSlot.ch <- struct{}{}:
		return func() { <-recordSlot.ch }, nil
	case <-ctx.Done():
		return nil, actions.Unavailable("other DNS record changes are still running; try again in a moment")
	}
}

// DomainRecordOut is one of ServerDock's records as it was last seen.
type DomainRecordOut struct {
	Type      string `json:"type"`
	Name      string `json:"name"`
	Content   string `json:"content"`
	Proxied   bool   `json:"proxied,omitempty"`
	State     string `json:"state" doc:"creating (not confirmed by Cloudflare), ok, missing, changed_outside (somebody changed it: ServerDock leaves it alone) or delete_pending"`
	Detail    string `json:"detail,omitempty"`
	CheckedAt string `json:"checked_at,omitempty" doc:"when the state was last read or written"`
}

func domainRecordOuts(rs []domainstore.DNSRecord) []DomainRecordOut {
	out := []DomainRecordOut{}
	for _, r := range rs {
		// Proxied is said only of a record Cloudflare confirmed: in any other state the row may
		// hold what was asked for.
		proxied := r.Proxied && r.State == domainstore.RecordOK
		out = append(out, DomainRecordOut{Type: r.Type, Name: r.Name, Content: shown(r.Type, r.Content), Proxied: proxied, State: r.State, Detail: r.Detail, CheckedAt: r.Updated})
	}
	return out
}

// DNSResultOut says what happened to the records in a change.
type DNSResultOut struct {
	Done    bool              `json:"done" doc:"everything that was asked about the records is done and confirmed by Cloudflare"`
	Message string            `json:"message,omitempty"`
	Records []DomainRecordOut `json:"records,omitempty" doc:"ServerDock's records of the name now"`
	Left    []RecordOut       `json:"left,omitempty" doc:"records at Cloudflare that stay: ServerDock did not make them or somebody changed them; delete them by hand"`
	Kept    []RecordOut       `json:"kept,omitempty" doc:"records that stay because a domain uses the name again"`
}

// DNSAddIn is what domains.add may ask about DNS.
type DNSAddIn struct {
	Create         bool `json:"create,omitempty" doc:"make the DNS record in the stored Cloudflare zone, with the address entered for the server"`
	Proxied        bool `json:"proxied,omitempty" doc:"the name is behind Cloudflare's proxy (needs a signed-in session with fresh two-factor confirmation)"`
	AcceptDeepName bool `json:"accept_deep_name,omitempty" doc:"proxied: accept that Cloudflare's free certificate does not cover a name this deep"`
}

// dnsAddIn is the DNS part of domains.add.
type dnsAddIn struct {
	DNS *DNSAddIn `json:"dns,omitempty"`
}

func (dnsAddIn) validateDNS() error { return nil }

func (in dnsAddIn) dns() DNSAddIn {
	if in.DNS == nil {
		return DNSAddIn{}
	}
	return *in.DNS
}

// removeDNSIn is the DNS part of domains.remove.
type removeDNSIn struct {
	KeepDNS bool `json:"keep_dns,omitempty" doc:"keep ServerDock's DNS records at Cloudflare; they stop being ServerDock's (default false: they are deleted)"`
}

// DomainRemoveIn is the input of domains.remove.
type DomainRemoveIn struct {
	DomainRefIn
	removeDNSIn
}

// dnsDomainOut is the DNS part of one domain's output, and dnsChangeOut of a change's.
type (
	dnsDomainOut struct {
		Proxied bool              `json:"proxied,omitempty" doc:"marked as behind Cloudflare's proxy"`
		Zone    string            `json:"zone,omitempty" doc:"the stored Cloudflare zone this name is in"`
		Via     string            `json:"via,omitempty" doc:"tunnel: through the server's Cloudflare tunnel; moving: served both ways while it moves; absent: directly"`
		ViaTo   string            `json:"via_to,omitempty" doc:"where a moving name is going: tunnel or direct"`
		Records []DomainRecordOut `json:"records,omitempty" doc:"ServerDock's DNS records of this name, as last seen"`
	}
	dnsChangeOut struct {
		RecordResult *DNSResultOut `json:"record_result,omitempty" doc:"what happened to the DNS records"`
	}
)

// ---- ownership ---------------------------------------------------------------------------

// tagged reports whether this install's tag starts a record's comment.
func (s *DNS) tagged(rec cloudflare.Record) bool {
	return strings.HasPrefix(rec.Comment, s.OwnerTag()+" ")
}

// sameContent compares two values of one record type: addresses as addresses, TXT as text.
func sameContent(typ, a, b string) bool {
	switch typ {
	case "A", "AAAA":
		x, errX := netip.ParseAddr(a)
		y, errY := netip.ParseAddr(b)
		return errX == nil && errY == nil && x == y
	case "CNAME":
		return strings.EqualFold(strings.TrimSuffix(a, "."), strings.TrimSuffix(b, "."))
	case "TXT":
		return cloudflare.UnquoteTXT(a) == cloudflare.UnquoteTXT(b)
	}
	return a == b
}

// holds reports whether stored, the content of a row, names actual. A row whose last change
// Cloudflare did not confirm names two addresses, the one before and the one asked for, so the
// record is known as ServerDock's with either.
func holds(typ, stored, actual string) bool {
	if typ == "TXT" {
		return sameContent(typ, stored, actual)
	}
	return slices.ContainsFunc(strings.Fields(stored), func(c string) bool { return sameContent(typ, c, actual) })
}

// shown is the content of a row as it is said to people: the last one Cloudflare confirmed.
func shown(typ, stored string) string {
	if typ != "TXT" {
		stored, _, _ = strings.Cut(stored, " ")
	}
	return stored
}

// answers reports whether rec, Cloudflare's answer to a write, is what was asked for. An
// answer that is not is never stored or shown.
func (s *DNS) answers(rec cloudflare.Record, spec cloudflare.RecordSpec) bool {
	return s.matches(rec, spec.Type, spec.Name, spec.Content) && rec.Proxied == spec.Proxied
}

// matches reports whether rec is a record of this install with that type, name and content.
func (s *DNS) matches(rec cloudflare.Record, typ, name, content string) bool {
	return s.tagged(rec) && rec.Type == typ && rec.Name == name && holds(typ, content, rec.Content)
}

// owns reports whether rec is the record of row, as ServerDock wrote it.
func (s *DNS) owns(rec cloudflare.Record, row domainstore.DNSRecord) bool {
	return row.CFID != "" && rec.ID == row.CFID && s.matches(rec, row.Type, row.Name, row.Content)
}

// changedOutside is the detail of a record ServerDock leaves alone.
const changedOutside = "Somebody changed this record in Cloudflare, so ServerDock leaves it alone"

func (s *DNS) zoneByID(ctx context.Context, id int64) (domainstore.Zone, error) {
	zs, err := domainstore.Zones(ctx, s.DB.R, `id = ?`, id)
	if err != nil {
		return domainstore.Zone{}, err
	}
	if len(zs) == 0 {
		return domainstore.Zone{}, actions.NotFound("the zone of this record is not stored any more")
	}
	return zs[0], nil
}

func (s *DNS) save(ctx context.Context, r *domainstore.DNSRecord) error {
	ctx = context.WithoutCancel(ctx) // what Cloudflare did is written down whoever gave up
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error { return domainstore.SaveDNSRecordTx(ctx, tx, r, s.now()) })
}

func (s *DNS) forget(ctx context.Context, id int64) error {
	ctx = context.WithoutCancel(ctx)
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error { return domainstore.DeleteDNSRecordTx(ctx, tx, id) })
}

// readRecord reads a row's record by id and writes down what was found: ok, missing or
// changed_outside. rec is set only when the record is ServerDock's as written.
func (s *DNS) readRecord(ctx context.Context, c *cloudflare.Client, z domainstore.Zone, row *domainstore.DNSRecord) (rec *cloudflare.Record, err error) {
	got, err := c.Record(ctx, z.CFZoneID, row.CFID)
	switch {
	case errors.Is(err, cloudflare.ErrNotFound):
		row.State, row.Detail = domainstore.RecordMissing, "The record is gone from Cloudflare"
	case err != nil:
		return nil, err // the client's own error: callers word it
	case s.owns(got, *row):
		row.State, row.Detail, row.Content, row.Proxied = domainstore.RecordOK, "", got.Content, got.Proxied
		rec = &got
	default:
		row.State, row.Detail = domainstore.RecordChangedOutside, changedOutside
	}
	return rec, s.save(ctx, row)
}

// update changes the record of row, which was just read and found to be ServerDock's. Both the
// old and the new address are written down before the call, so neither a lost answer nor a crash
// leaves a record that ServerDock no longer knows. After an answer that says nothing, the record
// is read again by its id.
func (s *DNS) update(ctx context.Context, c *cloudflare.Client, z domainstore.Zone, row *domainstore.DNSRecord, content string, proxied bool) error {
	spec := cloudflare.RecordSpec{Type: row.Type, Name: row.Name, Content: content, Proxied: proxied, Comment: s.RecordComment()}
	old := *row
	if !sameContent(row.Type, row.Content, content) {
		row.Content += " " + content
	}
	row.State, row.Detail = domainstore.RecordCreating, "Cloudflare did not confirm the last change"
	if err := s.save(ctx, row); err != nil {
		return err
	}
	got, err := c.UpdateRecord(ctx, z.CFZoneID, row.CFID, spec)
	if err != nil && noRecordMade(err) { // refused: nothing changed
		old.Updated = row.Updated
		*row = old
		if serr := s.save(ctx, row); serr != nil {
			return serr
		}
		return err
	}
	if err != nil || got.ID != row.CFID || !s.answers(got, spec) {
		if err == nil {
			err = cloudflare.ErrBadAnswer
		}
		again, rerr := c.Record(ctx, z.CFZoneID, row.CFID)
		switch {
		case rerr != nil:
			return err // both addresses stay in the row
		case again.ID == row.CFID && s.answers(again, spec):
			got = again
		default:
			if s.owns(again, *row) {
				row.Content, row.Proxied, row.State, row.Detail = again.Content, again.Proxied, domainstore.RecordOK, ""
			} else {
				row.State, row.Detail = domainstore.RecordChangedOutside, changedOutside
			}
			if serr := s.save(ctx, row); serr != nil {
				return serr
			}
			return err
		}
	}
	row.Content, row.Proxied, row.State, row.Detail = got.Content, got.Proxied, domainstore.RecordOK, ""
	return s.save(ctx, row)
}

// refreshName reads every record of a name that ServerDock has an id for.
func (s *DNS) refreshName(ctx context.Context, name string) ([]domainstore.DNSRecord, error) {
	unlock, err := lockRecords(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	rows, err := domainstore.DNSRecords(ctx, s.DB.R, `name = ?`, name)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if rows[i].CFID == "" || rows[i].State == domainstore.RecordDeletePending {
			continue
		}
		z, err := s.zoneByID(ctx, rows[i].ZoneID)
		if err != nil {
			return rows, err
		}
		c, err := s.Client(z)
		if err != nil {
			return rows, err
		}
		if _, err := s.readRecord(ctx, c, z, &rows[i]); err != nil {
			return rows, callError(err)
		}
	}
	return rows, nil
}

// ---- create and correct ------------------------------------------------------------------

// wantRecord is a record a name should have.
type wantRecord struct{ Type, Content string }

// addressRecords are the records of a server's address.
func addressRecords(v4, v6 string) []wantRecord {
	var out []wantRecord
	if v4 != "" {
		out = append(out, wantRecord{"A", v4})
	}
	if v6 != "" {
		out = append(out, wantRecord{"AAAA", v6})
	}
	return out
}

// ensureReq says which records a name should have. Proxied is for all of them.
type ensureReq struct {
	Zone     domainstore.Zone
	Name     string
	DomainID int64
	Server   string
	Want     []wantRecord
	Proxied  bool
}

// foreignError is a record of somebody else in the way.
type foreignError struct{ name, content string }

func (e foreignError) Error() string {
	return fmt.Sprintf("%s already points to %s. ServerDock did not make that record and won't change it. Delete it in Cloudflare, then press Create record.", e.name, agent.CleanText(e.content, 80))
}

func isAddressType(t string) bool { return t == "A" || t == "AAAA" || t == "CNAME" }

// callError words a failed Cloudflare call for the caller; any other error stays as it is.
func callError(err error) error {
	var ce *cloudflare.Error
	if errors.As(err, &ce) || errors.Is(err, cloudflare.ErrBadAnswer) {
		return cfError(err)
	}
	return err
}

// noRecordMade reports whether a failed call certainly made no record. After no answer, or one
// that cannot be read, it may have.
func noRecordMade(err error) bool {
	return !errors.Is(err, cloudflare.ErrUnreachable) && !errors.Is(err, cloudflare.ErrBadAnswer)
}

// revoked reports whether server is an enrolled server that was revoked.
func (s *DNS) revoked(ctx context.Context, server string) (bool, error) {
	if server == "" {
		return false, nil
	}
	var n int
	err := s.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM servers WHERE name = ? COLLATE NOCASE AND state = 'revoked'`, server).Scan(&n)
	return n > 0, err
}

// ensureLocked creates the records a name is missing and corrects ServerDock's own ones. A
// foreign address record stops every creation; it is returned as a foreignError after the own
// records were corrected. The caller holds the record slot.
func (s *DNS) ensureLocked(ctx context.Context, q ensureReq) error {
	if err := s.RefuseUnderHold(ctx); err != nil {
		return err
	}
	// A revoked server's address can go to a stranger: nothing is made or moved for it.
	if gone, err := s.revoked(ctx, q.Server); err != nil {
		return err
	} else if gone {
		return actions.Conflict("%s was revoked: ServerDock makes no DNS record for it", agent.CleanText(q.Server, 64))
	}
	c, err := s.Client(q.Zone)
	if err != nil {
		return err
	}
	// What another server left at the name is deleted first, never taken over: its row stays that
	// server's, and so does the alert, for as long as the record may name its address.
	others, err := domainstore.DNSRecords(ctx, s.DB.R, `zone_id = ? AND `+otherServers, q.Zone.ID, q.Name, q.Server)
	if err != nil {
		return err
	}
	for _, r := range others {
		if _, _, err := s.deleteLocked(ctx, c, q.Zone, r, false); err != nil {
			// The record is still there: that is what to say.
			if left := s.refuseOthers(ctx, q.Name, q.Server); left != nil {
				return left
			}
			return callError(err)
		}
	}
	if err := s.refuseOthers(ctx, q.Name, q.Server); err != nil {
		return err
	}
	// All of it or an error: what is not in this list is not at this name.
	list, err := c.Records(ctx, q.Zone.CFZoneID, cloudflare.RecordFilter{Name: q.Name})
	if err != nil {
		return cfError(err)
	}
	rows, err := domainstore.DNSRecords(ctx, s.DB.R, `zone_id = ? AND name = ?`, q.Zone.ID, q.Name)
	if err != nil {
		return err
	}
	ours := func(rec cloudflare.Record) bool {
		for _, w := range q.Want {
			if s.matches(rec, w.Type, q.Name, w.Content) {
				return true
			}
		}
		for _, r := range rows {
			if s.owns(rec, r) || r.CFID == "" && s.matches(rec, r.Type, r.Name, r.Content) {
				return true
			}
		}
		return false
	}
	// foreign is somebody else's record at the name; changed is one of ServerDock's that
	// somebody changed, which its row says. Either stops every creation.
	var foreign error
	changed := false
	for _, rec := range list {
		if rec.Name != q.Name || !isAddressType(rec.Type) || ours(rec) {
			continue
		}
		if slices.ContainsFunc(rows, func(r domainstore.DNSRecord) bool { return r.CFID == rec.ID }) {
			changed = true
		} else if foreign == nil {
			foreign = foreignError{q.Name, rec.Content}
		}
	}
	// A CNAME cannot stand beside address records: one batch replaces the one with the other, as
	// one transaction (plan 0041). Resolvers can still see it at different moments.
	alias := slices.ContainsFunc(q.Want, func(w wantRecord) bool { return w.Type == "CNAME" })
	var replaced []domainstore.DNSRecord
	for _, r := range rows {
		if (r.Type == "CNAME") != alias {
			replaced = append(replaced, r)
		}
	}
	if len(replaced) > 0 {
		if foreign != nil {
			return foreign
		}
		done, err := s.swapLocked(ctx, c, q, rows, replaced, list)
		if err != nil || done {
			return err
		}
		if rows, err = domainstore.DNSRecords(ctx, s.DB.R, `zone_id = ? AND name = ?`, q.Zone.ID, q.Name); err != nil {
			return err
		}
	}
	for _, w := range q.Want {
		row := domainstore.DNSRecord{ZoneID: q.Zone.ID, Kind: recordKind(w.Type), Type: w.Type, Name: q.Name, Content: w.Content}
		if i := slices.IndexFunc(rows, func(r domainstore.DNSRecord) bool { return r.Type == w.Type }); i >= 0 {
			row = rows[i]
		}
		row.DomainID, row.Server = q.DomainID, q.Server
		if err := s.ensureOne(ctx, c, q, w, row, list, foreign != nil || changed); err != nil {
			return err
		}
	}
	// An own address record of a type the server no longer has would send visitors astray.
	for _, r := range rows {
		if r.Kind != domainstore.RecordAddress || slices.ContainsFunc(q.Want, func(w wantRecord) bool { return w.Type == r.Type }) {
			continue
		}
		if _, _, err := s.deleteLocked(ctx, c, q.Zone, r, false); err != nil {
			return callError(err)
		}
	}
	return foreign
}

func recordKind(typ string) string {
	if typ == "CNAME" {
		return domainstore.RecordTunnel
	}
	return domainstore.RecordAddress
}

// swapLocked replaces ServerDock's own records of the other kind (replaced) by what is wanted,
// in one batch call, which Cloudflare runs as one transaction. The new rows are written before
// the call. done is false when none of the old records is there any more: their rows are gone
// then, and the caller creates or finds the wanted ones as usual (a crash after the call).
func (s *DNS) swapLocked(ctx context.Context, c *cloudflare.Client, q ensureReq, rows, replaced []domainstore.DNSRecord, list []cloudflare.Record) (done bool, err error) {
	var ids []string
	for _, row := range replaced {
		i := slices.IndexFunc(list, func(rec cloudflare.Record) bool {
			return row.CFID != "" && rec.ID == row.CFID || row.CFID == "" && s.matches(rec, row.Type, row.Name, row.Content)
		})
		if i < 0 {
			continue
		}
		if !s.matches(list[i], row.Type, row.Name, row.Content) {
			row.State, row.Detail = domainstore.RecordChangedOutside, changedOutside
			if err := s.save(ctx, &row); err != nil {
				return false, err
			}
			return false, actions.Conflict("somebody changed the %s record of %s in Cloudflare, so ServerDock leaves it alone: change or delete it there by hand", row.Type, row.Name)
		}
		ids = append(ids, list[i].ID)
	}
	if len(ids) == 0 {
		for _, row := range replaced {
			if err := s.forget(ctx, row.ID); err != nil {
				return false, err
			}
		}
		return false, nil
	}
	var made []domainstore.DNSRecord
	var specs []cloudflare.RecordSpec
	for _, w := range q.Want {
		// A swapped record has a new row: when it was made is when the record changed.
		if i := slices.IndexFunc(rows, func(r domainstore.DNSRecord) bool { return r.Type == w.Type }); i >= 0 {
			if err := s.forget(ctx, rows[i].ID); err != nil {
				return false, err
			}
		}
		row := domainstore.DNSRecord{ZoneID: q.Zone.ID, Kind: recordKind(w.Type), Type: w.Type, Name: q.Name}
		row.DomainID, row.Server, row.CFID, row.Content, row.Proxied, row.State, row.Detail = q.DomainID, q.Server, "", w.Content, q.Proxied, domainstore.RecordCreating, ""
		if err := s.save(ctx, &row); err != nil {
			return false, err
		}
		made = append(made, row)
		specs = append(specs, cloudflare.RecordSpec{Type: w.Type, Name: q.Name, Content: w.Content, Proxied: q.Proxied, Comment: s.RecordComment()})
	}
	recs, err := c.Batch(ctx, q.Zone.CFZoneID, ids, specs)
	if err == nil {
		for i := range recs {
			if !s.answers(recs[i], specs[i]) {
				err = cloudflare.ErrBadAnswer
			}
		}
	}
	if err != nil {
		if noRecordMade(err) { // nothing changed: the old records and their rows stay
			for _, row := range made {
				if ferr := s.forget(ctx, row.ID); ferr != nil {
					return false, ferr
				}
			}
		}
		return false, cfError(err)
	}
	for _, row := range replaced {
		if err := s.forget(ctx, row.ID); err != nil {
			return false, err
		}
	}
	for i := range made {
		made[i].CFID, made[i].Content, made[i].Proxied, made[i].State = recs[i].ID, recs[i].Content, recs[i].Proxied, domainstore.RecordOK
		if err := s.save(ctx, &made[i]); err != nil {
			return false, err
		}
	}
	return true, nil
}

// wantFor is what the records of a stored name of an app on server should be: the CNAME of the
// server's tunnel for a name that goes, or is moving, through it, else the server's address.
func (s *DNS) wantFor(ctx context.Context, name, server string) (want []wantRecord, proxied bool, err error) {
	way, _, err := domainstore.Way(ctx, s.DB.R, name)
	if err != nil {
		return nil, false, err
	}
	if way.Via == "tunnel" || way.ViaTo == "tunnel" {
		t, ok, err := s.tunnelOn(ctx, server)
		if err != nil {
			return nil, false, err
		}
		if !ok {
			return nil, false, actions.Conflict("the tunnel of this name's server is gone: create it first, or move the name to direct")
		}
		return []wantRecord{{Type: "CNAME", Content: tunnelTarget(t)}}, true, nil
	}
	want, err = serverAddressFor(ctx, s.DB.R, server)
	return want, way.Proxied, err
}

// ensureOne brings one record of a name to what is wanted.
func (s *DNS) ensureOne(ctx context.Context, c *cloudflare.Client, q ensureReq, w wantRecord, row domainstore.DNSRecord, list []cloudflare.Record, blocked bool) error {
	spec := cloudflare.RecordSpec{Type: w.Type, Name: q.Name, Content: w.Content, Proxied: q.Proxied, Comment: s.RecordComment()}
	// mine is the record that is ServerDock's: the row's own, or one with our tag that holds
	// what is wanted or was being written (a crash after the call, or an older database).
	var mine *cloudflare.Record
	for i := range list {
		rec := &list[i]
		if rec.ID == row.CFID && (s.owns(*rec, row) || s.matches(*rec, w.Type, q.Name, w.Content)) {
			mine = rec
			break
		}
		if row.CFID == "" && (s.matches(*rec, w.Type, q.Name, w.Content) || row.ID != 0 && s.matches(*rec, w.Type, q.Name, row.Content)) {
			mine = rec
			break
		}
	}
	if mine == nil && row.CFID != "" {
		got, err := c.Record(ctx, q.Zone.CFZoneID, row.CFID)
		switch {
		case errors.Is(err, cloudflare.ErrNotFound):
			row.CFID = "" // gone: made again below
		case err != nil:
			return cfError(err)
		case s.owns(got, row) || s.matches(got, w.Type, q.Name, w.Content):
			mine = &got
		default:
			row.State, row.Detail = domainstore.RecordChangedOutside, changedOutside
			return s.save(ctx, &row)
		}
	}
	if mine != nil {
		row.CFID, row.Content, row.Proxied, row.State, row.Detail = mine.ID, mine.Content, mine.Proxied, domainstore.RecordOK, ""
		if sameContent(w.Type, mine.Content, w.Content) && mine.Proxied == q.Proxied {
			return s.save(ctx, &row)
		}
		// Read again by id right before the change.
		if err := s.save(ctx, &row); err != nil {
			return err
		}
		fresh, err := s.readRecord(ctx, c, q.Zone, &row)
		if err != nil || fresh == nil {
			return callError(err)
		}
		return callError(s.update(ctx, c, q.Zone, &row, w.Content, q.Proxied))
	}
	if blocked {
		if row.ID == 0 {
			return nil
		}
		row.State, row.Detail = domainstore.RecordMissing, "A record that ServerDock did not make is at this name"
		return s.save(ctx, &row)
	}
	return s.createLocked(ctx, c, q.Zone, row, spec)
}

// createLocked writes the row and then makes the record.
func (s *DNS) createLocked(ctx context.Context, c *cloudflare.Client, z domainstore.Zone, row domainstore.DNSRecord, spec cloudflare.RecordSpec) error {
	row.CFID, row.Content, row.Proxied, row.State, row.Detail = "", spec.Content, spec.Proxied, domainstore.RecordCreating, ""
	if err := s.save(ctx, &row); err != nil {
		return err
	}
	rec, err := c.CreateRecord(ctx, z.CFZoneID, spec)
	if err == nil && !s.answers(rec, spec) {
		err = cloudflare.ErrBadAnswer
	}
	if err != nil {
		// "An identical record already exists" (81058) may well be ServerDock's: the row stays,
		// and the next look at the name finds it.
		var ce *cloudflare.Error
		if noRecordMade(err) && !(errors.As(err, &ce) && ce.Code == 81058) {
			if ferr := s.forget(ctx, row.ID); ferr != nil {
				return ferr
			}
		} else {
			row.Detail = "Cloudflare did not confirm that the record was made"
			if serr := s.save(ctx, &row); serr != nil {
				return serr
			}
		}
		return cfError(err)
	}
	row.CFID, row.Content, row.Proxied, row.State = rec.ID, rec.Content, rec.Proxied, domainstore.RecordOK
	return s.save(ctx, &row)
}

func (s *DNS) ensure(ctx context.Context, q ensureReq) error {
	unlock, err := lockRecords(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	return s.ensureLocked(ctx, q)
}

// setProxied switches the proxy of ServerDock's own records of a name, each read by id right
// before. It changes nothing else.
func (s *DNS) setProxied(ctx context.Context, z domainstore.Zone, name string, on bool) error {
	unlock, err := lockRecords(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if err := s.RefuseUnderHold(ctx); err != nil {
		return err
	}
	if z, err = s.zoneByID(ctx, z.ID); err != nil {
		return err
	}
	c, err := s.Client(z)
	if err != nil {
		return err
	}
	rows, err := domainstore.DNSRecords(ctx, s.DB.R, `zone_id = ? AND name = ? AND cf_record_id IS NOT NULL AND state <> 'delete_pending'`, z.ID, name)
	if err != nil {
		return err
	}
	for _, row := range rows {
		rec, err := s.readRecord(ctx, c, z, &row)
		if err != nil {
			return callError(err)
		}
		if rec == nil || rec.Proxied == on {
			continue
		}
		if err := s.update(ctx, c, z, &row, rec.Content, on); err != nil {
			return callError(err)
		}
	}
	return nil
}

// ---- delete ------------------------------------------------------------------------------

// deleteLocked deletes a row's record if it is still ServerDock's, and forgets the row. A
// record that somebody changed is returned in left and stays. With sweep, a name that a domain
// uses again keeps its record, returned in kept, asked in one transaction right before the delete. An error
// keeps the row. The caller holds the record slot and has refused the hold.
func (s *DNS) deleteLocked(ctx context.Context, c *cloudflare.Client, z domainstore.Zone, row domainstore.DNSRecord, sweep bool) (left, kept *RecordOut, err error) {
	used := func() *RecordOut {
		return &RecordOut{Zone: z.Name, Name: row.Name, Type: row.Type, Content: shown(row.Type, row.Content), Server: row.Server}
	}
	var stays func() (*RecordOut, error)
	// A changed record of a revoked server that still names its address keeps its row, and so
	// the alert.
	keeps := func(rec cloudflare.Record) (*RecordOut, error) {
		gone, err := s.revoked(ctx, row.Server)
		if err != nil {
			return nil, err
		}
		if !gone || rec.Type != row.Type || !holds(row.Type, row.Content, rec.Content) {
			return stays()
		}
		row.State, row.Detail = domainstore.RecordChangedOutside, changedOutside
		return &RecordOut{Zone: z.Name, Name: row.Name, Type: row.Type, Content: rec.Content, Server: row.Server}, s.save(ctx, &row)
	}
	stays = func() (*RecordOut, error) {
		return &RecordOut{Zone: z.Name, Name: row.Name, Type: row.Type, Content: shown(row.Type, row.Content), Server: row.Server}, s.forget(ctx, row.ID)
	}
	if row.CFID == "" {
		// A crash after the call: look for it. A list that failed or is partial keeps the row.
		list, err := c.Records(ctx, z.CFZoneID, cloudflare.RecordFilter{Name: row.Name, Type: row.Type})
		if err != nil {
			return nil, nil, err
		}
		held, err := domainstore.DNSRecords(ctx, s.DB.R, `cf_record_id IS NOT NULL AND zone_id = ?`, z.ID)
		if err != nil {
			return nil, nil, err
		}
		i := slices.IndexFunc(list, func(rec cloudflare.Record) bool {
			return s.matches(rec, row.Type, row.Name, row.Content) && !slices.ContainsFunc(held, func(h domainstore.DNSRecord) bool { return h.CFID == rec.ID })
		})
		if i < 0 {
			return nil, nil, s.forget(ctx, row.ID)
		}
		row.CFID = list[i].ID
		if err := s.save(ctx, &row); err != nil {
			return nil, nil, err
		}
	}
	rec, err := c.Record(ctx, z.CFZoneID, row.CFID)
	switch {
	case errors.Is(err, cloudflare.ErrNotFound):
		return nil, nil, s.forget(ctx, row.ID)
	case err != nil:
		return nil, nil, err
	case !s.owns(rec, row):
		left, err = keeps(rec)
		return left, nil, err
	}
	if sweep {
		taken := false
		if err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			id, server, live, err := domainstore.LiveDomain(ctx, tx, row.Name)
			if err != nil || !live || !strings.EqualFold(server, row.Server) {
				return err
			}
			taken = true
			return domainstore.RetakeDNSRecordsTx(ctx, tx, row.Name, id, server, s.now())
		}); err != nil {
			return nil, nil, err
		}
		if taken {
			return nil, used(), nil
		}
	}
	if err := c.DeleteRecord(ctx, z.CFZoneID, row.CFID); err != nil && !errors.Is(err, cloudflare.ErrNotFound) {
		row.Detail = "Still in Cloudflare; ServerDock tries again once a day"
		if serr := s.save(ctx, &row); serr != nil {
			return nil, nil, serr
		}
		return nil, nil, err
	}
	now, err := domainstore.DNSRecords(ctx, s.DB.R, `id = ?`, row.ID)
	if err != nil {
		return nil, nil, err
	}
	if sweep && len(now) == 1 && now[0].State != domainstore.RecordDeletePending {
		// The name was added again between the question and the delete: make it again.
		return nil, used(), s.createLocked(ctx, c, z, now[0], cloudflare.RecordSpec{Type: row.Type, Name: row.Name, Content: row.Content, Proxied: row.Proxied, Comment: s.RecordComment()})
	}
	return nil, nil, s.forget(ctx, row.ID)
}

// sweepResult is what one pass over the pending deletions did.
type sweepResult struct {
	Deleted, Pending int
	Left, Kept       []RecordOut // changed by somebody; in use again
	Held             bool
	Err              error // the first thing that stopped a deletion
}

// summary says what one pass did, counting what was deleted and naming what stays.
func (r sweepResult) summary() string {
	if r.Pending == 0 && len(r.Left) == 0 && len(r.Kept) == 0 {
		return "The records were deleted."
	}
	named := func(rs []RecordOut) string {
		var out []string
		for _, x := range rs {
			out = append(out, x.Type+" "+x.Name)
		}
		return strings.Join(out, ", ")
	}
	parts := []string{fmt.Sprintf("Records deleted: %d.", r.Deleted)}
	if r.Pending > 0 {
		parts = append(parts, fmt.Sprintf("%d of the records are still in Cloudflare; ServerDock tries again once a day.", r.Pending))
	}
	if len(r.Kept) > 0 {
		parts = append(parts, fmt.Sprintf("Kept because a domain uses the name: %d (%s).", len(r.Kept), named(r.Kept)))
	}
	if len(r.Left) > 0 {
		parts = append(parts, fmt.Sprintf("Somebody changed these in Cloudflare, so they stay: %d (%s). Delete them by hand.", len(r.Left), named(r.Left)))
	}
	return strings.Join(parts, " ")
}

// One pass stops after sweepMax records or sweepBudget, so that it neither holds the record
// slot for long nor uses up the calls the certificate checks share. Tests shorten the budget.
const sweepMax = 50

var sweepBudget = recordBudget

// sweep deletes the records that wait for it; where narrows them ("" all).
func (s *DNS) sweep(ctx context.Context, where string, args ...any) (res sweepResult, err error) {
	cond := `state = 'delete_pending'`
	if where != "" {
		cond += " AND (" + where + ")"
	}
	unlock, err := lockRecords(ctx)
	if err != nil {
		return res, err
	}
	defer unlock()
	// A domain that went with its service leaves no reason of a move behind.
	if err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error { return forgetMoveProblems(ctx, tx) }); err != nil {
		return res, err
	}
	rows, err := domainstore.DNSRecords(ctx, s.DB.R, cond, args...)
	if err != nil || len(rows) == 0 {
		return res, err
	}
	if res.Held, err = s.Held(ctx); err != nil || res.Held {
		res.Pending = len(rows)
		return res, err
	}
	// The longest untried first: a record that was refused goes to the end.
	slices.SortStableFunc(rows, func(a, b domainstore.DNSRecord) int { return strings.Compare(a.Updated, b.Updated) })
	if len(rows) > sweepMax {
		res.Pending, rows = len(rows)-sweepMax, rows[:sweepMax]
	}
	ctx, cancel := context.WithTimeout(ctx, sweepBudget)
	defer cancel()
	failed := map[int64]bool{} // one failure is enough for a zone
	stop := false              // Cloudflare is away or says to wait
	for _, row := range rows {
		if stop || failed[row.ZoneID] || ctx.Err() != nil {
			res.Pending++
			continue
		}
		z, err := s.zoneByID(ctx, row.ZoneID)
		if err == nil {
			var c *cloudflare.Client
			if c, err = s.Client(z); err == nil {
				var left, kept *RecordOut
				if left, kept, err = s.deleteLocked(ctx, c, z, row, true); err == nil {
					switch {
					case left != nil:
						res.Left = append(res.Left, *left)
					case kept != nil:
						res.Kept = append(res.Kept, *kept)
					default:
						res.Deleted++
					}
					continue
				}
			}
		}
		if errors.Is(err, cloudflare.ErrRejected) {
			// About this record alone: the others go on.
			row.Detail = "Cloudflare refused to delete it; ServerDock tries again once a day"
			if serr := s.save(ctx, &row); serr != nil {
				return res, serr
			}
		} else {
			failed[row.ZoneID] = true
			stop = errors.Is(err, cloudflare.ErrRateLimited) || errors.Is(err, cloudflare.ErrUnreachable)
		}
		res.Pending++
		if res.Err == nil {
			res.Err = callError(err)
		}
	}
	return res, nil
}

// ---- revoked servers ---------------------------------------------------------------------

// revokedRecordsKey is the standing alert of a revoked server whose records are still there.
func revokedRecordsKey(server string) string { return alerts.KindDNSRevokedServer + ":" + server }

// syncRevokedAlerts raises the alert of each revoked server that still has records, and ends
// the others.
func (s *DNS) syncRevokedAlerts(ctx context.Context) error {
	rows, err := s.DB.R.QueryContext(ctx, `SELECT v.name, v.state = 'revoked' AND count(r.id) > 0 FROM servers v
		LEFT JOIN dns_records r ON r.server_name = v.name COLLATE NOCASE AND r.kind <> 'challenge' GROUP BY v.name`)
	if err != nil {
		return err
	}
	defer rows.Close()
	standing := map[string]bool{}
	for rows.Next() {
		var name string
		var on bool
		if err := rows.Scan(&name, &on); err != nil {
			return err
		}
		standing[name] = on
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for name, on := range standing {
		if !on {
			s.resolve(revokedRecordsKey(name))
			continue
		}
		s.notice(alerts.Alert{Key: revokedRecordsKey(name), Kind: alerts.KindDNSRevokedServer,
			Title:  "DNS records still point to the revoked server " + name,
			Detail: "The address of a cancelled server can go to a stranger, who could then get a valid certificate for these names. Use \"Delete its DNS records\" on the server's page, or remove the domains."})
	}
	return nil
}

// RevokedRecords is the DNS part of servers.revoke: the records that point at the server, and
// with del their deletion. The server must be revoked already.
func (s *DNS) RevokedRecords(ctx context.Context, server string, del bool) (records []string, notice string, err error) {
	if s == nil || s.DB == nil {
		return nil, "", nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordBudget)
	defer cancel()
	rows, err := domainstore.DNSRecords(ctx, s.DB.R, `server_name = ? COLLATE NOCASE`, server)
	if err != nil {
		return nil, "", err
	}
	for _, r := range rows {
		records = append(records, r.Type+" "+r.Name+" "+shown(r.Type, r.Content))
	}
	if len(rows) == 0 {
		return nil, "", s.syncRevokedAlerts(ctx)
	}
	held, err := s.Held(ctx)
	if err != nil {
		return records, "", err
	}
	switch {
	case !del:
		notice = "These DNS records still point to the server."
	case held:
		notice = "No record was deleted. " + HoldMessage
	default:
		if err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE dns_records SET state = 'delete_pending', updated_at = ? WHERE server_name = ? COLLATE NOCASE AND kind <> 'challenge'`,
				s.now().UTC().Format(time.RFC3339), server)
			return err
		}); err != nil {
			return records, "", err
		}
		res, err := s.sweep(ctx, `server_name = ? COLLATE NOCASE`, server)
		if err != nil {
			return records, "", err
		}
		notice = res.summary()
	}
	return records, notice, s.syncRevokedAlerts(ctx)
}

// ---- domains.add and domains.remove ------------------------------------------------------

// serverAddressFor is a server's entered address, refused when there is none.
func serverAddressFor(ctx context.Context, db *sql.DB, server string) ([]wantRecord, error) {
	v4, v6, err := domainstore.ServerAddress(ctx, db, server)
	if err != nil {
		return nil, err
	}
	if v4 == "" && v6 == "" {
		where := "this server"
		if server != "" {
			where = agent.CleanText(server, 64)
		}
		return nil, actions.Conflict("enter the public address of %s in Settings > DNS first", where)
	}
	return addressRecords(v4, v6), nil
}

// AddedTx queues the record work of a new domain in the transaction that inserts it: the
// rows that wait to be deleted are taken back, the mark is set and the records to make are
// written down in state creating.
func (s *DNS) AddedTx(ctx context.Context, tx *sql.Tx, row domainstore.Domain, in DomainAddIn) error {
	if s == nil || s.DB == nil {
		return nil
	}
	server := domainServerOf(ctx)
	if err := domainstore.RetakeDNSRecordsTx(ctx, tx, row.Name, row.ID, server, s.now()); err != nil {
		return err
	}
	if in.Via == "tunnel" {
		return s.addedViaTunnelTx(ctx, tx, row, server)
	}
	ask := in.dns()
	if !ask.Create && !ask.Proxied {
		return nil
	}
	zone, ok, err := domainstore.ZoneHolding(ctx, tx, row.Name)
	if err != nil {
		return err
	}
	if ask.Proxied {
		if _, err := tx.ExecContext(ctx, `UPDATE domains SET proxied = 1 WHERE id = ?`, row.ID); err != nil {
			return err
		}
		if ok && server == "" && row.CertSource == domainstore.SourceACME {
			if _, err := tx.ExecContext(ctx, `UPDATE domains SET challenge = 'dns', zone_id = ? WHERE id = ?`, zone.ID, row.ID); err != nil {
				return err
			}
		}
	}
	if !ask.Create {
		return nil
	}
	if !ok {
		return actions.Conflict("no stored Cloudflare zone holds this name")
	}
	v4, v6, err := domainstore.ServerAddress(ctx, tx, server)
	if err != nil {
		return err
	}
	have, err := domainstore.DNSRecords(ctx, tx, `zone_id = ? AND name = ?`, zone.ID, row.Name)
	if err != nil {
		return err
	}
	for _, w := range addressRecords(v4, v6) {
		r := domainstore.DNSRecord{ZoneID: zone.ID, Kind: domainstore.RecordAddress, Type: w.Type, Name: row.Name, Content: w.Content}
		if i := slices.IndexFunc(have, func(x domainstore.DNSRecord) bool { return x.Type == w.Type }); i >= 0 {
			r = have[i] // its content stays what was last written
			// A row of this server was taken back above: any other pending or changed one is
			// another server's.
			if r.State == domainstore.RecordDeletePending || r.State == domainstore.RecordChangedOutside && !strings.EqualFold(r.Server, server) {
				return actions.Conflict("the record of %s still points to another server's address: delete it in Cloudflare first, then try again", row.Name)
			}
		}
		r.DomainID, r.Server, r.State, r.Proxied, r.Detail = row.ID, server, domainstore.RecordCreating, ask.Proxied, ""
		if err := domainstore.SaveDNSRecordTx(ctx, tx, &r, s.now()); err != nil {
			return err
		}
	}
	return nil
}

// AfterAdd does that work once the change is applied, and says what happened in out. The
// domain stays whatever Cloudflare does.
func (s *DNS) AfterAdd(ctx context.Context, name string, out *DomainChangeOut) {
	if s == nil || s.DB == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordBudget)
	defer cancel()
	// A record taken back with an old address waits for Fix it: an add changes only what it asks.
	rows, err := domainstore.DNSRecords(ctx, s.DB.R, `name = ? AND state = 'creating' AND detail <> ?`, name, domainstore.StaleDetail)
	if err != nil || len(rows) == 0 {
		return
	}
	res := &DNSResultOut{}
	out.RecordResult = res
	way, _, err := domainstore.Way(ctx, s.DB.R, name)
	switch {
	case err != nil:
		res.Message = "The record was not created."
	case (way.Proxied || way.Via != "direct") && !out.Applied:
		// A proxied record before the proxy knows the mark would have it judge Cloudflare's
		// addresses as visitors.
		res.Message = "The record was not created, because the proxy does not have the domain yet. Once it has, press Fix it."
	default:
		proxied := way.Proxied || way.Via == "tunnel"
		if err := s.createFor(ctx, rows[0]); err != nil {
			res.Message = recordFailure(err)
		} else if res.Done = s.confirmed(ctx, name, proxied); res.Done {
			res.Message = "The DNS record was created."
		} else {
			res.Message = "The record was not created: somebody changed a record of this name in Cloudflare, or it could not be confirmed."
		}
	}
	if now, err := domainstore.DNSRecords(ctx, s.DB.R, `name = ?`, name); err == nil {
		res.Records = domainRecordOuts(now)
	}
}

// confirmed reports whether every record of name that is not waiting to be deleted is one
// Cloudflare confirmed, with that proxy setting.
func (s *DNS) confirmed(ctx context.Context, name string, proxied bool) bool {
	rows, err := domainstore.DNSRecords(ctx, s.DB.R, `name = ? AND state <> 'delete_pending'`, name)
	return err == nil && len(rows) > 0 && !slices.ContainsFunc(rows, func(r domainstore.DNSRecord) bool {
		return r.State != domainstore.RecordOK || r.Proxied != proxied
	})
}

// createFor makes or corrects the records of the name of a queued row.
func (s *DNS) createFor(ctx context.Context, row domainstore.DNSRecord) error {
	z, err := s.zoneByID(ctx, row.ZoneID)
	if err != nil {
		return err
	}
	want, proxied, err := s.wantFor(ctx, row.Name, row.Server)
	if err != nil {
		return err
	}
	return s.ensure(ctx, ensureReq{Zone: z, Name: row.Name, DomainID: row.DomainID, Server: row.Server, Want: want, Proxied: proxied})
}

// recordFailure is what a person reads when a record was not made. The words are ServerDock's.
func recordFailure(err error) string {
	var f foreignError
	if errors.As(err, &f) {
		return f.Error()
	}
	msg := agent.CleanText(err.Error(), 300)
	return "The record was not created: " + msg + ". Try again with Fix it."
}

// BeforeRemoveTx forgets the records of a domain that is to be removed with its records kept.
// Without keep_dns the trigger on the delete queues them.
func (s *DNS) BeforeRemoveTx(ctx context.Context, tx *sql.Tx, in DomainRemoveIn) error {
	// Not recordName: a private name has no record and must still be removable.
	parsed, err := domains.ParseDomainName(in.Name)
	if err != nil {
		return actions.InvalidInput("the domain name isn't valid")
	}
	n := parsed.ASCII
	// Why a move of this name waited goes with the domain.
	if _, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, moveProblemKey+n); err != nil {
		return err
	}
	if !in.KeepDNS {
		return nil
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM dns_records WHERE kind <> 'challenge' AND domain_id = (SELECT id FROM domains WHERE name = ? AND kind = 'app')`, n)
	return err
}

// AfterRemove deletes them, and says what happened and what stays in out.
func (s *DNS) AfterRemove(ctx context.Context, in DomainRemoveIn, out *DomainChangeOut) {
	if s == nil || s.DB == nil {
		return
	}
	name, err := recordName(in.Name)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordBudget)
	defer cancel()
	if res := s.removedName(ctx, name); res != nil {
		out.RecordResult = res
	}
}

// removedName sweeps the records of a name that was removed and names the address records that
// stay at Cloudflare. nil: the name is in no stored zone and had no record.
func (s *DNS) removedName(ctx context.Context, name string) *DNSResultOut {
	zone, ok, err := s.ZoneFor(ctx, name)
	if err != nil {
		return nil
	}
	sw, err := s.sweep(ctx, `name = ?`, name)
	if err != nil {
		return &DNSResultOut{Message: "The records were not deleted yet; ServerDock tries again once a day."}
	}
	_ = s.syncRevokedAlerts(ctx)
	if !ok && sw.Deleted+sw.Pending+len(sw.Left) == 0 {
		return nil
	}
	res := &DNSResultOut{Done: sw.Pending == 0, Left: sw.Left, Kept: sw.Kept}
	switch {
	case sw.Held:
		res.Message = "The records are still in Cloudflare: " + HoldMessage
	case sw.Pending > 0:
		res.Message = "Some records are still in Cloudflare; ServerDock tries again once a day, or use Fix it on this name to delete them now."
	case sw.Deleted > 0:
		res.Message = "ServerDock's DNS records were deleted."
	}
	if len(sw.Kept) > 0 {
		res.Message += " Records that a domain uses again were kept."
	}
	rows, err := domainstore.DNSRecords(ctx, s.DB.R, `name = ?`, name)
	if err == nil {
		res.Records = domainRecordOuts(rows)
	}
	if !ok {
		return res
	}
	c, err := s.Client(zone)
	var list []cloudflare.Record
	if err == nil {
		list, err = c.Records(ctx, zone.CFZoneID, cloudflare.RecordFilter{Name: name})
	}
	if err != nil {
		res.Message += " Cloudflare could not be asked which other records name it."
		return res
	}
	for _, rec := range list {
		pending := slices.ContainsFunc(rows, func(r domainstore.DNSRecord) bool {
			return r.Type == rec.Type && holds(rec.Type, r.Content, rec.Content)
		})
		known := slices.ContainsFunc(res.Left, func(r RecordOut) bool { return r.Type == rec.Type && sameContent(rec.Type, r.Content, rec.Content) })
		if isAddressType(rec.Type) && !pending && !known {
			res.Left = append(res.Left, RecordOut{Zone: zone.Name, Name: name, Type: rec.Type, Content: agent.CleanText(rec.Content, 200)})
		}
	}
	if len(res.Left) > 0 {
		res.Message += " Records that stay at Cloudflare are listed: delete them by hand if they are not needed."
	}
	res.Message = strings.TrimSpace(res.Message)
	return res
}

// FillDomains adds the DNS part to domain outputs. It asks Cloudflare nothing.
func (s *DNS) FillDomains(ctx context.Context, outs []DomainOut) error {
	if s == nil || s.DB == nil || len(outs) == 0 {
		return nil
	}
	rows, err := domainstore.DNSRecords(ctx, s.DB.R, "")
	if err != nil {
		return err
	}
	zones, err := domainstore.Zones(ctx, s.DB.R, "")
	if err != nil {
		return err
	}
	proxied, err := domainstore.ProxiedNames(ctx, s.DB.R)
	if err != nil {
		return err
	}
	ways, err := domainstore.Ways(ctx, s.DB.R)
	if err != nil {
		return err
	}
	for i := range outs {
		outs[i].Via, outs[i].ViaTo = ways[outs[i].Name].Via, ways[outs[i].Name].ViaTo
		outs[i].Proxied = proxied[outs[i].Name]
		// The longest stored zone that holds the name.
		for _, z := range zones {
			if (outs[i].Name == z.Name || strings.HasSuffix(outs[i].Name, "."+z.Name)) && len(z.Name) > len(outs[i].Zone) {
				outs[i].Zone = z.Name
			}
		}
		for _, r := range rows {
			if r.Name == outs[i].Name {
				outs[i].Records = append(outs[i].Records, domainRecordOuts([]domainstore.DNSRecord{r})...)
			}
		}
	}
	return nil
}

// DNSRecordsTask is the daily retry of record deletions.
func (h *Housekeeping) DNSRecordsTask(ctx context.Context) (string, error) {
	s := h.DNS
	if s == nil || s.DB == nil {
		return "", housekeeping.ErrSkipped
	}
	var pending int
	if err := s.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM dns_records WHERE state = 'delete_pending' AND kind <> 'challenge'`).Scan(&pending); err != nil {
		return "", err
	}
	if err := s.syncRevokedAlerts(ctx); err != nil {
		return "", err
	}
	if h.Run != nil {
		todo, err := s.needsMoves(ctx)
		if err != nil {
			return "", err
		}
		if todo {
			if _, err := h.Run.Invoke(ctx, "domains.finish_moves", []byte(`{}`), actions.Options{}); err != nil && s.Log != nil {
				s.Log.Warn("moving domains could not be looked at", "err", agent.CleanText(err.Error(), 200))
			}
		}
	}
	if pending == 0 || h.Run == nil {
		return "", housekeeping.ErrSkipped
	}
	if held, err := s.Held(ctx); err != nil || held {
		return "DNS record deletions wait: the panel is on hold after a restore.", housekeeping.ErrSkipped
	}
	res, err := h.Run.Invoke(ctx, "dns.sweep_records", []byte(`{}`), actions.Options{})
	if err != nil {
		return "DNS records could not be deleted: " + agent.CleanText(err.Error(), 200), err
	}
	o, _ := res.Out.(SweepRecordsOut)
	return fmt.Sprintf("DNS records: %d deleted, %d still pending.", o.Deleted, o.Pending), nil
}

// ---- the actions --------------------------------------------------------------------------

// recordName reads a domain name as it is stored.
func recordName(raw string) (string, error) {
	n, err := domains.ParseDomainName(raw)
	if err != nil {
		return "", actions.InvalidInput("the domain name isn't valid")
	}
	if domains.Private(n.ASCII) {
		return "", actions.InvalidInput("a private name gets no public DNS record")
	}
	return n.ASCII, nil
}

// proxiedGate is uploadGate's rule for marking a name as proxied: a signed-in user with fresh
// two-factor confirmation, never a token.
const proxiedGateMessage = "marking a domain as proxied makes ServerDock believe a header, so it needs a signed-in session with fresh two-factor confirmation; API tokens cannot do it"

func (d *svcDeps) proxiedGate(c actions.Call) error {
	if c.Actor.Kind() != actions.KindUser {
		return &actions.DeniedError{Reason: proxiedGateMessage}
	}
	if !c.Actor.MFAFreshUntil().After(d.Now()) {
		return &actions.DeniedError{Reason: "fresh two-factor confirmation required: " + proxiedGateMessage, Code: "mfa_required"}
	}
	return nil
}

// serverCanProxy refuses a proxied mark for a server whose agent would not receive it.
func (d *svcDeps) serverCanProxy(ctx context.Context, server string) error {
	if server == "" {
		return nil
	}
	var raw sql.NullString
	if err := d.DB.R.QueryRowContext(ctx, `SELECT info_json FROM servers WHERE name = ?`, server).Scan(&raw); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var info agent.ServerInfoResult
	if raw.Valid {
		_ = json.Unmarshal([]byte(raw.String), &info)
	}
	if !info.HasCap(agent.CapDNS01) {
		return actions.Conflict("the agent of %s cannot be told that a name is proxied: update it first", agent.CleanText(server, 64))
	}
	return nil
}

// universalSSLNote is what Cloudflare's free certificate does not cover.
const universalSSLNote = "Cloudflare's free certificate does not cover names more than one level below the zone; visitors get a certificate error without an advanced certificate."

// deepName reports whether name is more than one level below zone.
func deepName(name, zone string) bool {
	rest, ok := strings.CutSuffix(name, "."+zone)
	return ok && strings.Contains(rest, ".")
}

// checkProxied is what Cloudflare's side must allow before a name is marked: the encryption
// mode, read again, and a certificate that covers the name. The mode is only the zone's, as
// read now.
func (d *svcDeps) checkProxied(ctx context.Context, z domainstore.Zone, name string, acceptDeep bool) (warnings []string, err error) {
	mode, err := d.DNS.RefreshSSLMode(ctx, z)
	if err != nil {
		mode = z.SSLMode // not reached: what was read before stands
	}
	switch mode {
	case cloudflare.SSLFlexible, cloudflare.SSLOff:
		return nil, actions.Conflict("the SSL/TLS mode of %s is %s, which gives visitors a redirect loop: set it to Full (strict) in Cloudflare first", z.Name, mode)
	case cloudflare.SSLFull:
		warnings = append(warnings, "The SSL/TLS mode is Full. Full (strict) is safer.")
	case "":
		warnings = append(warnings, "The SSL/TLS mode was not checked: the token cannot read it.")
	default:
		warnings = append(warnings, "Under Full (strict), visitors get error 526 until the first certificate is there.")
	}
	if deepName(name, z.Name) {
		if !acceptDeep {
			return nil, actions.Conflict("%s Set accept_deep_name to go on.", universalSSLNote)
		}
		warnings = append(warnings, universalSSLNote)
	}
	return warnings, nil
}

// answersCloudflare reports whether every address DNS gives for name is Cloudflare's, looked
// up now.
func (d *svcDeps) answersCloudflare(ctx context.Context, name string) error {
	if d.Check == nil {
		return actions.Unavailable("domain checks are not available on this server, so DNS cannot be looked up")
	}
	// The lookup alone: nothing is probed.
	res, err := d.Check.Check(ctx, domaincheck.Input{Name: name, Remote: &domaincheck.Remote{}})
	if err != nil {
		return err
	}
	if len(res.Addrs) == 0 || slices.ContainsFunc(res.Addrs, func(a domaincheck.AddrResult) bool { return a.Verdict != domaincheck.VerdictCloudflare }) {
		return actions.Conflict("DNS does not answer with Cloudflare's addresses for %s: turn the proxy on in Cloudflare first", name)
	}
	return nil
}

// checkDNSAdd refuses a domains.add whose DNS part cannot be done, before anything is written,
// and gives the warnings of a proxied name.
func (d *svcDeps) checkDNSAdd(ctx context.Context, c actions.Call, in DomainAddIn) (warnings []string, err error) {
	ask := in.dns()
	if in.Via == proxyspec.ViaTunnel {
		return nil, d.checkTunnelAdd(ctx, c, in)
	}
	if !ask.Create && !ask.Proxied {
		return nil, nil
	}
	if ask.Proxied {
		if err := d.proxiedGate(c); err != nil {
			return nil, err
		}
	}
	s, err := d.dnsSide()
	if err != nil {
		return nil, err
	}
	name, err := recordName(in.Name)
	if err != nil {
		return nil, err
	}
	server := domainServerOf(ctx)
	if ask.Proxied {
		if err := d.serverCanProxy(ctx, server); err != nil {
			return nil, err
		}
	}
	z, ok, err := s.ZoneFor(ctx, name)
	if err != nil {
		return nil, err
	}
	if ask.Create {
		if !ok {
			return nil, actions.Conflict("no stored Cloudflare zone holds %s: add the zone in Settings > DNS first, or create the record at your DNS provider", name)
		}
		if err := s.RefuseUnderHold(ctx); err != nil {
			return nil, err
		}
		if _, err := s.Client(z); err != nil {
			return nil, err
		}
		if _, err := serverAddressFor(ctx, s.DB.R, server); err != nil {
			return nil, err
		}
		if err := s.clearOthers(ctx, name, server); err != nil {
			return nil, err
		}
	}
	if !ask.Proxied {
		return nil, nil
	}
	if ok {
		if warnings, err = d.checkProxied(ctx, z, name, ask.AcceptDeepName); err != nil {
			return nil, err
		}
	}
	if !ask.Create {
		return warnings, d.answersCloudflare(ctx, name)
	}
	return warnings, nil
}

// otherServers narrows to the rows of a name that another server than the one given left
// behind: waiting to be deleted, changed by somebody, or of a revoked server.
const otherServers = `name = ? AND ifnull(server_name, '') <> ? COLLATE NOCASE
	AND (state IN ('delete_pending', 'changed_outside') OR server_name IN (SELECT name FROM servers WHERE state = 'revoked'))`

// refuseOthers refuses while such a row remains.
func (s *DNS) refuseOthers(ctx context.Context, name, server string) error {
	rows, err := domainstore.DNSRecords(ctx, s.DB.R, otherServers, name, server)
	if err != nil || len(rows) == 0 {
		return err
	}
	return actions.Conflict("the record of %s still points to another server's address: delete it in Cloudflare first, then try again", name)
}

// clearOthers deletes what another server left at a name before a record is made for this one.
func (s *DNS) clearOthers(ctx context.Context, name, server string) error {
	rows, err := domainstore.DNSRecords(ctx, s.DB.R, otherServers, name, server)
	if err != nil || len(rows) == 0 {
		return err
	}
	if err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE dns_records SET state = 'delete_pending', updated_at = ? WHERE kind <> 'challenge' AND `+otherServers,
			s.now().UTC().Format(time.RFC3339), name, server)
		return err
	}); err != nil {
		return err
	}
	if _, err := s.sweep(ctx, `name = ? AND ifnull(server_name, '') <> ? COLLATE NOCASE`, name, server); err != nil {
		return err
	}
	return s.refuseOthers(ctx, name, server)
}

// DNSSetIn is the input of domains.dns_set.
type DNSSetIn struct {
	Name           string `json:"name"`
	Proxied        bool   `json:"proxied" doc:"the name is behind Cloudflare's proxy"`
	AcceptDeepName bool   `json:"accept_deep_name,omitempty" doc:"accept that Cloudflare's free certificate does not cover a name this deep"`
	DNS01          bool   `json:"dns01,omitempty" doc:"on another server: get the certificate by a DNS check there too"`
	// AcceptNames is the list a names_covered refusal showed, sent back (plan 0041).
	AcceptNames []string `json:"accept_names,omitempty" doc:"the names of apps on other servers that a DNS check covers, as the refusal names_covered listed them"`
}

// Validate implements actions.Validator.
func (in DNSSetIn) Validate() error {
	if len(in.AcceptNames) > domains.MaxTotal {
		return errors.New("accept_names holds too many names")
	}
	_, err := recordName(in.Name)
	return err
}

func (d *svcDeps) dnsSet(ctx context.Context, in DNSSetIn) (DomainChangeOut, error) {
	var out DomainChangeOut
	if err := d.needDomains(); err != nil {
		return out, err
	}
	s, err := d.dnsSide()
	if err != nil {
		return out, err
	}
	name, err := recordName(in.Name)
	if err != nil {
		return out, err
	}
	row, err := d.DomainStore.Get(ctx, name)
	if err != nil {
		return out, mapDomainErr(err)
	}
	if row.Kind != domainstore.KindApp {
		return out, actions.Conflict("the panel's domain is never behind the proxy")
	}
	way, _, err := domainstore.Way(ctx, s.DB.R, name)
	if err != nil {
		return out, err
	}
	if way.Via != "direct" {
		return out, actions.Conflict("%s goes through the tunnel, which is always proxied", name)
	}
	server, err := d.serverOfDomain(ctx, name)
	if err != nil {
		return out, err
	}
	// A DNS check for an app on another server: its agent asks, the hub makes the records.
	dns01 := server != "" && in.DNS01 && in.Proxied
	if server != "" {
		if err := d.proxyGate(ctx, server); err != nil {
			return out, err
		}
		if dns01 {
			if err := d.dns01Gate(ctx, server); err != nil {
				return out, err
			}
		}
		ctx = withDomainServer(ctx, server)
	}
	zone, hasZone, err := s.ZoneFor(ctx, name)
	if err != nil {
		return out, err
	}
	if dns01 {
		if !hasZone || zone.Token == nil || zone.State == domainstore.ZoneRefused {
			return out, mapDomainErr(domainstore.ErrNoZone)
		}
		if err := s.RefuseUnderHold(ctx); err != nil {
			return out, err
		}
	}
	if in.Proxied {
		if err := d.serverCanProxy(ctx, server); err != nil {
			return out, err
		}
		if hasZone {
			if out.Warnings, err = d.checkProxied(ctx, zone, name, in.AcceptDeepName); err != nil {
				return out, err
			}
		}
	}
	// ServerDock's own records, as they are now.
	var own []domainstore.DNSRecord
	if hasZone {
		rows, err := domainstore.DNSRecords(ctx, s.DB.R, `name = ? AND cf_record_id IS NOT NULL AND state <> 'delete_pending'`, name)
		if err != nil {
			return out, err
		}
		if len(rows) > 0 {
			if err := s.RefuseUnderHold(ctx); err != nil {
				return out, err
			}
			if rows, err = s.refreshName(ctx, name); err != nil {
				return out, err
			}
		}
		for _, r := range rows {
			if r.CFID != "" && r.State == domainstore.RecordOK {
				own = append(own, r)
			}
		}
	}
	if in.Proxied && len(own) == 0 && !way.Proxied {
		if err := d.answersCloudflare(ctx, name); err != nil {
			return out, err
		}
	}
	// Off: the record first, so the proxy keeps the mark while Cloudflare still proxies.
	if !in.Proxied && len(own) > 0 {
		if err := s.setProxied(ctx, zone, name, false); err != nil {
			return out, err
		}
	}
	applied, notice, err := d.applyDomainChange(ctx, func() error {
		return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			var sid sql.NullInt64
			var source string
			if err := tx.QueryRowContext(ctx, `SELECT service_id, cert_source FROM domains WHERE name = ? AND kind = 'app'`, name).Scan(&sid, &source); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return domainstore.ErrNotFound
				}
				return err
			}
			if !in.Proxied {
				// A wildcard keeps its DNS check: there is no other way to its certificate.
				if _, err := tx.ExecContext(ctx, `UPDATE domains SET proxied = 0 WHERE name = ?`, name); err != nil {
					return err
				}
				if !strings.HasPrefix(name, "*.") {
					_, err := tx.ExecContext(ctx, `UPDATE domains SET challenge = 'http', zone_id = NULL WHERE name = ? AND challenge = 'dns'`, name)
					return err
				}
				return nil
			}
			if _, err := tx.ExecContext(ctx, `UPDATE domains SET proxied = 1 WHERE name = ?`, name); err != nil {
				return err
			}
			if hasZone && source == domainstore.SourceACME && (server == "" || in.DNS01) {
				if dns01 {
					if err := checkTrustTx(ctx, tx, name, server, true, d.Routes.dom.cfg.PanelHosts(), in.AcceptNames); err != nil {
						return err
					}
				}
				if _, err := tx.ExecContext(ctx, `UPDATE domains SET challenge = 'dns', zone_id = ? WHERE name = ?`, zone.ID, name); err != nil {
					return err
				}
			}
			return CheckEdgeChange(ctx, tx, sid.Int64, name, EdgeProxied)
		})
	}, "")
	if err != nil {
		return out, err
	}
	out.Applied, out.Notice = applied, notice
	switch {
	case in.Proxied && len(own) > 0:
		// On: the record only after the proxy has the mark.
		res := &DNSResultOut{}
		out.RecordResult = res
		if !applied {
			res.Message = "The record was not switched, because the proxy does not have the mark yet. Switch it again once it has."
		} else if err := s.setProxied(ctx, zone, name, true); err != nil {
			res.Message = "The record was not switched: " + agent.CleanText(err.Error(), 300) + ". Switch it again."
		} else if res.Done = s.confirmed(ctx, name, true); res.Done {
			res.Message = "The record is proxied now."
		} else {
			res.Message = "Not every record is proxied: somebody changed one in Cloudflare, or it is gone."
		}
	case in.Proxied:
		out.Warnings = append(out.Warnings, "ServerDock changed no record and checked nothing about it with Cloudflare.")
	case len(own) > 0:
		out.RecordResult = &DNSResultOut{Done: s.confirmed(ctx, name, false), Message: "The record is DNS only now."}
		if !out.RecordResult.Done {
			out.RecordResult.Message = "Not every record is DNS only: somebody changed one in Cloudflare, or it is gone. Check it there."
		}
	default:
		out.Warnings = append(out.Warnings, "ServerDock changed no record: turn the proxy off in Cloudflare as well.")
	}
	if out.RecordResult != nil {
		if rows, err := domainstore.DNSRecords(ctx, s.DB.R, `name = ?`, name); err == nil {
			out.RecordResult.Records = domainRecordOuts(rows)
		}
	}
	out.Domain, err = d.oneDomainOut(ctx, name)
	return out, err
}

// DNSFixOut is the answer of domains.dns_fix and panel.dns_set.
type DNSFixOut struct {
	Name         string          `json:"name"`
	RecordResult DNSResultOut    `json:"record_result"`
	Check        *DomainCheckOut `json:"check,omitempty" doc:"what DNS answers now"`
}

// fixRecords brings the records of a stored name to the entered address of its server. A
// foreign record is an answer, not an error: nothing was changed, and it says which record to
// change by hand.
func (d *svcDeps) fixRecords(ctx context.Context, row domainstore.Domain, server string, proxied bool) (DNSResultOut, error) {
	var res DNSResultOut
	s, err := d.dnsSide()
	if err != nil {
		return res, err
	}
	z, ok, err := s.ZoneFor(ctx, row.Name)
	if err != nil {
		return res, err
	}
	if !ok {
		return res, actions.Conflict("no stored Cloudflare zone holds %s: change the record at your DNS provider, or add the zone in Settings > DNS", row.Name)
	}
	if err := s.RefuseUnderHold(ctx); err != nil {
		return res, err
	}
	// The panel's domain is always direct and DNS only; an app's follows its way in.
	var want []wantRecord
	if row.Kind == domainstore.KindPanel {
		want, err = serverAddressFor(ctx, s.DB.R, server)
	} else {
		want, proxied, err = s.wantFor(ctx, row.Name, server)
	}
	if err != nil {
		return res, err
	}
	err = s.ensure(ctx, ensureReq{Zone: z, Name: row.Name, DomainID: row.ID, Server: server, Want: want, Proxied: proxied})
	rows, rerr := domainstore.DNSRecords(ctx, s.DB.R, `name = ?`, row.Name)
	if rerr != nil {
		return res, rerr
	}
	res.Records = domainRecordOuts(rows)
	var foreign foreignError
	switch {
	case errors.As(err, &foreign):
		res.Message = foreign.Error()
	case err != nil:
		return res, err
	case slices.ContainsFunc(rows, func(r domainstore.DNSRecord) bool { return r.State == domainstore.RecordChangedOutside }):
		res.Message = "Somebody changed a record of this name in Cloudflare. ServerDock leaves it alone: change it there by hand."
	case slices.ContainsFunc(rows, func(r domainstore.DNSRecord) bool { return r.State != domainstore.RecordOK }):
		res.Message = "Cloudflare has not confirmed the record. Try again."
	default:
		res.Done, res.Message = true, "The DNS record is as ServerDock wants it."
	}
	return res, nil
}

// DNSFixIn is the input of domains.dns_fix.
type DNSFixIn struct {
	DomainRefIn
	DeleteOnly bool `json:"delete_only,omitempty" doc:"only delete the records of a removed name that wait to be deleted; refused when a domain has the name again, so nothing is ever created"`
}

func (d *svcDeps) dnsFix(ctx context.Context, c actions.Call, in DNSFixIn, check func(context.Context, string) (*DomainCheckOut, error)) (DNSFixOut, error) {
	var out DNSFixOut
	if err := d.needDomains(); err != nil {
		return out, err
	}
	s, err := d.dnsSide()
	if err != nil {
		return out, err
	}
	name, err := recordName(in.Name)
	if err != nil {
		return out, err
	}
	out.Name = name
	row, err := d.DomainStore.Get(ctx, name)
	if errors.Is(err, domainstore.ErrNotFound) {
		// A removed name: "Delete now" for the records that could not be deleted then.
		rows, qerr := domainstore.DNSRecords(ctx, s.DB.R, `name = ? AND state = 'delete_pending'`, name)
		if qerr != nil {
			return out, qerr
		}
		if len(rows) == 0 {
			return out, actions.NotFound("no such domain")
		}
		if err := s.RefuseUnderHold(ctx); err != nil {
			return out, err
		}
		if res := s.removedName(ctx, name); res != nil {
			out.RecordResult = *res
		}
		return out, nil
	}
	if err != nil {
		return out, mapDomainErr(err)
	}
	if in.DeleteOnly {
		return out, actions.Conflict("%s is a domain again, so nothing was deleted: its records are on the domain's page", name)
	}
	if row.Kind != domainstore.KindApp {
		return out, actions.Conflict("this is the panel's domain: its record is set in Settings, with a signed-in session")
	}
	way, _, err := domainstore.Way(ctx, s.DB.R, name)
	if err != nil {
		return out, err
	}
	if way.Via == "moving" {
		return out, actions.Conflict("%s is being moved: domains.set_via changes its record", name)
	}
	server, err := d.serverOfDomain(ctx, name)
	if err != nil {
		return out, err
	}
	if out.RecordResult, err = d.fixRecords(ctx, row, server, way.Proxied); err != nil {
		return out, err
	}
	if check != nil {
		if res, err := check(ctx, name); err == nil {
			out.Check = res
		}
	}
	return out, nil
}

func (d *svcDeps) panelDNSSet(ctx context.Context) (DNSFixOut, error) {
	var out DNSFixOut
	if err := d.needDomains(); err != nil {
		return out, err
	}
	row, ok, err := d.DomainStore.GetPanel(ctx)
	if err != nil {
		return out, err
	}
	if !ok {
		return out, actions.Conflict("no panel domain is set")
	}
	out.Name = row.Name
	out.RecordResult, err = d.fixRecords(ctx, row, "", false) // always DNS only
	return out, err
}

// AddressSetIn is the input of dns.address_set.
type AddressSetIn struct {
	Server        string `json:"server,omitempty" doc:"an enrolled server; absent: this one"`
	IPv4          string `json:"ipv4,omitempty"`
	IPv6          string `json:"ipv6,omitempty" doc:"both empty forgets the address"`
	UpdateRecords bool   `json:"update_records,omitempty" doc:"also change ServerDock's records that hold another address"`
}

// Validate implements actions.Validator.
func (in AddressSetIn) Validate() error {
	_, _, err := ParseServerAddresses(in.IPv4, in.IPv6)
	return err
}

// StaleRecordOut is a record that holds another address than the one entered.
type StaleRecordOut struct {
	RecordOut
	Updated bool   `json:"updated" doc:"changed at Cloudflare (or deleted: the server has no address of that kind now)"`
	Note    string `json:"note,omitempty"`
}

// AddressSetOut is its answer.
type AddressSetOut struct {
	Server  string           `json:"server,omitempty"`
	IPv4    string           `json:"ipv4,omitempty"`
	IPv6    string           `json:"ipv6,omitempty"`
	Records []StaleRecordOut `json:"records" doc:"ServerDock's records that held another address"`
}

func (d *svcDeps) addressSet(ctx context.Context, in AddressSetIn) (AddressSetOut, error) {
	out := AddressSetOut{Records: []StaleRecordOut{}}
	s, err := d.dnsSide()
	if err != nil {
		return out, err
	}
	v4, v6, err := ParseServerAddresses(in.IPv4, in.IPv6)
	if err != nil {
		return out, err
	}
	out.IPv4, out.IPv6 = v4, v6
	if in.UpdateRecords {
		if err := s.RefuseUnderHold(ctx); err != nil {
			return out, err
		}
	}
	if err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if in.Server != "" {
			err := tx.QueryRowContext(ctx, `SELECT name FROM servers WHERE name = ? COLLATE NOCASE AND state <> 'revoked'`, in.Server).Scan(&out.Server)
			if errors.Is(err, sql.ErrNoRows) {
				return actions.NotFound("no server named %q", agent.CleanText(in.Server, 64))
			}
			if err != nil {
				return err
			}
		}
		return domainstore.SetServerAddressTx(ctx, tx, out.Server, v4, v6, s.now())
	}); err != nil {
		return out, err
	}
	unlock, err := lockRecords(ctx)
	if err != nil {
		return out, err
	}
	defer unlock()
	rows, err := domainstore.DNSRecords(ctx, s.DB.R, `ifnull(server_name, '') = ? COLLATE NOCASE AND kind = 'address' AND state <> 'delete_pending'`, out.Server)
	if err != nil {
		return out, err
	}
	// The calls end with a budget and at the first answer that says Cloudflare is away or asks
	// to wait: the record slot is not held for one call after another that fails.
	calls, cancel := context.WithTimeout(ctx, sweepBudget)
	defer cancel()
	stopped := false
	for _, row := range rows {
		content := v4
		if row.Type == "AAAA" {
			content = v6
		}
		if content != "" && sameContent(row.Type, row.Content, content) {
			continue
		}
		z, err := s.zoneByID(ctx, row.ZoneID)
		if err != nil {
			return out, err
		}
		o := StaleRecordOut{RecordOut: RecordOut{Zone: z.Name, Name: row.Name, Type: row.Type, Content: shown(row.Type, row.Content), Server: row.Server}}
		switch {
		case !in.UpdateRecords:
		case stopped || calls.Err() != nil:
			o.Note = notTried
		default:
			var err error
			o.Updated, o.Note, err = s.readdress(calls, z, row, content)
			stopped = errors.Is(err, cloudflare.ErrUnreachable) || errors.Is(err, cloudflare.ErrRateLimited)
		}
		out.Records = append(out.Records, o)
	}
	return out, nil
}

// notTried is the note of a record dns.address_set did not get to.
const notTried = "Not tried: Cloudflare did not answer or asked to wait. Save the address again with update_records to go on."

// readdress moves one own record to a new address, or deletes it when content is empty. The
// caller holds the record slot.
func (s *DNS) readdress(ctx context.Context, z domainstore.Zone, row domainstore.DNSRecord, content string) (bool, string, error) {
	// The error is the client's own, so the caller can tell whether to go on.
	fail := func(err error) (bool, string, error) {
		return false, agent.CleanText(callError(err).Error(), 300), err
	}
	if row.CFID == "" {
		return false, "Cloudflare has not confirmed this record: use Fix it on the name", nil
	}
	c, err := s.Client(z)
	if err != nil {
		return fail(err)
	}
	if content == "" {
		left, _, err := s.deleteLocked(ctx, c, z, row, false)
		if err != nil {
			return fail(err)
		}
		if left != nil {
			return false, changedOutside, nil
		}
		return true, "Deleted: the server has no address of this kind now", nil
	}
	rec, err := s.readRecord(ctx, c, z, &row)
	if err != nil {
		return fail(err)
	}
	if rec == nil {
		return false, row.Detail, nil
	}
	if err := s.update(ctx, c, z, &row, content, rec.Proxied); err != nil {
		return fail(err)
	}
	return true, "", nil
}

// SweepRecordsOut is the answer of dns.sweep_records.
type SweepRecordsOut struct {
	Deleted int         `json:"deleted"`
	Pending int         `json:"pending" doc:"deletions that wait for another try"`
	Left    []RecordOut `json:"left"`
	Kept    []RecordOut `json:"kept" doc:"records that stay because a domain uses the name again"`
}

func registerDNSRecordActions(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[DNSSetIn, DomainChangeOut]{
		Name: "domains.dns_set", Summary: "Mark a domain as behind Cloudflare's proxy, or not. With a stored zone, ServerDock's own record is switched too: on after the proxy knows the mark, off before the mark goes. Records ServerDock did not make are never changed. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in DNSSetIn) string { return in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in DNSSetIn) (DomainChangeOut, error) {
			return d.dnsSet(ctx, in)
		},
	})
	// Fix it checks DNS again with domains.check's own code, without its rate limit: it has
	// just written the record itself.
	actions.Register(r, actions.Def[DNSFixIn, DNSFixOut]{
		Name: "domains.dns_fix", Summary: "Create the missing DNS record of a domain, or correct ServerDock's own one, with the address entered for its server; then check DNS again. A record ServerDock did not make is never changed. For a removed domain it deletes the records that are still waiting to be deleted; delete_only does nothing but that.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in DNSFixIn) string { return in.Name },
		Execute: func(ctx context.Context, c actions.Call, in DNSFixIn) (DNSFixOut, error) {
			var check func(context.Context, string) (*DomainCheckOut, error)
			if d.Check != nil {
				check = d.runCheck
			}
			return d.dnsFix(ctx, c, in, check)
		},
	})
	actions.Register(r, actions.Def[actions.None, DNSFixOut]{
		Name: "panel.dns_set", Summary: "Create the DNS record of the panel's domain, or correct ServerDock's own one. Always DNS only, never through Cloudflare's proxy. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(actions.None) string { return "panel" },
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (DNSFixOut, error) {
			return d.panelDNSSet(ctx)
		},
	})
	actions.Register(r, actions.Def[AddressSetIn, AddressSetOut]{
		Name: "dns.address_set", Summary: "Enter the public address of a server, which the DNS records point at. Records that hold another address are listed, and changed only with update_records. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in AddressSetIn) string {
			if in.Server == "" {
				return "this server"
			}
			return in.Server
		},
		Execute: func(ctx context.Context, _ actions.Call, in AddressSetIn) (AddressSetOut, error) {
			return d.addressSet(ctx, in)
		},
	})
	actions.Register(r, actions.Def[actions.None, SweepRecordsOut]{
		Name: "dns.sweep_records", Summary: "Delete ServerDock's DNS records that wait to be deleted. Run only by the daily run and after a service delete.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, ConsoleOnly: true, Target: func(actions.None) string { return "dns records" },
		System: "delete the DNS records that ServerDock made for names that were removed, each only if it is still as ServerDock wrote it and no domain uses the name (plan 0041, section B)",
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (SweepRecordsOut, error) {
			out := SweepRecordsOut{Left: []RecordOut{}, Kept: []RecordOut{}}
			s, err := d.dnsSide()
			if err != nil {
				return out, err
			}
			res, err := s.sweep(ctx, "")
			if err != nil {
				return out, err
			}
			out.Deleted, out.Pending = res.Deleted, res.Pending
			out.Left, out.Kept = append(out.Left, res.Left...), append(out.Kept, res.Kept...)
			if err := s.syncRevokedAlerts(ctx); err != nil {
				return out, err
			}
			return out, res.Err
		},
	})
}
