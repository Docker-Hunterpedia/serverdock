package proxy

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// A change to another app loads Caddy's config again. That must not close a socket through
// the panel (an open terminal), and what the control plane closes is still closed at once.
func TestAReloadKeepsThePanelsSocketsOpen(t *testing.T) {
	end := make(chan struct{})
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		go func() {
			<-end
			_ = c.Close(websocket.StatusNormalClosure, "ended")
		}()
		for {
			typ, p, err := c.Read(context.Background())
			if err != nil {
				return
			}
			_ = c.Write(context.Background(), typ, p)
		}
	}))
	t.Cleanup(cp.Close)
	s := newSite(t, TLSPart{}, func(c *Config) { c.Upstream = hostPort(cp) })

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", s.tlsAddr)
		},
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true, ServerName: "panel.lan.example"},
	}}
	ws, _, err := websocket.Dial(ctx, "wss://panel.lan.example/ws", &websocket.DialOptions{HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	echo := func(say string) {
		t.Helper()
		if err := ws.Write(ctx, websocket.MessageText, []byte(say)); err != nil {
			t.Fatal(say, ": ", err)
		}
		if _, p, err := ws.Read(ctx); err != nil || string(p) != say {
			t.Fatalf("%s: %q %v", say, p, err)
		}
	}
	echo("before")
	if failed, err := s.ap.Apply(ctx, []AppRoute{up(freePort(t), "10.0.0.2:80")}, false); err != nil || len(failed) != 0 {
		t.Fatalf("apply: %v %v", failed, err)
	}
	time.Sleep(500 * time.Millisecond) // without the delay it is closed during the load
	echo("after the reload")
	close(end)
	quick, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	if _, _, err := ws.Read(quick); websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Errorf("the control plane's close did not arrive: %v", err)
	}
}
