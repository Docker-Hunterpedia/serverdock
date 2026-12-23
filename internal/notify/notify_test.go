package notify

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

const (
	sentinelKey   = "SIGNING-KEY-SENTINEL-0123456789"
	sentinelToken = "123456789:AAH-sentinel-token-abcdefghijklmnopqrstuv"
	sentinelPass  = "SMTP-PASSWORD-SENTINEL-42"
	sentinelPath  = "/hooks/SECRET-PATH-SENTINEL"
)

func TestValidateRefusesBadChannels(t *testing.T) {
	bad := []struct {
		kind string
		pub  Public
		sec  Secret
	}{
		{KindWebhook, Public{}, Secret{URL: "http://example.com/x", SigningKey: sentinelKey}},
		{KindWebhook, Public{}, Secret{URL: "https://user:pw@example.com/x", SigningKey: sentinelKey}},
		{KindWebhook, Public{}, Secret{URL: "https://example.com/x", SigningKey: "short"}},
		{KindWebhook, Public{}, Secret{URL: "https:///nohost", SigningKey: sentinelKey}},
		{KindTelegram, Public{ChatID: "not a chat"}, Secret{BotToken: sentinelToken}},
		{KindTelegram, Public{ChatID: "-1001"}, Secret{BotToken: "nope"}},
		{KindEmail, Public{SMTPHost: "smtp.example.com", SMTPPort: 587, From: "Bad <a@b.c>", To: []string{"x@y.z"}}, Secret{}},
		{KindEmail, Public{SMTPHost: "smtp.example.com", SMTPPort: 587, From: "a@b.c"}, Secret{}},
		{KindEmail, Public{SMTPHost: "smtp.example.com", SMTPPort: 587, From: "a@b.c", To: []string{"x@y.z"}}, Secret{Password: sentinelPass}},
		{"sms", Public{}, Secret{}},
	}
	for i, c := range bad {
		err := Validate(c.kind, c.pub, c.sec, true)
		if err == nil {
			t.Errorf("case %d: accepted", i)
			continue
		}
		for _, s := range []string{sentinelKey, sentinelToken, sentinelPass, "pw@"} {
			if strings.Contains(err.Error(), s) {
				t.Errorf("case %d: the error echoes a secret: %v", i, err)
			}
		}
	}
	good := []struct {
		kind string
		pub  Public
		sec  Secret
	}{
		{KindWebhook, Public{}, Secret{URL: "https://hooks.example.com" + sentinelPath, SigningKey: sentinelKey}},
		{KindTelegram, Public{ChatID: "-1001234"}, Secret{BotToken: sentinelToken}},
		{KindTelegram, Public{ChatID: "@my_channel"}, Secret{BotToken: sentinelToken}},
		{KindEmail, Public{SMTPHost: "smtp.example.com", SMTPPort: 587, Username: "u", From: "a@b.c", To: []string{"x@y.z"}}, Secret{Password: sentinelPass}},
	}
	for i, c := range good {
		if err := Validate(c.kind, c.pub, c.sec, true); err != nil {
			t.Errorf("good case %d refused: %v", i, err)
		}
	}
}

// tlsServer starts a TLS test server and a sender that dials it whatever the address.
func tlsSender(t *testing.T, h http.Handler) (*Sender, *httptest.Server) {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	addr := srv.Listener.Addr().String()
	s := &Sender{roots: pool, dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}
	return s, srv
}

func TestWebhookIsSignedAndCarriesNoSecret(t *testing.T) {
	var got struct {
		sig, ts, ev string
		body        []byte
		path        string
	}
	s, _ := tlsSender(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.sig, got.ts, got.ev = r.Header.Get("X-ServerDock-Signature"), r.Header.Get("X-ServerDock-Timestamp"), r.Header.Get("X-ServerDock-Event")
		got.body, _ = io.ReadAll(r.Body)
		got.path = r.URL.Path
	}))
	// The certificate is for "example.com"; the dial goes to the test server.
	err := s.Send(context.Background(), KindWebhook, Public{}, Secret{URL: "https://example.com" + sentinelPath, SigningKey: sentinelKey},
		Message{Kind: "deploy_failed", Title: "Deploy failed: shop/api", Text: "Deploy #3 failed.", Service: "shop/api", At: time.Unix(1700000000, 0)})
	if err != nil {
		t.Fatal(err)
	}
	if got.path != sentinelPath || got.ev != "alert" {
		t.Fatalf("path %q event %q", got.path, got.ev)
	}
	ts, _ := strconv.ParseInt(got.ts, 10, 64)
	if want := Sign(sentinelKey, ts, got.body); got.sig != want {
		t.Fatalf("signature %q, want %q", got.sig, want)
	}
	var b WebhookBody
	if err := json.Unmarshal(got.body, &b); err != nil || b.Kind != "deploy_failed" || b.Service != "shop/api" || b.At != "2023-11-14T22:13:20Z" {
		t.Fatalf("body %s (%v)", got.body, err)
	}
	if bytes.Contains(got.body, []byte(sentinelKey)) {
		t.Fatal("the body carries the signing key")
	}
}

