package api

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/limits"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
)

// serveFixture serves the fixture's handler on a real socket, as the server runs it: only
// there can a body arrive long after its headers.
func serveFixture(t *testing.T, h http.Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	// Go keeps a refused request's connection for half a second, and looks at it twice a second.
	go func() { served <- Serve(ctx, ln, h, 10*time.Second) }()
	t.Cleanup(func() {
		stop()
		if err := <-served; err != nil {
			t.Error(err)
		}
	})
	return ln.Addr().String()
}

// held is a request whose headers and first byte have been sent.
type held struct {
	t    *testing.T
	conn net.Conn
	rest string
}

func hold(t *testing.T, addr, path, body string, c restCred) *held {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	head := "POST " + path + " HTTP/1.1\r\nHost: 127.0.0.1:8443\r\nContent-Type: application/json\r\nAccept: application/json, text/event-stream\r\n"
	if c.session != "" {
		head += "Origin: https://127.0.0.1:8443\r\nCookie: " + SessionCookie + "=" + c.session + "\r\n" + CSRFHeader + ": " + CSRFToken(c.session) + "\r\n"
	}
	for k, v := range c.headers {
		head += k + ": " + v + "\r\n"
	}
	if c.token != "" {
		head += "Authorization: Bearer " + c.token + "\r\n"
	}
	if _, err := io.WriteString(conn, head+fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body[:1])); err != nil {
		t.Fatal(err)
	}
	return &held{t: t, conn: conn, rest: body[1:]}
}

func (h *held) answer() (int, string) {
	h.t.Helper()
	res, err := http.ReadResponse(bufio.NewReader(h.conn), nil)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func (h *held) finish() (int, string) {
	h.t.Helper()
	if _, err := io.WriteString(h.conn, h.rest); err != nil {
		h.t.Fatal(err)
	}
	return h.answer()
}

// The client decides when a body ends. A request opened before its session or token was
// revoked, and finished after, runs nothing.
func TestARequestHeldOpenDoesNotOutliveItsCredential(t *testing.T) {
	f := newFixture(t, true)
	reached := make(chan struct{}, 1)
	addr := serveFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The body is first read after the credential was checked for the first time.
		r.Body = &signalBody{ReadCloser: r.Body, at: reached}
		f.h.ServeHTTP(w, r)
	}))
	token := f.tokens["token admin"]
	for _, c := range []struct {
		name, path, body string
		cred             func() restCred
		revoke           string
	}{
		{"a session, an action", actionPath("t.write"), `{}`, func() restCred { return restCred{session: f.freshSession()} }, `DELETE FROM sessions`},
		{"a token, an action", actionPath("t.write"), `{}`, func() restCred { return restCred{token: token} }, `UPDATE api_tokens SET revoked_at = 1`},
		{"a session, a new code", "/api/v1/auth/reauth", `{"code":"123456"}`, func() restCred { return restCred{session: f.freshSession()} }, `DELETE FROM sessions`},
	} {
		cred := c.cred()
		// The control: without a revocation the held request does what it asks.
		if c.path == actionPath("t.write") {
			h := hold(t, addr, c.path, c.body, cred)
			wait(t, reached)
			before := cellRuns.Load()
			if code, body := h.finish(); code != 200 || cellRuns.Load() != before+1 {
				t.Fatalf("%s: not revoked: %d %s", c.name, code, body)
			}
		}
		h := hold(t, addr, c.path, c.body, cred)
		wait(t, reached)
		if _, err := f.st.W.Exec(c.revoke); err != nil {
			t.Fatal(err)
		}
		before := cellRuns.Load()
		code, body := h.finish()
		if code != 401 || cellRuns.Load() != before {
			t.Errorf("%s: %d %s (%d runs)", c.name, code, body, cellRuns.Load()-before)
		}
	}
}

// What the actor may do is also read after the body: a role taken away in between counts.
func TestARequestHeldOpenHasTheRoleOfItsEnd(t *testing.T) {
	f := newFixture(t, true)
	reached := make(chan struct{}, 1)
	addr := serveFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = &signalBody{ReadCloser: r.Body, at: reached}
		f.h.ServeHTTP(w, r)
	}))
	h := hold(t, addr, actionPath("t.admin_mutate"), `{}`, restCred{session: f.freshSession()})
	wait(t, reached)
	if _, err := f.st.W.Exec(`UPDATE users SET scope = 'write'`); err != nil {
		t.Fatal(err)
	}
	if code, body := h.finish(); code != 403 {
		t.Errorf("%d %s", code, body)
	}
}

