package push

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

func b64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The keys of the example of RFC 8291 (section 5 and appendix A).
const (
	rfcUAPublic  = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"
	rfcUAPrivate = "q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94"
	rfcASPrivate = "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"
	rfcAuth      = "BTBZMqHH6r4Tts7J_aSIgg"
	rfcSalt      = "DGv6ra1nlYgDCS1FRnbzlw"
	rfcBody      = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
)

func TestEncryptIsTheExampleOfRFC8291(t *testing.T) {
	sender, err := ecdh.P256().NewPrivateKey(b64(t, rfcASPrivate))
	if err != nil {
		t.Fatal(err)
	}
	to, err := Subscription{P256DH: rfcUAPublic, Auth: rfcAuth + "=="}.keys()
	if err != nil {
		t.Fatal(err)
	}
	plain := append([]byte("When I grow up, I want to be a watermelon"), 2)
	got, err := encrypt(to, plain, sender, b64(t, rfcSalt))
	if err != nil {
		t.Fatal(err)
	}
	if want := b64(t, rfcBody); !bytes.Equal(got, want) {
		t.Fatalf("got %s", base64.RawURLEncoding.EncodeToString(got))
	}
}

func TestEveryMessageHasOneLength(t *testing.T) {
	for _, n := range []int{0, 1, 200, MaxPayload} {
		if p, err := pad(make([]byte, n)); err != nil || len(p) != padded || p[n] != 2 {
			t.Fatalf("%d: %v %d", n, err, len(p))
		}
	}
	if _, err := pad(make([]byte, MaxPayload+1)); err == nil {
		t.Fatal("a payload that cannot be padded was taken")
	}
}

const good = "https://fcm.googleapis.com/fcm/send/SECRET-PATH"

func TestEndpoints(t *testing.T) {
	for endpoint, provider := range map[string]string{
		good:                               Google,
		"https://fcm.googleapis.com:443/x": Google,
		"https://updates.push.services.mozilla.com/wpush/v2": Mozilla,
		"https://web.push.apple.com/QG":                      Apple,
		"https://wns2-par02p.notify.windows.com/w/?token=a":  Microsoft,
	} {
		if _, p, err := CheckEndpoint(endpoint); err != nil || p != provider {
			t.Errorf("%s: %q %v", endpoint, p, err)
		}
	}
	for _, endpoint := range []string{
		"", "http://fcm.googleapis.com/x", "https://push.apple.com.example.org/SECRET-PATH", "https://push.apple.com/SECRET-PATH",
		"https://evilpush.apple.com/x", "https://storage.googleapis.com/x", "https://fcm.googleapis.com.evil.test/x",
		"https://mozilla.com/x", "https://notify.windows.com/x", "https://fcm.googleapis.com:8443/x", "https://fcm.googleapis.com:/x",
		"https://user@fcm.googleapis.com/x", "https://fcm.googleapis.com@127.0.0.1/x", "https://127.0.0.1/x", "https://[::1]/x",
		"https://FCM.googleapis.com/x", "https://fcm.googleapis.com./x", "https://a..push.apple.com/x", "https://.push.apple.com/x",
		"https://fcm%2egoogleapis.com/x", "https://fcm.googleapis.com/x#y", "https://fcm.googleapis.com/x y", "https://x\u3002push.apple.com/x",
		"https://169.254.169.254\\.push.apple.com/x", "https://fcm.googleapis.com/" + strings.Repeat("a", MaxEndpoint),
	} {
		_, _, err := CheckEndpoint(endpoint)
		if err == nil {
			t.Errorf("%q was accepted", endpoint)
		} else if strings.Contains(err.Error(), "SECRET-PATH") {
			t.Errorf("the refusal of %q holds the path: %v", endpoint, err)
		}
	}
	if _, _, err := CheckEndpoint("https://push.apple.com.example.org/x"); !strings.Contains(err.Error(), "push.apple.com.example.org") {
		t.Errorf("an unknown host is not named: %v", err)
	}
}

