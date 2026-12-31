package agentops

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

// The head of a dump of MySQL 9.7, as mysqldump writes it, and what follows.
const gtidHead = "-- MySQL dump 10.13  Distrib 9.7.4, for Linux (x86_64)\n--\n" +
	"SET @MYSQLDUMP_TEMP_LOG_BIN = @@SESSION.SQL_LOG_BIN;\nSET @@SESSION.SQL_LOG_BIN= 0;\n\n--\n-- GTID state at the beginning of the backup \n--\n\n"

const gtidSet = "SET @@GLOBAL.GTID_PURGED=/*!80000 '+'*/ '152a15e4-04c6-11f2-9de7-dc9c798b4fe6:1,\n3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5';\n"

const gtidBody = "\n--\n-- Current Database: `app`\n--\n\nUSE `app`;\nINSERT INTO `t` VALUES ('SET @@GLOBAL.GTID_PURGED=x;');\n" +
	"CREATE PROCEDURE p()\nBEGIN\nSET @@GLOBAL.GTID_PURGED='';\nEND ;;\n"

func TestWithoutGTIDPurged(t *testing.T) {
	long := "SET @@GLOBAL.GTID_PURGED=/*!80000 '+'*/ '" + strings.Repeat("3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5,\n", 5000) + strings.Repeat("a", 200<<10) + "';\n"
	row := "INSERT INTO `t` VALUES ('" + strings.Repeat("y", 64<<10-27) + gtidSet + strings.Repeat("z", 100<<10) + "');\n"
	for name, c := range map[string]struct{ in, want string }{
		"an old copy":                  {gtidHead + gtidSet + gtidBody, gtidHead + gtidBody},
		"a new copy":                   {gtidHead + gtidBody, gtidHead + gtidBody},
		"a long set of ids":            {gtidHead + long + gtidBody, gtidHead + gtidBody},
		"windows line ends":            {"SET @@GLOBAL.GTID_PURGED='a:1';\r\nUSE `app`;\r\n", "USE `app`;\r\n"},
		"only after a table":           {"CREATE TABLE t(a int);\n" + gtidSet, "CREATE TABLE t(a int);\n" + gtidSet},
		"not at the start of a line":   {"/* " + gtidSet, "/* " + gtidSet},
		"a long row at a buffer's end": {row, row},
		"cut inside the statement":     {gtidHead + gtidSet[:40], gtidHead + gtidSet[:40]},
		"no line end after it":         {gtidHead + strings.TrimSuffix(gtidSet, "\n"), gtidHead},
		"not ids":                      {gtidHead + "SET @@GLOBAL.GTID_PURGED=@x;\n" + gtidBody, gtidHead + "SET @@GLOBAL.GTID_PURGED=@x;\n" + gtidBody},
		"never ends":                   {gtidHead + "SET @@GLOBAL.GTID_PURGED='a:1,\nCREATE TABLE t(a int);\n", gtidHead + "SET @@GLOBAL.GTID_PURGED='a:1,\nCREATE TABLE t(a int);\n"},
		"another statement behind it":  {"SET @@GLOBAL.GTID_PURGED='a:1'; SELECT 1;\n", "SET @@GLOBAL.GTID_PURGED='a:1'; SELECT 1;\n"},
		"tagged ids":                   {"SET @@GLOBAL.GTID_PURGED='3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5:tag_a:1-3';\nUSE x;\n", "USE x;\n"},
		"too long to be it":            {"SET @@GLOBAL.GTID_PURGED='" + strings.Repeat("a:1,\n", 300<<10) + "';\n", "SET @@GLOBAL.GTID_PURGED='" + strings.Repeat("a:1,\n", 300<<10) + "';\n"},
		"the log lines stay":           {gtidHead, gtidHead},
		"nothing":                      {"", ""},
		"no line end":                  {"abc", "abc"},
	} {
		for how, r := range map[string]io.Reader{"whole": strings.NewReader(c.in), "byte by byte": iotest.OneByteReader(strings.NewReader(c.in))} {
			got, err := io.ReadAll(WithoutGTIDPurged(r))
			if err != nil || string(got) != c.want {
				t.Errorf("%s, %s: %v, %d bytes, want %d: %.300q", name, how, err, len(got), len(c.want), got)
			}
		}
		if err := iotest.TestReader(WithoutGTIDPurged(strings.NewReader(c.in)), []byte(c.want)); len(c.in) < 4096 && err != nil {
			t.Error(name, err)
		}
	}
	// A stream that breaks, breaks for the reader: a cut copy is not a whole one.
	broken := errors.New("tampered")
	for _, at := range []string{"", gtidHead, gtidHead + gtidSet[:30], gtidHead + gtidSet + gtidBody} {
		_, err := io.ReadAll(WithoutGTIDPurged(io.MultiReader(strings.NewReader(at), iotest.ErrReader(broken))))
		if !errors.Is(err, broken) {
			t.Errorf("after %d bytes: %v", len(at), err)
		}
	}
}
