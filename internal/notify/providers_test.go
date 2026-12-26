package notify

// Plan 0038 C: the five new kinds, what each sends, what each refuses, and that no
// secret ever comes back.

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

const (
	discordURL = "https://discord.com/api/webhooks/1/SECRET-DISCORD-SENTINEL"
	slackURL   = "https://hooks.slack.com/services/T/B/SECRET-SLACK-SENTINEL"
	ntfyToken  = "tk_SECRET-NTFY-SENTINEL"
	gotToken   = "SECRET-GOTIFY-SENTINEL"
	ntfyTopic  = "SECRET-TOPIC-SENTINEL"
	poToken    = "SENTINELpushoverapptoken000000"
	poUser     = "SENTINELpushoveruserkey0000000"
)

var providerCases = []struct {
	kind string
	pub  Public
	sec  Secret
}{
	{KindDiscord, Public{}, Secret{URL: discordURL}},
	{KindSlack, Public{}, Secret{URL: slackURL}},
	{KindNtfy, Public{Server: "https://example.com"}, Secret{Token: ntfyToken, Topic: ntfyTopic}},
	{KindGotify, Public{Server: "https://example.com/gotify"}, Secret{Token: gotToken}},
	{KindPushover, Public{}, Secret{Token: poToken, UserKey: poUser}},
}

type got struct {
	host, path, query string
	hdr               http.Header
	body              map[string]any
}

func TestProviderRequests(t *testing.T) {
	var last got
	s, _ := tlsSender(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		last = got{host: r.Host, path: r.URL.Path, query: r.URL.RawQuery, hdr: r.Header}
		_ = json.Unmarshal(b, &last.body)
	}))
	s.pushoverBase = "https://example.com/1/messages.json"
	m := Message{Kind: "deploy_failed", Title: "Deploy failed: <shop>&co", Text: "@everyone look"}
	for _, c := range providerCases {
		for _, quiet := range []bool{false, true} {
			last = got{}
			m.Quiet = quiet
			if urlKind(c.kind) { // on their own hosts: TestHookHostsAreSent
				continue
			}
			if err := s.Send(context.Background(), c.kind, c.pub, c.sec, m); err != nil {
				t.Fatalf("%s: %v", c.kind, err)
			}
			switch c.kind {
			case KindNtfy:
				want := 3.0
				if quiet {
					want = 2
				}
				if last.path != "/" || last.body["topic"] != ntfyTopic || last.body["priority"] != want || last.body["title"] != m.Title || last.body["message"] != m.Text || last.hdr.Get("Authorization") != "Bearer "+ntfyToken {
					t.Fatalf("ntfy quiet=%v: %+v", quiet, last)
				}
			case KindGotify:
				want := 5.0
				if quiet {
					want = 1
				}
				if last.path != "/gotify/message" || last.body["priority"] != want || last.hdr.Get("X-Gotify-Key") != gotToken || last.query != "" {
					t.Fatalf("gotify quiet=%v: %+v", quiet, last)
				}
			case KindPushover:
				want := 0.0
				if quiet {
					want = -1
				}
				if last.body["priority"] != want || last.body["token"] != poToken || last.body["user"] != poUser {
					t.Fatalf("pushover quiet=%v: %+v", quiet, last)
				}
			}
		}
	}
}

// Discord and Slack are checked to be on their own host, so their requests are read
// from a server whose certificate carries those names.
func TestHookHostsAreSent(t *testing.T) {
	var last got
	s := namedTLSSender(t, []string{discordHost, slackHost}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		last = got{host: r.Host, path: r.URL.Path, query: r.URL.RawQuery}
		_ = json.Unmarshal(b, &last.body)
	}))
	long := strings.Repeat("é", 3000)
	for _, quiet := range []bool{false, true} {
		if err := s.Send(context.Background(), KindDiscord, Public{}, Secret{URL: discordURL}, Message{Title: "t", Text: long, Quiet: quiet}); err != nil {
			t.Fatal(err)
		}
		am, _ := last.body["allowed_mentions"].(map[string]any)
		parse, ok := am["parse"].([]any)
		flags, hasFlags := last.body["flags"]
		if last.host != discordHost || last.query != "wait=true" || !ok || len(parse) != 0 || len(last.body["content"].(string)) > 2000 {
			t.Fatalf("discord: %+v", last)
		}
		if hasFlags != quiet || (quiet && flags != 4096.0) {
			t.Fatalf("discord quiet=%v: flags %v", quiet, flags)
		}
	}
	if err := s.Send(context.Background(), KindSlack, Public{}, Secret{URL: slackURL}, Message{Title: "a <!channel> & b", Text: "x>y"}); err != nil {
		t.Fatal(err)
	}
	if last.host != slackHost || last.body["text"] != "a &lt;!channel&gt; &amp; b\n\nx&gt;y" || len(last.body) != 1 {
		t.Fatalf("slack: %+v", last)
	}
}

