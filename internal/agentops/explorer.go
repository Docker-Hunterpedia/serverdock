package agentops

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// The data explorer (plan 0047, C): explorer_account makes or removes the read-only account
// in a database, explorer_read reads as that account. Rows, key names, values and passwords
// are Hidden where they are arguments and are never part of an error.

// Bounds of the explorer.
const (
	ExplorerPage        = 50        // rows per page, and elements of a collection
	ExplorerMaxOffset   = 10_000    // how far into a table a page may start
	ExplorerColumns     = 100       // shown of one table
	ExplorerCellChars   = 1024      // of one value
	ExplorerAnswerBytes = 512 << 10 // of the values of one answer
	ExplorerMaxTables   = 500
	ExplorerMaxPattern  = 200
	ExplorerMaxKey      = 4096
	explorerMaxName     = 128
)

// ExplorerAccountArgs makes the read-only account anew (Enable) or removes it.
type ExplorerAccountArgs struct {
	Container string `json:"container"`
	Service   int64  `json:"service"`
	Engine    string `json:"engine"`
	Enable    bool   `json:"enable"`
	// Database and Admin are the database's name and its administrator, empty for Redis.
	Database string `json:"database"`
	Admin    string `json:"admin"`
	// AdminPassword is MySQL's root password or Redis's password; PostgreSQL's socket is used.
	AdminPassword Hidden[string] `json:"admin_password"`
	// Password is the account's, only with Enable.
	Password Hidden[string] `json:"password"`
}