func TestSubscriptionKeys(t *testing.T) {
	ok := Subscription{Endpoint: good, P256DH: rfcUAPublic, Auth: rfcAuth}
	if p, err := ok.Check(); err != nil || p != Google {
		t.Fatal(p, err)
	}
	offCurve := b64(t, rfcUAPublic)
	offCurve[64] ^= 1
	for name, s := range map[string]Subscription{
		"short key":   {good, "BCVx", rfcAuth},
		"off curve":   {good, base64.RawURLEncoding.EncodeToString(offCurve), rfcAuth},
		"compressed":  {good, base64.RawURLEncoding.EncodeToString(append([]byte{2}, offCurve[1:33]...)), rfcAuth},
		"short auth":  {good, rfcUAPublic, "BTBZ"},
		"not base64":  {good, rfcUAPublic, "!!!!"},
		"bad address": {"https://example.org/x", rfcUAPublic, rfcAuth},
	} {
		if _, err := s.Check(); err == nil {
			t.Error(name, "was accepted")
		}
	}
	for _, v := range []string{fmt.Sprintf("%v %+v %#v %s %q %x", ok, ok, ok, ok, ok, ok), fmt.Sprintf("%v", &ok)} {
		if strings.Contains(v, "SECRET-PATH") || strings.Contains(v, rfcAuth) {
			t.Fatal("a subscription printed:", v)
		}
	}
	var back Subscription
	if err := json.Unmarshal(ok.Marshal(), &back); err != nil || back != ok {
		t.Fatal(err)
	}
}

func testKey(t *testing.T) *Key {
	t.Helper()
	st := storetest.Open(t)
	box, _ := secretbox.New(bytes.Repeat([]byte{9}, 32))
	k, err := EnsureKey(context.Background(), st, box, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestKeyIsMadeOnceAndSealed(t *testing.T) {
	ctx := context.Background()
	st := storetest.Open(t)
	box, _ := secretbox.New(bytes.Repeat([]byte{9}, 32))
	if _, err := LoadKey(ctx, st, box); !errors.Is(err, ErrNoKey) {
		t.Fatal(err)
	}
	first, err := EnsureKey(ctx, st, box, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	again, err := EnsureKey(ctx, st, box, time.Now())
	if err != nil || again.Public() != first.Public() {
		t.Fatal(err)
	}
	var sealed []byte
	if err := st.R.QueryRow(`SELECT private_enc FROM push_keys`).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	raw, err := first.private.Bytes()
	if err != nil || bytes.Contains(sealed, raw) {
		t.Fatal("the private key is stored in the clear")
	}
	// Another master key: it says so, and makes nothing anew.
	other, _ := secretbox.New(bytes.Repeat([]byte{8}, 32))
	if _, err := EnsureKey(ctx, st, other, time.Now()); !errors.Is(err, ErrKeyUnreadable) {
		t.Fatal(err)
	}
	if s := fmt.Sprintf("%v %+v", first, first); !strings.HasPrefix(s, "[push key] [push key]") {
		t.Fatal("the key printed:", s)
	}
}

// service is a fake push service: TLS with a certificate for the four hosts' names.
func service(t *testing.T, h http.HandlerFunc) (*Sender, func() int) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		h(w, r)
	}))
	cert, roots := certificate(t)
	srv.EnableHTTP2 = true
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	s := &Sender{roots: roots}
	s.dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	return s, func() int { return int(calls.Load()) }
}

// certificate is one for the push services' names, so that the sender verifies the name it dials.
func certificate(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		DNSNames: []string{"fcm.googleapis.com", "updates.push.services.mozilla.com", "*.push.apple.com", "*.notify.windows.com"},
		IsCA:     true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, roots
}

func TestSendStatuses(t *testing.T) {
	key := testKey(t)
	for status, want := range map[int]Outcome{200: Accepted, 201: Accepted, 202: Accepted, 404: Gone, 410: Gone, 401: RejectedKey, 403: RejectedKey,
		400: Refused, 413: Refused, 429: Busy, 500: Busy, 503: Busy, 301: Refused, 307: Refused} {
		s, calls := service(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "https://fcm.googleapis.com/elsewhere")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, strings.Repeat("x", 4096))
		})
		got := s.Send(context.Background(), key, Subscription{good, rfcUAPublic, rfcAuth}, Topic("t", "d"), []byte("hello"))
		if got != want {
			t.Errorf("%d: %q, want %q", status, got, want)
		}
		if calls() != 1 {
			t.Errorf("%d: %d requests (a redirect is not followed, nothing is tried twice)", status, calls())
		}
	}
}

