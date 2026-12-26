package push

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

const (
	keyAAD = "push_keys/1/private_enc"
	// contact is the "sub" of every token: the project's public address. The panel's own
	// address is not sent.
	contact = "https://github.com/Docker-Hunterpedia/serverdock"
	// tokenLife is how long a signed token is good for; a push service takes at most 24 h.
	tokenLife = 12 * time.Hour
	// tokenReuse: Apple wants a token made anew at most once an hour.
	tokenReuse = 6 * time.Hour
)

// ErrKeyUnreadable: the stored key cannot be opened. Nothing is made anew without a
// person, because every subscription hangs on the old key.
var ErrKeyUnreadable = errors.New("the push key cannot be read with the master key")

// ErrNoKey: nobody has subscribed yet.
var ErrNoKey = errors.New("there is no push key yet")

// Key is the panel's push identity. It prints as nothing.
type Key struct {
	private *ecdsa.PrivateKey
	public  []byte // 65 bytes, uncompressed

	mu     sync.Mutex
	tokens map[string]madeToken // by audience
}

type madeToken struct {
	made   time.Time
	header string
}

// Format keeps the key out of logs.
func (*Key) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte("[push key]")) }

// Public is the key a browser subscribes with (applicationServerKey), base64url.
func (k *Key) Public() string { return base64.RawURLEncoding.EncodeToString(k.public) }

func newKey(private []byte) (*Key, error) {
	priv, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), private)
	if err != nil {
		return nil, ErrKeyUnreadable
	}
	public, err := priv.PublicKey.Bytes()
	if err != nil {
		return nil, ErrKeyUnreadable
	}
	return &Key{private: priv, public: public}, nil
}

// LoadKey answers the stored key, ErrNoKey or ErrKeyUnreadable.
func LoadKey(ctx context.Context, db *store.Store, box *secretbox.Box) (*Key, error) {
	var sealed []byte
	err := db.R.QueryRowContext(ctx, `SELECT private_enc FROM push_keys WHERE id = 1`).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoKey
	}
	if err != nil {
		return nil, err
	}
	raw, err := box.Open(keyAAD, sealed)
	if err != nil {
		return nil, ErrKeyUnreadable
	}
	return newKey(raw)
}

// EnsureKey answers the stored key and makes it at the first subscription. It never
// replaces one.
func EnsureKey(ctx context.Context, db *store.Store, box *secretbox.Box, now time.Time) (*Key, error) {
	k, err := LoadKey(ctx, db, box)
	if !errors.Is(err, ErrNoKey) {
		return k, err
	}
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	raw, err := priv.Bytes()
	if err != nil {
		return nil, err
	}
	sealed, err := box.Seal(keyAAD, raw)
	if err != nil {
		return nil, err
	}
	public, err := priv.PublicKey.Bytes()
	if err != nil {
		return nil, err
	}
	// Of two first subscriptions at once, the first row stays and both read it.
	err = db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO push_keys(id, public_key, private_enc, created_at) VALUES (1, ?, ?, ?)`, public, sealed, now.Unix())
		return err
	})
	if err != nil {
		return nil, err
	}
	return LoadKey(ctx, db, box)
}

// Keys holds the one Key in memory, so that its tokens are reused. Every call reads the
// stored public key: a reset or a restore removes or replaces the row, and the held key
// is dropped with it.
type Keys struct {
	DB  *store.Store
	Box *secretbox.Box

	mu   sync.Mutex
	held *Key
}

// Get answers the stored key, ErrNoKey or ErrKeyUnreadable.
func (h *Keys) Get(ctx context.Context) (*Key, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var public []byte
	err := h.DB.R.QueryRowContext(ctx, `SELECT public_key FROM push_keys WHERE id = 1`).Scan(&public)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		h.held = nil
		return nil, ErrNoKey
	case err != nil:
		return nil, err
	case h.held != nil && bytes.Equal(h.held.public, public):
		return h.held, nil
	}
	h.held, err = LoadKey(ctx, h.DB, h.Box)
	return h.held, err
}

// Ensure is Get, making the key at the first subscription.
func (h *Keys) Ensure(ctx context.Context, now time.Time) (*Key, error) {
	if k, err := h.Get(ctx); !errors.Is(err, ErrNoKey) {
		return k, err
	}
	if _, err := EnsureKey(ctx, h.DB, h.Box, now); err != nil {
		return nil, err
	}
	return h.Get(ctx)
}

// authorization is the Authorization header of one request to endpoint (RFC 8292).
func (k *Key) authorization(endpoint *url.URL, now time.Time) (string, error) {
	aud := "https://" + endpoint.Hostname()
	k.mu.Lock()
	defer k.mu.Unlock()
	if t, ok := k.tokens[aud]; ok && !now.Before(t.made) && now.Sub(t.made) < tokenReuse {
		return t.header, nil
	}
	claims, err := json.Marshal(map[string]any{"aud": aud, "exp": now.Add(tokenLife).Unix(), "sub": contact})
	if err != nil {
		return "", err
	}
	b64 := base64.RawURLEncoding.EncodeToString
	signed := b64([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + b64(claims)
	sum := sha256.Sum256([]byte(signed))
	r, s, err := ecdsa.Sign(rand.Reader, k.private, sum[:])
	if err != nil {
		return "", err
	}
	// JWS takes r and s as two numbers of 32 bytes, not ASN.1.
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	header := "vapid t=" + signed + "." + b64(sig) + ", k=" + k.Public()
	if k.tokens == nil || len(k.tokens) >= 64 {
		k.tokens = map[string]madeToken{} // a few hosts in practice
	}
	k.tokens[aud] = madeToken{now, header}
	return header, nil
}