func wait(t *testing.T, c <-chan struct{}) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(10 * time.Second):
		t.Fatal("the body was never read")
	}
}

type signalBody struct {
	io.ReadCloser
	at   chan struct{}
	done bool
}

func (b *signalBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if !b.done {
		b.done = true
		b.at <- struct{}{}
	}
	return n, err
}

// A body that never ends is given up, with a credential and without one; and the limit ends
// with the body: work that takes longer is not cut off.
func TestABodyHasATimeLimitAndTheWorkAfterItHasNone(t *testing.T) {
	f := newFixture(t, true)
	f.srv.bodyTime = 400 * time.Millisecond
	addr := serveFixture(t, f.h)
	if code, body := hold(t, addr, actionPath("t.write"), `{}`, restCred{session: f.freshSession()}).answer(); code != 408 {
		t.Errorf("with a session: %d %s", code, body)
	}
	if code, body := hold(t, addr, "/api/v1/auth/login", `{"email":"a@b.example","password":"x"}`, restCred{}).answer(); code != 408 {
		t.Errorf("without a credential: %d %s", code, body)
	}
	for i := 0; heldPlaces(f.srv.openBodies) != 0; i++ { // it gave its place back
		if i == 500 {
			t.Fatal("a request that was too slow keeps its place")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, kind := range []PrincipalKind{SessionPrincipal, Anonymous} {
		cut := make(chan error, 1)
		slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, err := io.ReadAll(r.Body)
			if err != nil || string(b) != `{"a":1}` {
				t.Errorf("the body: %q, %v", b, err)
			}
			select {
			case <-r.Context().Done():
				cut <- r.Context().Err()
			case <-time.After(3 * f.srv.bodyTime):
				cut <- nil
			}
		})
		rt := Route{Method: "POST", Pattern: "/x", Auth: Public, Handler: slow}
		if kind == SessionPrincipal {
			rt.Auth = SessionOrToken
		}
		at := serveFixture(t, f.srv.wrap(rt))
		if code, body := hold(t, at, "/x", `{"a":1}`, restCred{session: f.freshSession()}).finish(); code != 200 {
			t.Errorf("kind %v: %d %s", kind, code, body)
		}
		if err := <-cut; err != nil {
			t.Errorf("kind %v: the work was cut off: %v", kind, err)
		}
	}
}

// Every route still refuses a body that is too large in its own words, and none is given more
// than a little over its own limit.
func TestABodyTooLargeIsRefusedByItsRoute(t *testing.T) {
	f := newFixture(t, true)
	for _, n := range []int{actions.MaxInputBytes + 1, smallBody - 1, smallBody, smallBody + 1, MaxBodyBytes} {
		r := f.rest("POST", actionPath("t.write"), `{"pass":"`+strings.Repeat("x", n-len(`{"pass":""}`))+`"}`, restCred{session: f.freshSession()})
		if r.Code != 400 || !strings.Contains(r.Raw, "larger than 65536 bytes") {
			t.Errorf("%d bytes: %d %.200s", n, r.Code, r.Raw)
		}
	}
}

