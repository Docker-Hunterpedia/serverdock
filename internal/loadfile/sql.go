package loadfile

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// prefixMax is how much of a line is looked at: a statement that names a database is short.
const prefixMax = 4 << 10

// lines walks a text line by line without ever holding a long one. fn gets the start of the
// line, its end (the last bytes) and its number, and says whether the line is to be blanked.
// out, if set, is written the lines that are not blanked; a blanked one stays as an empty line,
// so that the loader's line numbers stay the file's.
func lines(r *bufio.Reader, out io.Writer, fn func(prefix, suffix []byte, n int) (blank bool, err error)) error {
	var prefix, suffix []byte
	for n := 1; ; n++ {
		chunk, err := r.ReadSlice('\n')
		if len(chunk) == 0 && err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		prefix = append(prefix[:0], chunk[:min(len(chunk), prefixMax)]...)
		suffix = tail(suffix[:0], chunk)
		long := errors.Is(err, bufio.ErrBufferFull)
		var blank bool
		if !long {
			var ferr error
			if blank, ferr = fn(bytes.TrimRight(prefix, "\r\n"), bytes.TrimRight(suffix, "\r\n"), n); ferr != nil {
				return ferr
			}
		}
		if out != nil && !long {
			if blank {
				chunk = []byte("\n")
			}
			if _, werr := out.Write(chunk); werr != nil {
				return werr
			}
		}
		if long {
			// A line longer than the buffer is data. It is passed on as it is, and fn
			// sees it once, at its end, without the chance to blank it.
			for {
				if out != nil {
					if _, werr := out.Write(chunk); werr != nil {
						return werr
					}
				}
				if !errors.Is(err, bufio.ErrBufferFull) {
					break
				}
				chunk, err = r.ReadSlice('\n')
				suffix = tail(suffix, chunk)
			}
			if _, ferr := fn(bytes.TrimRight(prefix, "\r\n"), bytes.TrimRight(suffix, "\r\n"), n); ferr != nil {
				return ferr
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

const suffixMax = 64

func tail(have, chunk []byte) []byte {
	have = append(have, chunk[max(0, len(chunk)-suffixMax):]...)
	if len(have) > suffixMax {
		have = append(have[:0], have[len(have)-suffixMax:]...)
	}
	return have
}

// Text is what the first reading of SQL text found.
type Text struct {
	Version  string   // of the server it was made from
	Tables   []string // names of the strict form only
	Creates  bool     // it makes at least one table, whatever its name
	Roles    []string // owners and definers it names
	Database string   // MySQL: the one database a --databases dump names
	MariaDB  bool
	Restrict bool // Postgres: it has \restrict lines
	header   bool
	end      bool
}

// Whole reports whether the text is known to be complete; a text without a tool's header
// cannot be told.
func (t Text) Whole() (known, whole bool) { return t.header, t.end }

const maxNames = 500

var strictName = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`) })

func addName(list []string, name string) []string {
	name = strings.Trim(name, "\"`'")
	if len(list) >= maxNames || !strictName().MatchString(name) || slices.Contains(list, name) {
		return list
	}
	return append(list, name)
}

var (
	pgTable = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^CREATE (?:UNLOGGED )?TABLE (?:IF NOT EXISTS )?(?:"?[A-Za-z0-9_]+"?\.)?("?[A-Za-z0-9_]+"?)`)
	})
	pgOwner   = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^ALTER [A-Z ]+ .* OWNER TO ("?[A-Za-z0-9_]+"?);$`) })
	pgVersion = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^-- Dumped from database version ([0-9]{1,3}(\.[0-9]{1,3})?)`)
	})
	pgDBStmt = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)^\s*(?:(?:CREATE|DROP|ALTER)\s+DATABASE\b|\\connect\b|\\c(?:\s|$))`)
	})
)

const (
	pgHeader  = "-- PostgreSQL database dump"
	pgEnd     = "-- PostgreSQL database dump complete"
	pgCluster = "-- PostgreSQL database cluster dump"
)

// postgres is the state of one walk over Postgres text.
type postgres struct {
	Text
	copying bool
}

func (p *postgres) line(prefix, suffix []byte, n int) (bool, error) {
	if p.copying {
		if string(prefix) == `\.` {
			p.copying = false
		}
		return false, nil
	}
	if len(prefix) == 0 {
		return false, nil
	}
	s := string(prefix)
	if strings.HasPrefix(s, "--") {
		switch {
		case strings.HasPrefix(s, pgCluster):
			return false, refuse("this is a dump of a whole server (pg_dumpall). Make a dump of one database with pg_dump")
		case strings.HasPrefix(s, pgEnd):
			p.end = true
		case s == pgHeader && n < 40:
			p.header = true
		default:
			if m := pgVersion().FindStringSubmatch(s); m != nil && n < 60 {
				p.Version = m[1]
			}
		}
		return false, nil
	}
	if pgDBStmt().MatchString(s) {
		return false, refuse("line %d names a database: make the dump without -C (and not of a whole server)", n)
	}
	if s[0] == '\\' {
		switch word, _, _ := strings.Cut(s, " "); word {
		case `\restrict`, `\unrestrict`:
			p.Restrict = true
			return true, nil // ServerDock restricts psql itself, with a key of its own
		case `\.`:
			return false, nil
		}
		return false, refuse("line %d is a command of psql, not SQL: make the dump with -Fc", n)
	}
	p.end = false // something follows the end mark
	if strings.HasPrefix(s, "COPY ") && bytes.HasSuffix(suffix, []byte("FROM stdin;")) {
		p.copying = true
	}
	if strings.HasPrefix(s, "CREATE TABLE ") || strings.HasPrefix(s, "CREATE UNLOGGED TABLE ") || strings.HasPrefix(s, "CREATE MATERIALIZED VIEW ") {
		p.Creates = true
	}
	if m := pgTable().FindStringSubmatch(s); m != nil {
		p.Tables = addName(p.Tables, m[1])
	}
	if m := pgOwner().FindStringSubmatch(s); m != nil {
		p.Roles = addName(p.Roles, m[1])
	}
	return false, nil
}

