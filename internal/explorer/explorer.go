// Package explorer is the data explorer (plan 0047, C): a read-only look at the tables of a
// PostgreSQL or MySQL database and the keys of a Redis one. It is read only because the
// database makes it so: ServerDock reads through an account of its own that may only read,
// and only an admin with a signed-in session sees it. Rows, keys and values are never stored,
// logged, recorded or put into an error.
package explorer

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Agent is the two ops of this server's agent.
type Agent interface {
	ExplorerAccount(context.Context, agentops.ExplorerAccountArgs) (agentops.ExplorerAccountResult, error)
	ExplorerRead(context.Context, agentops.ExplorerReadArgs) (agentops.ExplorerReadResult, error)
}

// Config is what the explorer needs.
type Config struct {
	DB    *store.Store
	Box   *secretbox.Box
	Agent Agent
	Log   *slog.Logger
	// Target is the running container of "<project>/<service>" on this server.
	Target func(ctx context.Context, ref string) (service int64, container string, err error)
	// Lock is the service's lock, so that the account is never changed during an upgrade or
	// a restore.
	Lock func(ctx context.Context, service int64) (unlock func(), err error)
}

// reads is how many databases are read at once; one at a time each.
const reads = 2

// Explorer serves the explorer.* actions.
type Explorer struct {
	c    Config
	mu   sync.Mutex
	busy map[int64]bool
}

// New makes the explorer. Nothing of it runs while nobody asks.
func New(c Config) *Explorer { return &Explorer{c: c, busy: map[int64]bool{}} }

func (e *Explorer) take(service int64) (func(), error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.busy[service] || len(e.busy) >= reads {
		return nil, actions.Conflict("busy, try again")
	}
	e.busy[service] = true
	return func() {
		e.mu.Lock()
		delete(e.busy, service)
		e.mu.Unlock()
	}, nil
}

// database is one database as the explorer asks it.
type database struct {
	service            int64
	container          string
	engine, name, user string
	// kept: an old account could only be shut.
	kept bool
}

// find names the database of ref. live: its running container is needed too.
func (e *Explorer) find(ctx context.Context, ref string) (database, error) {
	var d database
	project, name, ok := splitRef(ref)
	if !ok {
		return d, actions.InvalidInput("service: <project>/<service>")
	}
	var server sql.NullString
	err := e.c.DB.R.QueryRowContext(ctx, `SELECT s.id, d.engine, d.db_name, d.db_user, d.reader_kept, p.server_name
		FROM services s JOIN projects p ON p.id = s.project_id JOIN databases d ON d.service_id = s.id
		WHERE p.name = ? AND s.name = ?`, project, name).Scan(&d.service, &d.engine, &d.name, &d.user, &d.kept, &server)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return d, actions.NotFound("no database %s", ref)
	case err != nil:
		return d, err
	case server.Valid:
		return d, actions.Conflict("Data works on this server only")
	case d.engine != "postgres" && d.engine != "mysql" && d.engine != "redis":
		return d, actions.Conflict("the data explorer reads PostgreSQL, MySQL and Redis")
	}
	return d, nil
}

func (e *Explorer) running(ctx context.Context, ref string, d *database) error {
	service, container, err := e.c.Target(ctx, ref)
	if err != nil {
		return err
	}
	if service != d.service {
		return actions.Conflict("the service changed while this was asked: try again")
	}
	d.container = container
	return nil
}

// aad is what database_readers.password_enc is sealed under.
func aad(service int64) string {
	return "database_readers/" + strconv.FormatInt(service, 10) + "/password_enc"
}

// password opens the reader's password; on is false while the explorer is off.
func (e *Explorer) password(ctx context.Context, service int64) (password string, on bool, err error) {
	var sealed []byte
	err = e.c.DB.R.QueryRowContext(ctx, `SELECT password_enc FROM database_readers WHERE service_id = ?`, service).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	plain, err := e.c.Box.Open(aad(service), sealed)
	if err != nil {
		return "", true, actions.Unavailable("the password of the read-only account cannot be opened with this master key: turn the explorer off and on again")
	}
	return string(plain), true, nil
}

// account asks the agent to make (password) or remove the reader, as the administrator.
// refused: it is certain that no account came to be.
func (e *Explorer) account(ctx context.Context, d database, password string) (kept, refused bool, err error) {
	a, err := e.accountArgs(ctx, d, password)
	if err != nil {
		return false, true, err
	}
	return e.ask(ctx, a)
}

