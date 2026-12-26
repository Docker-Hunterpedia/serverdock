package proxy

import (
	"bufio"
	"context"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/reqlog"
)

func logAll() *edgepolicy.Log {
	return &edgepolicy.Log{Mode: edgepolicy.LogAll, Sample: 1, Days: 7, Address: edgepolicy.AddressFull}
}

// loggedApplier has one domain of service 3 with the policy, and a store for its log.
func loggedApplier(t *testing.T, p *edgepolicy.Policy) *Applier {
	t.Helper()
	a := testApplier(t, Domain{Host: "a.example.com", Guard: 3, Upstream: "100.64.0.2:80"}, Domain{Host: "*.w.example.com", Guard: 3, Upstream: "100.64.0.2:80"})
	t.Cleanup(CloseRequestLogs)
	RequestLogs(a.base.DataDir)
	if err := a.SetPolicy(3, p); err != nil {
		t.Fatal(err)
	}
	return a
}

func logged(t *testing.T, a *Applier) []reqlog.Entry {
	t.Helper()
	page, err := RequestLogs(a.base.DataDir).Read(context.Background(), reqlog.ReadArgs{Service: 3})
	if err != nil {
		t.Fatal(err)
	}
	return page.Lines
}

// do sends one request through the host handler, with next in the app's place.
func do(r *http.Request, next func(http.ResponseWriter, *http.Request) error) (*httptest.ResponseRecorder, error) {
	w := httptest.NewRecorder()
	err := serveHost(w, r, caddyhttp.HandlerFunc(next), false)
	return w, err
}

func visit(method, url string) *http.Request {
	r := httptest.NewRequest(method, url, nil)
	r.RemoteAddr = "8.8.4.4:1000"
	return r
}

