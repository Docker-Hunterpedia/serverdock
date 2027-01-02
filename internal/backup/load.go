package backup

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/loadfile"
	"github.com/Docker-Hunterpedia/serverdock/internal/loads"
)

// Loading a dump into a managed database (plan 0057, D3 to D7). The frame is that of a
// restore: lock, backup first, hold, Replacing, needs_attention, release. How the database is
// emptied and which program reads belong to the load; a restore's commands are not touched.

// LoadOps is what a load needs of the agent.
type LoadOps interface {
	DatabaseLoad(ctx context.Context, a agentops.LoadArgs) (agentops.LoadInfo, error)
	DatabaseLoadIn(ctx context.Context, a agentops.LoadArgs, produce func(w io.Writer) error) (agentops.LoadResult, error)
}

// LoadSource is where the dump comes from: an uploaded file, or a dump program (D7). Write
// sends all of it, and returns an error unless it is whole: with a program as the source that
// means it ended with exit code 0.
type LoadSource struct {
	Format   string // loadfile's
	Database string // MongoDB: the archive's database to take
	// FileBytes is the size of the file, Unpacked of what the program reads (0: not known).
	FileBytes, Unpacked int64
	// Holds: the source has something in it; nil: not known. The count after the load is
	// judged by it.
	Holds *bool
	// Check, when set, is asked before anything is changed.
	Check func(ctx context.Context) error
	Write func(ctx context.Context, w io.Writer) error
}

// The stages of a load, written before each step that changes something.
const (
	stageStopping   = "stopping"
	stageClosing    = "closing"
	stagePreparing  = "preparing"
	stageLoading    = "loading"
	stageExchanging = "exchanging"
	stageLoaded     = "loaded"
	// A load that failed and was cleaned up: from here, too, the apps may write.
	stageCleared = "cleared"
)

// StoppedApp is an app a load stopped, and by which job: one a person stopped or started
// since is left as it is.
type StoppedApp struct {
	Service int64  `json:"service"`
	Ref     string `json:"ref"`
	Job     int64  `json:"job,omitempty"`
}

// ClosedAccess is what outside access was before a load closed it.
type ClosedAccess struct {
	Port   int             `json:"port"`
	Allow  json.RawMessage `json:"allow,omitempty"`
	Public bool            `json:"public,omitempty"`
}

// LoadReport is what a load says of itself.
type LoadReport struct {
	Tables int64 `json:"tables,omitempty"`
	// Keys is what Redis loaded, over all its databases, and Expired how many of the file's
	// had expired. CountUnknown: nothing is there, and ServerDock cannot tell whether the
	// file holds anything. AppendOnlyWasOn: it was switched on by hand before the load.
	Keys            int64 `json:"keys,omitempty"`
	Expired         int64 `json:"expired,omitempty"`
	CountUnknown    bool  `json:"count_unknown,omitempty"`
	AppendOnlyWasOn bool  `json:"append_only_was_on,omitempty"`
	// Accounts are named with their rights.
	NewAccounts     []string `json:"new_accounts,omitempty"`
	ChangedAccounts []string `json:"changed_accounts,omitempty"`
	GoneAccounts    []string `json:"gone_accounts,omitempty"`
	NewDatabases    []string `json:"new_databases,omitempty"`
	// ListsUnknown: the accounts could not be listed, or are too many to compare.
	ListsUnknown  bool `json:"lists_unknown,omitempty"`
	PasswordReset bool `json:"password_reset,omitempty"`
	// SignInUnchecked: whether a wrong password is refused could not be asked afterwards.
	SignInUnchecked bool     `json:"sign_in_unchecked,omitempty"`
	NotStarted      []string `json:"not_started,omitempty"`
}

func (p LoadReport) left() string {
	var parts []string
	add := func(what string, names []string) {
		if len(names) > 0 {
			parts = append(parts, what+" "+strings.Join(names[:min(len(names), 10)], ", "))
		}
	}
	add("account", p.NewAccounts)
	add("changed account", p.ChangedAccounts)
	add("removed account", p.GoneAccounts)
	add("database", p.NewDatabases)
	if p.ListsUnknown {
		parts = append(parts, "accounts or databases that could not be listed")
	}
	return strings.Join(parts, "; ")
}

