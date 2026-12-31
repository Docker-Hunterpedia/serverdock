package localops

import (
	"fmt"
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
		{in: `select /* user=joe@example.com */ 1`, want: `select ?`},
		{in: "SELECT 1 -- joe@example.com\n, 2", want: `SELECT ? , ?`},
		{in: `SELECT /* a /* b */ joe@example.com */ 1`, want: `SELECT ?`},
		{in: `SELECT 'joe@example.com', 'it''s', E'a\'b', x'ff', N'x'`, want: `SELECT ?, ?, ?, ?, ?`},
		{in: `SELECT $$joe@example.com$$, $tag$ $$ ' $tag$`, want: `SELECT ?, ?`},
		{in: `SELECT "odd -- name" FROM a$b`, want: `SELECT "odd -- name" FROM a$b`},
		{in: `INSERT INTO t VALUES ('x');  `, want: `INSERT INTO t VALUES (?);`},
		{in: "SELECT `a#b` FROM `t` WHERE x = ? # joe@example.com", want: "SELECT `a#b` FROM `t` WHERE x = ?", mysql: true},
		{in: `SELECT "joe@example.com"`, want: `SELECT ?`, mysql: true},
		{in: `WITH a AS (SELECT 1) SELECT * FROM a`, want: `WITH a AS (SELECT ?) SELECT * FROM a`},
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
		// Numbers are values too: a phone, card or ID number. PostgreSQL does not always write
		// $1 for them. Parameters and digits inside names stay.
		{in: `SELECT 963912345678, 4.5, -1, 0xff, 1e5, .5, 2.5e-7 FROM t1 WHERE a = $12`, want: `SELECT ?, ?, -?, ?, ?, ?, ? FROM t1 WHERE a = $12`},
		{in: `SELECT 963912345678, 4.5, -1, 0xff, 1E+5, 0b101 FROM t1 WHERE a = ?`, want: `SELECT ?, ?, -?, ?, ?, ? FROM t1 WHERE a = ?`, mysql: true},
		{in: `SELECT * FROM table2 WHERE card=4111111111111111 AND id IN (7,8, 9)`, want: `SELECT * FROM table2 WHERE card=? AND id IN (?,?, ?)`},
		{in: `INSERT INTO t2 VALUES (1, 2), (3_000, 4)`, want: `INSERT INTO t2 VALUES (?, ?), (?, ?)`},
		{in: `SELECT 1-2, a1.b2 FROM s3.t4 LIMIT 10`, want: `SELECT ?-?, a1.b2 FROM s3.t4 LIMIT ?`},
		// PostgreSQL ends a -- comment at a lone carriage return too; MySQL does not. Read the
		// other way, what is in a comment or a string comes out.
		{in: "SELECT $1 --x\r , $2 AS b /* note\n phone 963912 joe */", want: `SELECT $1 , $2 AS b`},
		{in: "SELECT 'x' --c\r, 'a\njoe secret -- '", want: `SELECT ? , ?`},
		{in: "SELECT 1 --c\r\n, 2", want: `SELECT ? , ?`},
		{in: "SELECT 1 -- joe\r phone\n, 2", want: `SELECT ? , ?`, mysql: true},
		// The sign of an exponent has a digit after it: otherwise it begins a comment.
		{in: `SELECT 1e--phone joe963`, want: `SELECT ?`},
		{in: `SELECT 1E+-- joe`, want: `SELECT ?+`},
		{in: `SELECT 1e-5, 2E+7`, want: `SELECT ?, ?`},
		// PostgreSQL 14 reads 0x1F as 0 and a name, and writes $1 for the 0 only.
		{in: `SELECT $1x1F, $2_912_345, $3::int, $4`, want: `SELECT ?, ?, $3::int, $4`},
		// x$e is a name: its e begins no E'...' string.
		{in: `SELECT x$e'a\' , 'joe secret --'`},
		// PostgreSQL 14 reads 1a$b$ as a number and a name: from there on it is not certain.
		{in: `SELECT 1a$b$ /* $b$ joe 963912 */ , 2`},
		{in: `SELECT 1a$b$, 'x $b$ joe secret' -- '`},
		{in: `SELECT $1a$b$ /* $b$ joe phone */ , $2`},
		// e is a name to MySQL, and no letter of its strings.
		{in: `SELECT e'joe\'s'`, mysql: true},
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

// No number of a statement is in the answer, however it is written.
func FuzzSafeQueryTextNumbers(f *testing.F) {
	f.Add(uint64(963912345678), uint64(5))
	f.Fuzz(func(t *testing.T, a, b uint64) {
		in := fmt.Sprintf("SELECT %d, -%d, %d.%d, 0x%x, %de%d, .%d FROM t1 WHERE p IN (%d,%d) AND q = $3", a, b, a, b, a, a, b%300, b, a, b)
		for _, mysql := range []bool{false, true} {
			got, ok := safeQueryText(in, mysql)
			rest := strings.NewReplacer("t1", "", "$3", "").Replace(got)
			if mysql {
				rest = strings.Replace(got, "t1", "", 1)
				rest = strings.Replace(rest, "$?", "", 1)
			}
			if !ok || strings.ContainsAny(rest, "0123456789") {
				t.Errorf("%q (mysql %v): %q %v", in, mysql, got, ok)
			}
		}
	})
}
