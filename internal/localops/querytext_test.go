package localops

import (
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

func TestSafeQueryText(t *testing.T) {
	for _, c := range []struct {
		in, want string
		mysql    bool
	}{
		{in: `SELECT * FROM t WHERE a = $1`, want: `SELECT * FROM t WHERE a = $1`},
		{in: `select /* user=joe@example.com */ 1`, want: `select 1`},
		{in: "SELECT 1 -- joe@example.com\n, 2", want: `SELECT 1 , 2`},
		{in: `SELECT /* a /* b */ joe@example.com */ 1`, want: `SELECT 1`},
		{in: `SELECT 'joe@example.com', 'it''s', E'a\'b', x'ff', N'x'`, want: `SELECT ?, ?, ?, ?, ?`},
		{in: `SELECT $$joe@example.com$$, $tag$ $$ ' $tag$`, want: `SELECT ?, ?`},
		{in: `SELECT "odd -- name" FROM a$b`, want: `SELECT "odd -- name" FROM a$b`},
		{in: `INSERT INTO t VALUES ('x');  `, want: `INSERT INTO t VALUES (?);`},
		{in: "SELECT `a#b` FROM `t` WHERE x = ? # joe@example.com", want: "SELECT `a#b` FROM `t` WHERE x = ?", mysql: true},
		{in: `SELECT "joe@example.com"`, want: `SELECT ?`, mysql: true},
		{in: `WITH a AS (SELECT 1) SELECT * FROM a`, want: `WITH a AS (SELECT 1) SELECT * FROM a`},
		// Never shown: what is no statement of rows, and what the scanner is not certain of.
		{in: `ALTER ROLE app PASSWORD 'hunter2secret'`},
		{in: `CREATE USER a IDENTIFIED BY 'hunter2secret'`, mysql: true},
		{in: `SET password = 'hunter2secret'`},
		{in: `SELECT 1; ALTER ROLE app PASSWORD 'hunter2secret'`},
		{in: `/* SELECT */ ALTER ROLE app PASSWORD 'x'`},
		{in: `SELECT 'a\', 'hunter2secret'`},
		{in: `SELECT 'hunter2secret`},
		{in: `SELECT /* hunter2secret`},
		{in: `SELECT $x$ hunter2secret`},
		{in: `SELECT $ hunter2secret`},
		{in: `SELECT "hunter2secret`},
		{in: `SELECT /*! 'x' */ 1`, mysql: true},
		{in: "SELECT `a...", mysql: true},
		{in: `(SELECT 1)`},
		{in: ""},
		{in: "SELECT \x00"},
	} {
		got, ok := safeQueryText(c.in, c.mysql)
		if got != c.want || ok != (c.want != "") {
			t.Errorf("%q (mysql %v): %q %v, want %q", c.in, c.mysql, got, ok, c.want)
		}
	}
	long, ok := safeQueryText("SELECT "+strings.Repeat("a, ", 2000)+"a", false)
	if !ok || len([]rune(long)) > agentops.HealthTextMax+1 {
		t.Errorf("a long text is not cut: %d", len(long))
	}
}

// Whatever a statement holds, what was in a comment or a string is not in the answer.
func FuzzSafeQueryText(f *testing.F) {
	f.Add("x", "y")
	f.Add("*/ ", "$$ ' \" ` -- \\")
	f.Fuzz(func(t *testing.T, a, b string) {
		const mark = "Zq9secretZq9"
		lit := "SELECT '" + strings.ReplaceAll(a+mark+b, "'", "''") + "' FROM t"
		if got, ok := safeQueryText(lit, false); ok && strings.Contains(got, mark) {
			t.Errorf("%q: %q", lit, got)
		}
	})
}
