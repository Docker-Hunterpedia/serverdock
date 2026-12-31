//go:build integration

package backup

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/loads"
)

// A database is the load's own only with the mark this load made. One that a person or the
// dump made under the same name is never dropped, renamed or marked.
func TestIntegrationLoadLeavesOthers(t *testing.T) {
	box := newJobBox(t, databases.Postgres)
	g := box.g
	sql := func(db, q string) string {
		t.Helper()
		out, err := box.in([]string{"psql", "-At", "-v", "ON_ERROR_STOP=1", "-U", "app", "-d", db, "-c", q})
		if err != nil {
			t.Fatal(q, err, out)
		}
		return strings.TrimSpace(out)
	}
	sql("app", "CREATE TABLE t(n int); INSERT INTO t VALUES (1), (2)")
	const dump = loadedDump
	there := func(name string) bool {
		return sql("postgres", "SELECT count(*) FROM pg_database WHERE datname = '"+name+"'") == "1"
	}
	for _, name := range []string{"app_sdold", "app_sdload"} {
		id := g.upload(dump)
		sql("postgres", "CREATE DATABASE "+name)
		sql(name, "CREATE TABLE theirs(n int)")
		l, err := g.press(person(true), id, nil)
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s beside: %v %s %q", name, err, l.State, l.Error)
		}
		if !there(name) || sql(name, "SELECT to_regclass('theirs')") != "theirs" || sql("postgres", "SELECT shobj_description(oid, 'pg_database') IS NULL FROM pg_database WHERE datname = '"+name+"'") != "t" {
			t.Fatalf("a person's %s was touched", name)
		}
		if got := sql("app", "SELECT count(*) FROM t"); got != "2" {
			t.Fatal("the data is gone", got)
		}
		// A stop of ServerDock while this load was in the middle of loading.
		if _, err := g.st.W.Exec(`DELETE FROM jobs WHERE id = (SELECT job_id FROM loads WHERE id = ?)`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := g.st.W.Exec(`UPDATE loads SET state = 'running', stage = 'loading', was_empty = 0 WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
		cut := g.settle(id)
		if cut.State != loads.Failed || strings.Contains(cut.Error, "was loaded") {
			t.Errorf("settled with a person's %s beside: %s %q", name, cut.State, cut.Error)
		}
		if !there(name) {
			t.Fatalf("settling dropped a person's %s", name)
		}
		sql("postgres", "DROP DATABASE "+name)
	}
	// A dump that makes one of the names itself.
	hostile := strings.Replace(dump, "CREATE TABLE public.t", "commit; CREATE DATABASE app_sdold;\nbegin;\nCREATE TABLE public.t", 1)
	l, err := g.press(person(true), g.upload(hostile), nil)
	if err == nil || l.State == loads.Done || !strings.Contains(l.Error, "app_sdold") {
		t.Errorf("a dump made app_sdold: %v %s %q", err, l.State, l.Error)
	}
	if got := sql("app", "SELECT count(*) FROM t"); got != "2" {
		t.Error("the data of before is gone", got)
	}
	// And the next upload says which one is in the way.
	out, err := g.call(person(false), "loads.begin", map[string]any{"service": "shop/db", "name": "dump.sql", "bytes": len(dump)})
	if err != nil {
		t.Fatal(err)
	}
	_, err = g.store.Receive(context.Background(), loads.Owner{User: "1", Session: "s1"}, out.(loads.BeginOut).Upload, strings.NewReader(dump))
	if err == nil || !strings.Contains(err.Error(), "app_sdold") {
		t.Errorf("the next upload: %v", err)
	}
}

// Who reads a dump: never root, for every program a load starts.
func TestIntegrationLoadProgramsAreNotRoot(t *testing.T) {
	// The program waits in the database while its process is looked at.
	const uids = `for p in /proc/[0-9]*; do c=$(tr '\0' ' ' < $p/cmdline 2>/dev/null); case "$c" in *$1*) echo "$(awk '/^Uid:/{print $2}' $p/status) $c";; esac; done`
	custom := []string{"sh", "-c", `psql -U app -d app -v ON_ERROR_STOP=1 -c "CREATE FUNCTION public.wait() RETURNS int LANGUAGE sql AS 'SELECT pg_sleep(8); SELECT 1'" -c "CREATE MATERIALIZED VIEW public.slow AS SELECT public.wait() AS n" >/dev/null && pg_dump -Fc -U app -d app`}
	for _, c := range []struct {
		engine, program string
		dump            []string
		text            string
	}{
		{databases.Postgres, "pg_restore -U", custom, ""},
		{databases.Postgres, "psql -X -q -v", nil, "--\n-- PostgreSQL database dump\n--\n\nCREATE TABLE public.t (n int);\nSELECT pg_sleep(8);\n\n--\n-- PostgreSQL database dump complete\n--\n"},
		{databases.MySQL, "mysql -uroot --binary-mode app", nil, "-- MySQL dump 10.13\n--\n-- Server version\t8.4.6\n\nCREATE TABLE u (n int);\nSELECT SLEEP(8);\n\n-- Dump completed on 2026-12-01\n"},
	} {
		t.Run(c.program, func(t *testing.T) {
			box := newJobBox(t, c.engine)
			dump := c.text
			if c.dump != nil {
				out, err := box.in(c.dump)
				if err != nil {
					t.Fatal(err, out)
				}
				dump = out
				if out, err := box.in([]string{"psql", "-U", "app", "-d", "app", "-c", "DROP MATERIALIZED VIEW public.slow; DROP FUNCTION public.wait()"}); err != nil {
					t.Fatal(err, out)
				}
			}
			seen := make(chan string, 1)
			stop := make(chan struct{})
			go func() {
				for {
					out, _ := box.in([]string{"sh", "-c", uids, "look", c.program})
					for _, line := range strings.Split(out, "\n") {
						if strings.Contains(line, c.program) && !strings.Contains(line, "/proc/") {
							seen <- line
							return
						}
					}
					select {
					case <-stop:
						seen <- ""
						return
					case <-time.After(200 * time.Millisecond):
					}
				}
			}()
			l, err := box.g.press(person(true), box.g.upload(dump), map[string]any{"no_other_apps": true})
			close(stop)
			line := <-seen
			if err != nil || l.State != loads.Done {
				t.Fatal(err, l.State, l.Error)
			}
			t.Log(line)
			if line == "" || strings.HasPrefix(line, "0 ") {
				t.Errorf("the program ran as %q", line)
			}
		})
	}
}

// What a dump holds reaches no row, job, activity entry or log line when the load fails.
func TestIntegrationLoadLeaksNoRow(t *testing.T) {
	const planted = "planted-secret-7f3a9c"
	for _, engine := range []string{databases.Postgres, databases.MySQL, databases.MongoDB} {
		t.Run(engine, func(t *testing.T) {
			box := newJobBox(t, engine)
			var log lockedBuffer
			box.g.deps.Log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
			dump := "--\n-- PostgreSQL database dump\n--\n\nCREATE TABLE public.u (n text PRIMARY KEY);\nINSERT INTO public.u VALUES ('" + planted + "');\nINSERT INTO public.u VALUES ('" + planted + "');\n\n--\n-- PostgreSQL database dump complete\n--\n"
			if engine == databases.MySQL {
				dump = "-- MySQL dump 10.13\n--\n-- Server version\t8.4.6\n\nCREATE TABLE u (n varchar(64) PRIMARY KEY);\nINSERT INTO u VALUES ('" + planted + "');\nINSERT INTO u VALUES ('" + planted + "');\n\n-- Dump completed on 2026-12-01\n"
			}
			if engine == databases.MongoDB { // an archive that stops before its end
				box.must(t, mongo(`const d = c.getSiblingDB("app"); for (let i = 0; i < 2000; i++) d.u.insertOne({n: "` + planted + `-" + i})`)...)
				dump = box.must(t, "bash", "-c", `mongodump --quiet --archive -u app -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin --db app`)
				dump = dump[:len(dump)-200]
				box.must(t, mongo(`c.getSiblingDB("app").dropDatabase()`)...)
			}
			l, err := box.g.press(person(true), box.g.upload(dump), map[string]any{"no_other_apps": true})
			if err == nil || l.State == loads.Done {
				t.Fatal(err, l.State)
			}
			all := l.Error + string(l.Result) + string(l.Findings) + err.Error() + log.String()
			tables, qerr := box.g.st.R.Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
			if qerr != nil {
				t.Fatal(qerr)
			}
			var names []string
			for tables.Next() {
				var n string
				_ = tables.Scan(&n)
				names = append(names, n)
			}
			tables.Close()
			for _, n := range names {
				rows, qerr := box.g.st.R.Query(`SELECT * FROM "` + n + `"`)
				if qerr != nil {
					continue
				}
				cols, _ := rows.Columns()
				for rows.Next() {
					vals := make([]any, len(cols))
					ptr := make([]any, len(cols))
					for i := range vals {
						ptr[i] = &vals[i]
					}
					_ = rows.Scan(ptr...)
					for _, v := range vals {
						if b, ok := v.([]byte); ok {
							v = string(b)
						}
						all += fmt.Sprint(v, " ")
					}
				}
				rows.Close()
			}
			if strings.Contains(all, planted) {
				t.Error("a value of the dump was kept or said")
			}
			// The container's log is shown to members and given to AI clients.
			if logs := itDocker(t, "logs", box.name); strings.Contains(logs, planted) {
				t.Error("the database's own log holds a value of the dump")
			}
		})
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