// compare names what is different after a load.
func compare(before, after agentops.LoadInfo, own []string) (p LoadReport) {
	p.ListsUnknown = before.Truncated || after.Truncated
	old := map[string]agentops.Account{}
	for _, a := range before.Accounts {
		old[a.Name] = a
	}
	named := func(a agentops.Account) string {
		if a.Rights == "" {
			return a.Name
		}
		return a.Name + " (" + a.Rights + ")"
	}
	for _, a := range after.Accounts {
		was, ok := old[a.Name]
		switch {
		case !ok:
			p.NewAccounts = append(p.NewAccounts, named(a))
		case was.Digest != a.Digest:
			p.ChangedAccounts = append(p.ChangedAccounts, named(a))
		}
		delete(old, a.Name)
	}
	for _, a := range before.Accounts {
		if _, gone := old[a.Name]; gone {
			p.GoneAccounts = append(p.GoneAccounts, a.Name)
		}
	}
	for _, db := range after.Databases {
		if !slices.Contains(before.Databases, db) && !slices.Contains(own, db) {
			p.NewDatabases = append(p.NewDatabases, db)
		}
	}
	return p
}

// appAccount reports whether an account of the list is the app's own.
func appAccount(engine, user, name string) bool {
	switch engine {
	case databases.MySQL:
		return strings.HasPrefix(name, user+"@")
	case databases.MongoDB:
		return name == user+"@admin"
	}
	return name == user
}

// loadRun is one load while it runs.
type loadRun struct {
	r     *Runner
	ops   LoadOps
	l     loads.Load
	info  databases.Info
	args  agentops.LoadArgs
	job   int64
	actor actions.Actor
}

func (x *loadRun) set(ctx context.Context, column string, value any) error {
	_, err := x.r.d.DB.W.ExecContext(context.WithoutCancel(ctx), `UPDATE loads SET `+column+` = ? WHERE id = ?`, value, x.l.ID)
	return err
}

// loadArgs builds the args every step of a load needs from the database's live variables.
func (r *Runner) loadArgs(ctx context.Context, service int64, id string) (databases.Info, agentops.LoadArgs, map[string]string, error) {
	var a agentops.LoadArgs
	d := r.d
	info, err := databases.Lookup(ctx, d.DB.R, service)
	if err != nil {
		return info, a, nil, errors.New("the database no longer exists")
	}
	live, err := deploy.Live(ctx, d.DB, d.Box, service)
	if err != nil {
		return info, a, nil, errors.New("the database has no live version: deploy it first")
	}
	container, err := r.liveContainer(ctx, service, live.Deploy)
	if err != nil && info.Engine == databases.Redis {
		container, err = r.stoppedContainer(ctx, service, live.Deploy)
	}
	if err != nil {
		return info, a, nil, err
	}
	spec, err := dumpSpec(prepared{info: info, env: live.Env}, true)
	if err != nil {
		return info, a, nil, errors.New("the database has no password to load with")
	}
	a = agentops.LoadArgs{Container: container, Service: service, Engine: info.Engine, DB: info.DBName, User: info.User, ID: id, Env: spec.Env}
	if info.Engine == databases.Postgres {
		if a.Earlier, err = r.earlierLoads(ctx, service, id); err != nil {
			return info, a, nil, err
		}
	}
	switch info.Engine {
	case databases.Postgres:
		// PGOPTIONS of a restore is not a password, and the load sets its own.
		a.Env = a.Env[:min(len(a.Env), 1)]
	case databases.Redis:
		a.DB, a.User = "", ""
	}
	return info, a, live.Env, nil
}