func TestSendWhatTheServiceGets(t *testing.T) {
	key := testKey(t)
	var got *http.Request
	var body []byte
	s, _ := service(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(context.Background())
		body, _ = io.ReadAll(r.Body)
		w.WriteHeader(201)
	})
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	if o := s.Send(context.Background(), key, Subscription{good, rfcUAPublic, rfcAuth}, Topic("thread", "device"), []byte("A deploy failed")); o != Accepted {
		t.Fatal(o)
	}
	h := got.Header
	if h.Get("Content-Encoding") != "aes128gcm" || h.Get("TTL") != "86400" || len(h.Get("Topic")) != 32 || got.URL.Path != "/fcm/send/SECRET-PATH" || got.ProtoMajor != 2 {
		t.Fatal(got.Proto, h)
	}
	// The body reads back with the browser's private key.
	if len(body) != 16+4+1+65+padded+16 {
		t.Fatal("length", len(body))
	}
	if plain := decrypt(t, body); string(bytes.TrimRight(plain, "\x00")) != "A deploy failed\x02" {
		t.Fatalf("%q", plain)
	}
	// The token is for this service's origin, expires within a day, names the project and
	// is signed by the key it shows.
	auth := h.Get("Authorization")
	token, shown, ok := strings.Cut(strings.TrimPrefix(auth, "vapid t="), ", k=")
	if !ok || shown != key.Public() {
		t.Fatal(auth)
	}
	parts := strings.Split(token, ".")
	var claims struct {
		Aud, Sub string
		Exp      int64
	}
	if len(parts) != 3 || json.Unmarshal(b64(t, parts[1]), &claims) != nil || claims.Aud != "https://fcm.googleapis.com" || claims.Sub != contact ||
		claims.Exp <= now.Unix() || claims.Exp > now.Add(24*time.Hour).Unix() {
		t.Fatal(claims)
	}
	sig := b64(t, parts[2])
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), b64(t, shown))
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err != nil || len(sig) != 64 || !ecdsa.Verify(pub, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("the signature does not verify", err)
	}
}

func TestSendHangsAreUnreachable(t *testing.T) {
	key := testKey(t)
	stop := make(chan struct{})
	s, _ := service(t, func(http.ResponseWriter, *http.Request) { <-stop })
	defer close(stop)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if o := s.Send(ctx, key, Subscription{good, rfcUAPublic, rfcAuth}, "t", nil); o != Unreachable {
		t.Fatal(o)
	}
}

// An allowed name that resolves to a private address is not dialed, and neither is an
// address that was stored before the list of hosts was right.
func TestSendReachesNoPrivateAddress(t *testing.T) {
	key := testKey(t)
	s, calls := service(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(201) })
	addr := ""
	conn, err := s.dial(context.Background(), "tcp", "")
	if err != nil {
		t.Fatal(err)
	}
	addr = conn.RemoteAddr().String()
	_ = conn.Close()
	s.dial = nil
	for _, private := range []string{addr, "10.0.0.7:443", "169.254.169.254:443", "[::1]:443"} {
		s.resolve = func(string) string { return private }
		if o := s.Send(context.Background(), key, Subscription{good, rfcUAPublic, rfcAuth}, "t", nil); o != Unreachable {
			t.Fatal(private, o)
		}
	}
	for _, endpoint := range []string{"https://push.apple.com.example.org/x", "https://storage.googleapis.com/x", "https://fcm.googleapis.com:8443/x", "https://127.0.0.1/x"} {
		if o := s.Send(context.Background(), key, Subscription{endpoint, rfcUAPublic, rfcAuth}, "t", nil); o != Refused {
			t.Fatal(endpoint, o)
		}
	}
	if calls() != 0 {
		t.Fatal("a request arrived")
	}
}

