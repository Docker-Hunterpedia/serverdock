package agentops

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// Plan 0067, D2: locked only by time and text together.
func TestAGivenUpLockIsKnownByTimeAndText(t *testing.T) {
	pg := "pg_dump: error: query failed: ERROR:  canceling statement due to statement timeout\npg_dump: detail: Query was: LOCK TABLE public.a IN ACCESS SHARE MODE"
	my := "mysqldump: Couldn't execute 'show create table `a`': Lock wait timeout exceeded; try restarting transaction (1205)"
	for _, c := range []struct {
		engine, stderr string
		ran            time.Duration
		want           bool
	}{
		{"postgres", pg, time.Hour, true},
		{"postgres", pg, time.Minute, false},
		{"postgres", "pg_dump: error: connection lost", time.Hour, false},
		{"postgres", "ERROR: canceling statement due to statement timeout\nQuery was: COPY a TO stdout", time.Hour, false},
		{"mysql", my, time.Hour, true},
		{"mysql", "mysqldump: Got error: 1205: Lock wait timeout", time.Hour, true},
		{"mysql", my, time.Minute, false},
		{"mysql", "mysqldump: Table `t1205` doesn't exist (1146)", time.Hour, false},
		{"redis", my, time.Hour, false},
	} {
		if got := gaveUpOnALock(DumpSpec{Engine: c.engine, LockWaitS: 1800}, c.ran, c.stderr); got != c.want {
			t.Errorf("%s after %s %q: %v", c.engine, c.ran, c.stderr, got)
		}
	}
	if gaveUpOnALock(DumpSpec{Engine: "postgres"}, time.Hour, pg) {
		t.Error("a dump without a limit of its own")
	}
}

// D4: a name is data of the app.
func TestQuoteTable(t *testing.T) {
	for name, want := range map[string]string{
		"orders":                 `"orders"`,
		"a\"b\\c\nd":             `"a?b?c?d"`,
		"@everyone":              `"?everyone"`,
		"https://evil.example/x": `"https???evil?example?x"`,
		"public.app":             `"public?app"`,
		"a\u202eb\u200bc":        `"a?b?c"`,
		"الطلبات":                `"الطلبات"`,
		"مُدُن":                  `"مُدُن"`,
		"किताब":                  `"किताब"`,
		"order_items $1-2 new":   `"order_items $1-2 new"`,
		strings.Repeat("x", 200): `"` + strings.Repeat("x", 64) + `"`,
		strings.Repeat("😀", 40):  `"` + strings.Repeat("?", 40) + `"`,
		strings.Repeat("ع", 100): `"` + strings.Repeat("ع", 32) + `"`,
		strings.Repeat("中", 100): `"` + strings.Repeat("中", 21) + `"`,
	} {
		if got := quoteTable(name); got != want || !utf8.ValidString(got) {
			t.Errorf("%q: %q, want %q", name, got, want)
		}
	}
}

// The agent's side: the database is asked once, and the answer's absence is said as such.
func TestALockedDumpNamesTheTable(t *testing.T) {
	long := strings.Repeat("中", 100)
	for name, c := range map[string]struct {
		answer, want string
	}{
		"named":      {`["public", "orders", 3]`, `Table "orders" (schema "public") is locked, and 2 more. Look for`},
		"one":        {`["public", "orders", 1]`, `Table "orders" (schema "public") is locked. Look for`},
		"nothing":    {"", "A table was locked. Look for"},
		"not json":   {"ERROR: permission denied", "A table was locked. Look for"},
		"long names": {`["` + long + `", "` + long + `", 1000000]`, "and 999999 more. Look for a migration or a transaction that was left open, then run the backup again."},
	} {
		t.Run(name, func(t *testing.T) {
			r, bucket, args := backupRig(t)
			args.Dump.LockWaitS, args.Dump.LockCmd = 1, []string{"ask-the-locks"}
			r.fd.execReply = func(cmd []string) (string, int) {
				if cmd[0] == "ask-the-locks" {
					return c.answer, 0
				}
				time.Sleep(1100 * time.Millisecond)
				return "", 1
			}
			r.fd.execStderr = "ERROR: canceling statement due to statement timeout\nQuery was: LOCK TABLE public.orders"
			_, err := r.cl.BackupRun(context.Background(), args)
			if !IsCode(err, agent.CodeLocked) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("%v", err)
			}
			if len(bucket.Keys()) != 0 {
				t.Fatal("an object was left")
			}
			// With the sentence before it, the advice is still whole in the 480 bytes of a reason.
			if whole := "the dump waited 30 minutes for a locked table and gave up. " + err.Error()[strings.Index(err.Error(), ": ")+2:]; len("the backup failed: "+whole) > 480 {
				t.Fatalf("%d bytes", len(whole))
			}
		})
	}
}