func (e *Explorer) ask(ctx context.Context, a agentops.ExplorerAccountArgs) (kept, refused bool, err error) {
	res, err := e.c.Agent.ExplorerAccount(ctx, a)
	var oe *agent.OpError
	return res.Kept, errors.As(err, &oe) && oe.Code == agent.CodeConflict, said(err)
}

// accountArgs reads what the agent needs from the database's variables.
func (e *Explorer) accountArgs(ctx context.Context, d database, password string) (agentops.ExplorerAccountArgs, error) {
	a := agentops.ExplorerAccountArgs{Container: d.container, Service: d.service, Engine: d.engine,
		Enable: password != "", Password: agentops.Hide(password)}
	if d.engine != "redis" {
		a.Database = d.name
	}
	env, _, err := deploy.Current(ctx, e.c.DB, e.c.Box, d.service)
	if err != nil {
		return a, actions.Unavailable("the variables of this database cannot be read right now")
	}
	missing := func(name string) error {
		return actions.Conflict("the variables of this database hold no %s", name)
	}
	switch d.engine {
	case "postgres":
		if a.Admin = env["POSTGRES_USER"]; a.Admin == "" {
			a.Admin = d.user
		}
	case "mysql":
		if env["MYSQL_ROOT_PASSWORD"] == "" {
			return a, missing("MYSQL_ROOT_PASSWORD")
		}
		a.AdminPassword = agentops.Hide(env["MYSQL_ROOT_PASSWORD"])
	case "redis":
		if env["REDIS_PASSWORD"] == "" {
			return a, missing("REDIS_PASSWORD")
		}
		a.AdminPassword = agentops.Hide(env["REDIS_PASSWORD"])
	}
	return a, nil
}

// said turns the agent's answer into the person's: the sentences of the explorer ops are
// ServerDock's own and hold nothing of the database.
func said(err error) error {
	var oe *agent.OpError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &oe) && oe.Code == agent.CodeNotFound:
		return actions.NotFound("%s", oe.Msg)
	case errors.As(err, &oe) && (oe.Code == agent.CodeConflict || oe.Code == agent.CodeTimeout):
		return actions.Conflict("%s", oe.Msg)
	}
	return actions.Unavailable("the database could not be asked")
}