var (
	// explorerDBRe keeps a database name from being read as a connection string.
	explorerDBRe       = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9_-]{1,63}$`) })
	explorerPasswordRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9a-f]{64}$`) })
	explorerCursorRe   = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9]{1,20}$`) })
)

func checkExplorerTarget(container string, service int64, engine, database string) error {
	err := errors.Join(checkContainer(container), checkService(service))
	switch engine {
	case "postgres", "mysql":
		if !explorerDBRe().MatchString(database) {
			err = errors.Join(err, fmt.Errorf("%w: database", errArgs))
		}
	case "redis":
	default:
		err = errors.Join(err, fmt.Errorf("%w: engine", errArgs))
	}
	return err
}

// Check validates the request.
func (a ExplorerAccountArgs) Check() error {
	err := checkExplorerTarget(a.Container, a.Service, a.Engine, a.Database)
	if a.Engine == "postgres" && !explorerDBRe().MatchString(a.Admin) {
		err = errors.Join(err, fmt.Errorf("%w: admin", errArgs))
	}
	if a.Engine != "postgres" && a.AdminPassword.Get() == "" {
		err = errors.Join(err, fmt.Errorf("%w: admin password", errArgs))
	}
	if a.Enable && !explorerPasswordRe().MatchString(a.Password.Get()) {
		err = errors.Join(err, fmt.Errorf("%w: password", errArgs))
	}
	return err
}

func (a ExplorerAccountArgs) wire() any {
	type plain ExplorerAccountArgs
	return struct {
		plain
		AdminPassword string `json:"admin_password"`
		Password      string `json:"password"`
	}{plain(a), a.AdminPassword.Get(), a.Password.Get()}
}

// What explorer_read reads.
const (
	ExplorerTables = "tables"
	ExplorerRows   = "rows"
	ExplorerKeys   = "keys"
	ExplorerKey    = "key"
)

// ExplorerAccountResult: Kept, the old account could not be removed and can no longer sign in.
type ExplorerAccountResult struct {
	Kept bool `json:"kept"`
	// Holds says what a PostgreSQL account that stays owns, by database.
	Holds string `json:"holds,omitempty"`
}

// ExplorerReadArgs is one read as the read-only account.
type ExplorerReadArgs struct {
	Container string         `json:"container"`
	Service   int64          `json:"service"`
	Engine    string         `json:"engine"`
	Database  string         `json:"database"`
	Password  Hidden[string] `json:"password"`
	What      string         `json:"what"`
	// Schema and Table name the table of rows. They are only ever looked up in the catalogue.
	Schema string `json:"schema"`
	Table  string `json:"table"`
	Offset int    `json:"offset"`
	// Pattern and Cursor are of keys; Key is the key of key, any bytes.
	Pattern Hidden[string] `json:"pattern"`
	Cursor  string         `json:"cursor"`
	Key     Hidden[[]byte] `json:"key"`
}

func explorerName(s string) bool {
	return s != "" && len(s) <= explorerMaxName && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

// Check validates the request.
func (a ExplorerReadArgs) Check() error {
	if err := checkExplorerTarget(a.Container, a.Service, a.Engine, a.Database); err != nil {
		return err
	}
	ok := explorerPasswordRe().MatchString(a.Password.Get())
	switch a.What {
	case ExplorerTables:
		ok = ok && a.Engine != "redis"
	case ExplorerRows:
		ok = ok && a.Engine != "redis" && explorerName(a.Schema) && explorerName(a.Table) && a.Offset >= 0 && a.Offset <= ExplorerMaxOffset-ExplorerPage
	case ExplorerKeys:
		p := a.Pattern.Get()
		ok = ok && a.Engine == "redis" && utf8.RuneCountInString(p) <= ExplorerMaxPattern && len(p) <= 4*ExplorerMaxPattern && explorerCursorRe().MatchString(a.Cursor)
	case ExplorerKey:
		ok = ok && a.Engine == "redis" && len(a.Key.Get()) <= ExplorerMaxKey
	default:
		ok = false
	}
	if !ok {
		return fmt.Errorf("%w: explorer read", errArgs)
	}
	return nil
}

func (a ExplorerReadArgs) wire() any {
	type plain ExplorerReadArgs
	return struct {
		plain
		Password string `json:"password"`
		Pattern  string `json:"pattern"`
		Key      []byte `json:"key"`
	}{plain(a), a.Password.Get(), a.Pattern.Get(), a.Key.Get()}
}

// Kinds of a cell.
const (
	CellText   = "text"
	CellBinary = "binary" // Text holds its first bytes in hexadecimal
	CellLarge  = "large"  // too large to be read
)

// ExplorerCell is one value. In a row, a missing cell (null) is NULL.
type ExplorerCell struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
	Size int64  `json:"size"` // of the whole value, in bytes
	Cut  bool   `json:"cut,omitempty"`
}

// The reasons a table of the list is not openable.
const (
	NotOpenableForeign = "foreign"
	NotOpenableOwner   = "owner"
)

// MySQLSystemDatabase reports whether name is one of MySQL's own databases, which hold
// its accounts and their password hashes.
func MySQLSystemDatabase(name string) bool {
	switch strings.ToLower(name) {
	case "mysql", "sys", "information_schema", "performance_schema":
		return true
	}
	return false
}

// ExplorerTable is one table or view of the list. Openable is false, and Reason set, for
// one that reads from another server, and for one whose reading would run code of a role
// that is not a superuser.
type ExplorerTable struct {
	Schema   string `json:"schema"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`     // table, view, materialized view or foreign table
	Estimate int64  `json:"estimate"` // of its rows, -1 unknown
	Openable bool   `json:"openable"`
	// Reason says why one is not openable: "foreign" (it reads from another server) or
	// "owner" (opening it would run code of a role that is not a superuser).
	Reason string `json:"reason,omitempty"`
}

// ExplorerColumn is one column.
type ExplorerColumn struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Key  bool   `json:"key"` // part of the primary key
}

// ExplorerKeyInfo is one key of the list.
type ExplorerKeyInfo struct {
	// ID is the key's bytes; empty when the name is too long to open.
	ID     []byte `json:"id"`
	Name   string `json:"name"` // for showing: quoted when it is not plain text, and cut
	Binary bool   `json:"binary"`
	Type   string `json:"type"`
	TTLMs  int64  `json:"ttl_ms"` // -1: none
}

// ExplorerItem is one element of a collection: a value, with the field of a hash, the score
// of a sorted set or the id of a stream entry in Name.
type ExplorerItem struct {
	Name  *ExplorerCell `json:"name"`
	Value *ExplorerCell `json:"value"`
}

// ExplorerValue is one key.
type ExplorerValue struct {
	Type  string `json:"type"`
	TTLMs int64  `json:"ttl_ms"`
	Bytes int64  `json:"bytes"` // MEMORY USAGE, or a string's length
	Count int64  `json:"count"` // elements of a collection
	// CountOnly: the elements are too large on average to be fetched.
	CountOnly bool           `json:"count_only,omitempty"`
	Value     *ExplorerCell  `json:"value"` // of a string
	Items     []ExplorerItem `json:"items"`
}

// ExplorerReadResult is explorer_read's.
type ExplorerReadResult struct {
	// NoAccount: the database refused the read-only account.
	NoAccount bool `json:"no_account,omitempty"`

	Tables    []ExplorerTable `json:"tables"`
	TablesCut bool            `json:"tables_cut,omitempty"`

	Columns      []ExplorerColumn  `json:"columns"`
	ColumnsLeft  int               `json:"columns_left,omitempty"`
	Rows         [][]*ExplorerCell `json:"rows"`
	Estimate     int64             `json:"estimate"`
	NoPrimaryKey bool              `json:"no_primary_key,omitempty"`
	// RowSecurity: the database's own rules may hide rows from the reader, so no rows is
	// not an empty table.
	RowSecurity bool `json:"row_security"`
	More        bool `json:"more,omitempty"`      // there is a further page
	CutShort    bool `json:"cut_short,omitempty"` // the answer was full: fewer rows or elements

	Keys   []ExplorerKeyInfo `json:"keys"`
	Cursor string            `json:"cursor,omitempty"` // "0" or empty: the end

	Value *ExplorerValue `json:"value"`
}

// ExplorerAccount runs explorer_account.
func (c *Client) ExplorerAccount(ctx context.Context, a ExplorerAccountArgs) (ExplorerAccountResult, error) {
	var r ExplorerAccountResult
	if err := a.Check(); err != nil {
		return r, err
	}
	err := c.call(ctx, agent.OpExplorerAccount, a.wire(), &r, nil)
	return r, err
}

// ExplorerRead runs explorer_read.
func (c *Client) ExplorerRead(ctx context.Context, a ExplorerReadArgs) (ExplorerReadResult, error) {
	var r ExplorerReadResult
	if err := a.Check(); err != nil {
		return r, err
	}
	err := c.call(ctx, agent.OpExplorerRead, a, &r, nil)
	return r, err
}