func TestFailuresAreFixedTextsWithoutSecrets(t *testing.T) {
	s, _ := tlsSender(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope "+r.URL.Path, http.StatusUnauthorized) // echoes the token-bearing path
	}))
	s.telegramBase = "https://example.com"
	err := s.Send(context.Background(), KindTelegram, Public{ChatID: "42"}, Secret{BotToken: sentinelToken}, Message{Title: "t"})
	if err == nil || strings.Contains(err.Error(), sentinelToken) || !strings.Contains(err.Error(), "bot token") {
		t.Fatalf("telegram 401: %v", err)
	}
	err = s.Send(context.Background(), KindWebhook, Public{}, Secret{URL: "https://example.com" + sentinelPath, SigningKey: sentinelKey}, Message{Title: "t"})
	if err == nil || strings.Contains(err.Error(), "SENTINEL") || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("webhook 401: %v", err)
	}
	// A certificate the sender does not trust: no URL in the text.
	s.roots = x509.NewCertPool()
	err = s.Send(context.Background(), KindWebhook, Public{}, Secret{URL: "https://example.com" + sentinelPath, SigningKey: sentinelKey}, Message{Title: "t"})
	if err == nil || strings.Contains(err.Error(), "SENTINEL") || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("untrusted: %v", err)
	}
}

func TestNetpolicyRefusesLoopbackAndPrivateTargets(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the request reached a loopback server") }))
	defer srv.Close()
	s := &Sender{Policy: func(context.Context) netpolicy.Policy { return netpolicy.Policy{} }}
	err := s.Send(context.Background(), KindWebhook, Public{}, Secret{URL: srv.URL + sentinelPath, SigningKey: sentinelKey}, Message{Title: "t"})
	if err == nil || !strings.Contains(err.Error(), "not at a public address") {
		t.Fatalf("loopback: %v", err)
	}
	for _, host := range []string{"10.1.2.3", "169.254.169.254", "192.168.1.1"} {
		err := s.Send(context.Background(), KindWebhook, Public{}, Secret{URL: "https://" + host + "/x", SigningKey: sentinelKey}, Message{Title: "t"})
		if err == nil || !strings.Contains(err.Error(), "not at a public address") {
			t.Errorf("%s: %v", host, err)
		}
	}
	err = s.Send(context.Background(), KindEmail, Public{SMTPHost: "127.0.0.1", SMTPPort: 587, From: "a@b.c", To: []string{"x@y.z"}}, Secret{}, Message{Title: "t"})
	if err == nil || !strings.Contains(err.Error(), "not at a public address") {
		t.Fatalf("smtp loopback: %v", err)
	}
}

// fakeSMTP is a minimal SMTP server: STARTTLS (when offered), AUTH PLAIN, one message.
type fakeSMTP struct {
	ln       net.Listener
	cert     tls.Certificate
	starttls bool
	mu       sync.Mutex
	authLine string
	data     string
	sawTLS   bool
}

func newFakeSMTP(t *testing.T, starttls bool) (*fakeSMTP, *x509.CertPool) {
	t.Helper()
	srv := httptest.NewUnstartedServer(nil) // only for its certificate
	srv.StartTLS()
	cert := srv.TLS.Certificates[0]
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	srv.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSMTP{ln: ln, cert: cert, starttls: starttls}
	t.Cleanup(func() { ln.Close() })
	go f.serve()
	return f, pool
}

