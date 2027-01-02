package loadfile

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc64"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// The formats that are taken.
const (
	PostgresCustom = "postgres_custom"
	PostgresSQL    = "postgres_sql"
	MySQLSQL       = "mysql_sql"
	RedisRDB       = "redis_rdb"
	MongoArchive   = "mongodb_archive"
	TarArchive     = "tar"
)

// Findings is what the first reading found: names and numbers, never content.
type Findings struct {
	// Empty: the database held nothing when the file was read; nil: not known.
	Empty *bool `json:"empty,omitempty"`
	Gzip  bool  `json:"gzip,omitempty"`
	// Version is of the server or program the dump was made with, when the file says it.
	Version string `json:"version,omitempty"`
	// Unpacked is the size of what the loader is given; 0: not known.
	Unpacked int64    `json:"unpacked,omitempty"`
	Tables   []string `json:"tables,omitempty"`
	// Holds: the file has tables, collections or keys in it, so a load that leaves none
	// behind has failed. nil: the first reading cannot see that.
	Holds *bool `json:"holds,omitempty"`
	// Databases are the sources a MongoDB archive holds; Database is MySQL's one.
	Databases []string `json:"databases,omitempty"`
	Database  string   `json:"database,omitempty"`
	Warnings  []string `json:"warnings,omitempty"`
	Restrict  bool     `json:"restrict,omitempty"`
	MariaDB   bool     `json:"mariadb,omitempty"`
	RDB       int      `json:"rdb,omitempty"`
	Volume    *Tree    `json:"volume,omitempty"`
}

var dumpHelp = map[string]string{
	"postgres": "pg_dump -Fc -d <database> -f dump.pgc",
	"mysql":    "mysqldump --single-transaction --routines --triggers --no-tablespaces <database> > dump.sql",
	"redis":    "redis-cli --rdb dump.rdb",
	"mongodb":  "mongodump --db=<database> --archive=dump.archive --gzip",
}

func wrongFormat(engine, what string) error {
	if what == "" {
		what = "not a format that can be loaded"
	}
	return refuse("this file is %s. Make one with: %s", what, dumpHelp[engine])
}

// sniff says what the first bytes are, when they say anything.
func sniff(head []byte) string {
	switch {
	case bytes.HasPrefix(head, []byte("PGDMP")):
		return PostgresCustom
	case bytes.HasPrefix(head, []byte("REDIS0")):
		return RedisRDB
	case len(head) >= 4 && binary.LittleEndian.Uint32(head) == mongoMagic:
		return MongoArchive
	case len(head) >= 262 && string(head[257:262]) == "ustar":
		return TarArchive
	case bytes.HasPrefix(head, []byte("PK\x03\x04")):
		return "a zip file"
	case bytes.HasPrefix(head, []byte("\x28\xb5\x2f\xfd")), bytes.HasPrefix(head, []byte("\xfd7zXZ")), bytes.HasPrefix(head, []byte("BZh")):
		return "compressed with something other than gzip"
	case bytes.HasPrefix(head, []byte("Rar!")):
		return "a rar file"
	case bytes.HasPrefix(head, []byte("*")):
		return "a Redis append-only file"
	case bytes.IndexByte(head, 0) >= 0:
		return "a binary file of an unknown kind"
	}
	return "" // text
}

// Target is the database the file is meant for.
type Target struct {
	Engine  string // postgres | mysql | redis | mongodb
	Version string // databases.engine_version; "" unknown
	User    string
}

