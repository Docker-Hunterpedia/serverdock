package domainstore

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
)

// The one-way start-up step of plan 0027 (D7; ADR 0026): per-domain uploads from before
// migration 0017 become stored certificates, and their keys are re-sealed from the AAD
// domain_certificates/<domain>/key to certificates/<id>/key. The SQL migration cannot do
// it (it runs before the master key is loaded), so server.go calls this right after the
// key is loaded and before the proxy starts.

// ErrMoveVerify is returned when a re-sealed key did not open to the same bytes. The
// whole move is rolled back and the start refused.
var ErrMoveVerify = errors.New("domainstore: a moved certificate key did not verify; nothing was changed")

// MoveReport says what MoveLegacyCertificates did: names and counts only.
type MoveReport struct {
	Moved   int      // certificates created
	KeyLost []string // domains whose old key could not be opened: cert_key_lost was set, the old row kept
}

type legacyRow struct {
	domainID                         int64
	domain                           string
	chain, sha, issuer, sans, nb, na string
	ct                               []byte
	origin                           int
	actorKind, actorID, uploadedAt   string
}

// MoveLegacyCertificates is the move, in one write transaction (BEGIN IMMEDIATE):
//  1. every domain_certificates row of an upload domain that has no certificate_id yet
//     (so a second start finds nothing to do);
//  2. the old key is opened with the old AAD; a row that fails, or whose facts cannot be
//     read (a bad names list or date, a name or key that cannot be stored), flags its
//     domain cert_key_lost, keeps its row and the others carry on (one damaged row never
//     stops the server from starting);
//  3. a certificates row is inserted, named after the domain (or "<domain>-2", "-3" ...
//     when the name is taken), with every fact copied and the original actor and time;
//  4. the key is sealed under the new AAD and opened again in the same transaction; a
//     difference aborts the whole move (ErrMoveVerify);
//  5. domains.certificate_id is set, the old domain_certificates row is deleted (the new
//     copy has just verified, so nothing retired stays behind, with or without the proxy)
//     and the plaintext buffers are wiped.
//
// Only ErrMoveVerify and a real database error stop the move, and roll all of it back.
func (s *Store) MoveLegacyCertificates(ctx context.Context) (MoveReport, error) {
	var rep MoveReport
	if s.Box == nil {
		return rep, ErrKeyUnavailable
	}
	err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		rep = MoveReport{}
		rows, err := tx.QueryContext(ctx, `SELECT d.id, d.name, c.chain_pem, c.key_ciphertext, c.sha256, c.issuer, c.sans_json, c.not_before, c.not_after,
				c.cloudflare_origin, c.actor_kind, c.actor_id, c.uploaded_at
			FROM domain_certificates c JOIN domains d ON d.id = c.domain_id
			WHERE d.certificate_id IS NULL AND d.kind = 'app' AND d.cert_source = 'upload' ORDER BY d.id`)
		if err != nil {
			return err
		}
		var todo []legacyRow
		for rows.Next() {
			var r legacyRow
			if err := rows.Scan(&r.domainID, &r.domain, &r.chain, &r.ct, &r.sha, &r.issuer, &r.sans, &r.nb, &r.na, &r.origin, &r.actorKind, &r.actorID, &r.uploadedAt); err != nil {
				rows.Close()
				return err
			}
			todo = append(todo, r)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, r := range todo {
			lost := func() error {
				// One damaged row: the existing "Lost: save it again" state; the row stays.
				if _, err := tx.ExecContext(ctx, `UPDATE domains SET cert_key_lost = 1 WHERE id = ?`, r.domainID); err != nil {
					return err
				}
				rep.KeyLost = append(rep.KeyLost, r.domain)
				return nil
			}
			pt, err := s.Box.Open(legacyKeyAAD(r.domain), r.ct)
			if err != nil {
				if err := lost(); err != nil {
					return err
				}
				continue
			}
			// A savepoint, so a row that is refused part-way leaves nothing of itself behind.
			if _, err := tx.ExecContext(ctx, `SAVEPOINT move_row`); err != nil {
				wipe(pt)
				return err
			}
			err = s.moveOne(ctx, tx, r, pt)
			wipe(pt)
			switch {
			case err == nil:
				if _, err := tx.ExecContext(ctx, `RELEASE move_row`); err != nil {
					return err
				}
				rep.Moved++
			case errors.Is(err, errRowUnreadable):
				if _, err := tx.ExecContext(ctx, `ROLLBACK TO move_row`); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `RELEASE move_row`); err != nil {
					return err
				}
				if err := lost(); err != nil {
					return err
				}
			default:
				return err
			}
		}
		return nil
	})
	if err != nil {
		return MoveReport{}, err
	}
	return rep, nil
}

