// Package webhook verifies signed webhook deliveries (plan 0007): ServerDock's
// generic webhook and the shared pieces GitHub's uses (the signature check, the
// replay cache, the call a delivery turns into).
//
// Every check runs before the body is parsed, compares in constant time, and fails
// with one error whatever went wrong, so a caller cannot tell an unknown hook from a
// bad signature or a replay.
package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Headers of the generic webhook.
const (
	HeaderTimestamp = "X-ServerDock-Timestamp"
	HeaderDelivery  = "X-ServerDock-Delivery"
	HeaderSignature = "X-ServerDock-Signature"
)

// Limits.
const (
	// MaxBody is the largest delivery read. No request to the panel is larger (api.MaxBodyBytes).
	MaxBody = 1 << 20
	// Window is how far a generic delivery's timestamp may be from now.
	Window = 5 * time.Minute
	// GenericReplayTTL is how long a generic delivery id is remembered (twice the
	// window, so a delivery inside the window is always still remembered).
	GenericReplayTTL = 2 * Window
	// GitHubReplayTTL is how long a GitHub delivery id is remembered (plan 0007 D9).
	GitHubReplayTTL = 72 * time.Hour
	// GitHubQuota and HookQuota bound the remembered ids per source. A GitHub delivery
	// takes two (its number and the hash of its body), so 20,000 are remembered.
	GitHubQuota = 40000
	HookQuota   = 2000
)

// ErrUnauthorized is every refusal of a delivery's authenticity.
var ErrUnauthorized = errors.New("webhook: the delivery could not be verified")

// ErrBusy is a full replay cache (only signed deliveries reach it).
var ErrBusy = errors.New("webhook: too many deliveries; try again later")

var deliveryRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9._:-]{8,64}$`) })

// Sign is the generic webhook's signature: "sha256=" + hex(HMAC-SHA256(secret,
// timestamp + "." + delivery + "." + body)). The delivery id is signed too, so a
// captured delivery cannot be replayed under a new id.
func Sign(secret []byte, timestamp, delivery string, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(timestamp))
	m.Write([]byte{'.'})
	m.Write([]byte(delivery))
	m.Write([]byte{'.'})
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

// VerifyGeneric checks a generic delivery: the timestamp (unix seconds) within
// Window of now, the delivery id's shape, and the signature (constant time).
func VerifyGeneric(secret []byte, timestamp, delivery, signature string, body []byte, now time.Time) error {
	want := Sign(secret, timestamp, delivery, body)
	sigOK := hmac.Equal([]byte(want), []byte(signature))
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	timeOK := err == nil && len(timestamp) <= 12
	if timeOK {
		d := now.Sub(time.Unix(ts, 0))
		timeOK = d <= Window && d >= -Window
	}
	if !sigOK || !timeOK || !deliveryRe().MatchString(delivery) {
		return ErrUnauthorized
	}
	return nil
}

// VerifyGitHub checks X-Hub-Signature-256: "sha256=" + hex(HMAC-SHA256(secret, body)).
func VerifyGitHub(secret []byte, signature string, body []byte) error {
	m := hmac.New(sha256.New, secret)
	m.Write(body)
	want := "sha256=" + hex.EncodeToString(m.Sum(nil))
	if len(secret) == 0 || !hmac.Equal([]byte(want), []byte(signature)) {
		return ErrUnauthorized
	}
	return nil
}

// Replay remembers delivery ids per source. A seen id is ErrUnauthorized, a source
// over its quota ErrBusy.
type Replay interface {
	Add(ctx context.Context, source, delivery string, ttl time.Duration, quota int, now time.Time) error
	// AddAll remembers every id of one delivery, or none: any of them already seen is
	// ErrUnauthorized.
	AddAll(ctx context.Context, source string, ids []string, ttl time.Duration, quota int, now time.Time) error
	// Forget drops the ids of a delivery whose build could not be queued, so it can be sent again.
	Forget(ctx context.Context, source string, ids []string) error
}

// DBReplay is the Replay of a running server: the webhook_deliveries table. Each insert
// first deletes up to 500 expired rows of its source (lazy, no timer), so a restart
// forgets nothing and a source holds at most its quota of live ids.
type DBReplay struct{ DB *store.Store }

const tsLayout = "2006-01-02T15:04:05.000Z"

// Add implements Replay.
func (r DBReplay) Add(ctx context.Context, source, delivery string, ttl time.Duration, quota int, now time.Time) error {
	return r.AddAll(ctx, source, []string{delivery}, ttl, quota, now)
}

// AddAll implements Replay, in one transaction.
func (r DBReplay) AddAll(ctx context.Context, source string, ids []string, ttl time.Duration, quota int, now time.Time) error {
	ts := now.UTC().Format(tsLayout)
	var out error
	err := r.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		out = nil
		if _, err := tx.ExecContext(ctx, `DELETE FROM webhook_deliveries WHERE rowid IN (SELECT rowid FROM webhook_deliveries WHERE source = ? AND expires_at <= ? LIMIT 500)`, source, ts); err != nil {
			return err
		}
		for _, id := range ids {
			var seen bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM webhook_deliveries WHERE source = ? AND delivery = ? AND expires_at > ?)`, source, id, ts).Scan(&seen); err != nil {
				return err
			}
			if seen {
				out = ErrUnauthorized
				return nil
			}
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM webhook_deliveries WHERE source = ? AND expires_at > ?`, source, ts).Scan(&n); err != nil {
			return err
		}
		if n+len(ids) > quota {
			out = ErrBusy
			return nil
		}
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `INSERT INTO webhook_deliveries(source, delivery, expires_at) VALUES (?, ?, ?)
				ON CONFLICT(source, delivery) DO UPDATE SET expires_at = excluded.expires_at`, source, id, now.Add(ttl).UTC().Format(tsLayout)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return out
}

// Forget implements Replay.
func (r DBReplay) Forget(ctx context.Context, source string, ids []string) error {
	return r.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			if _, err := tx.ExecContext(ctx, `DELETE FROM webhook_deliveries WHERE source = ? AND delivery = ?`, source, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// PruneExpired deletes every expired delivery id, of all sources (the daily
// housekeeping job: a source that stops receiving deliveries never prunes its own
// rows on insert). Batches of 1,000 rows, each its own short write.
func (r DBReplay) PruneExpired(ctx context.Context, now time.Time) (int64, error) {
	ts := now.UTC().Format(tsLayout)
	var total int64
	for range 1000 {
		var n int64
		err := r.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, `DELETE FROM webhook_deliveries WHERE rowid IN (SELECT rowid FROM webhook_deliveries WHERE expires_at <= ? LIMIT 1000)`, ts)
			if err != nil {
				return err
			}
			n, err = res.RowsAffected()
			return err
		})
		if err != nil {
			return total, err
		}
		total += n
		if n < 1000 {
			break
		}
	}
	return total, nil
}

// Call is an action a verified delivery asks for, as the webhook actor ActorID
// bound to Target.
type Call struct {
	ActorID string
	Target  string
	Action  string
	Input   json.RawMessage
	// LeftOut, on the first call only, counts the apps of the same push that are over the
	// limit and get no build.
	LeftOut int
	// Forget, when set, is called when the call failed: the sender may repeat the delivery.
	Forget func(ctx context.Context) error
}

// Resolver verifies generic deliveries against the webhooks table.
type Resolver struct {
	DB    *store.Store
	Box   *secretbox.Box
	Cache Replay
	Now   func() time.Time
	// Pulls and ImageHook answer the hooks of plan 0045: pull requests of a project with
	// previews (track 45-A) and a CI job's image (track 45-E). Nil: no such hook exists.
	Pulls     Lookup
	ImageHook Lookup
}

// Lookup verifies a delivery to an id that is no service's push webhook. found is false
// for an id that is not one of its hooks; calls and err then say nothing. So an error of
// its own (a database that cannot be read) comes with found true, or it reads as 401.
type Lookup func(ctx context.Context, publicID string, h http.Header, body []byte) (calls []Call, found bool, err error)

// SecretAAD is the AAD of a webhook's sealed secret.
func SecretAAD(publicID string) string { return "webhooks/" + publicID + "/secret" }

var publicIDRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9a-f]{24}$`) })