// Without a credential, one address holds a limited number of requests open, and fewer large deliveries;
// another address is not kept out by it, and a place is free again when its request ends.
func TestStrangersCannotHoldThePanelsMemoryOrConnections(t *testing.T) {
	f := newFixture(t, true)
	f.srv.cfg.Hooks = &fakeHooks{}
	client := "198.51.100.1"
	addr := serveFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = r.Header.Get("X-Test-From") + ":1"
		f.h.ServeHTTP(w, r)
	}))
	login, delivery := `{"username":"nobody","password":"x"}`, strings.Repeat("x", smallDelivery+1)
	open := func(path, body string) *held {
		return hold(t, addr, path, body, restCred{headers: map[string]string{"X-Test-From": client}})
	}
	occupied := func(p *places, n int) {
		t.Helper()
		for i := 0; ; i++ {
			taken := heldPlaces(p)
			if taken == n {
				return
			}
			if i == 1000 {
				t.Fatalf("%d places are taken, not %d", taken, n)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	for _, c := range []struct {
		path, body string
		p          *places
		n          int
	}{{"/api/v1/auth/login", login, f.srv.openBodies, openBodiesPerClient}, {"/api/v1/hooks/abc", delivery, f.srv.largeDeliveries, largeDeliveriesPerClient}} {
		client = "198.51.100.1"
		var waiting []*held
		for range c.n {
			waiting = append(waiting, open(c.path, c.body))
		}
		occupied(c.p, c.n)
		if code, body := open(c.path, c.body).answer(); code != 429 {
			t.Errorf("%s: one too many: %d %s", c.path, code, body)
		}
		client = "198.51.100.2"
		if code, body := open(c.path, c.body).finish(); code == 429 {
			t.Errorf("%s: another address: %d %s", c.path, code, body)
		}
		client = "198.51.100.1"
		if code, body := waiting[0].finish(); code == 429 {
			t.Errorf("%s: a held request: %d %s", c.path, code, body)
		}
		occupied(c.p, c.n-1)
		if code, body := open(c.path, c.body).finish(); code == 429 {
			t.Errorf("%s: after a place was free: %d %s", c.path, code, body)
		}
		for _, h := range waiting[1:] {
			h.conn.Close()
		}
		occupied(c.p, 0)
	}
	// Bodies that hold every place make room for one that comes: the oldest is cut off.
	f.srv.largeDeliveries.slow = 50 * time.Millisecond
	var slow []*held
	for i := range largeDeliveries {
		client = fmt.Sprintf("198.51.100.%d", 10+i/largeDeliveriesPerClient)
		slow = append(slow, open("/api/v1/hooks/abc", delivery))
		occupied(f.srv.largeDeliveries, i+1)
	}
	client = "198.51.100.9"
	time.Sleep(2 * f.srv.largeDeliveries.slow)
	if code, body := open("/api/v1/hooks/abc", delivery).finish(); code != 401 { // taken, and its signature is wrong
		t.Errorf("a delivery while strangers hold every place: %d %s", code, body)
	}
	if code, body := slow[0].answer(); code != 408 {
		t.Errorf("the oldest held one: %d %s", code, body)
	}
}

// A client that keeps opening deliveries it does not finish is stopped like one that guesses.
func TestUnfinishedDeliveriesStopTheirSender(t *testing.T) {
	f := newFixture(t, true)
	f.srv.cfg.Hooks = &fakeHooks{}
	addr := serveFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = "198.51.100.1:1" // the limits leave the server's own addresses alone
		f.h.ServeHTTP(w, r)
	}))
	f.srv.bodyTime = 20 * time.Millisecond
	f.srv.badTokens = limits.NewKeyed(5, 10, 0, nil) // the server's own limit; the fixture has none
	for i := range 40 {
		if code, _ := hold(t, addr, "/api/v1/hooks/abc", strings.Repeat("x", smallDelivery+1), restCred{}).answer(); code == 429 {
			if i < 5 {
				t.Errorf("stopped after only %d", i)
			}
			return
		}
	}
	t.Error("40 unfinished deliveries, and the sender is not stopped")
}

// workingHooks holds a delivery that has arrived until work closes, and says how it went.
type workingHooks struct {
	fakeHooks
	started chan struct{}
	work    chan struct{}
}

func (h *workingHooks) Generic(ctx context.Context, _ string, _ http.Header, _ []byte) ([]webhook.Call, error) {
	h.started <- struct{}{}
	<-h.work
	time.Sleep(50 * time.Millisecond) // a cut reaches the request's context a moment later
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return nil, webhook.Ignored("nothing to start")
}

// The places are taken by deliveries whose bodies are there and which are being worked on: a new
// one is refused, and says so in the log, instead of cutting one off.
func TestADeliveryThatArrivedIsNotCutOff(t *testing.T) {
	for name, body := range map[string]string{"small": "xx", "large": strings.Repeat("x", smallDelivery+1)} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, true)
			h := &workingHooks{started: make(chan struct{}, 2), work: make(chan struct{})}
			f.srv.cfg.Hooks = h
			var out lockedBuffer
			f.srv.log = slog.New(slog.NewTextHandler(&out, nil))
			full := newPlaces(1, 1)
			full.slow = 0
			if name == "small" {
				f.srv.openBodies = full
			} else {
				f.srv.largeDeliveries = full
			}
			addr := serveFixture(t, f.h)
			first := hold(t, addr, "/api/v1/hooks/abc", body, restCred{})
			if _, err := io.WriteString(first.conn, first.rest); err != nil {
				t.Fatal(err)
			}
			<-h.started
			if code, b := hold(t, addr, "/api/v1/hooks/abc", body, restCred{}).answer(); code != 429 {
				t.Errorf("one more: %d %s", code, b)
			}
			if !strings.Contains(out.String(), "a webhook delivery was refused") {
				t.Errorf("the lost delivery is not in the log: %q", out.String())
			}
			close(h.work)
			if code, b := first.answer(); code >= 300 {
				t.Errorf("the one that had arrived: %d %s", code, b)
			}
		})
	}
}