// earlierLoads are the loads of the database that are over, done or failed: what one of them
// left under the load's names may go. One that ended incomplete may hold the only good copy.
func (r *Runner) earlierLoads(ctx context.Context, service int64, id string) ([]string, error) {
	rows, err := r.d.DB.R.QueryContext(ctx, `SELECT id FROM loads WHERE service_id = ? AND kind = 'database' AND state IN ('done', 'failed') AND stage <> '' AND id <> ? ORDER BY created_at DESC LIMIT 40`, service, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// appPassword is the saved password of the app's own account.
func appPassword(info databases.Info, env map[string]string) string {
	t, _ := databases.TemplateFor(info.Engine)
	return env[t.PassVar]
}

// fileSource reads an uploaded file again as the program is to get it.
func fileSource(l loads.Load, path string, f loadfile.Findings, database string) LoadSource {
	return LoadSource{
		Format: l.Format, Database: database, FileBytes: l.Bytes, Unpacked: f.Unpacked, Holds: f.Holds,
		Check: func(ctx context.Context) error {
			file, err := os.Open(path)
			if err != nil {
				return errors.New("the uploaded file is gone: upload it again")
			}
			defer file.Close()
			sum := sha256.New()
			if _, err := io.Copy(sum, ctxReader{ctx, file}); err != nil || hex.EncodeToString(sum.Sum(nil)) != l.SHA256 {
				return errors.New("the uploaded file is not the one that was checked: upload it again")
			}
			return nil
		},
		Write: func(ctx context.Context, w io.Writer) error {
			s, err := loadfile.Open(path)
			if err != nil {
				return err
			}
			defer s.Close()
			in := bufio.NewReaderSize(ctxReader{ctx, s}, 64<<10)
			switch l.Format {
			case loadfile.PostgresSQL:
				_, err = loadfile.PostgresText(in, w)
			case loadfile.MySQLSQL:
				_, err = loadfile.MySQLText(in, w)
			default:
				_, err = io.Copy(w, in)
			}
			return err
		},
	}
}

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

// loadRoom is how much must be free (D3 step 4).
func loadRoom(s LoadSource) uint64 {
	n := 5 * uint64(s.FileBytes)
	if s.Unpacked > 0 {
		n = 3 * uint64(s.Unpacked)
	}
	return n + 1<<30
}

// noRoom says what the load needs on Docker's disk, why, and what is free.
func noRoom(s LoadSource, need, free uint64) string {
	mb := func(n uint64) uint64 { return (n + 1<<20 - 1) >> 20 }
	why := fmt.Sprintf("its size when unpacked is not known, so five times the %d MB of the file", mb(uint64(s.FileBytes)))
	if s.Unpacked > 0 {
		why = fmt.Sprintf("three times the %d MB of the unpacked data", mb(uint64(s.Unpacked)))
	}
	return fmt.Sprintf("Not enough free space on Docker's disk: the load needs %d MB free (%s, and 1 GB that stays free) and %d MB are.", mb(need), why, mb(free))
}

// outcome is how a load ended.
type outcome struct {
	state, message string
	report         LoadReport
}

// LoadInto loads src into the database of service: D7's one way in, for an upload and for a
// dump program. The caller holds nothing; this takes the database's lock.
func (r *Runner) LoadInto(ctx context.Context, x *loadRun, src LoadSource, stop []int64, enqueued time.Time) outcome {
	d := r.d
	refused := func(format string, args ...any) outcome {
		return outcome{state: loads.Failed, message: fmt.Sprintf(format, args...) + " Nothing was changed."}
	}
	if src.Check != nil { // step 1
		if err := src.Check(ctx); err != nil {
			return refused("%s.", err.Error())
		}
	}
	before, err := x.step(ctx, agentops.LoadInspect) // steps 2 and 5
	if err != nil {
		return refused("The database could not be asked what it holds: %s.", loadErrText(err))
	}
	if before.Blocked != "" {
		return refused("%s.", upper(before.Blocked))
	}
	// The press asked for no code because the database was empty.
	if x.l.WasEmpty && !x.l.CodeAsked && !before.Empty {
		return refused("The database is not empty any more. Please press Load again.")
	}
	if !before.Empty {
		if err := d.needTarget(ctx, x.args.Service); err != nil {
			return refused("Set up a backup place first, or make a new database and load into that.")
		}
	}
	if d.DockerFree != nil { // step 4
		free, err := d.DockerFree(ctx)
		if err != nil {
			return refused("The free disk space cannot be read.")
		}
		if need := loadRoom(src); free < need {
			return refused("%s", noRoom(src, need, free))
		}
	}

	postgres := x.info.Engine == databases.Postgres
	// MySQL, MongoDB and Redis: the apps are stopped before the backup, so that the backup
	// holds all they wrote, and nothing fills the database between emptying and loading.
	// Whatever happens next, they are started again unless the database is left incomplete.
	var stopped []StoppedApp
	finish := func(o outcome) outcome {
		if o.state == "" {
			return o
		}
		o, ok := x.end(o, stopped)
		if !ok {
			return outcome{}
		}
		return o
	}
	if !postgres && len(stop) > 0 {
		if err := x.stage(ctx, stageStopping); err != nil {
			return refused("The load could not be written down.")
		}
		stopped, err = x.stopApps(ctx, stop)
		if err != nil {
			return finish(refused("%s.", upper(err.Error())))
		}
	}
	if !before.Empty { // step 3
		pre, err := r.backup(ctx, x.args.Service, "pre_restore", x.job)
		if pre > 0 {
			x.l.PreBackup = pre
			// Without it on the disk a later start could take the database for empty.
			if werr := x.write(ctx, "pre_backup_id = ?", pre); werr != nil && err == nil {
				err = errors.New("it could not be written down")
			}
		}
		if err != nil {
			return finish(refused("The backup before the load failed: %s.", agent.CleanText(err.Error(), 200)))
		}
	}
	if d.HoldDatabase != nil {
		release, err := d.HoldDatabase(ctx, x.args.Service)
		if err != nil {
			return finish(refused("%s.", upper(err.Error())))
		}
		defer release()
	}
	if d.Replacing != nil {
		if err := d.Replacing(ctx, x.args.Service); err != nil {
			return finish(refused("%s.", upper(err.Error())))
		}
	}

	// Step 6: the last look.
	if d.Refresh != nil {
		actor, err := d.Refresh.RefreshJobActor(ctx, x.actor, enqueued)
		if err != nil || !actor.Admin() {
			return finish(refused("Only an administrator loads a database."))
		}
	}
	if x.l.WasEmpty && !x.l.CodeAsked {
		now, err := x.step(ctx, agentops.LoadInspect)
		if err != nil || !now.Empty {
			return finish(refused("The database is not empty any more. Please press Load again."))
		}
	}

	// Step 7: outside access goes off and stays off.
	if err := x.stage(ctx, stageClosing); err != nil {
		return finish(refused("The load could not be written down."))
	}
	if err := x.closeAccess(ctx); err != nil {
		return finish(refused("Access from outside could not be turned off."))
	}

	// Step 8. MySQL's character set is kept, so that the database can be made again.
	if before.Charset != "" {
		if err := x.write(ctx, "charset = ?", before.Charset); err != nil {
			return finish(refused("The load could not be written down."))
		}
		x.l.Charset = before.Charset
	}
	// fail ends a load from here on: by the stage, as after a restart.
	fail := func(why string, ended bool) outcome {
		o, ok := x.settle(why, &before, ended)
		if !ok {
			return outcome{}
		}
		return finish(o)
	}
	if err := x.stage(ctx, stagePreparing); err != nil {
		return finish(refused("The load could not be written down."))
	}
	if _, err := x.step(ctx, agentops.LoadPrepare); err != nil {
		return fail("The database could not be prepared: "+loadErrText(err)+".", true)
	}
	if err := x.stage(ctx, stageLoading); err != nil {
		return fail("The load could not be written down.", true)
	}
	a := x.args
	a.Kind, a.Source = src.Format, src.Database
	if x.info.Engine == databases.Redis {
		a.Bytes = src.Unpacked
	}
	var readErr error
	res, err := x.ops.DatabaseLoadIn(ctx, a, func(w io.Writer) error {
		readErr = src.Write(ctx, w)
		return readErr
	})
	// After any error of the source the target is incomplete, whatever the program said.
	switch {
	case agentops.IsCode(err, agent.CodeDiskFull):
		return fail("Stopped: "+loadErrText(err)+".", false)
	case err != nil && readErr != nil && errors.Is(err, readErr):
		return fail("The dump stopped before its end.", false)
	case err != nil:
		return fail("The load stopped: "+loadErrText(err)+".", false)
	case res.Code != 0:
		return fail(loadStopped(x.l, res), true)
	}

	// Step 9.
	count, err := x.step(ctx, agentops.LoadCheck)
	if err != nil {
		return fail("What was loaded could not be checked: "+loadErrText(err)+".", true)
	}
	// The count decides: what holds something and left nothing is never "done".
	if why := nothingArrived(x.info.Engine, src, count); why != "" {
		return fail(why, true)
	}
	if postgres {
		if err := x.stage(ctx, stageExchanging); err != nil {
			return fail("The load could not be written down.", true)
		}
		// Not stopped by the job's cancel: it has its own time.
		if _, err := x.step(context.WithoutCancel(ctx), agentops.LoadExchange); err != nil {
			// Its answer may be an error after the names were exchanged: they are looked at.
			o, ok := x.settle(upper(loadErrText(err))+".", &before, true)
			if !ok {
				return outcome{}
			}
			if o.state != loads.Done {
				return finish(o)
			}
		} else {
			// The old database stays until it is on the disk that the load is over.
			if !x.written(stageLoaded) || x.dropOld() != nil {
				return outcome{}
			}
		}
	} else if !x.written(stageLoaded) {
		return outcome{}
	}
	out := x.after(context.WithoutCancel(ctx), before)
	if x.info.Engine == databases.Redis {
		out.report.Keys, out.report.Expired = count.Count, count.Expired
		out.report.AppendOnlyWasOn = before.AppendOnly
	} else {
		out.report.Tables = count.Count
	}
	out.report.CountUnknown = count.Count == 0 && count.Expired == 0 && src.Holds == nil
	if out.state == loads.Done {
		_, _ = d.DB.W.ExecContext(context.WithoutCancel(ctx), `UPDATE services SET needs_attention = NULL WHERE id = ? AND needs_attention = ?`, x.args.Service, deploy.AttentionRestoreInterrupted)
	}
	return finish(out)
}

// nothingArrived is why a load is a failed one when the database holds nothing afterwards,
// and "" when that is what the file says, or cannot be told from it.
func nothingArrived(engine string, src LoadSource, count agentops.LoadInfo) string {
	if count.Count > 0 || count.Expired > 0 || src.Holds == nil || !*src.Holds {
		return ""
	}
	switch engine {
	case databases.Redis:
		if count.ExpiredUnknown {
			return "The file holds keys and Redis has none. They may all have expired, which this version of Redis does not tell."
		}
		return "The file holds keys and Redis loaded none: it did not read the file."
	case databases.MongoDB:
		return "The file holds collections and none is there after loading it."
	}
	return "The file holds tables and none is there after loading it."
}

// after looks at a database that was loaded: who can sign in now, whether the app's own
// password still does, and whether a wrong one does not.
func (x *loadRun) after(ctx context.Context, before agentops.LoadInfo) outcome {
	out := x.accounts(ctx, before)
	check := x.r.d.CheckSignIn
	if check == nil || x.info.Engine == databases.Redis {
		return out
	}
	// A dump can change the server's own sign-in rules, which no list shows.
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	switch err := check(ctx, x.l.Service); {
	case errors.Is(err, databases.ErrNotRefused):
		out.state = loads.Failed
		out.message = "The data was loaded, but " + agent.CleanText(err.Error(), 200) + ". The dump may have changed how the database checks passwords: check it before you use it."
	case err != nil:
		x.r.d.Log.Warn("the sign-in of a loaded database could not be checked", "service", x.l.Service, "err", agent.CleanText(err.Error(), 160))
		out.report.SignInUnchecked = true
	}
	return out
}

func (x *loadRun) accounts(ctx context.Context, before agentops.LoadInfo) outcome {
	out := outcome{state: loads.Done}
	if x.info.Engine == databases.Redis {
		return out // an RDB file holds no accounts
	}
	after, err := x.step(ctx, agentops.LoadInspect)
	if err != nil {
		out.report.ListsUnknown = true
		out.state = loads.Failed
		out.message = "The data was loaded, but the database could not be asked about its accounts afterwards: the dump may have changed the administrator's password. Check the database before you use it."
		return out
	}
	out.report = compare(before, after, x.ownDatabases())
	// A dump that changed the app's own password locks the app out: the saved one is set
	// again, and the load counts as failed.
	for _, a := range after.Accounts {
		if !appAccount(x.info.Engine, x.info.User, a.Name) {
			continue
		}
		for _, b := range before.Accounts {
			if b.Name == a.Name && b.Password != a.Password && !out.report.PasswordReset {
				out.state = loads.Failed
				if err := x.resetPassword(ctx); err != nil {
					out.message = "The data was loaded, but the dump changed the password of the app's own account and it could not be set back."
					return out
				}
				out.report.PasswordReset = true
				out.message = "The data was loaded, but the dump changed the password of the app's own account. ServerDock set the saved one again."
			}
		}
	}
	return out
}

func (x *loadRun) ownDatabases() []string {
	return []string{x.info.DBName}
}

func (x *loadRun) resetPassword(ctx context.Context) error {
	_, _, env, err := x.r.loadArgs(ctx, x.args.Service, x.l.ID)
	if err != nil {
		return err
	}
	a := x.args
	a.Step, a.Password = agentops.LoadSetPassword, appPassword(x.info, env)
	if a.Password == "" {
		return errors.New("no saved password")
	}
	_, err = x.ops.DatabaseLoad(ctx, a)
	return err
}

// attention marks a database that was left incomplete, as a cut-off restore does.
func (r *Runner) attention(ctx context.Context, service int64) {
	_, _ = r.d.DB.W.ExecContext(context.WithoutCancel(ctx), `UPDATE services SET needs_attention = ? WHERE id = ? AND (needs_attention IS NULL OR needs_attention = ?)`,
		deploy.AttentionRestoreInterrupted, service, deploy.AttentionDeleteConfirmAgain)
}

// loadStopped is the fixed sentence of a program that stopped: the database's words can quote
// rows, so only the line, and a table of the first reading, are taken from them.
func loadStopped(l loads.Load, res agentops.LoadResult) string {
	msg := "The load failed"
	if res.Code == 137 {
		msg = "The database was stopped by its memory limit"
	}
	if res.Line > 0 {
		msg += " at line " + strconv.Itoa(res.Line)
	}
	var f loadfile.Findings
	if res.Table != "" && json.Unmarshal(l.Findings, &f) == nil && slices.Contains(f.Tables, res.Table) {
		msg += " at table " + res.Table
	}
	return msg + "."
}

// loadErrText is the agent's own words, which quote nothing of a dump.
func loadErrText(err error) string {
	var oe *agent.OpError
	if errors.As(err, &oe) {
		return agent.CleanText(oe.Msg, 240)
	}
	return "the agent did not answer"
}

func upper(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// closeAccess deletes the database's outside access, keeping what it was for the page.
func (x *loadRun) closeAccess(ctx context.Context) error {
	d := x.r.d
	return d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var c ClosedAccess
		var allow string
		err := tx.QueryRowContext(ctx, `SELECT public_port, allow_json, public FROM port_forwards WHERE service_id = ? AND mode <> 'plain'`, x.args.Service).Scan(&c.Port, &allow, &c.Public)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		c.Allow = json.RawMessage(allow)
		b, err := json.Marshal(c)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE loads SET outside_json = ? WHERE id = ?`, string(b), x.l.ID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM port_forwards WHERE service_id = ? AND mode <> 'plain'`, x.args.Service)
		return err
	})
}