// Database reads a database dump once completely.
func Database(ctx context.Context, path string, t Target) (string, Findings, error) {
	var f Findings
	s, err := Open(path)
	if err != nil {
		return "", f, err
	}
	defer s.Close()
	f.Gzip = s.Gzip
	head, err := s.Peek(512)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", f, err
	}
	if len(head) == 0 {
		return "", f, refuse("the file is empty")
	}
	kind := sniff(head)
	wrong := func() (string, Findings, error) {
		what := kind
		switch kind {
		case PostgresCustom:
			what = "a Postgres dump"
		case RedisRDB:
			what = "a Redis RDB file"
		case MongoArchive:
			what = "a MongoDB archive"
		case TarArchive:
			what = "a tar archive (the tar and folder formats of dumps are not taken)"
		case "":
			what = "SQL or other text"
		}
		return "", f, wrongFormat(t.Engine, what)
	}
	newer := func(what, v string) error {
		if v != "" && t.Version != "" && Major(v) > Major(t.Version) {
			return refuse("this dump is from %s %s, the database is %s. Upgrade the database first", what, v, t.Version)
		}
		return nil
	}
	// A cancelled upload is not read on.
	count := &counter{r: ctxReader{ctx, s.Reader}}
	body := bufio.NewReaderSize(count, 64<<10)
	switch {
	case t.Engine == "postgres" && kind == PostgresCustom:
		h, err := pgHead(body)
		if err != nil {
			return "", f, err
		}
		f.Version = h.server
		if err := newer("Postgres", h.server); err != nil {
			return "", f, err
		}
		if err := newer("pg_dump", h.program); err != nil {
			return "", f, err
		}
		// pg_restore checks the rest as it loads; here the file is read to its end.
		if _, err := io.Copy(io.Discard, body); err != nil {
			return "", f, err
		}
		return PostgresCustom, f, nil
	case t.Engine == "postgres" && kind == "":
		x, err := PostgresText(body, nil)
		if err != nil {
			return "", f, err
		}
		f.Version, f.Tables, f.Restrict, f.Unpacked = x.Version, x.Tables, x.Restrict, count.n
		f.Holds = &x.Creates
		if err := newer("Postgres", x.Version); err != nil {
			return "", f, err
		}
		// With the major version alone the minor is not known: the agent asks psql itself.
		if x.Restrict && strings.Contains(t.Version, ".") && !CanRestrict(t.Version) {
			return "", f, refuse("this dump is from a newer pg_dump than the database's psql knows. Make the dump with -Fc")
		}
		if err := f.whole(x, t.User); err != nil {
			return "", f, err
		}
		return PostgresSQL, f, nil
	case t.Engine == "mysql" && kind == "":
		x, err := MySQLText(body, nil)
		if err != nil {
			return "", f, err
		}
		f.Version, f.Tables, f.Database, f.MariaDB, f.Unpacked = x.Version, x.Tables, x.Database, x.MariaDB, count.n
		f.Holds = &x.Creates
		if x.MariaDB {
			f.Version = ""
			f.Warnings = append(f.Warnings, "This dump is from MariaDB, not MySQL. Most of it loads; if it does not, load MariaDB's data folder into a volume instead.")
		} else if err := newer("MySQL", x.Version); err != nil {
			return "", f, err
		}
		if err := f.whole(x, t.User); err != nil {
			return "", f, err
		}
		return MySQLSQL, f, nil
	case t.Engine == "redis" && kind == RedisRDB:
		v, sum, err := rdb(body)
		if err != nil {
			return "", f, err
		}
		if latest := rdbLatest(t.Version); v > latest {
			return "", f, refuse("this RDB file is of version %d and Redis %s reads up to %d. Upgrade the database first", v, t.Version, latest)
		}
		if !sum {
			f.Warnings = append(f.Warnings, "The file has no checksum, so ServerDock cannot tell whether it is complete.")
		}
		f.RDB, f.Unpacked = v, count.n
		// Read once more, the start of it, for whether it holds anything.
		again, err := Open(path)
		if err != nil {
			return "", f, err
		}
		defer again.Close()
		f.Holds = rdbHolds(again.Reader)
		return RedisRDB, f, nil
	case t.Engine == "mongodb" && kind == MongoArchive:
		a, err := mongoHead(body)
		if err != nil {
			return "", f, err
		}
		f.Version, f.Databases = a.server, a.databases
		// Each database of the list is there for a collection of it.
		holds := true
		f.Holds = &holds
		if err := newer("MongoDB", a.server); err != nil {
			return "", f, err
		}
		if _, err := io.Copy(io.Discard, body); err != nil {
			return "", f, err
		}
		return MongoArchive, f, nil
	}
	return wrong()
}