func TestRequestIDHeaders(t *testing.T) {
	for _, mode := range []string{edgepolicy.RequestIDSeparate, edgepolicy.RequestIDReplace} {
		a := loggedApplier(t, &edgepolicy.Policy{Version: 1, RequestID: mode, Log: logAll()})
		r := visit("GET", "https://a.example.com/x")
		r.Header.Set("X-Request-Id", "visitor")
		r.Header.Set("X-ServerDock-Request-Id", "forged")
		var seen http.Header
		w, err := do(r, func(w http.ResponseWriter, r *http.Request) error {
			seen = r.Header.Clone()
			// reverse_proxy adds what the app answers: an echo must not stand beside ours.
			w.Header().Add(idHeader(mode), "echo")
			w.WriteHeader(204)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		key := idHeader(mode)
		id := seen.Get(key)
		if !reqlog.IsID(id) || strings.Join(w.Header().Values(key), ",") != id {
			t.Fatalf("%s: app %q, response %q", mode, id, w.Header().Values(key))
		}
		if mode == edgepolicy.RequestIDSeparate && seen.Get("X-Request-Id") != "visitor" {
			t.Errorf("separate dropped the visitor's header: %v", seen)
		}
		if mode == edgepolicy.RequestIDReplace && seen.Get(requestIDHeader) != "" {
			t.Errorf("replace left a forged header: %v", seen)
		}
		if l := logged(t, a); len(l) != 1 || l[0].ID != id || l[0].Status != 204 {
			t.Errorf("%+v", l)
		}
	}
	// A refusal carries the ID too.
	loggedApplier(t, &edgepolicy.Policy{Version: 1, RequestID: edgepolicy.RequestIDSeparate, CloudflareOnly: true})
	w, _ := do(visit("GET", "https://a.example.com/"), nil)
	if w.Code != 403 || !reqlog.IsID(w.Header().Get(requestIDHeader)) {
		t.Errorf("refused: %d %v", w.Code, w.Header())
	}
}

// How a request ends, as the line says it (plan 0040, "The recorder").
func TestHowARequestEndsIsLogged(t *testing.T) {
	a := loggedApplier(t, &edgepolicy.Policy{Version: 1, Log: &edgepolicy.Log{Mode: edgepolicy.LogErrors, Sample: 1, Days: 7, Address: edgepolicy.AddressShort}})
	ends := []func(http.ResponseWriter, *http.Request) error{
		func(http.ResponseWriter, *http.Request) error { return caddyhttp.Error(502, io.EOF) },                   // a dead app
		func(http.ResponseWriter, *http.Request) error { return caddyhttp.Error(504, context.DeadlineExceeded) }, // a timeout
		func(w http.ResponseWriter, _ *http.Request) error { w.WriteHeader(499); return nil },                    // the visitor left
		func(http.ResponseWriter, *http.Request) error { return caddyhttp.Error(499, context.Canceled) },
		func(w http.ResponseWriter, _ *http.Request) error { // cut midway
			_, _ = w.Write([]byte("half"))
			panic(http.ErrAbortHandler)
		},
		func(http.ResponseWriter, *http.Request) error { return nil }, // fine: not logged
	}
	for i, end := range ends {
		func() {
			defer func() {
				if v := recover(); v != nil && v != http.ErrAbortHandler {
					panic(v)
				} else if (v != nil) != (i == 4) {
					t.Errorf("end %d: panic %v", i, v)
				}
			}()
			_, _ = do(visit("GET", "https://a.example.com/"+strconv.Itoa(i)), end)
		}()
	}
	l := logged(t, a)
	var got []string
	for _, e := range l {
		got = append(got, e.Path+" "+strconv.Itoa(e.Status)+" "+strconv.FormatBool(e.Aborted)+" "+strconv.FormatInt(e.Bytes, 10)+" "+e.Address+" "+e.Domain)
	}
	want := []string{
		"/4 200 true 4 8.8.4.0/24 a.example.com", "/3 499 false 0 8.8.4.0/24 a.example.com", "/2 499 false 0 8.8.4.0/24 a.example.com",
		"/1 504 false 0 8.8.4.0/24 a.example.com", "/0 502 false 0 8.8.4.0/24 a.example.com",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s", strings.Join(got, "\n"))
	}
}

// No query, header, cookie, body or panel host reaches the data directory.
func TestNothingPrivateIsWritten(t *testing.T) {
	a := loggedApplier(t, &edgepolicy.Policy{Version: 1, RequestID: edgepolicy.RequestIDSeparate, Log: logAll()})
	const canary = "CANARYq7x"
	r := httptest.NewRequest("POST", "https://A.example.com:443/reset/"+canary+"?token="+canary, strings.NewReader(canary))
	r.RemoteAddr = "8.8.4.4:1"
	for _, h := range []string{"Authorization", "Cookie", "Referer", "X-Anything", "X-Request-Id"} {
		r.Header.Set(h, canary)
	}
	_, _ = do(r, func(w http.ResponseWriter, r *http.Request) error {
		_, _ = io.ReadAll(r.Body)
		http.SetCookie(w, &http.Cookie{Name: "s", Value: canary})
		_, _ = w.Write([]byte(canary))
		return nil
	})
	// The panel's host is not this table's: it is answered 421 here and never recorded.
	panel := visit("GET", "https://panel.lan.example/"+canary)
	panel.Header.Set("Cookie", canary)
	_, _ = do(panel, nil)
	wild := visit("GET", "https://x.w.example.com/a%3Fq="+canary)
	_, _ = do(wild, func(http.ResponseWriter, *http.Request) error { return nil })
	l := logged(t, a)
	if len(l) != 2 || l[0].Domain != "*.w.example.com" || l[1].Domain != "a.example.com" || l[1].Path != "/reset/[hidden]" {
		t.Fatalf("%+v", l)
	}
	err := filepath.WalkDir(a.base.DataDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if strings.Contains(string(b), canary) || strings.Contains(p, canary) {
			t.Errorf("%s holds it: %s", p, b)
		}
		if st, serr := d.Info(); serr == nil && strings.HasSuffix(p, ".log") && st.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v", p, st.Mode())
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// What the guard says about a request reaches its line, and a refusal counts as one: its
// own limit of 10 a second, also where only errors are kept.
func TestTheGuardsWordIsLogged(t *testing.T) {
	a := loggedApplier(t, &edgepolicy.Policy{Version: 1, Log: &edgepolicy.Log{Mode: edgepolicy.LogErrors, Sample: 1, Days: 7, Address: edgepolicy.AddressNone, Country: true}})
	for range 30 {
		_, _ = do(visit("GET", "https://a.example.com/x"), func(w http.ResponseWriter, _ *http.Request) error {
			noteDecision(w, "blocked", 7, true)
			noteLookedUpCountry(w, "DE")
			w.WriteHeader(403)
			return nil
		})
	}
	l := logged(t, a)
	limited, _ := RequestLogs(a.base.DataDir).Dropped(3)
	if len(l) < reqlog.RefusedPerSecond || len(l) > 2*reqlog.RefusedPerSecond || len(l)+int(limited) != 30 {
		t.Fatalf("%d lines, %d counted", len(l), limited)
	}
	if e := l[0]; e.Decision != "blocked" || e.Rule != 7 || e.Country != "DE" || e.Address != "" {
		t.Errorf("%+v", e)
	}
}

// A request that ends after its app stopped logging writes nothing, and a removed app's
// buffers go.
func TestLateRequests(t *testing.T) {
	p := &edgepolicy.Policy{Version: 1, Log: logAll()}
	a := loggedApplier(t, p)
	_, _ = do(visit("GET", "https://a.example.com/early"), func(http.ResponseWriter, *http.Request) error { return nil })
	store := RequestLogs(a.base.DataDir)
	_, _ = do(visit("GET", "https://a.example.com/late"), func(http.ResponseWriter, *http.Request) error {
		_ = a.SetPolicy(3, nil)
		store.Configure(3, false) // what guard_put does
		return nil
	})
	if err := os.RemoveAll(store.Root()); err != nil {
		t.Fatal(err)
	}
	store.Flush(3)
	if _, err := os.Stat(store.Root()); err == nil {
		t.Error("a removed app's log was written again")
	}
}

// Through the real Caddy: a dead app, streaming, an upgraded connection, and headers that
// Caddy writes after us.
func TestRequestLogThroughCaddy(t *testing.T) {
	ap := startApplier(t)
	t.Cleanup(CloseRequestLogs)
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stream":
			_, _ = io.WriteString(w, "one\n")
			_ = http.NewResponseController(w).Flush()
			<-release
			_, _ = io.WriteString(w, "two\n")
		case "/ws":
			c, buf, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			defer c.Close()
			_, _ = buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
			_ = buf.Flush()
			line, _ := buf.ReadString('\n')
			_, _ = c.Write([]byte("echo " + line))
		}
	}))
	defer up.Close()
	dead, _ := net.Listen("tcp", "127.0.0.1:0")
	deadAddr := dead.Addr().String()
	dead.Close()
	RequestLogs(ap.base.DataDir)
	p := &edgepolicy.Policy{Version: 1, RequestID: edgepolicy.RequestIDSeparate, Log: logAll()}
	for _, id := range []int64{3, 4} {
		if err := ap.SetPolicy(id, p); err != nil {
			t.Fatal(err)
		}
	}
	live, gone := freePort(t), freePort(t)
	if failed, err := ap.Apply(context.Background(), []AppRoute{{Port: live, Upstream: hostPort(up), Guard: 3}, {Port: gone, Upstream: deadAddr, Guard: 4}}, false); err != nil || len(failed) != 0 {
		t.Fatal(failed, err)
	}
	resp, _ := get(t, "http://127.0.0.1:"+strconv.Itoa(gone)+"/")
	if resp.StatusCode != 502 || !reqlog.IsID(resp.Header.Get(requestIDHeader)) {
		t.Errorf("dead app: %d %v", resp.StatusCode, resp.Header)
	}

	res, err := http.Get("http://127.0.0.1:" + strconv.Itoa(live) + "/stream")
	if err != nil {
		t.Fatal(err)
	}
	first, err := bufio.NewReader(res.Body).ReadString('\n') // arrives before the app ends
	if err != nil || first != "one\n" {
		t.Fatal(first, err)
	}
	close(release)
	_, _ = io.Copy(io.Discard, res.Body)
	res.Body.Close()

	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(live))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(c, "GET /ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	br := bufio.NewReader(c)
	status, _ := br.ReadString('\n')
	for line := status; line != "\r\n" && line != ""; line, _ = br.ReadString('\n') {
	}
	_, _ = io.WriteString(c, "hi\n")
	if echo, err := br.ReadString('\n'); !strings.Contains(status, "101") || echo != "echo hi\n" {
		t.Fatal(status, echo, err)
	}
	_, _ = io.Copy(io.Discard, br)

	var got []string
	for range 100 { // the upgraded request is written when it ends
		got = nil
		for _, svc := range []int64{3, 4} {
			page, err := RequestLogs(ap.base.DataDir).Read(context.Background(), reqlog.ReadArgs{Service: svc})
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range page.Lines {
				got = append(got, e.Path+" "+strconv.Itoa(e.Status)+" "+strconv.Itoa(e.Port))
			}
		}
		if len(got) == 3 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	want := "/ws 101 " + strconv.Itoa(live) + ",/stream 200 " + strconv.Itoa(live) + ",/ 502 " + strconv.Itoa(gone)
	if strings.Join(got, ",") != want {
		t.Errorf("%v, want %s", got, want)
	}
}

// BenchmarkRequestIDOnly is what an app with a request ID and no log pays (over the base
// path, BenchmarkGuardOff/domain: at most 1 us and 2 allocations); BenchmarkRequestLog is that and a line.
func BenchmarkRequestIDOnly(b *testing.B) {
	benchRecorder(b, &edgepolicy.Policy{Version: 1, RequestID: edgepolicy.RequestIDSeparate})
}

func BenchmarkRequestLog(b *testing.B) {
	benchRecorder(b, &edgepolicy.Policy{Version: 1, RequestID: edgepolicy.RequestIDSeparate, Log: logAll()})
}

func benchRecorder(b *testing.B, p *edgepolicy.Policy) {
	old := hosts.Load()
	b.Cleanup(func() { hosts.Store(old); CloseRequestLogs() })
	hosts.Store(newHostTable([]Domain{{Host: "app.example.com", Guard: 3, Upstream: "100.64.0.2:80"}}, "", false))
	a := NewApplier(Config{DataDir: b.TempDir()})
	RequestLogs(a.base.DataDir)
	if err := a.SetPolicy(3, p); err != nil {
		b.Fatal(err)
	}
	next := caddyhttp.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) error { w.WriteHeader(200); return nil })
	r := visit("GET", "https://app.example.com/some/path")
	r.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) Firefox/140.0")
	w := discardResponse{h: http.Header{}}
	b.ReportAllocs()
	for b.Loop() {
		_ = serveHost(w, r, next, false)
	}
}