// PostgresText reads Postgres SQL text. out, if set, receives what psql is given: the same
// text, with its own \restrict lines left empty.
func PostgresText(r *bufio.Reader, out io.Writer) (Text, error) {
	p := &postgres{}
	err := lines(r, out, p.line)
	return p.Text, err
}

var (
	myTable  = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile("^CREATE TABLE (?:IF NOT EXISTS )?`([A-Za-z0-9_]+)`") })
	myCreate = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile("^CREATE DATABASE (?:/\\*!32312 IF NOT EXISTS\\*/ )?`([^`]{1,64})`[^;]*(?:\\*/)?;$")
	})
	myUse          = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile("^USE `([^`]{1,64})`;$") })
	myCollationSet = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^/\*!\d+ SET collation_connection\s*=\s*[a-z0-9]+_uca1400_[a-z0-9_]+\s*\*/\s*;`)
	})
	myDefiner = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile("DEFINER=`([A-Za-z0-9_]+)`@") })
	myVersion = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^-- Server version\s+([0-9]{1,3}(\.[0-9]{1,3})?)`) })
	myDBStmt  = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)^(?:USE\b|(?:CREATE|DROP|ALTER)\s+(?:DATABASE|SCHEMA)\b|\\u(?:\s|$))`)
	})
	// The start of a statement behind comments: "/*!40000 USE x*/" runs in MySQL.
	myComment = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^(?:\s+|/\*!\d*|/\*M!\d*|/\*.*?\*/|;)`) })
)

const (
	myHeader      = "-- MySQL dump"
	mariaHeader   = "-- MariaDB dump"
	myEnd         = "-- Dump completed"
	mariaSandbox  = `/*!999999\- enable the sandbox mode */`
	mariaSandbox2 = `/*M!999999\- enable the sandbox mode */`
)

type mysql struct{ Text }

func (m *mysql) line(prefix, _ []byte, n int) (bool, error) {
	if len(prefix) == 0 {
		return false, nil
	}
	s := strings.TrimPrefix(string(prefix), "\uFEFF")
	if n <= 3 && (strings.HasPrefix(s, mariaSandbox) || strings.HasPrefix(s, mariaSandbox2)) {
		m.MariaDB = true
		return true, nil // the mysql program stops at it
	}
	if strings.HasPrefix(s, "--") {
		switch {
		case strings.HasPrefix(s, myEnd):
			m.end = true
		case strings.HasPrefix(s, myHeader) && n < 10:
			m.header = true
		case strings.HasPrefix(s, mariaHeader) && n < 10:
			m.header, m.MariaDB = true, true
		default:
			if v := myVersion().FindStringSubmatch(s); v != nil && n < 30 {
				m.Version = v[1]
			}
		}
		return false, nil
	}
	m.end = false
	// A view or trigger of a current MariaDB is dumped with its connection's collation, which
	// MySQL does not have. Only the session is set: left out, the load's own counts.
	if myCollationSet().MatchString(s) {
		return true, nil
	}
	// A table of a current MariaDB names a collation MySQL does not have. The load would
	// stop there, with the database already emptied: it is said before.
	if (s[0] == ')' || strings.HasPrefix(s, "  `") || strings.HasPrefix(s, "CREATE ")) && strings.Contains(s, "_uca1400_") {
		return false, refuse("line %d uses a collation of MariaDB that MySQL does not have, so this dump would not load. Make the dump with tables of a collation like utf8mb4_general_ci, or load MariaDB's data folder into a volume", n)
	}
	var name string
	if x := myCreate().FindStringSubmatch(s); x != nil {
		name = x[1]
	} else if x := myUse().FindStringSubmatch(s); x != nil {
		name = x[1]
	}
	if name != "" {
		if m.Database != "" && m.Database != name {
			return false, refuse("this dump holds several databases: make a dump of one database")
		}
		m.Database = name
		return true, nil
	}
	rest := s
	for {
		loc := myComment().FindStringIndex(rest)
		if loc == nil || loc[1] == 0 {
			break
		}
		rest = rest[loc[1]:]
	}
	if myDBStmt().MatchString(rest) {
		return false, refuse("line %d chooses or changes a database: make a dump of one database, without --databases for it", n)
	}
	if strings.HasPrefix(s, "CREATE TABLE ") {
		m.Creates = true
	}
	if x := myTable().FindStringSubmatch(s); x != nil {
		m.Tables = addName(m.Tables, x[1])
	}
	if strings.Contains(s, "DEFINER=") {
		if x := myDefiner().FindStringSubmatch(s); x != nil {
			m.Roles = addName(m.Roles, x[1])
		}
	}
	return false, nil
}

// MySQLText reads MySQL SQL text. out, if set, receives what mysql is given: the same text
// without the lines that choose the database and MariaDB's first line.
func MySQLText(r *bufio.Reader, out io.Writer) (Text, error) {
	m := &mysql{}
	err := lines(r, out, m.line)
	return m.Text, err
}

// Major is the first number of a version.
func Major(v string) int {
	v, _, _ = strings.Cut(v, ".")
	n, _ := strconv.Atoi(v)
	return n
}
