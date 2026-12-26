package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
)

// The hub's side of DNS-01 and wildcard names (plan 0041, track 41-C). The TXT record of a
// check is made and removed here, so the zone's token stays on the hub and never reaches a
// proxy's configuration or another server.

const (
	challengeLabel = "_acme-challenge."
	challengeTTL   = 60
	// challengeStale is the age at which a row's record is left over: no order waits that long.
	challengeStale = 15 * time.Minute
	challengeSweep = 20 // the most removed in one pass
)

// challengeValue reports whether v is a DNS-01 key authorisation: the base64url SHA-256, 43
// characters.
func challengeValue(v string) bool {
	return len(v) == 43 && strings.Trim(v, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-") == ""
}

// errNotOurCheck refuses a record that no domain of the server asks for.
var errNotOurCheck = errors.New("no domain on this server is checked by that DNS record")

// PresentTXT makes the TXT record of a DNS check for a name of this server (proxy.DNS01).
func (s *DNS) PresentTXT(ctx context.Context, name, value string) error {
	return s.present(ctx, "", name, value, nil)
}

// CleanUpTXT removes a record PresentTXT made (proxy.DNS01).
func (s *DNS) CleanUpTXT(ctx context.Context, name, value string) error {
	return s.cleanUp(ctx, "", name, value)
}

// cleanUp removes a record that present made for server ("" is this one), and no other.
func (s *DNS) cleanUp(ctx context.Context, server, name, value string) error {
	rows, err := domainstore.Challenges(ctx, s.DB.R, `ifnull(server_name, '') = ? AND name = ? AND content = ?`, server, name, value)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := s.removeChallenge(context.WithoutCancel(ctx), row); err != nil { // an order given up still cleans up
			return err
		}
	}
	return nil
}

// present makes the record; its error says why as one of the dns_* codes (*domains.CheckError).
// still, when set, is asked right before the record is made: an error refuses it.
func (s *DNS) present(ctx context.Context, server, name, value string, still func(context.Context) error) error {
	if err := s.RefuseUnderHold(ctx); err != nil {
		return &domains.CheckError{Code: domains.CodeDNSHold, Err: err}
	}
	err := s.makeRecord(ctx, server, name, value, still)
	var ce *domains.CheckError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ce):
		return err
	case errors.Is(err, errNotOurCheck):
		return &domains.CheckError{Code: domains.CodeDNSRefused, Err: err}
	case errors.Is(err, cloudflare.ErrRefused), errors.Is(err, cloudflare.ErrBadToken):
		return &domains.CheckError{Code: domains.CodeDNSToken, Err: err}
	}
	return &domains.CheckError{Code: domains.CodeDNSAPIDown, Err: err}
}

func (s *DNS) makeRecord(ctx context.Context, server, name, value string, still func(context.Context) error) error {
	base, ok := strings.CutPrefix(name, challengeLabel)
	if !ok || !challengeValue(value) {
		return errNotOurCheck
	}
	zoneID, ok, err := domainstore.DNSNameZone(ctx, s.DB.R, server, base)
	if err != nil {
		return err
	}
	if !ok {
		return errNotOurCheck
	}
	z, err := s.challengeZone(ctx, zoneID)
	if err != nil {
		return err
	}
	c, err := s.Client(z)
	if err != nil {
		return err
	}
	fresh := false // no earlier call wrote this row, so only this one can have made its record
	if err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		have, err := domainstore.Challenges(ctx, tx, `zone_id = ? AND name = ? AND content = ?`, z.ID, name, value)
		if err != nil {
			return err
		}
		fresh = len(have) == 0
		return domainstore.AddChallengeTx(ctx, tx, server, z.ID, name, value, s.now())
	}); err != nil {
		return err
	}
	maybe, err := s.publishChallenge(ctx, c, z, name, value, still)
	if !maybe && fresh {
		// Certainly no record: the row would only count against the server's limit, since
		// certmagic never cleans up after a failed present.
		if derr := s.DB.WriteTx(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `DELETE FROM dns_records WHERE zone_id = ? AND kind = 'challenge' AND name = ? AND content = ? AND cf_record_id IS NULL`, z.ID, name, value)
			return err
		}); derr != nil && s.Log != nil {
			s.Log.Warn("the row of a DNS check that made no record was not removed", "name", name, "err", derr.Error())
		}
	}
	return err
}

// publishChallenge makes the record at Cloudflare. maybe is true when a record of ours is
// there, or may be: then its row has to stay.
func (s *DNS) publishChallenge(ctx context.Context, c *cloudflare.Client, z domainstore.Zone, name, value string, still func(context.Context) error) (maybe bool, err error) {
	// Listed first: what Cloudflare answers to an identical record is not documented.
	recs, err := c.Records(ctx, z.CFZoneID, cloudflare.RecordFilter{Name: name})
	if err != nil {
		return false, fmt.Errorf("reading the DNS record of the check: %w", err)
	}
	for _, r := range recs {
		// A check's record name handed to another zone by a CNAME is not followed: a record
		// beside the CNAME would never be read.
		if r.Type == "CNAME" && strings.EqualFold(r.Name, name) {
			return false, &domains.CheckError{Code: domains.CodeDNSCNAME, Err: fmt.Errorf("%s is a CNAME record", name)}
		}
	}
	for _, r := range recs {
		if s.isChallenge(r, name, value) {
			return true, s.confirmChallenge(ctx, z.ID, name, value, r.ID)
		}
		if r.Type == "TXT" && strings.EqualFold(r.Name, name) && cloudflare.UnquoteTXT(r.Content) == value {
			return false, nil // somebody else's record with that value serves the check: it is never ours to remove
		}
	}
	if still != nil {
		if err := still(ctx); err != nil {
			return false, &domains.CheckError{Code: domains.CodeDNSRefused, Err: err}
		}
	}
	r, err := c.CreateRecord(ctx, z.CFZoneID, cloudflare.RecordSpec{Type: "TXT", Name: name, Content: value, TTL: challengeTTL, Comment: s.RecordComment()})
	if err != nil {
		// Only an answer that says no proves it: after silence, a 5xx or an unreadable
		// answer the record may be there.
		refused := errors.Is(err, cloudflare.ErrRefused) || errors.Is(err, cloudflare.ErrRejected) ||
			errors.Is(err, cloudflare.ErrRateLimited) || errors.Is(err, cloudflare.ErrNotFound)
		return !refused, fmt.Errorf("creating the DNS record of the check: %w", err)
	}
	return true, s.confirmChallenge(ctx, z.ID, name, value, r.ID)
}