// errRowUnreadable marks a row the move cannot carry over (not a database failure): the
// caller flags the domain and keeps the row.
var errRowUnreadable = errors.New("domainstore: a certificate row could not be read")

func (s *Store) moveOne(ctx context.Context, tx *sql.Tx, r legacyRow, key []byte) error {
	name, err := s.freeMovedName(ctx, tx, r.domain, r.domainID)
	if err != nil {
		return err
	}
	var sans []string
	if err := jsonUnmarshalStrings(r.sans, &sans); err != nil {
		return errRowUnreadable
	}
	nb, err1 := parseStrictT(r.nb)
	na, err2 := parseStrictT(r.na)
	if err1 != nil || err2 != nil {
		return errRowUnreadable
	}
	id, ct, err := s.insertStored(ctx, tx, storedRow{name: name, movedFrom: r.domain, chain: r.chain, sha: r.sha, issuer: r.issuer, sans: sans,
		notBefore: nb, notAfter: na, origin: r.origin == 1, who: Actor{Kind: r.actorKind, ID: r.actorID}, uploadedAt: r.uploadedAt}, key)
	if errors.Is(err, ErrCertNameTaken) || errors.Is(err, ErrKeyUnavailable) {
		return errRowUnreadable
	}
	if err != nil {
		return err
	}
	// Verify in the same transaction: open the new ciphertext again and compare.
	back, err := s.Box.Open(keyAAD(id), ct)
	if err != nil || subtle.ConstantTimeCompare(back, key) != 1 || moveVerifyFail != nil && moveVerifyFail(r.domain) {
		wipe(back)
		return ErrMoveVerify
	}
	wipe(back)
	if _, err := tx.ExecContext(ctx, `UPDATE domains SET certificate_id = ? WHERE id = ?`, id, r.domainID); err != nil {
		return err
	}
	// The new copy verified: the old row (and its key) goes in the same transaction.
	_, err = tx.ExecContext(ctx, `DELETE FROM domain_certificates WHERE domain_id = ?`, r.domainID)
	return err
}

// moveVerifyFail is set by a test to force a verification mismatch.
var moveVerifyFail func(domain string) bool

// freeMovedName is the domain's name, or "<domain>-2" ... "-999" when taken.
func (s *Store) freeMovedName(ctx context.Context, tx *sql.Tx, domain string, domainID int64) (string, error) {
	try := func(n string) (bool, error) {
		var taken bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM certificates WHERE name = ?)`, n).Scan(&taken)
		return !taken, err
	}
	if validName(domain, maxMovedCertName) {
		if ok, err := try(domain); err != nil || ok {
			return domain, err
		}
		for i := 2; i <= 999; i++ {
			n := domain + "-" + strconv.Itoa(i)
			if !validName(n, maxMovedCertName) {
				break
			}
			if ok, err := try(n); err != nil {
				return "", err
			} else if ok {
				return n, nil
			}
		}
	}
	return "cert-" + strconv.FormatInt(domainID, 10), nil // not reachable for a valid domain name
}

func jsonUnmarshalStrings(s string, out *[]string) error { return json.Unmarshal([]byte(s), out) }
