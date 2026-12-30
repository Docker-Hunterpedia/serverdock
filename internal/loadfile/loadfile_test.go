package loadfile

import (
	"context"
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func file(t *testing.T, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func gz(data []byte) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write(data)
	_ = w.Close()
	return b.Bytes()
}

var (
	pg = Target{Engine: "postgres", Version: "17.6", User: "app"}
	my = Target{Engine: "mysql", Version: "8.4", User: "app"}
)

const pgText = "--\n-- PostgreSQL database dump\n--\n\n\\restrict k\n-- Dumped from database version 17.6\n\nCREATE TABLE public.users (\n    id integer\n);\nALTER TABLE public.users OWNER TO bob;\nCOPY public.users (id) FROM stdin;\n\\N\nCREATE DATABASE not_a_statement\n\\.\n\n--\n-- PostgreSQL database dump complete\n--\n\n\\unrestrict k\n\n"

func TestPostgresText(t *testing.T) {
	format, f, err := Database(context.Background(), file(t, []byte(pgText)), pg)
	if err != nil {
		t.Fatal(err)
	}
	if format != PostgresSQL || f.Version != "17.6" || !f.Restrict || strings.Join(f.Tables, ",") != "users" || f.Unpacked != int64(len(pgText)) {
		t.Errorf("%s %+v", format, f)
	}
	if len(f.Warnings) != 1 || !strings.Contains(f.Warnings[0], "bob") {
		t.Errorf("warnings %v", f.Warnings)
	}
	var out bytes.Buffer
	if _, err := PostgresText(bufio.NewReader(strings.NewReader(pgText)), &out); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); strings.Contains(got, `restrict`) || strings.Count(got, "\n") != strings.Count(pgText, "\n") || !strings.Contains(got, "\\N\nCREATE DATABASE not_a_statement\n\\.\n") {
		t.Errorf("filtered:\n%s", got)
	}
}

