package localops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
)

const instance = "0123456789abcdef0123456789abcdef"

var cid = strings.Repeat("a", 64)

type fake struct {
	info   dockerapi.ContainerInfo
	argv   [][]string
	code   int
	out    string
	errOut string
}

func (f *fake) ContainerInspect(context.Context, string) (dockerapi.ContainerInfo, error) {
	return f.info, nil
}

func (f *fake) ExecCreate(_ context.Context, _ string, argv, env []string) (string, error) {
	if len(env) != 0 {
		return "", errors.New("readiness needs no environment")
	}
	f.argv = append(f.argv, argv)
	return "x", nil
}

func (f *fake) ExecStart(_ context.Context, _ string, stdout, stderr io.Writer) (int, error) {
	io.WriteString(stdout, f.out)
	io.WriteString(stderr, f.errOut)
	return f.code, nil
}

func owned() dockerapi.ContainerInfo {
	return dockerapi.ContainerInfo{ID: cid, State: dockerapi.ContainerState{Running: true},
		Labels:   map[string]string{agentops.LabelManaged: "1", agentops.LabelInstance: instance, agentops.LabelService: "7"},
		Networks: map[string]dockerapi.ContainerNet{agentops.NetworkName(instance): {IPAddress: "10.0.0.5"}}}
}

func ask(t *testing.T, d Deps, engine string, service int64) (agentops.DBReadyResult, error) {
	t.Helper()
	h := Handlers(d)
	raw, _ := json.Marshal(agentops.DBReadyArgs{Container: cid, Service: service, Engine: engine})
	v, err := h[agent.OpDBReady](context.Background(), raw, nil)
	if err != nil {
		return agentops.DBReadyResult{}, err
	}
	return v.(agentops.DBReadyResult), nil
}

func TestReadyByExec(t *testing.T) {
	for _, c := range []struct {
		engine      string
		code        int
		out, errOut string
		want        bool
		argv        string
	}{
		{"postgres", 0, "", "", true, "pg_isready -h 10.0.0.5 -t 3"},
		{"postgres", 2, "", "", false, "pg_isready -h 10.0.0.5 -t 3"},
		{"mysql", 0, "mysqld is alive", "", true, "mysqladmin ping -h 10.0.0.5 --connect-timeout=3"},
		{"mysql", 1, "", "", false, "mysqladmin ping -h 10.0.0.5 --connect-timeout=3"},
		{"redis", 0, "PONG\n", "", true, "redis-cli -h 10.0.0.5 ping"},
		{"redis", 0, "NOAUTH Authentication required.\n\n", "", true, "redis-cli -h 10.0.0.5 ping"},
		{"redis", 1, "", "Could not connect", false, "redis-cli -h 10.0.0.5 ping"},
		{"redis", 0, "LOADING Redis is loading the dataset in memory\n", "", false, "redis-cli -h 10.0.0.5 ping"},
	} {
		f := &fake{info: owned(), code: c.code, out: c.out, errOut: c.errOut}
		r, err := ask(t, Deps{Docker: f, Instance: instance}, c.engine, 7)
		if err != nil || r.Ready != c.want || len(f.argv) != 1 || strings.Join(f.argv[0], " ") != c.argv {
			t.Errorf("%s %d %q: %+v %v %v", c.engine, c.code, c.out, r, err, f.argv)
		}
		if c.errOut != "" && strings.Contains(r.Detail, c.errOut) {
			t.Error("a program's output was passed on")
		}
	}
}