// A delivery that does not say how long it is counts as a large one.
func TestADeliveryWithoutALengthIsALargeOne(t *testing.T) {
	f := newFixture(t, true)
	f.srv.cfg.Hooks = &fakeHooks{}
	f.srv.largeDeliveries = newPlaces(0, 0)
	for length, want := range map[int64]int{2: 401, -1: 429} {
		r := httptest.NewRequest("POST", "/api/v1/hooks/abc", strings.NewReader("xx"))
		r.Host, r.ContentLength = "127.0.0.1:8443", length
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		f.h.ServeHTTP(rec, r)
		if rec.Code != want {
			t.Errorf("length %d: %d %s, not %d", length, rec.Code, rec.Body, want)
		}
	}
}

func heldPlaces(p *places) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.held)
}

func TestPlacesAreForThoseWhoFinish(t *testing.T) {
	var cut []string
	take := func(p *places, client string) (*place, bool) {
		return p.take(client, func() { cut = append(cut, client) })
	}
	p := newPlaces(3, 2)
	a1, _ := take(p, "a")
	a2, _ := take(p, "a")
	if _, ok := take(p, "a"); ok {
		t.Error("a third place for one client")
	}
	b, _ := take(p, "b")
	if _, ok := take(p, "c"); ok || len(cut) != 0 {
		t.Errorf("a body was cut off that is not slow: %v", cut)
	}
	p.slow = 0
	a1.arrived()
	if _, ok := take(p, "c"); !ok || fmt.Sprint(cut) != "[a]" || heldPlaces(p) != 3 {
		t.Errorf("the oldest body on its way makes room, not the one that is there: %v, %d held", cut, heldPlaces(p))
	}
	a2.leave() // it was cut off: its place is another's now
	if n := heldPlaces(p); n != 3 {
		t.Errorf("%d held", n)
	}
	take(p, "a") // cuts b
	if _, ok := take(p, "a"); !ok || fmt.Sprint(cut) != "[a b a]" {
		t.Errorf("a client over its share gives up one of its own: %v", cut)
	}
	b.leave()
	a1.leave()
	if n := heldPlaces(p); n != 2 {
		t.Errorf("%d held", n)
	}
	for _, h := range slices.Clone(p.held) {
		h.arrived()
	}
	p.total = 2
	if _, ok := take(p, "d"); ok {
		t.Error("a body that is there was cut off")
	}
}

// A request that is refused before anything reads its body is answered although the body never
// ends: Go would otherwise wait for it, and few clients could take every connection.
func TestARefusedRequestDoesNotKeepItsConnection(t *testing.T) {
	f := newFixture(t, true)
	addr := serveFixture(t, f.h)
	for name, c := range map[string]struct {
		line, host, kind string
		want             int
	}{
		"a GET with a body":    {"GET /healthz", "127.0.0.1:8443", "application/json", 200},
		"a wrong content type": {"POST /api/v1/auth/login", "127.0.0.1:8443", "text/plain", 400},
		"no credential":        {"POST " + actionPath("t.write"), "127.0.0.1:8443", "application/json", 401},
		"no such path":         {"POST /api/v1/nothing", "127.0.0.1:8443", "application/json", 405},
		"a wrong host name":    {"POST /api/v1/auth/login", "evil.example", "application/json", 421},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			conn, err := net.Dial("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
			if _, err := fmt.Fprintf(conn, "%s HTTP/1.1\r\nHost: %s\r\nContent-Type: %s\r\nContent-Length: 1000\r\n\r\n{", c.line, c.host, c.kind); err != nil {
				t.Fatal(err)
			}
			code, body := (&held{t: t, conn: conn}).answer()
			if code != c.want {
				t.Errorf("%d %s", code, body)
			}
			if _, err := conn.Read(make([]byte, 1)); err == nil || strings.Contains(err.Error(), "timeout") {
				t.Errorf("the connection stays open: %v", err)
			}
		})
	}
}