func (s *DNS) confirmChallenge(ctx context.Context, zone int64, name, value, id string) error {
	return s.DB.WriteTx(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
		return domainstore.ConfirmChallengeTx(ctx, tx, zone, name, value, id, s.now())
	})
}

func (s *DNS) challengeZone(ctx context.Context, id int64) (domainstore.Zone, error) {
	zs, err := domainstore.Zones(ctx, s.DB.R, `id = ?`, id)
	if err == nil && len(zs) == 0 {
		err = errors.New("the Cloudflare zone of this name is not stored any more")
	}
	if err != nil {
		return domainstore.Zone{}, err
	}
	return zs[0], nil
}

// isChallenge reports whether r is a record this install made with that name and value.
func (s *DNS) isChallenge(r cloudflare.Record, name, value string) bool {
	return r.Type == "TXT" && strings.EqualFold(r.Name, name) && cloudflare.UnquoteTXT(r.Content) == value && strings.HasPrefix(r.Comment, s.OwnerTag()+" ")
}

// removeChallenge deletes the record of row, if it is still there and ours, then the row. An
// error keeps the row, so it is tried again. A row whose record was never confirmed also
// stays until it is challengeStale old: a create that timed out may still land, and only the
// row makes the sweep look for it.
func (s *DNS) removeChallenge(ctx context.Context, row domainstore.Challenge) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := s.RefuseUnderHold(ctx); err != nil {
		return err
	}
	z, err := s.challengeZone(ctx, row.ZoneID)
	if err != nil {
		return err
	}
	c, err := s.Client(z)
	if err != nil {
		return err
	}
	recs, err := c.Records(ctx, z.CFZoneID, cloudflare.RecordFilter{Name: row.Name, Type: "TXT"})
	if err != nil {
		return fmt.Errorf("reading the DNS record of a check: %w", err)
	}
	for _, r := range recs {
		if s.isChallenge(r, row.Name, row.Content) && (row.CFID == "" || r.ID == row.CFID) {
			if err := c.DeleteRecord(ctx, z.CFZoneID, r.ID); err != nil {
				return fmt.Errorf("removing the DNS record of a check: %w", err)
			}
		}
	}
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM dns_records WHERE id = ? AND kind = 'challenge' AND (cf_record_id IS NOT NULL OR created_at < ?)`,
			row.ID, s.now().Add(-challengeStale).UTC().Format(domainstore.TimeLayout))
		return err
	})
}

// SweepChallenges removes the records that a crash or a failed removal left: rows older than
// challengeStale. There is no timer of its own: it runs once a day, never in the way of an
// order. A
// younger row is never touched, since an order may still wait for its record.
func (s *DNS) SweepChallenges(ctx context.Context) { s.sweepChallenges(ctx, `1`) }

// zoneAnswers leaves out the rows of a zone whose token is dead: they would fill every pass,
// and the others would never be reached. A new token brings it back.
const zoneAnswers = `zone_id IN (SELECT id FROM dns_zones WHERE token IS NOT NULL AND state <> '` + domainstore.ZoneRefused + `')`

// sweepChallenges is SweepChallenges for the rows that match where, a trusted SQL condition.
func (s *DNS) sweepChallenges(ctx context.Context, where string, args ...any) {
	if s == nil || s.DB == nil {
		return
	}
	if held, err := s.Held(ctx); held || err != nil {
		return
	}
	rows, err := domainstore.Challenges(ctx, s.DB.R, `created_at < ? AND `+zoneAnswers+` AND (`+where+`)`,
		append([]any{s.now().Add(-challengeStale).UTC().Format(domainstore.TimeLayout)}, args...)...)
	if err != nil {
		return
	}
	dead := map[int64]bool{} // refused during this pass
	for tried, i := 0, 0; tried < challengeSweep && i < len(rows); i++ {
		row := rows[i]
		if dead[row.ZoneID] {
			continue
		}
		tried++
		if err := s.removeChallenge(ctx, row); err != nil {
			// A zone that refuses or does not answer is left for the next pass: each further
			// row would wait as long for the same.
			dead[row.ZoneID] = errors.Is(err, cloudflare.ErrRefused) || errors.Is(err, cloudflare.ErrUnreachable)
			if s.Log != nil {
				s.Log.Warn("a left-over DNS record of a check was not removed", "name", row.Name, "err", err.Error())
			}
			if ctx.Err() != nil || errors.Is(err, cloudflare.ErrRateLimited) {
				return // the next one would meet the same
			}
		}
	}
}
