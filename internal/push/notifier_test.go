package push

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

// Every kind of alert has its sentence: a new one without it fails here.
func TestEveryAlertKindHasItsText(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "../alerts/alerts.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	kinds := 0
	ast.Inspect(f, func(n ast.Node) bool {
		v, ok := n.(*ast.ValueSpec)
		if !ok || len(v.Names) != 1 || !strings.HasPrefix(v.Names[0].Name, "Kind") || len(v.Values) != 1 {
			return true
		}
		lit, ok := v.Values[0].(*ast.BasicLit)
		if !ok {
			return true
		}
		kind, _ := strconv.Unquote(lit.Value)
		kinds++
		if s, _, ok := text(kind); !ok || s == "" {
			t.Error("no push text for the kind", kind)
		}
		return true
	})
	if kinds < 30 {
		t.Fatal("only", kinds, "kinds were read")
	}
}

type notifierRig struct {
	n     *Notifier
	mu    sync.Mutex
	got   []string // the bodies that arrived
	at    time.Time
	calls atomic.Int32
}

// newNotifierRig has an administrator (device "names" shows app names) and a member.
func newNotifierRig(t *testing.T, answer func(path string, w http.ResponseWriter)) *notifierRig {
	t.Helper()
	g := &notifierRig{at: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	st := storetest.Open(t)
	box, _ := secretbox.New(bytes.Repeat([]byte{9}, 32))
	s, _ := service(t, func(w http.ResponseWriter, r *http.Request) {
		g.calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		var p struct{ Body, Tag string }
		if json.Unmarshal(bytes.TrimRight(decrypt(t, body), "\x00\x02"), &p) != nil || p.Tag != r.Header.Get("Topic") {
			t.Error("the payload cannot be read")
		}
		g.mu.Lock()
		g.got = append(g.got, strings.TrimPrefix(r.URL.Path, "/")+": "+p.Body)
		g.mu.Unlock()
		answer(r.URL.Path, w)
	})
	keys := &Keys{DB: st, Box: box}
	if _, err := keys.Ensure(context.Background(), g.at); err != nil {
		t.Fatal(err)
	}
	g.n = &Notifier{PanelHosts: []string{"panel.example.com"}, DB: st, Box: box, Keys: keys, Sender: s, Now: func() time.Time { g.mu.Lock(); defer g.mu.Unlock(); return g.at }}
	g.exec(t, `INSERT INTO users(id, username, scope, created_at) VALUES (1, 'ada', 'admin', 0), (2, 'mo', 'write', 0)`)
	return g
}

func (g *notifierRig) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := g.n.DB.W.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

func (g *notifierRig) subscribe(t *testing.T, user int, name, host string, names bool) {
	t.Helper()
	sub := Subscription{"https://" + host + "/" + name, rfcUAPublic, rfcAuth}
	id := (name + strings.Repeat("x", 24))[:24]
	sealed, err := g.n.Box.Seal(SubAAD(id), sub.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	provider, _ := sub.Check()
	g.exec(t, `INSERT INTO push_subscriptions(public_id, user_id, session_ref, endpoint_hash, sub_enc, provider, origin, label, show_names, created_at)
		VALUES (?, ?, 's', ?, ?, ?, 'https://panel.example.com', ?, ?, 0)`, id, user, []byte((name + strings.Repeat("h", 32))[:32]), sealed, provider, name, names)
}

func (g *notifierRig) device(t *testing.T, name string) (lastError string, ok, there bool) {
	t.Helper()
	var e sql.NullString
	var okAt sql.NullInt64
	err := g.n.DB.R.QueryRow(`SELECT last_error, last_ok_at FROM push_subscriptions WHERE label = ?`, name).Scan(&e, &okAt)
	if err == sql.ErrNoRows {
		return "", false, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return e.String, okAt.Valid, true
}

var deployFailed = alerts.Alert{Key: "deploy_failed:1", Kind: alerts.KindDeployFailed, ServiceRef: "shop/SECRET-MARKER", Title: "Deploy failed: SECRET-MARKER", Detail: "SECRET-MARKER log line"}

const host = "fcm.googleapis.com"

func TestWhatADeviceGets(t *testing.T) {
	g := newNotifierRig(t, func(_ string, w http.ResponseWriter) { w.WriteHeader(201) })
	g.subscribe(t, 1, "plain", host, false)
	g.subscribe(t, 2, "named", host, true)
	if !g.n.Push(context.Background(), deployFailed, "thread") {
		t.Fatal("not accepted")
	}
	got := strings.Join(g.got, "|")
	if !strings.Contains(got, "plain: A deploy failed") || strings.Contains(got, "plain: A deploy failed: ") || !strings.Contains(got, "named: Deploy failed: shop/SECRET-MARKER") || strings.Contains(got, "log line") {
		t.Fatal(got)
	}
	// A member gets the kinds about apps only.
	g.got = nil
	disk := alerts.Alert{Kind: alerts.KindDiskLow, ServiceRef: "shop/SECRET-MARKER"}
	if !g.n.Gets(context.Background(), alerts.KindDiskLow) || !g.n.Push(context.Background(), disk, "t") {
		t.Fatal("the administrator gets it")
	}
	if strings.Join(g.got, "|") != "plain: A server is low on disk space" {
		t.Fatal(g.got)
	}
	g.exec(t, `DELETE FROM push_subscriptions WHERE label = 'plain'`)
	if g.n.Gets(context.Background(), alerts.KindDiskLow) || !g.n.Gets(context.Background(), alerts.KindDeployFailed) {
		t.Fatal("a member's device counts for the member's kinds only")
	}
}

func TestWhatBecomesOfEachDevice(t *testing.T) {
	g := newNotifierRig(t, func(path string, w http.ResponseWriter) {
		w.WriteHeader(map[string]int{"/ok": 201, "/gone": 410, "/busy": 503, "/key": 403}[path])
	})
	for _, name := range []string{"ok", "gone", "busy", "key"} {
		g.subscribe(t, 1, name, host, false)
	}
	if !g.n.Push(context.Background(), deployFailed, "t") {
		t.Fatal("one accepted")
	}
	for name, want := range map[string]struct {
		err       string
		ok, there bool
	}{"ok": {"", true, true}, "gone": {"", false, false}, "busy": {"busy", false, true}, "key": {"rejected_key", false, true}} {
		if e, ok, there := g.device(t, name); e != want.err || ok != want.ok || there != want.there {
			t.Errorf("%s: %q %v %v", name, e, ok, there)
		}
	}
}

// A push service that does not answer is left alone for five minutes, then tried again;
// another one is not.
func TestAHangingServiceIsSkippedThenTriedAgain(t *testing.T) {
	stop := make(chan struct{})
	var hang atomic.Bool
	hang.Store(true)
	g := newNotifierRig(t, func(path string, w http.ResponseWriter) {
		if path == "/google" && hang.Load() {
			<-stop
		}
		w.WriteHeader(201)
	})
	defer close(stop)
	g.subscribe(t, 1, "google", host, false)
	g.subscribe(t, 1, "apple", "web.push.apple.com", false)
	push := func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		g.n.Push(ctx, deployFailed, "t")
	}
	push()
	if e, _, _ := g.device(t, "google"); e != "unreachable" {
		t.Fatal(e)
	}
	hang.Store(false)
	before := g.calls.Load()
	push()
	if g.calls.Load() != before+1 {
		t.Fatal("the skipped service was called", g.calls.Load()-before)
	}
	g.mu.Lock()
	g.at = g.at.Add(skipFor + time.Second)
	g.mu.Unlock()
	push()
	if e, ok, _ := g.device(t, "google"); e != "" || !ok {
		t.Fatal("not tried again", e)
	}
}

func TestNoKeyOrAnotherMasterKeySendsNothing(t *testing.T) {
	g := newNotifierRig(t, func(_ string, w http.ResponseWriter) { w.WriteHeader(201) })
	g.subscribe(t, 1, "ok", host, false)
	other, _ := secretbox.New(bytes.Repeat([]byte{8}, 32))
	g.n.Keys = &Keys{DB: g.n.DB, Box: other}
	if g.n.Push(context.Background(), deployFailed, "t") || g.calls.Load() != 0 {
		t.Fatal("sent without a key")
	}
}

// One push service hangs; the phones of another one still get the alert.
func TestOneHangingServiceLeavesTimeForTheOthers(t *testing.T) {
	stop := make(chan struct{})
	g := newNotifierRig(t, func(path string, w http.ResponseWriter) {
		if strings.HasPrefix(path, "/google") {
			<-stop
		}
		w.WriteHeader(201)
	})
	defer close(stop)
	for i := range atOnce {
		g.subscribe(t, 2, fmt.Sprintf("google%d", i), host, false)
	}
	g.subscribe(t, 1, "apple", "web.push.apple.com", false)
	if !g.n.Push(context.Background(), deployFailed, "t") {
		t.Fatal("the phone at the other service got nothing")
	}
	if e, ok, _ := g.device(t, "apple"); !ok || e != "" {
		t.Fatal(e)
	}
}

// The policy is read once for an alert, and a read that hangs is not held against a
// push service.
func TestThePolicyIsReadOncePerAlert(t *testing.T) {
	g := newNotifierRig(t, func(_ string, w http.ResponseWriter) { w.WriteHeader(201) })
	for i := range 6 {
		g.subscribe(t, 1, fmt.Sprintf("d%d", i), host, false)
	}
	var reads atomic.Int32
	g.n.Sender.dial = nil
	g.n.Sender.resolve = func(string) string { return "10.0.0.1:443" }
	g.n.Sender.Policy = func(context.Context) netpolicy.Policy { reads.Add(1); return netpolicy.Policy{} }
	g.n.Push(context.Background(), deployFailed, "t")
	if reads.Load() != 1 {
		t.Fatal(reads.Load(), "reads")
	}
	g.n.Sender.Policy = func(ctx context.Context) netpolicy.Policy { <-ctx.Done(); return netpolicy.Policy{} }
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	g.n.Push(ctx, deployFailed, "t")
	if g.n.skip(host) {
		t.Fatal("a service that was not asked is skipped")
	}
}

// The skip is per host: another host of the same service is still tried.
func TestOnlyTheHangingHostIsSkipped(t *testing.T) {
	stop := make(chan struct{})
	g := newNotifierRig(t, func(path string, w http.ResponseWriter) {
		if path == "/hangs" {
			<-stop
		}
		w.WriteHeader(201)
	})
	defer close(stop)
	g.subscribe(t, 2, "hangs", "gateway.push.apple.com", false)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	// A person's test neither sets the skip nor honours it.
	if o, found, err := g.n.Test(context.Background(), 2, "hangs"+strings.Repeat("x", 19)); err != nil || !found || o != Unreachable {
		t.Fatal(o, found, err)
	}
	if g.n.skip("gateway.push.apple.com") {
		t.Fatal("a test set the skip")
	}
	g.n.Push(ctx, deployFailed, "t")
	g.subscribe(t, 1, "admins", "web.push.apple.com", false)
	if g.n.skip("web.push.apple.com") || !g.n.Push(context.Background(), deployFailed, "t") {
		t.Fatal("the same service's other host got nothing")
	}
}

// Devices whose last push failed wait for the others.
func TestDevicesThatFailedComeLast(t *testing.T) {
	g := newNotifierRig(t, func(_ string, w http.ResponseWriter) { w.WriteHeader(201) })
	g.subscribe(t, 1, "first", host, false)
	g.subscribe(t, 1, "second", host, false)
	g.exec(t, `UPDATE push_subscriptions SET last_error = 'busy', last_error_at = 1, failing_since = 1 WHERE label = 'first'`)
	d, err := g.n.devices(context.Background(), alerts.KindDeployFailed)
	if err != nil || len(d) != 2 || !strings.HasPrefix(d[0].publicID, "second") {
		t.Fatal(d, err)
	}
}

func TestOnlyAddressesThePanelStillHasGetAlerts(t *testing.T) {
	g := newNotifierRig(t, func(_ string, w http.ResponseWriter) { w.WriteHeader(201) })
	g.n.PanelHosts = []string{"Tunnel.Example.com.", "cert.example.net"}
	g.exec(t, `INSERT INTO domains(name, kind, created_at) VALUES ('panel.example.com', 'panel', 'x')`)
	g.subscribe(t, 1, "d", host, false)
	for origin, want := range map[string]bool{
		"https://panel.example.com": true, "https://panel.example.com:8443": true, "https://panel.example.com.": true,
		"https://tunnel.example.com": true, "https://cert.example.net": true, "https://192.0.2.1:9443": true,
		"https://10.0.0.5": true, "https://[2001:db8::1]:9443": true, "https://localhost:9443": true,
		"https://old.example.com": false, "https://panel.example.com.evil.net": false,
	} {
		g.exec(t, `UPDATE push_subscriptions SET origin = ?`, origin)
		if got := g.n.Gets(context.Background(), alerts.KindDeployFailed); got != want {
			t.Errorf("%s: %v", origin, got)
		}
	}
	g.exec(t, `UPDATE push_subscriptions SET origin = 'https://panel.example.com'`)
	g.exec(t, `UPDATE users SET removed_at = 1, removed_name = 'ada', username = 'removed:1' WHERE id = 1`)
	if g.n.Gets(context.Background(), alerts.KindDeployFailed) {
		t.Fatal("a removed person's device still gets alerts")
	}
}