func TestProviderValidation(t *testing.T) {
	ok := func(kind string, pub Public, sec Secret) error { return Validate(kind, pub, sec, true) }
	for _, c := range providerCases {
		if err := ok(c.kind, c.pub, c.sec); err != nil {
			t.Errorf("%s refused: %v", c.kind, err)
		}
	}
	if err := ok(KindNtfy, Public{Server: "https://ntfy.sh"}, Secret{Topic: "a_b-1"}); err != nil {
		t.Errorf("ntfy without a token: %v", err)
	}
	bad := []struct {
		kind string
		pub  Public
		sec  Secret
	}{
		{KindDiscord, Public{}, Secret{URL: "http://discord.com/api/webhooks/1/SECRET"}},
		{KindDiscord, Public{}, Secret{URL: "https://discord.com.evil.example/SECRET"}},
		{KindDiscord, Public{}, Secret{URL: "https://evil.example/discord.com/SECRET"}},
		{KindDiscord, Public{}, Secret{URL: "https://ptb.discord.com/SECRET"}},
		{KindDiscord, Public{}, Secret{URL: "https://discord.com@evil.example/SECRET"}},
		{KindDiscord, Public{}, Secret{URL: "https://discord.com:8443/SECRET"}},
		{KindDiscord, Public{}, Secret{URL: "https://discord.com./SECRET"}},
		{KindDiscord, Public{}, Secret{URL: slackURL}},
		{KindSlack, Public{}, Secret{URL: discordURL}},
		{KindSlack, Public{}, Secret{URL: "https://slack.com/SECRET"}},
		{KindSlack, Public{}, Secret{URL: "https://hooks.slac\u212a.com/SECRET"}}, // the Kelvin sign lowercases to k
		{KindNtfy, Public{Server: "http://ntfy.example.com"}, Secret{Topic: "a"}},
		{KindNtfy, Public{Server: "https://ntfy.example.com/sub"}, Secret{Topic: "a"}},
		{KindNtfy, Public{Server: "https://u:SECRET@ntfy.example.com"}, Secret{Topic: "a"}},
		{KindNtfy, Public{Server: "https://ntfy.example.com?auth=SECRET"}, Secret{Topic: "a"}},
		{KindNtfy, Public{Server: "https://ntfy.example.com#f"}, Secret{Topic: "a"}},
		{KindNtfy, Public{Server: "https://ntfy.example.com"}, Secret{Topic: "a/b"}},
		{KindNtfy, Public{Server: "https://ntfy.example.com"}, Secret{}},
		{KindNtfy, Public{Server: "https://ntfy.example.com"}, Secret{Topic: "a", Token: "SECRET with space"}},
		{KindGotify, Public{Server: "https://g.example.com"}, Secret{}},
		{KindGotify, Public{Server: "https://g.example.com?token=SECRET"}, Secret{Token: gotToken}},
		{KindGotify, Public{}, Secret{Token: gotToken}},
		{KindPushover, Public{}, Secret{Token: poToken}},
		{KindPushover, Public{}, Secret{Token: "SECRET", UserKey: poUser}},
	}
	for i, c := range bad {
		err := ok(c.kind, c.pub, c.sec)
		if err == nil {
			t.Errorf("case %d (%s): accepted", i, c.kind)
		} else if strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "SENTINEL") {
			t.Errorf("case %d: the error echoes a secret: %v", i, err)
		}
	}
}