// ---- stopping and starting apps (plan 0052) ----

// powerWait bounds the wait for one Stop.
const powerWait = 20 * time.Minute

// power runs services.stop or services.start as the person, and returns the job.
func (x *loadRun) power(ctx context.Context, action, ref string) (int64, error) {
	in, _ := json.Marshal(map[string]string{"service": ref})
	res, err := x.r.d.inv.InvokeAs(ctx, x.actor, action, in, actions.Options{RequestID: jobs.RequestID(x.job, 1)})
	if err != nil {
		return 0, err
	}
	out, ok := res.Out.(deploy.PowerOut)
	if !ok {
		return 0, errors.New("no job was queued")
	}
	return out.Job, nil
}

func (x *loadRun) waitJob(ctx context.Context, id int64) error {
	ctx, cancel := context.WithTimeout(ctx, powerWait)
	defer cancel()
	for {
		var state string
		if err := x.r.d.DB.R.QueryRowContext(ctx, `SELECT state FROM jobs WHERE id = ?`, id).Scan(&state); err != nil {
			return err
		}
		switch state {
		case jobs.StateSucceeded:
			return nil
		case jobs.StateFailed, jobs.StateCancelled:
			return errors.New("it did not stop")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// stopApps stops the apps that run, writing each down before it is stopped. One that is
// stopped already is left alone, also afterwards.
func (x *loadRun) stopApps(ctx context.Context, ids []int64) ([]StoppedApp, error) {
	var stopped []StoppedApp
	write := func() error {
		b, err := json.Marshal(stopped)
		if err != nil {
			return err
		}
		return x.write(ctx, "stopped_json = ?", string(b)) // durably: nothing else names them
	}
	for _, id := range ids {
		var ref string
		var down bool
		err := x.r.d.DB.R.QueryRowContext(ctx, `SELECT p.name || '/' || s.name, s.stopped_at IS NOT NULL OR s.active_deploy_id IS NULL FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, id).Scan(&ref, &down)
		if errors.Is(err, sql.ErrNoRows) || err == nil && down {
			continue
		}
		if err != nil {
			return stopped, errors.New("an app could not be read")
		}
		stopped = append(stopped, StoppedApp{Service: id, Ref: ref})
		if err := write(); err != nil {
			return stopped, errors.New("the load could not be written down")
		}
		job, err := x.power(ctx, "services.stop", ref)
		if err != nil {
			stopped = stopped[:len(stopped)-1]
			_ = write()
			return stopped, fmt.Errorf("%s could not be stopped: %s", ref, agent.CleanText(err.Error(), 160))
		}
		stopped[len(stopped)-1].Job = job
		if err := write(); err != nil {
			return stopped, errors.New("the load could not be written down")
		}
		if err := x.waitJob(ctx, job); err != nil {
			return stopped, fmt.Errorf("%s did not stop", ref)
		}
	}
	return stopped, nil
}

// startApps starts exactly the apps the load stopped and nobody touched since, and names the
// ones that could not be.
func (x *loadRun) startApps(ctx context.Context, stopped []StoppedApp) (failed []string) {
	for _, s := range stopped {
		var ours bool
		err := x.r.d.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM services WHERE id = ? AND stopped_at IS NOT NULL AND (stop_job_id = ? OR (? = 0)))`, s.Service, s.Job, s.Job).Scan(&ours)
		if err != nil {
			failed = append(failed, s.Ref)
			continue
		}
		if !ours {
			continue
		}
		if _, err := x.power(ctx, "services.start", s.Ref); err != nil {
			x.r.d.Log.Warn("an app a load stopped could not be started again", "service", s.Service, "err", agent.CleanText(err.Error(), 160))
			failed = append(failed, s.Ref)
		}
	}
	return failed
}