func (e *Explorer) enable(ctx context.Context, actor actions.Actor, ref string) error {
	d, err := e.find(ctx, ref)
	if err != nil {
		return err
	}
	if err := own(d); err != nil {
		return err
	}
	unlock, err := e.c.Lock(ctx, d.service)
	if err != nil {
		return err
	}
	defer unlock()
	if err := e.running(ctx, ref, &d); err != nil {
		return err
	}
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	password := hex.EncodeToString(b)
	sealed, err := e.c.Box.Seal(aad(d.service), []byte(password))
	if err != nil {
		return actions.Unavailable("the password could not be sealed")
	}
	var user any
	if actor.Kind() == actions.KindUser {
		user = actor.ID()
	}
	// From here on a browser that goes away changes nothing. The record is written first: if
	// ServerDock stops here, the page says that the account is missing, never "off" while it
	// can sign in.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), enableWait)
	defer cancel()
	// What can be refused without asking the database is, before anything is written.
	args, err := e.accountArgs(ctx, d, password)
	if err != nil {
		return err
	}
	// The record of before, if there is one: a refusal puts it back.
	var before struct {
		sealed  []byte
		user    any
		created int64
	}
	if err := e.c.DB.R.QueryRowContext(ctx, `SELECT password_enc, created_by, created_at FROM database_readers WHERE service_id = ?`, d.service).
		Scan(&before.sealed, &before.user, &before.created); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := e.c.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO database_readers(service_id, account, password_enc, created_by, created_at)
			VALUES (?, 'serverdock_reader', ?, ?, ?) ON CONFLICT(service_id) DO UPDATE SET password_enc = excluded.password_enc,
			created_by = excluded.created_by, created_at = excluded.created_at`, d.service, sealed, user, time.Now().Unix())
		return err
	}); err != nil {
		return err
	}
	_, refused, err := e.ask(ctx, args)
	// Only a refusal takes the record back: after any other failure the account may be there.
	// An account of before may still be there after a refusal, so its record stays.
	if err == nil || refused {
		q, values := `UPDATE databases SET reader_kept = 0 WHERE service_id = ?`, []any{d.service}
		switch {
		case refused && before.sealed == nil:
			q = `DELETE FROM database_readers WHERE service_id = ?`
		case refused:
			q, values = `UPDATE database_readers SET password_enc = ?, created_by = ?, created_at = ? WHERE service_id = ?`,
				[]any{before.sealed, before.user, before.created, d.service}
		}
		if werr := e.c.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, q, values...)
			return err
		}); werr != nil {
			return werr
		}
	}
	return err
}

// enableWait bounds turning on, which goes on when the request is gone.
const enableWait = 5 * time.Minute

// own refuses MySQL's own databases, where the accounts and their password hashes are.
func own(d database) error {
	if d.engine == "mysql" && agentops.MySQLSystemDatabase(d.name) {
		return actions.Conflict("the data explorer does not open MySQL's own databases")
	}
	return nil
}

// disable removes the account from the database and then the row. A database that is down
// keeps both. kept: it could only be shut.
func (e *Explorer) disable(ctx context.Context, ref string) (kept bool, holds string, err error) {
	d, err := e.find(ctx, ref)
	if err != nil {
		return false, "", err
	}
	unlock, err := e.c.Lock(ctx, d.service)
	if err != nil {
		return false, "", err
	}
	defer unlock()
	if err := e.running(ctx, ref, &d); err != nil {
		return false, "", err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), enableWait)
	defer cancel()
	args, err := e.accountArgs(ctx, d, "")
	if err != nil {
		return false, "", err
	}
	res, err := e.c.Agent.ExplorerAccount(ctx, args)
	if err != nil {
		return false, "", said(err)
	}
	kept, holds = res.Kept, res.Holds
	return kept, holds, e.c.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE databases SET reader_kept = ? WHERE service_id = ?`, kept, d.service); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM database_readers WHERE service_id = ?`, d.service)
		return err
	})
}

// read asks as the reader. off: the explorer is not turned on.
func (e *Explorer) read(ctx context.Context, ref string, a agentops.ExplorerReadArgs) (res agentops.ExplorerReadResult, d database, off bool, err error) {
	if d, err = e.find(ctx, ref); err != nil {
		return
	}
	if err = own(d); err != nil {
		return
	}
	redis := a.What == agentops.ExplorerKeys || a.What == agentops.ExplorerKey
	if redis != (d.engine == "redis") && a.What != agentops.ExplorerTables {
		err = actions.Conflict("this database has no %s", a.What)
		return
	}
	password, on, err := e.password(ctx, d.service)
	if err != nil || !on {
		off = !on
		return
	}
	if d.engine == "redis" && a.What == agentops.ExplorerTables {
		return
	}
	release, err := e.take(d.service)
	if err != nil {
		return
	}
	defer release()
	if err = e.running(ctx, ref, &d); err != nil {
		return
	}
	a.Container, a.Service, a.Engine, a.Password = d.container, d.service, d.engine, agentops.Hide(password)
	if d.engine != "redis" {
		a.Database = d.name
		if d.engine == "mysql" && a.What == agentops.ExplorerRows && a.Schema == "" {
			a.Schema = d.name
		}
	}
	if a.Check() != nil {
		err = actions.InvalidInput("this cannot be asked of the database")
		return
	}
	res, err = e.c.Agent.ExplorerRead(ctx, a)
	// Redis forgets the account at a restart: the same account is set again, once.
	if err == nil && res.NoAccount && d.engine == "redis" {
		if err = e.again(ctx, d, password); err != nil {
			return
		}
		res, err = e.c.Agent.ExplorerRead(ctx, a)
	}
	err = said(err)
	return
}

func (e *Explorer) again(ctx context.Context, d database, password string) error {
	unlock, err := e.c.Lock(ctx, d.service)
	if err != nil {
		return err
	}
	defer unlock()
	// Turned off meanwhile: nothing is made.
	if now, on, err := e.password(ctx, d.service); err != nil || !on || now != password {
		return actions.Conflict("the explorer was changed meanwhile: try again")
	}
	_, _, err = e.account(ctx, d, password)
	return err
}