func TestPostgresTextRefused(t *testing.T) {
	head := "--\n-- PostgreSQL database dump\n--\n"
	end := "-- PostgreSQL database dump complete\n"
	for name, tc := range map[string]struct{ in, want string }{
		"-C":             {head + "CREATE DATABASE x WITH TEMPLATE = template0;\n" + end, "without -C"},
		"connect":        {head + "\\connect x\n" + end, "without -C"},
		"c":              {head + "\\c x\n" + end, "without -C"},
		"indented drop":  {"  drop database x;\n", "without -C"},
		"alter database": {"ALTER DATABASE x SET a = 1;\n", "without -C"},
		"shell":          {"\\! id\n", "-Fc"},
		"include":        {"\\i /etc/passwd\n", "-Fc"},
		"cluster":        {"--\n-- PostgreSQL database cluster dump\n--\n", "pg_dumpall"},
		"cut":            {head + "CREATE TABLE a (x int);\n", "missing"},
		"after the end":  {head + end + "DROP TABLE a;\n", "missing"},
		"newer":          {head + "-- Dumped from database version 18.1\n" + end, "Upgrade"},
		"mysql":          {"PGDMP", "damaged"},
		"zip":            {"PK\x03\x04", "zip"},
		"a redis file":   {"REDIS0012\xff", "Redis"},
		"empty":          {"", "empty"},
	} {
		if _, _, err := Database(context.Background(), file(t, []byte(tc.in)), pg); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, f, err := Database(context.Background(), file(t, []byte("create table a (x int);\n")), pg); err != nil || len(f.Warnings) != 1 {
		t.Errorf("plain text: %v %v", f.Warnings, err)
	}
}

const myText = "-- MySQL dump 10.13  Distrib 8.4.6\n-- Server version\t8.4.6\nCREATE DATABASE /*!32312 IF NOT EXISTS*/ `shop` /*!40100 DEFAULT CHARACTER SET utf8mb4 */ /*!80016 DEFAULT ENCRYPTION='N' */;\n\nUSE `shop`;\nCREATE TABLE `t` (\n  `id` int\n);\n/*!50003 CREATE*/ /*!50017 DEFINER=`bob`@`%`*/ /*!50003 TRIGGER x */;\n-- Dump completed on 2026-01-01\n"

func TestMySQLText(t *testing.T) {
	format, f, err := Database(context.Background(), file(t, gz([]byte(myText))), my)
	if err != nil {
		t.Fatal(err)
	}
	if format != MySQLSQL || !f.Gzip || f.Database != "shop" || f.Version != "8.4" || len(f.Warnings) != 1 {
		t.Errorf("%s %+v", format, f)
	}
	var out bytes.Buffer
	if _, err := MySQLText(bufio.NewReader(strings.NewReader(myText)), &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "USE `") || strings.Contains(out.String(), "CREATE DATABASE") {
		t.Errorf("filtered:\n%s", out.String())
	}
}

func TestMySQLTextRefused(t *testing.T) {
	for name, in := range map[string]string{
		"two names":    "USE `a`;\nUSE `b`;\n",
		"lower":        "use other\n",
		"comment":      "/*!40000 USE `other`*/;\n",
		"semicolon":    "use other;\n",
		"alone":        "USE\nother;\n",
		"create":       "create database x;\n",
		"drop":         "DROP DATABASE x;\n",
		"schema":       "create schema x;\n",
		"after other":  "; use other;\n",
		"comment pre":  "/* a */ use other;\n",
		"short":        "\\u other\n",
		"alter":        "ALTER DATABASE x CHARACTER SET latin1;\n",
		"cut":          "-- MySQL dump\nINSERT INTO t VALUES (1);\n",
		"mysql as pg?": "PGDMP",
	} {
		if _, _, err := Database(context.Background(), file(t, []byte(in)), my); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

func TestMariaDBSandboxLine(t *testing.T) {
	in := "/*M!999999\\- enable the sandbox mode */ \n-- MariaDB dump 10.19\nCREATE TABLE `t` (x int);\n-- Dump completed\n"
	_, f, err := Database(context.Background(), file(t, []byte(in)), my)
	if err != nil || !f.MariaDB || len(f.Warnings) != 1 {
		t.Fatalf("%v %+v", err, f)
	}
	var out bytes.Buffer
	_, _ = MySQLText(bufio.NewReader(strings.NewReader(in)), &out)
	if strings.Contains(out.String(), "sandbox") {
		t.Error("the sandbox line stayed")
	}
}

func TestLongLinesPass(t *testing.T) {
	long := "INSERT INTO t VALUES ('" + strings.Repeat("x", 300<<10) + "');\n"
	in := "COPY a (x) FROM stdin;\n" + strings.Repeat("y", 200<<10) + "\n\\.\n" + long
	var out bytes.Buffer
	if _, err := PostgresText(bufio.NewReaderSize(strings.NewReader(in), 64<<10), &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != in {
		t.Errorf("%d bytes of %d", out.Len(), len(in))
	}
	// A COPY statement longer than the buffer still starts its data.
	in = "COPY a (" + strings.Repeat("c,", 100<<10) + "c) FROM stdin;\n\\! x\n\\.\n"
	if _, err := PostgresText(bufio.NewReaderSize(strings.NewReader(in), 64<<10), nil); err != nil {
		t.Errorf("long COPY: %v", err)
	}
}

func TestRDB(t *testing.T) {
	if got := rdbSum(0, []byte("123456789")); got != 0xe9c6d914c4b8d9ca {
		t.Fatalf("crc %x", got)
	}
	good := []byte("REDIS0012\xfa\x09redis-ver\x057.4.5\xff")
	good = binary.LittleEndian.AppendUint64(good, rdbSum(0, good))
	r := Target{Engine: "redis", Version: "7.4"}
	if _, f, err := Database(context.Background(), file(t, good), r); err != nil || f.RDB != 12 || len(f.Warnings) != 0 {
		t.Fatalf("%v %+v", err, f)
	}
	bad := bytes.Clone(good)
	bad[12] ^= 1
	for name, in := range map[string][]byte{"wrong sum": bad, "cut": good[:len(good)-4], "newer": bytes.Replace(good, []byte("0012"), []byte("0099"), 1)} {
		if _, _, err := Database(context.Background(), file(t, in), r); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

func TestMongoSourceNames(t *testing.T) {
	for name, want := range map[string]bool{"shop": true, "a_b-1": true, "*": false, "a*": false, "a$b": false, `a\b`: false, "a.b": false, "admin": false, "config": false, "local": false, "": false, strings.Repeat("a", 64): false} {
		if MongoSource(name) != want {
			t.Errorf("%q", name)
		}
	}
}

func TestBomb(t *testing.T) {
	p := file(t, gz(make([]byte, 80<<20)))
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := io.Copy(io.Discard, s); err != ErrBomb {
		t.Errorf("%v", err)
	}
}

type ent struct {
	name, link string
	typ        byte
}

func tarOf(es ...ent) []byte {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, e := range es {
		h := &tar.Header{Name: e.name, Linkname: e.link, Typeflag: e.typ, Mode: 0o644, Uid: 501, Gid: 20}
		if e.typ == tar.TypeReg {
			h.Size = 1
		}
		_ = w.WriteHeader(h)
		if e.typ == tar.TypeReg {
			_, _ = w.Write([]byte("x"))
		}
	}
	_ = w.Close()
	return b.Bytes()
}

func names(t *testing.T, data []byte) (out []string) {
	r := tar.NewReader(bytes.NewReader(data))
	for {
		h, err := r.Next()
		if err != nil {
			return out
		}
		s := h.Name
		if h.Typeflag == tar.TypeLink {
			s += ">" + h.Linkname
		}
		if h.Uid != 1000 {
			t.Errorf("%s: owner %d", h.Name, h.Uid)
		}
		out = append(out, s)
	}
}

func TestVolume(t *testing.T) {
	one := tarOf(ent{"./", "", tar.TypeDir}, ent{"./uploads/", "", tar.TypeDir}, ent{"./uploads/a", "", tar.TypeReg}, ent{"./uploads/b", "uploads/a", tar.TypeLink})
	f, err := Volume(context.Background(), file(t, gz(one)))
	if err != nil {
		t.Fatal(err)
	}
	if f.Volume.Top != "uploads" || f.Volume.Entries != 3 || f.Volume.Bytes != 1 {
		t.Errorf("%+v", f.Volume)
	}
	var out bytes.Buffer
	sum, err := Rewrite(bytes.NewReader(one), &out, Options{StripTop: "uploads", Owner: true, UID: 1000, GID: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(names(t, out.Bytes()), " "); got != "./ a b>a" || sum.Entries != 3 || sum.Bytes != 1 {
		t.Errorf("%q %+v", got, sum)
	}
	two := tarOf(ent{"a/x", "", tar.TypeReg}, ent{"b/y", "", tar.TypeReg})
	// The folders an archive leaves out, and the volume's own, are written too.
	out.Reset()
	if sum, err := Rewrite(bytes.NewReader(two), &out, Options{Owner: true, UID: 1000, GID: 1000}); err != nil || sum.Entries != 5 {
		t.Fatal(err, sum)
	}
	if got := strings.Join(names(t, out.Bytes()), " "); got != "a/x b/y ./ a/ b/" {
		t.Errorf("%q", got)
	}
	if f, err := Volume(context.Background(), file(t, two)); err != nil || f.Volume.Top != "" {
		t.Errorf("two folders: %v %+v", err, f.Volume)
	}
	for name, es := range map[string][]ent{
		"absolute":      {{"/etc/x", "", tar.TypeReg}},
		"dots":          {{"uploads/../x", "", tar.TypeReg}},
		"link out":      {{"uploads/a", "", tar.TypeReg}, {"uploads/b", "../a", tar.TypeLink}},
		"device":        {{"uploads/d", "", tar.TypeChar}},
		"nothing in it": {},
	} {
		if _, err := Volume(context.Background(), file(t, tarOf(es...))); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	// Leaving the folder out must not make an absolute name of one, or keep a name outside it.
	for name, es := range map[string][]ent{
		"double slash":      {{"uploads//etc/x", "", tar.TypeReg}},
		"a link outside it": {{"uploads/a", "", tar.TypeReg}, {"uploads/b", "other/a", tar.TypeLink}},
		"outside the top":   {{"other/x", "", tar.TypeReg}},
	} {
		if _, err := Rewrite(bytes.NewReader(tarOf(es...)), io.Discard, Options{StripTop: "uploads"}); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	if _, err := Volume(context.Background(), file(t, one[:700])); err == nil {
		t.Error("a cut archive was taken")
	}
}

func TestMariaDBCollation(t *testing.T) {
	view := "/*!50001 SET collation_connection      = utf8mb4_uca1400_ai_ci */;\nINSERT INTO t VALUES ('_uca1400_');\n"
	var out bytes.Buffer
	if _, err := MySQLText(bufio.NewReader(strings.NewReader(view)), &out); err != nil || strings.Contains(out.String(), "collation") {
		t.Errorf("%v %q", err, out.String())
	}
	for _, in := range []string{") ENGINE=InnoDB COLLATE=utf8mb4_uca1400_ai_ci;\n", "  `a` varchar(9) COLLATE utf8mb4_uca1400_ai_ci,\n"} {
		if _, err := MySQLText(bufio.NewReader(strings.NewReader(in)), nil); err == nil {
			t.Errorf("%q taken", in)
		}
	}
}

// No program that runs as another user and no file capability comes with an archive,
// whatever owner is chosen.
func TestRewriteBringsNoSetuidAndNoCapability(t *testing.T) {
	var in bytes.Buffer
	w := tar.NewWriter(&in)
	for _, h := range []*tar.Header{
		{Name: "bin/", Typeflag: tar.TypeDir, Mode: 0o3775, Uid: 501},
		{Name: "bin/su", Typeflag: tar.TypeReg, Mode: 0o6755, Uid: 501, Size: 1, Format: tar.FormatPAX,
			PAXRecords: map[string]string{"SCHILY.xattr.security.capability": "\x01\x00\x00\x02", "SCHILY.xattr.user.x": "1"}},
	} {
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			_, _ = w.Write([]byte("x"))
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	for _, o := range []Options{{}, {Owner: true, UID: 0, GID: 0}} {
		var out bytes.Buffer
		if _, err := Rewrite(bytes.NewReader(in.Bytes()), &out, o); err != nil {
			t.Fatal(err)
		}
		r := tar.NewReader(&out)
		seen := 0
		for {
			h, err := r.Next()
			if err != nil {
				break
			}
			seen++
			if h.Mode&^0o1777 != 0 {
				t.Errorf("%+v: %s keeps mode %o", o, h.Name, h.Mode)
			}
			for k := range h.PAXRecords {
				if k != "mtime" && k != "atime" && k != "ctime" {
					t.Errorf("%+v: %s keeps the record %s", o, h.Name, k)
				}
			}
		}
		if seen < 2 {
			t.Fatal("entries", seen)
		}
	}
}