func TestProviderFailuresNameNoSecret(t *testing.T) {
	check := func(what string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: no error", what)
		}
		for _, sec := range []string{"SENTINEL", "SECRET", "https://"} {
			if strings.Contains(err.Error(), sec) {
				t.Fatalf("%s: the error quotes a secret: %v", what, err)
			}
		}
	}
	for _, status := range []int{302, 400, 401, 429, 500} {
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "https://example.com/again")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, r.URL.String()+r.Header.Get("Authorization")) // a server that echoes
		})
		s := namedTLSSender(t, []string{discordHost, slackHost, "example.com"}, h)
		s.pushoverBase = "https://example.com/1/messages.json"
		for _, c := range providerCases {
			check(c.kind, s.Send(context.Background(), c.kind, c.pub, c.sec, Message{Title: "t"}))
		}
	}
	// A connection that fails: Go's url.Error quotes the URL, which must not come through.
	down := &Sender{dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Err: io.EOF}
	}}
	// The network policy refuses a private address for every kind, whatever the name says.
	private := &Sender{Policy: func(context.Context) netpolicy.Policy { return netpolicy.Policy{} }}
	for _, c := range providerCases {
		check(c.kind+" down", down.Send(context.Background(), c.kind, c.pub, c.sec, Message{Title: "t"}))
		if serverKind(c.kind) {
			pub := c.pub
			pub.Server = "https://127.0.0.1"
			err := private.Send(context.Background(), c.kind, pub, c.sec, Message{Title: "t"})
			if err == nil || !strings.Contains(err.Error(), "public address") {
				t.Fatalf("%s on loopback: %v", c.kind, err)
			}
		}
	}
}

