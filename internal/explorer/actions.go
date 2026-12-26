package explorer

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

func splitRef(ref string) (project, service string, ok bool) {
	project, service, ok = strings.Cut(ref, "/")
	return project, service, ok && project != "" && service != "" && !strings.Contains(service, "/")
}

// ServiceIn names one database.
type ServiceIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
}

// Validate implements actions.Validator.
func (in ServiceIn) Validate() error {
	if _, _, ok := splitRef(in.Service); !ok || len(in.Service) > 200 {
		return errors.New("service: <project>/<service>")
	}
	return nil
}

// EnabledOut is what explorer.enable and .disable answer.
type EnabledOut struct {
	Service string `json:"service"`
	Enabled bool   `json:"enabled"`
	Note    string `json:"note,omitempty" doc:"what could not be done, to be shown"`
}

// TablesOut is what explorer.tables answers. It is also how the page learns what it can show:
// for Redis it holds no tables, and asks the database nothing.
type TablesOut struct {
	Engine  string `json:"engine" doc:"postgres, mysql or redis"`
	Enabled bool   `json:"enabled"`
	// AccountMissing: it was turned on, and the database refuses the account.
	AccountMissing bool `json:"account_missing,omitempty"`
	// OldAccount: an account of before could not be removed; it cannot sign in.
	OldAccount bool                     `json:"old_account_kept,omitempty"`
	Tables     []agentops.ExplorerTable `json:"tables"`
	Cut        bool                     `json:"cut,omitempty" doc:"there are more tables than are listed"`
}

// RowsIn names a page of one table.
type RowsIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Schema  string `json:"schema" doc:"as explorer.tables names it"`
	Table   string `json:"table"`
	Offset  int    `json:"offset,omitempty" doc:"the first row, 0 to 9950"`
}

// Validate implements actions.Validator.
func (in RowsIn) Validate() error {
	if err := (ServiceIn{in.Service}).Validate(); err != nil {
		return err
	}
	if in.Table == "" || len(in.Table) > 128 || len(in.Schema) > 128 || strings.ContainsRune(in.Table+in.Schema, 0) {
		return errors.New("table: the name of a table")
	}
	if in.Offset < 0 || in.Offset > agentops.ExplorerMaxOffset-agentops.ExplorerPage {
		return errors.New("offset: at most 10,000 rows can be looked through here: use your own client to go further")
	}
	return nil
}

// RowsOut is one page of a table.
type RowsOut struct {
	Columns        []agentops.ExplorerColumn  `json:"columns"`
	ColumnsLeft    int                        `json:"columns_left,omitempty" doc:"columns after the first 100, not shown"`
	Rows           [][]*agentops.ExplorerCell `json:"rows" doc:"a null cell is NULL"`
	Offset         int                        `json:"offset"`
	Estimate       int64                      `json:"estimate" doc:"the database's estimate of the table's rows, -1 unknown"`
	NoPrimaryKey   bool                       `json:"no_primary_key,omitempty" doc:"rows can repeat or be missing between pages"`
	RowSecurity    bool                       `json:"row_security,omitempty" doc:"the database's own rules may hide rows from the read-only account: no rows is not an empty table"`
	More           bool                       `json:"more,omitempty"`
	CutShort       bool                       `json:"cut_short,omitempty" doc:"the answer was full: fewer rows than a page"`
	AccountMissing bool                       `json:"account_missing,omitempty"`
}

// KeysIn asks for the next keys.
type KeysIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Pattern string `json:"pattern,omitempty" sd:"secret" doc:"as SCAN's MATCH, at most 200 characters"`
	Cursor  string `json:"cursor,omitempty" doc:"the cursor of the page before; empty: from the start"`
}

// Validate implements actions.Validator.
func (in KeysIn) Validate() error {
	if err := (ServiceIn{in.Service}).Validate(); err != nil {
		return err
	}
	if len([]rune(in.Pattern)) > agentops.ExplorerMaxPattern {
		return errors.New("pattern: at most 200 characters")
	}
	if len(in.Cursor) > 20 || strings.Trim(in.Cursor, "0123456789") != "" {
		return errors.New("cursor: as the page before answered it")
	}
	return nil
}

// KeysOut is a page of keys.
type KeysOut struct {
	Keys           []agentops.ExplorerKeyInfo `json:"keys"`
	Cursor         string                     `json:"cursor,omitempty" doc:"empty: the end"`
	CutShort       bool                       `json:"cut_short,omitempty" doc:"keys of this step were left out: a pattern finds them"`
	Note           string                     `json:"note" doc:"which of the server's databases was read"`
	AccountMissing bool                       `json:"account_missing,omitempty"`
}

// KeyIn names one key.
type KeyIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Key     string `json:"key" sd:"secret" doc:"the id explorer.keys answered: the key's bytes in base64"`
}

// Validate implements actions.Validator.
func (in KeyIn) Validate() error {
	if err := (ServiceIn{in.Service}).Validate(); err != nil {
		return err
	}
	if b, err := base64.StdEncoding.DecodeString(in.Key); err != nil || len(b) > agentops.ExplorerMaxKey {
		return errors.New("key: the id of a key")
	}
	return nil
}

// KeyOut is one key.
type KeyOut struct {
	Value          *agentops.ExplorerValue `json:"value"`
	AccountMissing bool                    `json:"account_missing,omitempty"`
}

const keptNote = "the account serverdock_reader was not removed and can no longer sign in: "