// whole refuses a tool's text without its end, and names what the dump expects to exist.
func (f *Findings) whole(x Text, user string) error {
	known, whole := x.Whole()
	switch {
	case known && !whole:
		return refuse("the end of this dump is missing: it is not complete. Make it again")
	case !known:
		f.Warnings = append(f.Warnings, "ServerDock cannot tell whether this file is complete.")
	}
	var others []string
	for _, r := range x.Roles {
		if r != user && r != "postgres" && r != "root" {
			others = append(others, r)
		}
	}
	if len(others) > 0 {
		f.Warnings = append(f.Warnings, "The dump names users that may not exist here: "+strings.Join(others[:min(len(others), 10)], ", ")+
			". If the load stops at one of them, make the dump without owners and definers.")
	}
	return nil
}

type counter struct {
	r io.Reader
	n int64
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// CanRestrict reports whether the psql of this server version knows \restrict (August 2025's
// releases: 13.22, 14.19, 15.14, 16.10, 17.6, and every 18).
func CanRestrict(version string) bool {
	major, minor, _ := strings.Cut(version, ".")
	m, _ := strconv.Atoi(major)
	n, _ := strconv.Atoi(strings.TrimFunc(minor, func(r rune) bool { return r < '0' || r > '9' }))
	first := map[int]int{13: 22, 14: 19, 15: 14, 16: 10, 17: 6}
	if m >= 18 {
		return true
	}
	want, ok := first[m]
	return ok && n >= want
}

// ---- Postgres custom format ----

type pgHeaderInfo struct{ server, program string }

var versionText = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9]{1,3}(\.[0-9]{1,3})?`) })

// pgHead reads the start of a custom-format archive (pg_backup_archiver.c, ReadHead).
func pgHead(r *bufio.Reader) (pgHeaderInfo, error) {
	var h pgHeaderInfo
	bad := refuse("the file starts like a custom-format dump and is damaged")
	var fixed [11]byte
	if _, err := io.ReadFull(r, fixed[:]); err != nil {
		return h, bad
	}
	maj, minor, intSize, format := int(fixed[5]), int(fixed[6]), int(fixed[8]), fixed[10]
	if maj != 1 || intSize < 1 || intSize > 8 {
		return h, bad
	}
	if format != 1 {
		return h, refuse("only the custom format (-Fc) and SQL text are taken")
	}
	readInt := func() (int64, error) {
		var b [9]byte
		if _, err := io.ReadFull(r, b[:1+intSize]); err != nil {
			return 0, bad
		}
		var v int64
		for i := intSize; i >= 1; i-- {
			v = v<<8 | int64(b[i])
		}
		if b[0] != 0 {
			v = -v
		}
		return v, nil
	}
	readString := func() (string, error) {
		n, err := readInt()
		if err != nil || n > 4096 {
			return "", bad
		}
		if n < 0 {
			return "", nil
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(r, b); err != nil {
			return "", bad
		}
		return string(b), nil
	}
	if minor >= 15 {
		if _, err := r.ReadByte(); err != nil { // compression algorithm
			return h, bad
		}
	} else if _, err := readInt(); err != nil {
		return h, err
	}
	for range 7 { // the time it was made
		if _, err := readInt(); err != nil {
			return h, err
		}
	}
	if _, err := readString(); err != nil { // the database's name
		return h, err
	}
	server, err := readString()
	if err != nil {
		return h, err
	}
	program, err := readString()
	if err != nil {
		return h, err
	}
	h.server, h.program = versionText().FindString(server), versionText().FindString(program)
	return h, nil
}

// ---- Redis ----

// Redis's checksum is CRC-64/Jones, with no inversion.
var jones = crc64.MakeTable(0x95ac9329ac4bc9b5)

// rdbSum is the running checksum of Redis: hash/crc64 inverts at both ends, so it is undone.
func rdbSum(sum uint64, p []byte) uint64 { return ^crc64.Update(^sum, jones, p) }

// rdb reads an RDB file to its end: its version, and whether its checksum was there and is
// right.
func rdb(r io.Reader) (int, bool, error) {
	var head [9]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return 0, false, refuse("the RDB file is cut")
	}
	v, err := strconv.Atoi(string(head[5:]))
	if err != nil || string(head[:5]) != "REDIS" {
		return 0, false, refuse("this is not an RDB file")
	}
	sum := rdbSum(0, head[:])
	// The last nine bytes are the end mark and the checksum: they are held back.
	buf := make([]byte, 64<<10)
	held := 0
	for {
		n, rerr := r.Read(buf[held:])
		held += n
		if held > 9 {
			sum = rdbSum(sum, buf[:held-9])
			held = copy(buf, buf[held-9:held])
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return 0, false, rerr
		}
	}
	if held != 9 || buf[0] != 0xff {
		return 0, false, refuse("the end of this RDB file is missing: it is not complete")
	}
	want := binary.LittleEndian.Uint64(buf[1:9])
	if want == 0 {
		return v, false, nil
	}
	if rdbSum(sum, buf[:1]) != want {
		return 0, false, refuse("the checksum of this RDB file is wrong: it is damaged or not complete")
	}
	return v, true, nil
}

// rdbLatest is the newest RDB version a Redis reads; unknown versions take what is current.
func rdbLatest(version string) int {
	major, rest, _ := strings.Cut(version, ".")
	minor, _, _ := strings.Cut(rest, ".")
	switch major {
	case "6":
		return 9
	case "7":
		switch minor {
		case "0":
			return 10
		case "2":
			return 11
		}
		return 12
	}
	return 12
}

// ---- MongoDB ----

const mongoMagic = 0x8199e26d

var mongoName = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9_-]{1,63}$`) })