func TestProviderChannelsSaveAndKeepSecrets(t *testing.T) {
	g, a := deliveryRig(t)
	sets := []map[string]any{
		{"name": "dc", "kind": "discord", "url": discordURL},
		{"name": "sl", "kind": "slack", "url": slackURL},
		{"name": "nt", "kind": "ntfy", "server": "https://push.example.com/", "topic": ntfyTopic, "token": ntfyToken},
		{"name": "go", "kind": "gotify", "server": "https://push.example.com/g", "token": gotToken},
		{"name": "po", "kind": "pushover", "token": poToken, "user_key": poUser},
	}
	for _, in := range sets {
		if _, err := g.call(t, "notify.set", in); err != nil {
			t.Fatalf("%v: %v", in["name"], err)
		}
	}
	out, err := g.call(t, "notify.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	lb, _ := json.Marshal(out)
	for _, want := range []string{`"host":"discord.com"`, `"host":"hooks.slack.com"`, `"server":"https://push.example.com"`} {
		if !strings.Contains(string(lb), want) {
			t.Fatalf("list lacks %s: %s", want, lb)
		}
	}
	var dump strings.Builder
	dump.Write(lb)
	rows, err := g.st.R.Query(`SELECT COALESCE(args_json, '') || COALESCE(error, '') FROM audit_log
		UNION ALL SELECT config_json || COALESCE(last_error, '') FROM notify_channels`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		dump.WriteString(s)
	}
	_ = rows.Close()
	dump.WriteString(g.log.String())
	if strings.Contains(dump.String(), "SENTINEL-") || strings.Contains(dump.String(), "SECRET") || strings.Contains(dump.String(), "SENTINELpushover") {
		t.Fatalf("a secret leaked: %s", dump.String())
	}

	// keep_secret keeps the host, and saving the same values again weakens nothing.
	a.calls = nil
	for _, in := range []map[string]any{
		{"name": "dc", "kind": "discord", "keep_secret": true},
		{"name": "nt", "kind": "ntfy", "server": "https://push.example.com", "keep_secret": true},
		{"name": "po", "kind": "pushover", "keep_secret": true},
	} {
		if _, err := g.call(t, "notify.set", in); err != nil {
			t.Fatalf("%v: %v", in["name"], err)
		}
	}
	if len(a.calls) != 0 {
		t.Fatalf("unchanged channels announced: %v", a.calls)
	}
	chans, _ := g.ns.Enabled(context.Background())
	i := slices.IndexFunc(chans, func(c Channel) bool { return c.Name == "dc" })
	if chans[i].Public.Host != "discord.com" || chans[i].Secret.URL != discordURL {
		t.Fatalf("keep_secret: %+v", chans[i].Public)
	}

	// A saved secret is never sent to another server, even one that cannot be opened now.
	moved := func() {
		t.Helper()
		for name, kind := range map[string]string{"nt": "ntfy", "go": "gotify"} {
			in := map[string]any{"name": name, "kind": kind, "server": "https://push2.example.com", "keep_secret": true}
			if _, err := g.call(t, "notify.set", in); err == nil || !strings.Contains(err.Error(), "server changed") {
				t.Fatalf("%s moved with its secret: %v", kind, err)
			}
		}
	}
	moved()
	var sealed []byte
	if err := g.st.R.QueryRow(`SELECT secret FROM notify_channels WHERE name = 'go'`).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if _, err := g.st.W.Exec(`UPDATE notify_channels SET secret = x'0102' WHERE name IN ('nt', 'go')`); err != nil {
		t.Fatal(err)
	}
	moved()
	if _, err := g.st.W.Exec(`UPDATE notify_channels SET secret = ? WHERE name = 'go'`, sealed); err != nil {
		t.Fatal(err)
	}
	// A new topic is another destination: announced.
	a.calls = nil
	if _, err := g.call(t, "notify.set", map[string]any{"name": "nt", "kind": "ntfy", "server": "https://push.example.com", "topic": ntfyTopic + "-1", "token": ntfyToken}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.call(t, "notify.set", map[string]any{"name": "nt", "kind": "ntfy", "server": "https://push.example.com", "topic": ntfyTopic + "-2", "token": ntfyToken}); err != nil {
		t.Fatal(err)
	}
	if len(a.calls) == 0 || !strings.Contains(a.calls[len(a.calls)-1], "another destination") {
		t.Fatalf("new topic: %v", a.calls)
	}

	refused := []struct {
		in   map[string]any
		want string
	}{
		{map[string]any{"name": "x", "kind": "discord", "url": discordURL, "signing_key": sentinelKey}, "takes url only"},
		{map[string]any{"name": "x", "kind": "slack", "url": slackURL, "token": "a-token"}, "takes url only"},
		{map[string]any{"name": "x", "kind": "ntfy", "server": "https://push.example.com", "topic": "a-topic", "url": discordURL}, "server, topic and token only"},
		{map[string]any{"name": "x", "kind": "gotify", "server": "https://push.example.com", "token": "a-token", "topic": "a-topic"}, "server and token only"},
		{map[string]any{"name": "x", "kind": "pushover", "token": poToken, "user_key": poUser, "server": "https://push.example.com"}, "token and user_key only"},
		{map[string]any{"name": "x", "kind": "webhook", "url": "https://hooks.example.com/x", "signing_key": sentinelKey, "token": "a-token"}, "url and signing_key only"},
		{map[string]any{"name": "x", "kind": "ntfy", "server": "https://lan.example.com", "topic": "a-topic"}, "public address"},
		{map[string]any{"name": "x", "kind": "gotify", "server": "https://lan.example.com", "token": "a-token"}, "public address"},
		{map[string]any{"name": "x", "kind": "gotify", "server": "https://127.0.0.1", "token": "a-token"}, "public address"},
		{map[string]any{"name": "x", "kind": "gotify", "server": "https://nowhere.example.com", "token": "a-token"}, "could not be looked up"},
		{map[string]any{"name": "x", "kind": "sms"}, "kind must be"},
	}
	for _, c := range refused {
		if _, err := g.call(t, "notify.set", c.in); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%v: %v", c.in, err)
		}
	}
}

// ---- routing: narrowing a channel is a weakening change ----

func TestProjectsNarrowingIsAnnouncedAndStored(t *testing.T) {
	g, a := deliveryRig(t)
	exec := func(q string) {
		t.Helper()
		if _, err := g.st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 't'), (2, 'blog', 't'), (3, 'docs', 't')`)
	set := func(projects ...string) error {
		_, err := g.call(t, "notify.set", map[string]any{"name": "tg", "kind": "telegram", "keep_secret": true, "chat_id": "-100123", "projects": projects})
		return err
	}
	channel := func() (scope []int64, names []string) {
		t.Helper()
		chans, err := g.ns.Enabled(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		out, err := g.call(t, "notify.list", map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range out.(ListOut).Channels {
			if c.Name == "tg" {
				names = c.Projects
			}
		}
		return chans[slices.IndexFunc(chans, func(c Channel) bool { return c.Name == "tg" })].Projects, names
	}
	step := func(what string, announced bool, projects ...string) {
		t.Helper()
		a.calls = nil
		if err := set(projects...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if (len(a.calls) == 1) != announced || (announced && !strings.Contains(a.calls[0], "limited to fewer projects")) {
			t.Fatalf("%s: announced %v", what, a.calls)
		}
	}
	step("everything to two projects", true, "shop", "blog", "SHOP")
	if ids, names := channel(); !slices.Equal(ids, []int64{1, 2}) || !slices.Equal(names, []string{"shop", "blog"}) {
		t.Fatalf("stored %v %v", ids, names)
	}
	step("one more project", false, "shop", "blog", "docs")
	step("one project fewer", true, "shop", "docs")
	step("one swapped for another", true, "shop", "blog")
	step("back to everything", false)
	if ids, names := channel(); ids != nil || names != nil {
		t.Fatalf("everything: %v %v", ids, names)
	}
	var stored any
	if err := g.st.R.QueryRow(`SELECT projects_json FROM notify_channels WHERE name = 'tg'`).Scan(&stored); err != nil || stored != nil {
		t.Fatalf("projects_json %v %v", stored, err)
	}

	step("to one project", true, "shop")
	if err := set("nosuch"); err == nil || !strings.Contains(err.Error(), "no project nosuch") {
		t.Fatalf("unknown project: %v", err)
	}
	// All its projects deleted: it stays limited and gets no app's alerts, so naming one
	// again takes nothing away (plan 0047 F1).
	exec(`DELETE FROM projects WHERE id = 1`)
	if ids, names := channel(); ids != nil || names != nil {
		t.Fatalf("after the delete: %v %v", ids, names)
	}
	step("a project again", false, "blog")

	// A disabled channel delivers nothing, so narrowing it announces nothing.
	a.calls = nil
	if _, err := g.call(t, "notify.set", map[string]any{"name": "ops", "kind": "webhook", "keep_secret": true, "disabled": true}); err != nil {
		t.Fatal(err)
	}
	a.calls = nil
	if _, err := g.call(t, "notify.set", map[string]any{"name": "ops", "kind": "webhook", "keep_secret": true, "disabled": true, "projects": []string{"blog"}}); err != nil || len(a.calls) != 0 {
		t.Fatalf("disabled: %v %v", err, a.calls)
	}
}

func TestChannelGets(t *testing.T) {
	all, one := Channel{}, Channel{Projects: []int64{1}}
	for _, c := range []struct {
		ch    Channel
		about []int64
		want  bool
	}{
		{all, nil, true}, {all, []int64{2}, true}, {one, nil, true}, {one, []int64{1}, true}, {one, []int64{2}, false}, {one, []int64{2, 1}, true},
	} {
		if c.ch.Gets(c.about, nil) != c.want {
			t.Errorf("%v gets %v: want %v", c.ch.Projects, c.about, c.want)
		}
	}
}

// namedTLSSender is tlsSender with a certificate of its own for the given names.
func namedTLSSender(t *testing.T, names []string, h http.Handler) *Sender {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: names, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(h)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	addr := srv.Listener.Addr().String()
	return &Sender{roots: pool, dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}
}

// The ntfy topic is a secret: not in the list, the audit row or the plain columns.
func TestNtfyTopicIsNeverShown(t *testing.T) {
	g := newRig(t, &Sender{})
	if _, err := g.call(t, "notify.set", map[string]any{"name": "nt", "kind": "ntfy", "server": "https://push.example.com", "topic": ntfyTopic}); err != nil {
		t.Fatal(err)
	}
	out, err := g.call(t, "notify.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	lb, _ := json.Marshal(out)
	var args, cfg string
	if err := g.st.R.QueryRow(`SELECT args_json FROM audit_log WHERE action = 'notify.set'`).Scan(&args); err != nil {
		t.Fatal(err)
	}
	if err := g.st.R.QueryRow(`SELECT config_json FROM notify_channels`).Scan(&cfg); err != nil {
		t.Fatal(err)
	}
	for _, where := range []string{string(lb), args, cfg, g.log.String()} {
		if strings.Contains(where, ntfyTopic) {
			t.Fatalf("the topic is shown: %s", where)
		}
	}
	chans, err := g.ns.Enabled(context.Background())
	if err != nil || len(chans) != 1 || chans[0].Secret.Topic != ntfyTopic || !slices.Contains(chans[0].Secret.Values(), ntfyTopic) {
		t.Fatalf("%v %v", err, chans)
	}
}

// Plan 0047 F1: apps beside projects. A list that was set keeps a channel limited, whatever
// still exists of it and whether it can be read.
func TestAChannelsApps(t *testing.T) {
	g, a := deliveryRig(t)
	exec := func(q string) {
		t.Helper()
		if _, err := g.st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 't')`)
	exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (5, 1, 'api', 'i', 'running', 60, 3, 'stop_first', 10, 10, 't', 't'), (6, 1, 'web', 'i', 'running', 60, 3, 'stop_first', 10, 10, 't', 't')`)
	set := func(more map[string]any) error {
		in := map[string]any{"name": "tg", "kind": "telegram", "keep_secret": true, "chat_id": "-100123"}
		for k, v := range more {
			in[k] = v
		}
		a.calls = nil
		_, err := g.call(t, "notify.set", in)
		return err
	}
	read := func() (Channel, ChannelOut) {
		t.Helper()
		chans, err := g.ns.Enabled(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		out, err := g.call(t, "notify.list", map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		i := func(n string) bool { return n == "tg" }
		return chans[slices.IndexFunc(chans, func(c Channel) bool { return i(c.Name) })],
			out.(ListOut).Channels[slices.IndexFunc(out.(ListOut).Channels, func(c ChannelOut) bool { return i(c.Name) })]
	}
	// One app: a weakening, announced.
	if err := set(map[string]any{"apps": []string{"shop/web", "shop/api", "shop/web"}}); err != nil || len(a.calls) != 1 || !strings.Contains(a.calls[0], "fewer projects or apps") {
		t.Fatalf("%v %v", err, a.calls)
	}
	c, o := read()
	if !slices.Equal(c.Services, []int64{5, 6}) || c.Everything() || !o.Limited || !slices.Equal(o.Apps, []string{"shop/api", "shop/web"}) {
		t.Fatalf("%+v %+v", c, o)
	}
	if err := set(map[string]any{"apps": []string{"shop/api"}}); err != nil || len(a.calls) != 1 {
		t.Fatalf("one app fewer: %v %v", err, a.calls)
	}
	if err := set(map[string]any{"apps": []string{"shop/nosuch"}}); err == nil || !strings.Contains(err.Error(), "no app shop/nosuch") {
		t.Fatalf("unknown app: %v", err)
	}
	if err := (SetIn{Name: "tg", Apps: []string{"shop"}}).Validate(); err == nil {
		t.Error("an app without its project was accepted")
	}
	// Its apps deleted, and a list that cannot be read: limited, and the list says so.
	for _, q := range []string{`DELETE FROM services`, `UPDATE notify_channels SET services_json = '"x"' WHERE name = 'tg'`} {
		exec(q)
		c, o = read()
		if c.Everything() || c.Gets([]int64{1}, []int64{5}) || !c.Gets(nil, nil) || !o.Limited || o.Apps != nil || o.Projects != nil {
			t.Fatalf("after %s: %+v %+v", q, c, o)
		}
	}
	if err := set(nil); err != nil || len(a.calls) != 0 {
		t.Fatalf("back to everything: %v %v", err, a.calls)
	}
	if c, o = read(); !c.Everything() || o.Limited {
		t.Fatalf("%+v %+v", c, o)
	}
}