// whyKept is the rest of keptNote. holds names databases and counts, nothing from inside one.
func whyKept(holds string) string {
	if holds == "" {
		return "it has rights in a database that takes no connections"
	}
	return "it owns something (" + holds + "), which stays its own; give it to another role or remove it"
}

var errOff = "the data explorer is off for this database: turn it on first"

// RegisterActions adds explorer.*. Every one is for a signed-in admin; rows, keys and values
// ask for a fresh code, and each read is recorded with the database, never with a value or a
// key.
func RegisterActions(r *actions.Registry, e *Explorer) {
	target := func(in ServiceIn) string { return in.Service }
	actions.Register(r, actions.Def[ServiceIn, EnabledOut]{
		Name: "explorer.enable", Summary: "Turn on the data explorer of a database: the account serverdock_reader is added to the database (made anew if it is there). It cannot change your app's tables. ServerDock writes every query itself and runs it in a read-only transaction; the account alone could still make temporary tables, large objects and notifications.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, Target: target,
		Execute: func(ctx context.Context, c actions.Call, in ServiceIn) (EnabledOut, error) {
			return EnabledOut{Service: in.Service, Enabled: true}, e.enable(ctx, c.Actor, in.Service)
		},
	})
	actions.Register(r, actions.Def[ServiceIn, EnabledOut]{
		Name: "explorer.disable", Summary: "Turn off the data explorer of a database and remove its read-only account.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, Target: target,
		Execute: func(ctx context.Context, _ actions.Call, in ServiceIn) (EnabledOut, error) {
			kept, holds, err := e.disable(ctx, in.Service)
			out := EnabledOut{Service: in.Service}
			if kept {
				out.Note = keptNote + whyKept(agent.CleanText(holds, 300))
			}
			return out, err
		},
	})
	actions.Register(r, actions.Def[ServiceIn, TablesOut]{
		Name: "explorer.tables", Summary: "Whether the data explorer of a database is on, and its tables.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true, AuditRead: true, Target: target,
		Execute: func(ctx context.Context, _ actions.Call, in ServiceIn) (TablesOut, error) {
			res, d, off, err := e.read(ctx, in.Service, agentops.ExplorerReadArgs{What: agentops.ExplorerTables})
			if err != nil {
				return TablesOut{}, err
			}
			out := TablesOut{Engine: d.engine, Enabled: !off, OldAccount: d.kept, AccountMissing: res.NoAccount, Tables: res.Tables, Cut: res.TablesCut}
			if out.Tables == nil {
				out.Tables = []agentops.ExplorerTable{}
			}
			return out, nil
		},
	})
	actions.Register(r, actions.Def[RowsIn, RowsOut]{
		Name: "explorer.rows", Summary: "A page of 50 rows of a table or view, read only, long values cut. Opening a view runs its query.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, AuditRead: true,
		Target: func(in RowsIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in RowsIn) (RowsOut, error) {
			res, _, off, err := e.read(ctx, in.Service, agentops.ExplorerReadArgs{What: agentops.ExplorerRows, Schema: in.Schema, Table: in.Table, Offset: in.Offset})
			if err != nil || off {
				return RowsOut{}, offOr(off, err)
			}
			return RowsOut{Columns: res.Columns, ColumnsLeft: res.ColumnsLeft, Rows: res.Rows, Offset: in.Offset, Estimate: res.Estimate,
				NoPrimaryKey: res.NoPrimaryKey, RowSecurity: res.RowSecurity, More: res.More, CutShort: res.CutShort, AccountMissing: res.NoAccount}, nil
		},
	})
	actions.Register(r, actions.Def[KeysIn, KeysOut]{
		Name: "explorer.keys", Summary: "Keys of a Redis database, from a cursor, with their type and time to live. Database 0 only.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, AuditRead: true,
		Target: func(in KeysIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in KeysIn) (KeysOut, error) {
			cursor := in.Cursor
			if cursor == "" {
				cursor = "0"
			}
			res, _, off, err := e.read(ctx, in.Service, agentops.ExplorerReadArgs{What: agentops.ExplorerKeys, Pattern: agentops.Hide(in.Pattern), Cursor: cursor})
			if err != nil || off {
				return KeysOut{}, offOr(off, err)
			}
			if res.Cursor == "0" {
				res.Cursor = ""
			}
			return KeysOut{Note: "database 0 only", Keys: res.Keys, Cursor: res.Cursor, CutShort: res.CutShort, AccountMissing: res.NoAccount}, nil
		},
	})
	actions.Register(r, actions.Def[KeyIn, KeyOut]{
		Name: "explorer.key", Summary: "One key of a Redis database: its value, or the first 50 elements, long ones cut.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, AuditRead: true,
		Target: func(in KeyIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in KeyIn) (KeyOut, error) {
			key, err := base64.StdEncoding.DecodeString(in.Key)
			if err != nil {
				return KeyOut{}, actions.InvalidInput("key: the id of a key")
			}
			res, _, off, err := e.read(ctx, in.Service, agentops.ExplorerReadArgs{What: agentops.ExplorerKey, Key: agentops.Hide(key)})
			if err != nil || off {
				return KeyOut{}, offOr(off, err)
			}
			return KeyOut{Value: res.Value, AccountMissing: res.NoAccount}, nil
		},
	})
}

func offOr(off bool, err error) error {
	if off && err == nil {
		return actions.Conflict("%s", errOff)
	}
	return err
}
