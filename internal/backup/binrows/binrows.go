// Package binrows is test data for restore tests of MySQL and MariaDB: rows that a dump can
// easily get wrong, and the query that compares them. It is imported only by tests.
package binrows

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"strings"
)

// Rows is the number of rows in the table.
const Rows = 40

func lit(b []byte) string { return "x'" + hex.EncodeToString(b) + "'" }

// SQL creates the tables in the current database. The keys are BINARY(16), the first of
// them all zero; the values hold every byte, NUL, quotes, backslashes, line ends, Ctrl-Z,
// text that is not UTF-8 and emoji.
func SQL() string {
	every := make([]byte, 256)
	for i := range every {
		every[i] = byte(i)
	}
	special := [][]byte{
		{}, {0}, make([]byte, 1000), every, bytes.Repeat(every, 40),
		[]byte("'"), []byte(`"`), []byte(`\`), []byte(`\'\"\\`), []byte("';\nDROP TABLE t; --\n"),
		[]byte("a\r\nb\rc\n"), {0x1a, 0x04, 0x08, 0x09}, {0xff, 0xfe, 0xc3, 0x28, 0x80, 0x27}, {0xc3, 0x27, 0x5c},
		[]byte("DELIMITER ;;\n\\! true\n\\. x\n"), []byte("/*!40101 SET NAMES latin1 */;"),
	}
	r := rand.NewChaCha8([32]byte{7})
	var s strings.Builder
	s.WriteString(`SET NAMES utf8mb4;
CREATE TABLE t (id BINARY(16) PRIMARY KEY, b BLOB, lb LONGBLOB, vb VARBINARY(300), note TEXT CHARACTER SET utf8mb4,
  blen BIGINT AS (LENGTH(lb)) STORED, tag VARCHAR(40) AS (HEX(SUBSTR(id, 1, 8))) VIRTUAL, seen INT NOT NULL DEFAULT 0);
CREATE TABLE log (n INT AUTO_INCREMENT PRIMARY KEY, id BINARY(16));
`)
	for i := range Rows {
		id := make([]byte, 16)
		if i > 0 {
			_, _ = r.Read(id)
			id[0], id[15] = byte(i), []byte{0, ' ', '\'', '\\'}[i%4] // trailing bytes that are easily lost
		}
		v := special[i%len(special)]
		big := make([]byte, 70_000+i*3000)
		_, _ = r.Read(big)
		if i < len(special) {
			big = special[i]
		}
		fmt.Fprintf(&s, "INSERT INTO t(id, b, lb, vb, note) VALUES (%s, %s, %s, %s, 'row %d 😀🇸🇾 é \\' \\\\ \" \\0 end');\n",
			lit(id), lit(v[:min(len(v), 60_000)]), lit(big), lit(v[:min(len(v), 300)]), i)
	}
	// Triggers are made after the rows: if a restore fired them while it loads, seen and log
	// would differ.
	s.WriteString(`CREATE TRIGGER t_in BEFORE INSERT ON t FOR EACH ROW SET NEW.seen = NEW.seen + 1;
CREATE TRIGGER t_log AFTER INSERT ON t FOR EACH ROW INSERT INTO log(id) VALUES (NEW.id);
CREATE VIEW v AS SELECT id, blen FROM t;
`)
	return s.String()
}

// Scribble changes every table after the backup.
const Scribble = `DELETE FROM t WHERE seen = 0 LIMIT 5; UPDATE t SET b = 'changed', lb = 'changed'; INSERT INTO log(id) VALUES (x'01'); DROP TRIGGER t_log;
`

// Sum has one line for every row with a checksum of each column, the counts and the triggers.
const Sum = `SET NAMES utf8mb4;
SELECT HEX(id), SHA2(b, 256), LENGTH(b), SHA2(lb, 256), LENGTH(lb), SHA2(vb, 256), SHA2(note, 256), HEX(note), blen, tag, seen FROM t ORDER BY id;
SELECT COUNT(*) FROM t;
SELECT COUNT(*) FROM log;
SELECT COUNT(*), SUM(CRC32(CONCAT(HEX(id), blen))) FROM v;
SELECT trigger_name, action_timing, event_manipulation, action_statement FROM information_schema.triggers WHERE trigger_schema = DATABASE() ORDER BY 1;
`

// Fires inserts one row and says whether the triggers ran, then takes it out again.
const Fires = `INSERT INTO t(id) VALUES (x'ffffffffffffffffffffffffffffffff');
SELECT seen, (SELECT COUNT(*) FROM log WHERE id = x'ffffffffffffffffffffffffffffffff') FROM t WHERE id = x'ffffffffffffffffffffffffffffffff';
DELETE FROM t WHERE id = x'ffffffffffffffffffffffffffffffff'; DELETE FROM log WHERE id = x'ffffffffffffffffffffffffffffffff';
`