// MongoDB starts mongosh only once the port is open.
func TestReadyMongoDB(t *testing.T) {
	open := false
	dial := func(_ context.Context, _, addr string) (net.Conn, error) {
		if addr != "10.0.0.5:27017" || !open {
			return nil, errors.New("refused")
		}
		a, _ := net.Pipe()
		return a, nil
	}
	f := &fake{info: owned(), out: "1\n"}
	d := Deps{Docker: f, Instance: instance, Dial: dial}
	if r, err := ask(t, d, "mongodb", 7); err != nil || r.Ready || len(f.argv) != 0 {
		t.Fatal(r, err, f.argv)
	}
	open = true
	if r, err := ask(t, d, "mongodb", 7); err != nil || !r.Ready || len(f.argv) != 1 || f.argv[0][0] != "mongosh" {
		t.Fatal(r, err, f.argv)
	}
	// It signs in, with the variables of the container: a ping alone passed a database
	// whose user was never made.
	script := f.argv[0][len(f.argv[0])-1]
	if !strings.Contains(script, "c.auth(process.env.MONGO_INITDB_ROOT_USERNAME, process.env.MONGO_INITDB_ROOT_PASSWORD)") {
		t.Fatal(f.argv)
	}
	f.code, f.out, f.errOut = 1, "", "MongoServerError: Authentication failed."
	if r, err := ask(t, d, "mongodb", 7); err != nil || r.Ready || !r.Refused || !strings.Contains(r.Detail, "does not accept the password") {
		t.Fatal(r, err)
	}
	f.errOut = "MongoNetworkError: connection closed"
	if r, err := ask(t, d, "mongodb", 7); err != nil || r.Ready || r.Refused {
		t.Fatal(r, err)
	}
}

// Every engine with a template has a question of its own.
func TestReadyAsksEveryEngine(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	for _, engine := range databases.Engines() {
		f := &fake{info: owned(), out: "1\n"}
		if _, err := ask(t, Deps{Docker: f, Instance: instance, Dial: dial}, engine, 7); err != nil || len(f.argv) == 0 {
			t.Error(engine, "is not asked:", err)
		}
	}
}

func TestReadyClickHouse(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ping" {
			status = http.StatusNotFound
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != "10.0.0.5:8123" {
			return nil, errors.New("wrong address " + addr)
		}
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	f := &fake{info: owned()}
	d := Deps{Docker: f, Instance: instance, Dial: dial}
	if r, err := ask(t, d, "clickhouse", 7); err != nil || !r.Ready {
		t.Fatal(r, err)
	}
	if len(f.argv) != 1 || strings.Join(f.argv[0], " ") != "clickhouse-client -q CREATE DATABASE IF NOT EXISTS app" {
		t.Fatal(f.argv)
	}
	f.code = 1
	if r, err := ask(t, d, "clickhouse", 7); err != nil || r.Ready {
		t.Fatal("ready without its database", r, err)
	}
	f.code = 0
	status = http.StatusServiceUnavailable
	if r, err := ask(t, d, "clickhouse", 7); err != nil || r.Ready {
		t.Fatal(r, err)
	}
}

func TestReadyRefusals(t *testing.T) {
	for name, change := range map[string]func(*dockerapi.ContainerInfo){
		"another install": func(i *dockerapi.ContainerInfo) { i.Labels[agentops.LabelInstance] = "other" },
		"not managed":     func(i *dockerapi.ContainerInfo) { delete(i.Labels, agentops.LabelManaged) },
		"another service": func(i *dockerapi.ContainerInfo) { i.Labels[agentops.LabelService] = "8" },
		"labels dropped":  func(i *dockerapi.ContainerInfo) { i.LabelsDropped = true },
		"another id":      func(i *dockerapi.ContainerInfo) { i.ID = strings.Repeat("b", 64) },
	} {
		f := &fake{info: owned()}
		change(&f.info)
		var oe *agent.OpError
		if _, err := ask(t, Deps{Docker: f, Instance: instance}, "postgres", 7); !errors.As(err, &oe) || oe.Code != agent.CodeRefusedUnowned || len(f.argv) != 0 {
			t.Errorf("%s: %v", name, err)
		}
	}
	f := &fake{info: owned()}
	if _, err := ask(t, Deps{Docker: f, Instance: instance}, "sqlite", 7); err == nil {
		t.Error("unknown engine accepted")
	}
	f.info.Networks = nil
	if r, err := ask(t, Deps{Docker: f, Instance: instance}, "postgres", 7); err != nil || r.Ready || len(f.argv) != 0 {
		t.Error(r, err)
	}
	f.info.State.Running = false
	if r, err := ask(t, Deps{Docker: f, Instance: instance}, "postgres", 7); err != nil || r.Ready {
		t.Error(r, err)
	}
	var b head
	b.Write(bytes.Repeat([]byte("x"), 4000))
	if b.Len() != 512 {
		t.Error("output is not bounded")
	}
}

func (f *fake) ExecExitCode(context.Context, string) (int, error) { return 0, nil }
