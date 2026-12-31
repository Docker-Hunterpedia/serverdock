//go:build integration

package backup

import (
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
)

// The whole story of a restore that is cut while it loads: the copy passes its check, the
// download for the load breaks off, and the backup the message names brings the database back.
// A Redis is left stopped, or crashing on half a file once something starts it again.
func TestIntegrationCutRestoreHasAWayBack(t *testing.T) {
	const mysqlLogin = `mysql -N -uroot -p"$MYSQL_ROOT_PASSWORD" app -e `
	for _, c := range []struct {
		name, engine               string
		ready, seed, sum, scribble []string
		crash                      bool // start it again, as a resync would, and wait for the loop
	}{
		{name: "redis left stopped", engine: databases.Redis},
		{name: "redis crashing on half a file", engine: databases.Redis, crash: true},
		{name: "mysql", engine: databases.MySQL,
			ready: []string{"sh", "-c", `mysql -h127.0.0.1 --protocol=tcp -uroot -p"$MYSQL_ROOT_PASSWORD" -e "SELECT 1"`},
			seed: []string{"sh", "-c", mysqlLogin + `"CREATE TABLE a(id int primary key, b varbinary(1000)); SET SESSION cte_max_recursion_depth = 100000;
				INSERT INTO a WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 6000) SELECT i, RANDOM_BYTES(1000) FROM n"`},
			sum:      []string{"sh", "-c", mysqlLogin + `"SELECT COUNT(*), SUM(CRC32(CONCAT(id, HEX(b)))) FROM a"`},
			scribble: []string{"sh", "-c", mysqlLogin + `"DELETE FROM a WHERE id < 100"`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.engine == databases.Redis {
				c.ready = []string{"sh", "-c", `redis-cli ping | grep PONG`}
				c.seed = []string{"sh", "-c", `i=0; while [ $i -lt 5000 ]; do i=$((i+1)); printf 'SET k%d %s\n' $i "$(head -c 750 /dev/urandom | base64 | tr -d '\n')"; done | redis-cli >/dev/null`}
				c.sum = []string{"redis-cli", "eval", "local k=redis.call('keys','*') table.sort(k) local s='' for _,n in ipairs(k) do s=redis.sha1hex(s..n..redis.call('get',n)) end return #k..' '..s", "0"}
				c.scribble = []string{"sh", "-c", `redis-cli del k1 k2 && redis-cli set later 1`}
			}
			l := newLiveDB(t, c.engine, c.ready)
			g := l.g
			l.must(c.seed...)
			g.manualBackup()
			l.must(c.scribble...)
			live := l.must(c.sum...)
			var key string
			if err := g.st.R.QueryRow(`SELECT object_key FROM backups WHERE id = 1`).Scan(&key); err != nil {
				t.Fatal(err)
			}
			good := l.bucket.Object(key)

			// The first GET reads the header, the second is the check, the third loads.
			var gets atomic.Int32
			cut := func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, key) || gets.Add(1) != 3 {
					return false
				}
				w.Header().Set("Content-Length", strconv.Itoa(len(good)))
				_, _ = w.Write(good[:len(good)/2])
				_ = http.NewResponseController(w).Flush()
				panic(http.ErrAbortHandler)
			}
			l.fault.Store(&cut)
			err := l.restore()
			l.fault.Store(nil)
			if err == nil || gets.Load() != 3 || !strings.Contains(err.Error(), "may be partly restored") {
				t.Fatalf("%d downloads: %v", gets.Load(), err)
			}
			t.Log(err)
			var pre int64
			var attention string
			g.st.R.QueryRow(`SELECT pre_backup_id FROM restores ORDER BY id DESC LIMIT 1`).Scan(&pre)
			g.st.R.QueryRow(`SELECT COALESCE(needs_attention, '') FROM services WHERE id = 1`).Scan(&attention)
			if pre < 2 || attention != "restore_interrupted" {
				t.Fatalf("backup %d, %q", pre, attention)
			}
			status := func() string {
				return itDocker(t, "inspect", "-f", "{{.State.Running}} {{.State.Restarting}} {{.RestartCount}}", l.cid)
			}
			if c.engine == databases.Redis {
				if !strings.HasPrefix(status(), "false ") {
					t.Fatal("not left stopped:", status())
				}
				if c.crash {
					itDocker(t, "start", l.cid)
					for i := 0; ; i++ {
						s := strings.Fields(status())
						if n, _ := strconv.Atoi(s[2]); s[1] == "true" && n >= 6 {
							break
						} else if i > 600 {
							t.Fatal("it does not crash on half a file:", s)
						}
						time.Sleep(100 * time.Millisecond)
					}
				}
			}
			t.Log("before the way back:", status())

			if err := l.restoreOf(pre); err != nil {
				t.Fatal(err)
			}
			for i := 0; ; i++ {
				if _, err := l.sh(c.ready...); err == nil {
					break
				} else if i > 60 {
					t.Fatal("the database does not answer:", status())
				}
				time.Sleep(time.Second)
			}
			if now := l.must(c.sum...); now != live {
				t.Errorf("after the way back: %q, was %q", now, live)
			}
			var recorded, taken int64
			g.st.R.QueryRow(`SELECT pre_backup_id FROM restores ORDER BY id DESC LIMIT 1`).Scan(&recorded)
			g.st.R.QueryRow(`SELECT count(*) FROM backups WHERE kind = 'pre_restore'`).Scan(&taken)
			g.st.R.QueryRow(`SELECT COALESCE(needs_attention, '') FROM services WHERE id = 1`).Scan(&attention)
			// A Redis with half a file is not backed up again; a MySQL that runs is.
			want := int64(1)
			if c.engine != databases.Redis {
				want = 2
			}
			if taken != want || c.engine == databases.Redis && recorded != pre || attention != "" {
				t.Errorf("%d backups before a restore, recorded %d of %d, attention %q", taken, recorded, pre, attention)
			}
		})
	}
}

// A load that fails before the Redis is stopped (the storage does not answer the second
// download) flags nothing: the Redis runs on as it did.
func TestIntegrationRedisNeverStoppedIsNotFlagged(t *testing.T) {
	l := newLiveDB(t, databases.Redis, []string{"sh", "-c", `redis-cli ping | grep PONG`})
	g := l.g
	l.must("redis-cli", "set", "a", "1")
	g.manualBackup()
	l.must("redis-cli", "set", "a", "2")
	started := l.started()
	var key string
	if err := g.st.R.QueryRow(`SELECT object_key FROM backups WHERE id = 1`).Scan(&key); err != nil {
		t.Fatal(err)
	}
	var gets atomic.Int32
	down := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, key) || gets.Add(1) != 3 {
			return false
		}
		http.Error(w, "<Error><Code>ServiceUnavailable</Code></Error>", http.StatusServiceUnavailable)
		return true
	}
	l.fault.Store(&down)
	err := l.restore()
	l.fault.Store(nil)
	var attention string
	g.st.R.QueryRow(`SELECT COALESCE(needs_attention, '') FROM services WHERE id = 1`).Scan(&attention)
	if err == nil || gets.Load() != 3 || !strings.HasPrefix(err.Error(), "nothing was restored") || attention != "" {
		t.Fatalf("%d downloads, attention %q: %v", gets.Load(), attention, err)
	}
	t.Log(err)
	if now := l.must("redis-cli", "get", "a"); now != "2" || l.started() != started {
		t.Errorf("the Redis was touched: %q, %s, was %s", now, l.started(), started)
	}
}
