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
	// MaxBody is the largest delivery read (plan 0002 M5: 2 MiB).
	MaxBody = 2 << 20
	// Window is how far a generic delivery's timestamp may be from now.
	Window = 5 * time.Minute
	// GenericReplayTTL is how long a generic delivery id is remembered (twice the
	// window, so a delivery inside the window is always still remembered).
	GenericReplayTTL = 2 * Window
	// GitHubReplayTTL is how long a GitHub delivery id is remembered (plan 0007 D9).
	GitHubReplayTTL = time.Hour
	// MaxReplayEntries bounds the replay cache.
	MaxReplayEntries = 10000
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

// ReplayCache remembers delivery ids for a while. Entries expire lazily: each
// insert drops the expired ones when the map has grown, so there is no timer and
// nothing runs while no delivery arrives (plan 0002, Background work).
type ReplayCache struct {
	mu  sync.Mutex
	m   map[string]time.Time // key -> expiry
	max int
}

// NewReplayCache returns an empty cache holding at most max entries (0: MaxReplayEntries).
func NewReplayCache(max int) *ReplayCache {
	if max <= 0 {
		max = MaxReplayEntries
	}
	return &ReplayCache{m: map[string]time.Time{}, max: max}
}

// Add records key until now+ttl. It returns ErrUnauthorized when key is already
// remembered (a replay) and ErrBusy when the cache is full of live entries.
func (c *ReplayCache) Add(key string, ttl time.Duration, now time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if exp, ok := c.m[key]; ok && now.Before(exp) {
		return ErrUnauthorized
	}
	if len(c.m) >= c.max/2 {
		for k, exp := range c.m {
			if !now.Before(exp) {
				delete(c.m, k)
			}
		}
	}
	if len(c.m) >= c.max {
		return ErrBusy
	}
	c.m[key] = now.Add(ttl)
	return nil
}

// Len is the number of entries (tests).
func (c *ReplayCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.m)
}

// Call is an action a verified delivery asks for, as the webhook actor ActorID
// bound to Target.
type Call struct {
	ActorID string
	Target  string
	Action  string
	Input   json.RawMessage
}

// Resolver verifies generic deliveries against the webhooks table.
type Resolver struct {
	DB    *store.Store
	Box   *secretbox.Box
	Cache *ReplayCache
	Now   func() time.Time
}

// SecretAAD is the AAD of a webhook's sealed secret.
func SecretAAD(publicID string) string { return "webhooks/" + publicID + "/secret" }

var publicIDRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9a-f]{24}$`) })

// dummySecret keeps the work of an unknown hook the same as a known one's.
var dummySecret = []byte("serverdock-webhook-dummy-secret-0000000000000000")

// Generic verifies a delivery to /api/v1/hooks/{id} and returns the build it asks
// for. The body may be empty or a JSON object with an optional "commit" (40 hex);
// it is parsed only after the signature, the window and the replay check passed.
func (r *Resolver) Generic(ctx context.Context, publicID string, h http.Header, body []byte) ([]Call, error) {
	now := time.Now()
	if r.Now != nil {
		now = r.Now()
	}
	secret := dummySecret
	known := false
	var project, service string
	if publicIDRe().MatchString(publicID) && r.Box != nil {
		var ct []byte
		err := r.DB.R.QueryRowContext(ctx, `SELECT w.secret, p.name, s.name FROM webhooks w JOIN services s ON s.id = w.service_id JOIN projects p ON p.id = s.project_id
			WHERE w.public_id = ?`, publicID).Scan(&ct, &project, &service)
		switch {
		case err == nil:
			if pt, oerr := r.Box.Open(SecretAAD(publicID), ct); oerr == nil {
				secret, known = pt, true
			}
		case !errors.Is(err, sql.ErrNoRows):
			return nil, err
		}
	}
	ts, delivery := h.Get(HeaderTimestamp), h.Get(HeaderDelivery)
	verr := VerifyGeneric(secret, ts, delivery, h.Get(HeaderSignature), body, now)
	if verr != nil || !known {
		return nil, ErrUnauthorized
	}
	if err := r.Cache.Add("g:"+publicID+":"+delivery, GenericReplayTTL, now); err != nil {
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
	input, _ := json.Marshal(struct {
		Service string `json:"service"`
		Commit  string `json:"commit,omitempty"`
	}{project + "/" + service, strings.ToLower(in.Commit)})
	_ = r.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE webhooks SET last_used_at = ? WHERE public_id = ?`, now.UTC().Format("2006-01-02T15:04:05.000Z"), publicID)
		return err
	})
	return []Call{{ActorID: "hook:" + publicID, Target: project + "/" + service, Action: "builds.start", Input: input}}, nil
}