// decrypt is the browser's side, with the private key of the example.
func decrypt(t *testing.T, body []byte) []byte {
	t.Helper()
	ua, err := ecdh.P256().NewPrivateKey(b64(t, rfcUAPrivate))
	if err != nil {
		t.Fatal(err)
	}
	salt, from := body[:16], body[21:86]
	sender, err := ecdh.P256().NewPublicKey(from)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := ua.ECDH(sender)
	if err != nil {
		t.Fatal(err)
	}
	ikm, _ := hkdf.Key(sha256.New, shared, b64(t, rfcAuth), "WebPush: info\x00"+string(ua.PublicKey().Bytes())+string(from), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, body[86:], nil)
	if err != nil {
		t.Fatal(err)
	}
	return plain
}

// The re-key, the upgrade check and the support bundle find the sealed key by its name.
func TestTheKeyIsAKnownSealedColumn(t *testing.T) {
	if col, ok := secretbox.MatchColumn(keyAAD); !ok || col.Table != "push_keys" {
		t.Fatal(col, ok)
	}
}

// As an action's input, a subscription stands in the audit row redacted, and its values
// are scrubbed from an error.
func TestASubscriptionIsSecretAsAnInput(t *testing.T) {
	sub := Subscription{good, rfcUAPublic, rfcAuth}
	in := struct {
		Label string       `json:"label"`
		Sub   Subscription `json:"subscription"`
	}{"phone", sub}
	args, err := redact.ArgsJSON(in)
	if err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("x", "s", sub)
	msg := redact.ForInput(in).String("refused: " + good + " " + rfcAuth)
	for _, got := range []string{args, msg, logged.String()} {
		for _, secret := range []string{"SECRET-PATH", rfcUAPublic, rfcAuth} {
			if strings.Contains(got, secret) {
				t.Error("holds a part of the subscription:", got)
			}
		}
	}
	if !strings.Contains(args, "phone") {
		t.Error(args)
	}
}

// One token per push service for hours, and one key in memory, dropped with its row.
func TestTokensAndTheKeyAreReused(t *testing.T) {
	ctx := context.Background()
	st := storetest.Open(t)
	box, _ := secretbox.New(bytes.Repeat([]byte{9}, 32))
	keys := &Keys{DB: st, Box: box}
	if _, err := keys.Get(ctx); !errors.Is(err, ErrNoKey) {
		t.Fatal(err)
	}
	k, err := keys.Ensure(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if again, err := keys.Get(ctx); err != nil || again != k {
		t.Fatal("the key was loaded anew", err)
	}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	token := func(host string, after time.Duration) string {
		h, err := k.authorization(&url.URL{Scheme: "https", Host: host}, at.Add(after))
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	first := token("web.push.apple.com", 0)
	if token("web.push.apple.com", tokenReuse-time.Second) != first {
		t.Error("a new token within the hours it is reused")
	}
	if token("fcm.googleapis.com", 0) == first {
		t.Error("one token for two services")
	}
	if token("web.push.apple.com", tokenReuse) == first {
		t.Error("the token was not made anew")
	}
	// A reset or a restore deletes the row.
	if err := st.WriteTx(ctx, func(tx *sql.Tx) error { _, err := tx.Exec(`DELETE FROM push_keys`); return err }); err != nil {
		t.Fatal(err)
	}
	if _, err := keys.Get(ctx); !errors.Is(err, ErrNoKey) {
		t.Fatal(err)
	}
	if fresh, err := keys.Ensure(ctx, time.Now()); err != nil || fresh.Public() == k.Public() {
		t.Fatal("the old key lived on", err)
	}
}

// A service that answers and then stalls its body holds nothing up.
func TestSendDoesNotWaitForTheBody(t *testing.T) {
	key := testKey(t)
	stop := make(chan struct{})
	s, _ := service(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(201)
		w.(http.Flusher).Flush()
		<-stop
	})
	defer close(stop)
	start := time.Now()
	if o := s.Send(context.Background(), key, Subscription{good, rfcUAPublic, rfcAuth}, "t", nil); o != Accepted || time.Since(start) > 5*time.Second {
		t.Fatal(o, time.Since(start))
	}
}
