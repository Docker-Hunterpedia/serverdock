package agentops

import (
	"io"
	"strings"
	"testing"
)

// A MySQL dump's GTID statement is not given to mysql, as with a restore, and an error's line
// stays the line of the file.
func TestLoadInputLeavesGTIDPurgedOut(t *testing.T) {
	const head, rest = "-- MySQL dump\n", "USE `app`;\nCREATE TABLE t(n int);\n"
	const gtid = "SET @@GLOBAL.GTID_PURGED=/*!80000 '+'*/ '152a15e4-04c6-11f2-9de7-dc9c798b4fe6:1,\n3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5';\n"
	src, dropped := loadInput(LoadArgs{Kind: "mysql_sql"}, strings.NewReader(head+gtid+rest), "")
	got, err := io.ReadAll(src)
	if err != nil || string(got) != head+rest || dropped() != 2 {
		t.Errorf("%v, %d lines left out, mysql reads %q", err, dropped(), got)
	}
	// Nothing is taken out of what is not a MySQL dump.
	src, _ = loadInput(LoadArgs{Kind: "postgres_sql"}, strings.NewReader(gtid), "\\restrict k\n")
	if got, _ := io.ReadAll(src); string(got) != "\\restrict k\n"+gtid {
		t.Errorf("psql reads %q", got)
	}
}
