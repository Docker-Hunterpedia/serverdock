package api

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/loads"
)

func init() {
	const id = "0123456789abcdef0123456789abcdef"
	validInputs["jobs.run_database_load"] = `{"job":1,"service":"p/x"}`
	validInputs["jobs.run_volume_load"] = `{"job":1}`
	validInputs["loads.begin"] = `{"service":"p/x","name":"dump.sql","bytes":10}`
	validInputs["loads.cancel"] = `{"upload":"` + id + `"}`
	validInputs["loads.get"] = `{"service":"p/x"}`
	validInputs["databases.load"] = `{"service":"p/x","upload":"` + id + `"}`
	validInputs["volumes.load"] = `{"service":"p/x","upload":"` + id + `","owner":"archive"}`
}

// The file of "Load data" is taken from the signed-in session that asked for the id, with its
// CSRF token and on the panel's own page, and from nobody else (plan 0057 D1).
func TestTheLoadRouteTakesTheFileOfTheIdsSessionOnly(t *testing.T) {
	f := newFixture(t, true)
	dir := filepath.Join(t.TempDir(), "loads")
	store := loads.New(loads.Config{DB: f.st, Dir: dir, Free: func(string) (uint64, error) { return 1 << 40, nil },
		Analyze: func(_ context.Context, _ loads.Load, path string) (string, any, error) {
			if b, _ := os.ReadFile(path); bytes.Contains(b, []byte("evil")) {
				return "", nil, loads.Refuse("this file is not taken")
			}
			return "postgres_sql", map[string]int{}, nil
		}})
	cfg := f.srv.cfg
	cfg.Loads = store
	srv := httptest.NewTLSServer(New(cfg).Handler())
	defer srv.Close()
	if _, err := f.st.W.Exec(`INSERT OR IGNORE INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.W.Exec(`INSERT OR IGNORE INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (1, 1, 'db', 'postgres:17', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`); err != nil {
		t.Fatal(err)
	}
	session, other := f.login(), f.login()
	ownerOf := func(s string) (o loads.Owner) {
		var user int64
		if err := f.st.R.QueryRow(`SELECT user_id, public_id FROM sessions WHERE id_hash = ?`, sha(s)).Scan(&user, &o.Session); err != nil {
			t.Fatal(err)
		}
		o.User = strconv.FormatInt(user, 10)
		return o
	}
	begin := func(body string) string {
		t.Helper()
		id, err := store.Begin(context.Background(), ownerOf(session), 1, loads.Database, "", "dump.sql", int64(len(body)))
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	send := func(id, body string, change func(*http.Request)) (int, string) {
		t.Helper()
		r, err := http.NewRequest("PUT", srv.URL+"/api/v1/loads/"+id, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Host = "127.0.0.1:8443"
		cookie(r, SessionCookie, session)
		r.Header.Set("Origin", "https://"+r.Host)
		r.Header.Set(CSRFHeader, CSRFToken(session))
		if change != nil {
			change(r)
		}
		res, err := srv.Client().Do(r)
		if err != nil {
			return 0, err.Error()
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	const dump = "CREATE TABLE t (a int);\n"
	id := begin(dump)
	for who, change := range map[string]struct {
		want int
		f    func(*http.Request)
	}{
		"no sign-in": {401, func(r *http.Request) { r.Header.Del("Cookie") }},
		"an API token": {400, func(r *http.Request) {
			r.Header.Del("Cookie")
			r.Header.Set("Authorization", "Bearer "+f.tokens["token admin"])
		}},
		"no CSRF token":  {403, func(r *http.Request) { r.Header.Del(CSRFHeader) }},
		"another origin": {403, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }},
		"another session": {404, func(r *http.Request) {
			r.Header.Del("Cookie")
			cookie(r, SessionCookie, other)
			r.Header.Set(CSRFHeader, CSRFToken(other))
		}},
	} {
		if code, msg := send(id, dump, change.f); code != change.want {
			t.Errorf("%s: %d %s, want %d", who, code, msg, change.want)
		}
	}
	if files, _ := os.ReadDir(dir); len(files) != 0 {
		t.Fatalf("a refused request left %d files", len(files))
	}
	if code, msg := send(id, dump, nil); code != 200 || !strings.Contains(msg, `"sha256"`) {
		t.Fatal(code, msg)
	}
	if code, msg := send(id, dump, nil); code != 409 {
		t.Error("twice:", code, msg)
	}
	if err := store.Cancel(context.Background(), ownerOf(session), id); err != nil {
		t.Fatal(err)
	}
	if code, msg := send(begin("evil"), "evil", nil); code != 400 || !strings.Contains(msg, "this file is not taken") {
		t.Error("a refused file:", code, msg)
	}
	if code, msg := send(begin(dump), dump+"more than was said", nil); code != 400 {
		t.Error("more bytes than announced:", code, msg)
	}
	if files, _ := os.ReadDir(dir); len(files) != 0 {
		t.Errorf("%d files stayed", len(files))
	}
}