// dummySecret keeps the work of an unknown hook the same as a known one's.
var dummySecret = []byte("serverdock-webhook-dummy-secret-0000000000000000")

// Generic verifies a delivery to /api/v1/hooks/{id} and returns the build it asks
// for, by the hook's provider (providers.go). For the generic provider the body may be empty or a JSON object with an optional "commit" (40 hex);
// it is parsed only after the signature, the window and the replay check passed.
func (r *Resolver) Generic(ctx context.Context, publicID string, h http.Header, body []byte) ([]Call, error) {
	now := time.Now()
	if r.Now != nil {
		now = r.Now()
	}
	secret := dummySecret
	known := false
	var project, service string
	provider := ProviderGeneric
	if publicIDRe().MatchString(publicID) && r.Box != nil {
		var ct []byte
		err := r.DB.R.QueryRowContext(ctx, `SELECT w.secret, w.provider, p.name, s.name FROM webhooks w JOIN services s ON s.id = w.service_id JOIN projects p ON p.id = s.project_id
			WHERE w.public_id = ?`, publicID).Scan(&ct, &provider, &project, &service)
		switch {
		case err == nil:
			if pt, oerr := r.Box.Open(SecretAAD(publicID), ct); oerr == nil {
				secret, known = pt, true
			}
		case !errors.Is(err, sql.ErrNoRows):
			return nil, err
		default:
			for _, look := range []Lookup{r.Pulls, r.ImageHook} {
				if look == nil {
					continue
				}
				if calls, found, err := look(ctx, publicID, h, body); found {
					return calls, err
				}
			}
		}
	}
	if provider != ProviderGeneric {
		return r.provider(ctx, publicID, provider, secret, known, project, service, h, body, now)
	}
	ts, delivery := h.Get(HeaderTimestamp), h.Get(HeaderDelivery)
	verr := VerifyGeneric(secret, ts, delivery, h.Get(HeaderSignature), body, now)
	if verr != nil || !known {
		return nil, ErrUnauthorized
	}
	if err := r.Cache.Add(ctx, "hook:"+publicID, delivery, GenericReplayTTL, HookQuota, now); err != nil {
		return nil, err
	}
	var in struct {
		Commit string `json:"commit"`
	}
	if len(strings.TrimSpace(string(body))) > 0 {
		dec := json.NewDecoder(strings.NewReader(string(body)))
		if err := dec.Decode(&in); err != nil {
			return nil, errors.New("webhook: the body must be empty or a JSON object")
		}
	}
	r.used(ctx, publicID, now)
	return []Call{buildCall(publicID, project, service, strings.ToLower(in.Commit))}, nil
}

// refusalQuota is how often an hour a hook's refused deliveries are given back.
const refusalQuota = 20

// refusedDelivery is the Forget of a delivery whose call did not run: it may be sent again,
// refusalQuota times an hour, counted apart from the deliveries that take places in the
// source's quota. Over that it stays remembered. Without a bound, one captured delivery sent
// over and over would write audit rows without end.
func refusedDelivery(cache Replay, source string, ids []string, now time.Time) func(context.Context) error {
	return func(ctx context.Context) error {
		// Counted before it is forgotten: a crash between the two leaves it remembered.
		if err := cache.Add(ctx, "refused:"+source, rand.Text(), time.Hour, refusalQuota, now); err != nil {
			return err
		}
		return cache.Forget(ctx, source, ids)
	}
}

// buildCall is the build a verified delivery to a service's webhook asks for.
func buildCall(publicID, project, service, commit string) Call {
	input, _ := json.Marshal(struct {
		Service string `json:"service"`
		Commit  string `json:"commit,omitempty"`
	}{project + "/" + service, commit})
	return Call{ActorID: "hook:" + publicID, Target: project + "/" + service, Action: "builds.start", Input: input}
}

func (r *Resolver) used(ctx context.Context, publicID string, now time.Time) {
	_ = r.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE webhooks SET last_used_at = ? WHERE public_id = ?`, now.UTC().Format("2006-01-02T15:04:05.000Z"), publicID)
		return err
	})
}