// A visitor cannot keep our ID from the app by naming its header in Connection, and cannot
// send it one, with IDs off too.
func TestOurHeaderIsNeverTheVisitors(t *testing.T) {
	for _, mode := range []string{edgepolicy.RequestIDSeparate, edgepolicy.RequestIDReplace} {
		a := loggedApplier(t, &edgepolicy.Policy{Version: 1, RequestID: mode, Log: logAll()})
		_ = a
		key := idHeader(mode)
		r := visit("GET", "https://a.example.com/x")
		r.Header["Connection"] = []string{"keep-alive, " + strings.ToLower(key), key, "X-Other"}
		var named []string
		var id string
		if _, err := do(r, func(w http.ResponseWriter, r *http.Request) error {
			named, id = r.Header["Connection"], r.Header.Get(key)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if !reqlog.IsID(id) || strings.Contains(strings.ToLower(strings.Join(named, ",")), strings.ToLower(key)) {
			t.Errorf("%s: id %q, Connection %q", mode, id, named)
		}
		if strings.Join(named, "|") != "keep-alive|X-Other" {
			t.Errorf("the other names: %q", named)
		}
		CloseRequestLogs()
	}
	for _, p := range []*edgepolicy.Policy{{Version: 1, Log: logAll()}, nil} {
		a := testApplier(t, Domain{Host: "a.example.com", Guard: 3, Upstream: "100.64.0.2:80"})
		if err := a.SetPolicy(3, p); err != nil {
			t.Fatal(err)
		}
		r := visit("GET", "https://a.example.com/x")
		r.Header.Set("X-ServerDock-Request-Id", "forged")
		var got string
		if _, err := do(r, func(w http.ResponseWriter, r *http.Request) error {
			got = r.Header.Get(requestIDHeader)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if got != "" {
			t.Errorf("IDs off: the app got %q", got)
		}
		CloseRequestLogs()
	}
}