func (f *fakeSMTP) serve() {
	c, err := f.ln.Accept()
	if err != nil {
		return
	}
	defer c.Close()
	var conn net.Conn = c
	rd := bufio.NewReader(conn)
	w := func(s string) { _, _ = io.WriteString(conn, s+"\r\n") }
	w("220 fake ESMTP")
	tlsOn := false
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		up := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(up, "EHLO"):
			if f.starttls && !tlsOn {
				w("250-fake\r\n250-STARTTLS\r\n250 AUTH PLAIN")
			} else {
				w("250-fake\r\n250 AUTH PLAIN")
			}
		case up == "STARTTLS":
			w("220 go ahead")
			tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{f.cert}})
			if tc.Handshake() != nil {
				return
			}
			conn, rd, tlsOn = tc, bufio.NewReader(tc), true
			f.mu.Lock()
			f.sawTLS = true
			f.mu.Unlock()
		case strings.HasPrefix(up, "AUTH PLAIN"):
			f.mu.Lock()
			f.authLine = line
			f.mu.Unlock()
			w("235 ok")
		case strings.HasPrefix(up, "MAIL FROM"), strings.HasPrefix(up, "RCPT TO"):
			w("250 ok")
		case up == "DATA":
			w("354 go")
			var b strings.Builder
			for {
				l, err := rd.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				b.WriteString(l)
			}
			f.mu.Lock()
			f.data = b.String()
			f.mu.Unlock()
			w("250 queued")
		case up == "QUIT":
			w("221 bye")
			return
		default:
			w("500 what")
		}
	}
}

func TestEmailRequiresStartTLSAndSends(t *testing.T) {
	f, pool := newFakeSMTP(t, true)
	addr := f.ln.Addr().String()
	s := &Sender{roots: pool, dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}
	pub := Public{SMTPHost: "example.com", SMTPPort: 587, Username: "alerts", From: "sd@example.com", To: []string{"ops@example.com"}}
	if err := s.Send(context.Background(), KindEmail, pub, Secret{Password: sentinelPass}, Message{Title: "Disk space low", Text: "Only 1 GiB left."}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.sawTLS || f.authLine == "" || !strings.Contains(f.data, "Subject:") || !strings.Contains(f.data, "Only 1 GiB left.") {
		t.Fatalf("tls %v auth %q data %q", f.sawTLS, f.authLine, f.data)
	}

	g, pool2 := newFakeSMTP(t, false)
	addr2 := g.ln.Addr().String()
	s2 := &Sender{roots: pool2, dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr2)
	}}
	err := s2.Send(context.Background(), KindEmail, pub, Secret{Password: sentinelPass}, Message{Title: "t"})
	if err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("no STARTTLS: %v", err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.authLine != "" {
		t.Fatal("the password was sent without TLS")
	}
}

// ---- the actions ----

type rig struct {
	st  *store.Store
	reg *actions.Registry
	ns  *Store
	log *bytes.Buffer
}

func newRig(t *testing.T, s *Sender) *rig {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	buf := &bytes.Buffer{}
	log := slog.New(slog.NewTextHandler(buf, nil))
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(bytes.Repeat([]byte{9}, 32))
	if err != nil {
		t.Fatal(err)
	}
	reg := actions.New(al, log)
	ns := &Store{DB: st, Box: box, Sender: s, Log: log, Lookup: func(_ context.Context, host string) ([]netip.Addr, error) {
		switch host {
		case "hooks.example.com", "smtp.example.com", "discord.com", "hooks.slack.com", "push.example.com", "push2.example.com":
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		case "lan.example.com":
			return []netip.Addr{netip.MustParseAddr("10.0.0.7")}, nil
		}
		return nil, io.EOF
	}}
	Register(reg, ns)
	return &rig{st: st, reg: reg, ns: ns, log: buf}
}

func (g *rig) call(t *testing.T, name string, in any) (any, error) {
	t.Helper()
	raw, _ := json.Marshal(in)
	res, err := g.reg.Invoke(context.Background(), actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour)), name, raw, actions.Options{})
	return res.Out, err
}