// MongoSource reports whether a database of an archive may be the source of a load.
func MongoSource(name string) bool {
	return mongoName().MatchString(name) && name != "admin" && name != "config" && name != "local"
}

type mongoInfo struct {
	server    string
	databases []string
}

// mongoHead reads the prelude of an archive: a header document, one for each collection, and
// an end mark of four 0xff bytes.
func mongoHead(r io.Reader) (mongoInfo, error) {
	var a mongoInfo
	bad := refuse("the MongoDB archive is damaged or cut")
	var magic [4]byte
	if _, err := io.ReadFull(r, magic[:]); err != nil || binary.LittleEndian.Uint32(magic[:]) != mongoMagic {
		return a, bad
	}
	total := 0
	for first := true; ; first = false {
		var size [4]byte
		if _, err := io.ReadFull(r, size[:]); err != nil {
			return a, bad
		}
		n := int32(binary.LittleEndian.Uint32(size[:]))
		if n == -1 {
			break
		}
		if total += int(n); n < 5 || n > 1<<20 || total > 16<<20 {
			return a, bad
		}
		doc := make([]byte, n-4)
		if _, err := io.ReadFull(r, doc); err != nil {
			return a, bad
		}
		fields := bsonStrings(doc)
		if first {
			a.server = versionText().FindString(fields["server_version"])
			continue
		}
		if db := fields["db"]; MongoSource(db) && !slices.Contains(a.databases, db) && len(a.databases) < 100 {
			a.databases = append(a.databases, db)
		}
	}
	if len(a.databases) == 0 {
		return a, refuse("the archive holds no database that can be loaded (admin, config and local are never taken, and a name has only letters, digits, - and _)")
	}
	slices.Sort(a.databases)
	return a, nil
}

// bsonStrings reads the string fields of a document's body, stopping at what it cannot skip.
func bsonStrings(d []byte) map[string]string {
	out := map[string]string{}
	for len(d) > 1 {
		kind := d[0]
		i := bytes.IndexByte(d[1:], 0)
		if i < 0 {
			return out
		}
		name := string(d[1 : 1+i])
		d = d[i+2:]
		skip := 0
		switch kind {
		case 0x02, 0x03, 0x04:
			if len(d) < 4 {
				return out
			}
			n := int(binary.LittleEndian.Uint32(d))
			if kind == 0x02 {
				if n < 1 || n > len(d)-4 {
					return out
				}
				out[name] = string(d[4 : 4+n-1])
				skip = 4 + n
			} else {
				skip = n
			}
		case 0x08:
			skip = 1
		case 0x10:
			skip = 4
		case 0x01, 0x09, 0x11, 0x12:
			skip = 8
		case 0x0a:
		default:
			return out
		}
		if skip < 0 || skip > len(d) {
			return out
		}
		d = d[skip:]
	}
	return out
}

// ctxReader ends a reading whose upload was cancelled, or whose session ended.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
