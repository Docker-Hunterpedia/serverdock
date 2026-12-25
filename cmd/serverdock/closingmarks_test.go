package main

import (
	"context"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// A database port whose close was never confirmed: the next ServerDock holds no port, so it
// refuses connections and the mark goes, with the proxy off too.
func TestAStartForgetsTheClosingDatabasePorts(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	data := newData(t)
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.W.Exec(`INSERT INTO meta(key, value) VALUES ('database_port_open:7', ?)`, strconv.Itoa(port)); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	sock, _ := startFakeEngine(t, `[]`)
	_, stop := startServer(t, serverConfig{Data: data, ControlSocket: shortSock(t), DockerSocket: sock})
	if c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), time.Second); err == nil {
		c.Close()
		t.Error("the port takes connections")
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if _, ok := readMeta(t, data, "database_port_open:7"); ok {
		t.Error("the mark stayed")
	}
}