func TestChannelSecretsNeverLeave(t *testing.T) {
	var hits int
	s, _ := tlsSender(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	g := newRig(t, s)
	if _, err := g.call(t, "notify.set", map[string]any{"name": "ops", "kind": "webhook", "url": "https://hooks.example.com" + sentinelPath, "signing_key": sentinelKey}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.call(t, "notify.set", map[string]any{"name": "tg", "kind": "telegram", "bot_token": sentinelToken, "chat_id": "-100123"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.call(t, "notify.set", map[string]any{"name": "mail", "kind": "email", "smtp_host": "smtp.example.com", "smtp_port": 587, "username": "u", "password": sentinelPass, "from": "a@example.com", "to": []string{"b@example.com"}}); err != nil {
		t.Fatal(err)
	}
	// A private SMTP host is refused at save.
	if _, err := g.call(t, "notify.set", map[string]any{"name": "lan", "kind": "email", "smtp_host": "lan.example.com", "smtp_port": 587, "from": "a@example.com", "to": []string{"b@example.com"}}); err == nil || !strings.Contains(err.Error(), "public") {
		t.Fatalf("private host: %v", err)
	}
	out, err := g.call(t, "notify.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	lb, _ := json.Marshal(out)
	if !strings.Contains(string(lb), `"host":"hooks.example.com"`) || !strings.Contains(string(lb), `"has_secret":true`) {
		t.Fatalf("list: %s", lb)
	}
	to, err := g.call(t, "notify.test", map[string]any{"name": "ops"})
	if err != nil || !to.(TestOut).Delivered || hits != 1 {
		t.Fatalf("test: %+v %v hits %d", to, err, hits)
	}
	// B5: the list says when each channel was last tried and last succeeded; a failed
	// send keeps the last success and records the try and the fixed reason.
	ls, _ := g.call(t, "notify.list", map[string]any{})
	for _, c := range ls.(ListOut).Channels {
		switch c.Name {
		case "ops":
			if c.LastAttemptAt == "" || c.LastSentAt != c.LastAttemptAt || c.LastError != "" {
				t.Fatalf("after a delivered test: %+v", c)
			}
		case "tg":
			if c.LastAttemptAt != "" || c.LastSentAt != "" {
				t.Fatalf("an untried channel has times: %+v", c)
			}
		}
	}
	g.st.W.Exec(`UPDATE notify_channels SET last_sent_at = last_sent_at - 60, last_attempt_at = last_attempt_at - 60 WHERE name = 'ops'`)
	g.ns.Record(context.Background(), 1, sendErr("the webhook answered HTTP 500"))
	ls, _ = g.call(t, "notify.list", map[string]any{})
	for _, c := range ls.(ListOut).Channels {
		if c.Name == "ops" && (c.LastSentAt == "" || c.LastAttemptAt == c.LastSentAt || c.LastError != "the webhook answered HTTP 500") {
			t.Fatalf("after a failed send: %+v", c)
		}
	}
	// keep_secret changes the public part only.
	if _, err := g.call(t, "notify.set", map[string]any{"name": "tg", "kind": "telegram", "chat_id": "@alerts_room", "keep_secret": true}); err != nil {
		t.Fatal(err)
	}
	chans, err := g.ns.Enabled(context.Background())
	if err != nil || len(chans) != 3 {
		t.Fatalf("enabled: %v %d", err, len(chans))
	}
	for _, c := range chans {
		if c.Name == "tg" && (c.Secret.BotToken != sentinelToken || c.Public.ChatID != "@alerts_room") {
			t.Fatalf("keep_secret: %+v", c.Public)
		}
	}
	// No secret in the list, the audit rows, the log or the database bytes outside the ciphertext.
	var dump strings.Builder
	rows, err := g.st.R.Query(`SELECT COALESCE(args_json, '') || COALESCE(error, '') FROM audit_log`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		dump.WriteString(s)
	}
	rows.Close()
	var cfgs strings.Builder
	cr, _ := g.st.R.Query(`SELECT config_json || COALESCE(last_error, '') FROM notify_channels`)
	for cr.Next() {
		var s string
		_ = cr.Scan(&s)
		cfgs.WriteString(s)
	}
	cr.Close()
	for _, where := range []string{string(lb), dump.String(), g.log.String(), cfgs.String()} {
		for _, sec := range []string{sentinelKey, sentinelToken, sentinelPass, "SECRET-PATH-SENTINEL"} {
			if strings.Contains(where, sec) {
				t.Fatalf("a secret leaked: %q in %q", sec, where)
			}
		}
	}
	if _, err := g.call(t, "notify.delete", map[string]any{"name": "ops"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.call(t, "notify.test", map[string]any{"name": "ops"}); err == nil {
		t.Fatal("a deleted channel was tested")
	}
}

// ---- urgency (plan 0018 E5): the zero value is loud ----

func TestTelegramSilentOnlyWhenQuiet(t *testing.T) {
	var body []byte
	s, _ := tlsSender(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
	}))
	s.telegramBase = "https://example.com"
	send := func(m Message) map[string]any {
		t.Helper()
		if err := s.Send(context.Background(), KindTelegram, Public{ChatID: "42"}, Secret{BotToken: sentinelToken}, m); err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if _, has := send(Message{})["disable_notification"]; has {
		t.Fatal("a plain Message{} went out silently: the zero value must be loud")
	}
	if got := send(Message{Quiet: true})["disable_notification"]; got != true {
		t.Fatalf("a quiet message: disable_notification = %v", got)
	}
}

func TestWebhookBodyHasNeedsAction(t *testing.T) {
	var body []byte
	s, _ := tlsSender(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { body, _ = io.ReadAll(r.Body) }))
	sec := Secret{URL: "https://example.com" + sentinelPath, SigningKey: sentinelKey}
	needs := func(m Message) bool {
		t.Helper()
		if err := s.Send(context.Background(), KindWebhook, Public{}, sec, m); err != nil {
			t.Fatal(err)
		}
		var raw map[string]any
		if err := json.Unmarshal(body, &raw); err != nil {
			t.Fatal(err)
		}
		v, ok := raw["needs_action"].(bool)
		if !ok {
			t.Fatalf("no needs_action in %s", body)
		}
		return v
	}
	if !needs(Message{Title: "t"}) {
		t.Fatal("a plain message must say needs_action true")
	}
	if needs(Message{Title: "t", Quiet: true}) {
		t.Fatal("a quiet message must say needs_action false")
	}
}

func TestEmailSubjectMarksAction(t *testing.T) {
	subject := func(m Message) string {
		t.Helper()
		f, pool := newFakeSMTP(t, true)
		addr := f.ln.Addr().String()
		s := &Sender{roots: pool, dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}}
		pub := Public{SMTPHost: "example.com", SMTPPort: 587, From: "sd@example.com", To: []string{"ops@example.com"}}
		if err := s.Send(context.Background(), KindEmail, pub, Secret{}, m); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, l := range strings.Split(f.data, "\n") {
			if strings.HasPrefix(l, "Subject:") {
				return strings.TrimSpace(l)
			}
		}
		t.Fatalf("no subject in %q", f.data)
		return ""
	}
	if got := subject(Message{Title: "Disk low"}); !strings.Contains(got, "[ServerDock, action needed] Disk low") {
		t.Fatalf("loud subject %q", got)
	}
	if got := subject(Message{Title: "Digest", Quiet: true}); strings.Contains(got, "action needed") || !strings.Contains(got, "[ServerDock] Digest") {
		t.Fatalf("quiet subject %q", got)
	}
}

// Plan 0026 B: thread and repeat fields.
func TestWebhookCarriesThreadAndRepeat(t *testing.T) {
	var body []byte
	s, _ := tlsSender(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { body, _ = io.ReadAll(r.Body) }))
	sec := Secret{URL: "https://example.com" + sentinelPath, SigningKey: sentinelKey}
	get := func(m Message) map[string]any {
		t.Helper()
		if err := s.Send(context.Background(), KindWebhook, Public{}, sec, m); err != nil {
			t.Fatal(err)
		}
		var raw map[string]any
		if err := json.Unmarshal(body, &raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	a := get(Message{Title: "t", Thread: ThreadID("disk_low:data"), Repeat: true})
	b := get(Message{Title: "t", Thread: ThreadID("high_cpu:1")})
	if a["thread"] == "" || a["thread"] == b["thread"] || a["repeat"] != true {
		t.Fatalf("thread/repeat: %v %v", a, b)
	}
	if _, ok := b["repeat"]; ok {
		t.Fatalf("repeat should be omitted when false: %v", b)
	}
	if a["thread"] != ThreadID("disk_low:data") || len(ThreadID("x")) != 24 {
		t.Fatal("thread is not the hash of the key")
	}
}

func TestEmailThreadHeaders(t *testing.T) {
	f, pool := newFakeSMTP(t, true)
	addr := f.ln.Addr().String()
	s := &Sender{roots: pool, dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}
	pub := Public{SMTPHost: "example.com", SMTPPort: 587, From: "sd@mail.example.com", To: []string{"ops@example.com"}}
	th := ThreadID("disk_low:secret-volume-name")
	if err := s.Send(context.Background(), KindEmail, pub, Secret{}, Message{Title: "Disk low", Thread: th}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	head := strings.SplitN(f.data, "\r\n\r\n", 2)[0]
	if !strings.Contains(head, "References: <sd-"+th+"@mail.example.com>") ||
		!strings.Contains(head, "In-Reply-To: <sd-"+th+"@mail.example.com>") ||
		!strings.Contains(head, "Message-ID: <sd-"+th+"-") {
		t.Fatalf("headers: %q", head)
	}
	if strings.Contains(head, "secret-volume-name") || strings.Contains(head, "disk_low") {
		t.Fatalf("the key leaked into the headers: %q", head)
	}
}
