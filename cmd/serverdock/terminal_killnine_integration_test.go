//go:build integration

package main

// The web terminal against the real binary and real Docker (plan 0047, A): the browser goes,
// the panel is stopped, and the panel is killed with SIGKILL. After each, no process that the
// terminal started runs in the app's container. The panel and the server's own agent are one
// process, so its end is the agent's end too (an agent's stream alone is cut in
// internal/localops).

import (
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/terminal"
	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
)

func TestKillNineTerminal(t *testing.T) {
	app := os.Getenv("SD_TEST_APP_IMAGE")
	if app == "" {
		t.Skip("SD_TEST_APP_IMAGE is not set")
	}
	base := testbin.ShortDir(t)
	r := &dbRig{t: t, data: filepath.Join(base, "data")}
	if err := os.MkdirAll(r.data, 0o700); err != nil {
		t.Fatal(err)
	}
	srv, release := testbin.ReserveAddrs(t, 2)
	_, httpsPort, _ := net.SplitHostPort(srv[1])
	args := []string{"server", "--data", r.data, "--control-socket", filepath.Join(base, "cp.sock"), "--listen", srv[0], "--https-listen", srv[1],
		"--docker-socket", "/var/run/docker.sock", "--allow-loopback-registry", "--app-subnet", "10.231.244.0/24", "--project-pool", "10.232.244.0/24"}
	release()
	var instance string
	t.Cleanup(func() {
		if t.Failed() && r.proc != nil {
			t.Logf("server log:\n%s", r.proc.Logs())
		}
		if instance == "" {
			return
		}
		label := "label=serverdock.instance=" + instance
		for _, k := range [][2][]string{{{"ps", "-aq"}, {"rm", "-f", "-v"}}, {{"volume", "ls", "-q"}, {"volume", "rm"}}, {{"network", "ls", "-q"}, {"network", "rm"}}} {
			out, _ := exec.Command("docker", append(k[0], "--filter", label)...).Output()
			for _, id := range strings.Fields(string(out)) {
				_ = exec.Command("docker", append(k[1], id)...).Run()
			}
		}
	})
	start := func() {
		t.Helper()
		r.proc = testbin.Start(t, testbin.Options{Args: args})
		if err := r.proc.WaitLog("control plane listening", 30*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	start()
	r.scan(`SELECT value FROM meta WHERE key = 'install_id'`, &instance)
	addr := "127.0.0.1:" + httpsPort
	r.admin, r.authed = newAdminSession(t, addr, r.data), time.Now()
	r.must("services.create", "", map[string]any{"project": "k47", "name": "web", "image_ref": app, "container_port": 8080, "deploy": true})
	r.settled()
	out, err := exec.Command("docker", "ps", "-q", "--filter", "label=serverdock.instance="+instance).Output()
	container := strings.TrimSpace(string(out))
	if err != nil || container == "" || strings.Contains(container, "\n") {
		t.Fatalf("the app's container: %q %v", container, err)
	}

	// marked lists the processes of the terminal that are alive in the container.
	marked := func(id string) string {
		t.Helper()
		out, err := exec.Command("docker", "exec", container, "sh", "-c", `grep -l "SERVERDOCK_TERMINAL=`+id+`" /proc/[0-9]*/environ 2>/dev/null; true`).Output()
		if err != nil {
			t.Fatal("docker exec:", err)
		}
		return strings.TrimSpace(string(out))
	}
	noneLeft := func(after string, ids ...string) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(300 * time.Millisecond) {
			left := ""
			for _, id := range ids {
				left += marked(id)
			}
			if left == "" {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("after %s these still run: %s", after, left)
			}
		}
	}
	dial := func(id, origin string) (*websocket.Conn, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		c, resp, err := websocket.Dial(ctx, "wss://"+addr+"/api/v1/terminals/"+id+"/attach", &websocket.DialOptions{
			HTTPClient: &http.Client{Transport: r.admin.hc.Transport},
			HTTPHeader: http.Header{"Origin": {origin}, "Cookie": {adminSessionCookie + "=" + r.admin.cookies[adminSessionCookie]}},
		})
		if resp != nil && resp.Body != nil && err != nil {
			_ = resp.Body.Close()
		}
		return c, err
	}
	// attach sends the key, which is the socket's first message.
	attach := func(c *websocket.Conn, key string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := c.Write(ctx, websocket.MessageBinary, append([]byte{terminal.AttachFrame}, key...)); err != nil {
			t.Fatal(err)
		}
	}
	// The end messages the browsers were sent.
	ends := make(chan string, 8)
	// open makes a terminal with a job behind and one in front, and keeps reading it.
	open := func() (string, *websocket.Conn) {
		t.Helper()
		id, key := "", ""
		// Right after a start the app's container may not have been listed yet.
		r.wait("a terminal of the app", 60*time.Second, func() bool {
			code, out := r.call("terminal.open", "", map[string]any{"service": "k47/web"})
			id, _ = out["id"].(string)
			key, _ = out["attach_key"].(string)
			return code == 200
		})
		if _, err := dial(id, "https://elsewhere.example"); err == nil {
			t.Fatal("a foreign origin was let in")
		}
		c, err := dial(id, "https://"+addr)
		if err != nil {
			t.Fatal("attach:", redactErr(err))
		}
		t.Cleanup(func() { _ = c.CloseNow() })
		attach(c, key)
		// Heard from before the second try, which could else come first.
		fctx, fcancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer fcancel()
		if _, m, err := c.Read(fctx); err != nil || len(m) == 0 || m[0] != agentops.TTYData {
			t.Fatal("no output of the shell:", err)
		}
		again, err := dial(id, "https://"+addr)
		if err != nil {
			t.Fatal("dial:", redactErr(err))
		}
		defer func() { _ = again.CloseNow() }()
		attach(again, key)
		rctx, rcancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer rcancel()
		if _, m, err := again.Read(rctx); err != nil || !strings.Contains(string(m), `"reason":"not_opened"`) {
			t.Fatal("the key worked twice:", err)
		}
		go func() {
			for {
				_, m, err := c.Read(context.Background())
				if err != nil {
					return
				}
				if len(m) > 0 && m[0] == agentops.TTYEnd {
					ends <- string(m[1:])
				}
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := c.Write(ctx, websocket.MessageBinary, append([]byte{agentops.TTYData}, "sleep 300 & sleep 301\r"...)); err != nil {
			t.Fatal(err)
		}
		r.wait("the shell and its two jobs", 20*time.Second, func() bool { return len(strings.Fields(marked(id))) >= 3 })
		return id, c
	}
	row := func(id string) (s string) {
		t.Helper()
		r.scan(`SELECT state || ' ' || ifnull(end_reason, '-') || ' ' || may_still_run FROM terminal_sessions WHERE public_id = ?`, &s, id)
		return s
	}
	wantRow := func(id, want string) {
		t.Helper()
		got := ""
		for deadline := time.Now().Add(20 * time.Second); got != want; time.Sleep(200 * time.Millisecond) {
			if got = row(id); got != want && time.Now().After(deadline) {
				t.Fatalf("row %q, want %q", got, want)
			}
		}
	}

	// The browser is gone, without a goodbye.
	id, c := open()
	_ = c.CloseNow()
	noneLeft("the browser going", id)
	wantRow(id, "ended connection_lost 0")

	// The panel is stopped with two terminals open: both shells are ended before it exits.
	first, _ := open()
	second, _ := open()
	began := time.Now()
	if err := r.proc.Cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if _, err := r.proc.Wait(30 * time.Second); err != nil {
		t.Fatal(err)
	}
	t.Logf("stopped with two terminals in %s", time.Since(began))
	if left := marked(first) + marked(second); left != "" {
		t.Errorf("after a stop these still run: %s", left)
	}
	// An update or a restart says so to whoever looks.
	for len(ends) > 1 {
		<-ends // of the browser that went, if it was still read
	}
	select {
	case end := <-ends:
		if !strings.Contains(end, `"reason":"panel_restarted"`) {
			t.Errorf("the page was told %s", end)
		}
	case <-time.After(5 * time.Second):
		t.Error("the page was not told why")
	}
	start()

	// SIGKILL: nobody ends the shell; the next start does.
	id, _ = open()
	if err := r.proc.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if _, err := r.proc.Wait(10 * time.Second); err != nil {
		t.Fatal(err)
	}
	if marked(id) == "" {
		t.Log("Docker ended the shell by itself")
	}
	start()
	noneLeft("kill -9 of the panel and its next start", id)
	wantRow(id, "ended panel_restarted 0")
}
