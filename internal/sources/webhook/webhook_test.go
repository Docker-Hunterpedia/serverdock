package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

func TestVerifyGeneric(t *testing.T) {
	secret := []byte("sdwh_secret")
	now := time.Unix(1_800_000_000, 0)
	ts := strconv.FormatInt(now.Unix(), 10)
	body := []byte(`{"commit":"` + strings.Repeat("a", 40) + `"}`)
	sig := Sign(secret, ts, "delivery-1", body)
	if err := VerifyGeneric(secret, ts, "delivery-1", sig, body, now); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		secret       []byte
		ts, del, sig string
		body         []byte
		now          time.Time
	}{
		"wrong secret":       {[]byte("other"), ts, "delivery-1", sig, body, now},
		"body changed":       {secret, ts, "delivery-1", sig, []byte(`{}`), now},
		"delivery swapped":   {secret, ts, "delivery-2", sig, body, now},
		"timestamp swapped":  {secret, strconv.FormatInt(now.Unix()+1, 10), "delivery-1", sig, body, now},
		"too old":            {secret, ts, "delivery-1", sig, body, now.Add(Window + time.Second)},
		"from the future":    {secret, ts, "delivery-1", sig, body, now.Add(-Window - time.Second)},
		"no signature":       {secret, ts, "delivery-1", "", body, now},
		"sha1 prefix":        {secret, ts, "delivery-1", "sha1=" + strings.TrimPrefix(sig, "sha256="), body, now},
		"short delivery":     {secret, ts, "d", Sign(secret, ts, "d", body), body, now},
		"bad delivery chars": {secret, ts, "delivery 1/..", Sign(secret, ts, "delivery 1/..", body), body, now},
		"bad timestamp":      {secret, "abc", "delivery-1", Sign(secret, "abc", "delivery-1", body), body, now},
	} {
		if err := VerifyGeneric(c.secret, c.ts, c.del, c.sig, c.body, c.now); !errors.Is(err, ErrUnauthorized) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestVerifyGitHub(t *testing.T) {
	secret := []byte("gh-secret")
	body := []byte(`{"zen":"x"}`)
	// GitHub's documented example uses this construction: sha256= + hex(HMAC(secret, body)).
	good := "sha256=" + hmacHex(secret, body)
	if err := VerifyGitHub(secret, good, body); err != nil {
		t.Fatal(err)
	}
	for _, sig := range []string{"", "sha256=00", strings.ToUpper(good), "sha1=" + hmacHex(secret, body)} {
		if VerifyGitHub(secret, sig, body) == nil {
			t.Errorf("%q accepted", sig)
		}
	}
	if VerifyGitHub(nil, good, body) == nil {
		t.Error("an empty secret verified")
	}
}

func hmacHex(secret, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

// The replay store refuses a seen id, survives a "restart" (it is the database),
// expires lazily on insert, and keeps a quota per source.
// The daily prune removes the expired ids of every source and keeps the live ones.
func TestDBReplayPruneExpired(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := DBReplay{DB: st}
	now := time.Unix(1000, 0)
	for i := range 1500 {
		_ = r.Add(ctx, "hook:quiet", fmt.Sprint("old", i), time.Minute, 5000, now)
	}
	_ = r.Add(ctx, "github", "live", time.Hour, 10, now)
	n, err := r.PruneExpired(ctx, now.Add(2*time.Minute))
	if err != nil || n != 1500 {
		t.Fatalf("pruned %d %v", n, err)
	}
	var left int
	st.R.QueryRow(`SELECT count(*) FROM webhook_deliveries`).Scan(&left)
	if left != 1 {
		t.Fatalf("%d rows left, want the live one", left)
	}
}

func TestDBReplay(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	r := DBReplay{DB: st}
	now := time.Unix(1000, 0)
	if err := r.Add(ctx, "github", "a", time.Minute, 3, now); err != nil {
		t.Fatal(err)
	}
	st.Close()
	st, err = store.Open(ctx, dir) // a restart
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r = DBReplay{DB: st}
	if err := r.Add(ctx, "github", "a", time.Minute, 3, now.Add(30*time.Second)); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("replay after restart: %v", err)
	}
	if err := r.Add(ctx, "github", "a", time.Minute, 3, now.Add(61*time.Second)); err != nil {
		t.Fatalf("after expiry: %v", err)
	}
	_ = r.Add(ctx, "github", "b", time.Minute, 3, now.Add(61*time.Second))
	_ = r.Add(ctx, "github", "c", time.Minute, 3, now.Add(61*time.Second))
	if err := r.Add(ctx, "github", "d", time.Minute, 3, now.Add(62*time.Second)); !errors.Is(err, ErrBusy) {
		t.Fatalf("over quota: %v", err)
	}
	// Another source is not crowded out.
	if err := r.Add(ctx, "hook:x", "d", time.Minute, 3, now.Add(62*time.Second)); err != nil {
		t.Fatalf("other source: %v", err)
	}
	// Later the expired rows are pruned by the next insert.
	if err := r.Add(ctx, "github", "e", time.Minute, 3, now.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = st.R.QueryRow(`SELECT COUNT(*) FROM webhook_deliveries WHERE source = 'github'`).Scan(&n)
	if n != 1 {
		t.Fatalf("%d rows left", n)
	}
}

// The resolver: a known hook verifies and yields one builds.start call; an unknown
// hook, a bad signature and a replay all give the same error.
func TestResolverGeneric(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	box, _ := secretbox.New(bytes.Repeat([]byte{3}, 32))
	exec := func(q string, a ...any) {
		if _, err := st.W.Exec(q, a...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'p', 'x')`)
	exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, 'web', 'serverdock.invalid/pending:none', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`)
	pub := "0123456789abcdef01234567"
	secret := "sdwh_" + strings.Repeat("ab", 32)
	ct, _ := box.Seal(SecretAAD(pub), []byte(secret))
	exec(`INSERT INTO webhooks(public_id, service_id, secret, created_at) VALUES (?, 1, ?, 'x')`, pub, ct)
	now := time.Unix(1_800_000_000, 0)
	r := &Resolver{DB: st, Box: box, Cache: DBReplay{DB: st}, Now: func() time.Time { return now }}
	ts := strconv.FormatInt(now.Unix(), 10)
	body := []byte(`{"commit":"` + strings.Repeat("A", 40) + `"}`)
	hdr := func(del, sig string) http.Header {
		h := http.Header{}
		h.Set(HeaderTimestamp, ts)
		h.Set(HeaderDelivery, del)
		h.Set(HeaderSignature, sig)
		return h
	}
	calls, err := r.Generic(ctx, pub, hdr("delivery-1", Sign([]byte(secret), ts, "delivery-1", body)), body)
	if err != nil || len(calls) != 1 {
		t.Fatalf("%v %v", calls, err)
	}
	c := calls[0]
	var in struct{ Service, Commit string }
	_ = json.Unmarshal(c.Input, &in)
	if c.ActorID != "hook:"+pub || c.Target != "p/web" || c.Action != "builds.start" || in.Service != "p/web" || in.Commit != strings.Repeat("a", 40) {
		t.Fatalf("%+v %+v", c, in)
	}
	for name, try := range map[string]func() error{
		"replay": func() error {
			_, err := r.Generic(ctx, pub, hdr("delivery-1", Sign([]byte(secret), ts, "delivery-1", body)), body)
			return err
		},
		"unknown hook": func() error {
			_, err := r.Generic(ctx, "ffffffffffffffffffffffff", hdr("delivery-2", Sign([]byte(secret), ts, "delivery-2", body)), body)
			return err
		},
		"malformed id": func() error {
			_, err := r.Generic(ctx, "../x", hdr("delivery-3", Sign([]byte(secret), ts, "delivery-3", body)), body)
			return err
		},
		"bad signature": func() error {
			_, err := r.Generic(ctx, pub, hdr("delivery-4", "sha256="+strings.Repeat("0", 64)), body)
			return err
		},
	} {
		if err := try(); !errors.Is(err, ErrUnauthorized) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A body that is not JSON is refused only after it verified.
	bad := []byte("not json")
	if _, err := r.Generic(ctx, pub, hdr("delivery-5", Sign([]byte(secret), ts, "delivery-5", bad)), bad); err == nil || errors.Is(err, ErrUnauthorized) {
		t.Fatalf("bad body: %v", err)
	}
	var last string
	_ = st.R.QueryRow(`SELECT COALESCE(last_used_at, '') FROM webhooks`).Scan(&last)
	if last == "" {
		t.Fatal("last_used_at not set")
	}
}

// An id that is no push webhook goes to the hooks of plan 0045, and is unauthorized as
// before when none of them knows it.
func TestResolverAsksTheOtherHooksForAnUnknownID(t *testing.T) {
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var asked []string
	look := func(name string, found bool) Lookup {
		return func(context.Context, string, http.Header, []byte) ([]Call, bool, error) {
			asked = append(asked, name)
			if !found {
				return nil, false, nil
			}
			return []Call{{Action: name}}, true, nil
		}
	}
	const id = "0123456789abcdef01234567"
	box, _ := secretbox.New(bytes.Repeat([]byte{3}, 32))
	r := &Resolver{DB: st, Box: box, Cache: DBReplay{DB: st}}
	if _, err := r.Generic(context.Background(), id, http.Header{}, nil); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("no other hooks: %v", err)
	}
	r.Pulls, r.ImageHook = look("pulls", false), look("image", true)
	calls, err := r.Generic(context.Background(), id, http.Header{}, nil)
	if err != nil || len(calls) != 1 || calls[0].Action != "image" || strings.Join(asked, " ") != "pulls image" {
		t.Fatalf("%+v %v %v", calls, err, asked)
	}
	r.ImageHook = look("image", false)
	if _, err := r.Generic(context.Background(), id, http.Header{}, nil); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("nobody knows it: %v", err)
	}
}
