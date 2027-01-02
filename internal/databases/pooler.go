package databases

// The optional PgBouncer of a Postgres database (plan 0042 E): a service <db>-pool in the same
// project, made and changed through the ordinary service actions. Its two config files are
// pgbouncer.ini and a userlist holding the SCRAM secret copied from Postgres, never the
// password. Nothing here runs on a timer.

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// PoolerImage is pinned by the digest of its index (amd64 and arm64). It is a community
// image: its fixes reach users with a ServerDock release, through "Update pooler".
const PoolerImage = "edoburu/pgbouncer:v1.26.2-p0@sha256:001ba8507c02529935f25116d7ca678b95a1112c7b1d8b682f6d986b8c76f28c"

const (
	poolerSuffix   = "-pool"
	poolerIniFile  = "/etc/pgbouncer/pgbouncer.ini"
	poolerFileMode = "0444" // the image runs as a named user, who must be able to read them
	// PoolerMemoryMB is the memory limit a new pooler gets.
	PoolerMemoryMB = 64

	poolModeTransaction, poolModeSession = "transaction", "session"

	defaultMaxClients, defaultPoolSize = 200, 10
	// poolShare: a pooler takes at most a third of max_connections. An update starts the new
	// one before the old one stops, so for a moment there are two.
	poolShare = 3
)

const (
	// passwordNotAccepted is what "Update pooler" says when Postgres refuses the variable's
	// password.
	passwordNotAccepted = "The database does not accept this password yet. Changing the variable does not change it inside the database."
)

// The states of the pooler's copy of the password.
const (
	PasswordCurrent   = "current"
	PasswordOld       = "old"       // the pooler still has the old password
	PasswordMissing   = "missing"   // no copy yet (a clone, or a set-up that was cut off)
	PasswordUnchecked = "unchecked" // it matches the variable; the database could not be asked
)

// PoolerOps are the agent ops the pooler needs (agentops.Client).
type PoolerOps interface {
	ContainerList(ctx context.Context) (agentops.ListResult, error)
	ContainerInspect(ctx context.Context, id string) (agentops.ContainerState, error)
	DBCheck(ctx context.Context, a agentops.DBCheckArgs) (agentops.DBCheckResult, error)
	DBScramSecret(ctx context.Context, a agentops.DBScramSecretArgs) (agentops.SCRAMSecret, error)
}

// PoolerDeps is what the pooler needs.
type PoolerDeps struct {
	DB       *store.Store
	Box      *secretbox.Box
	Registry *actions.Registry // the pooler's service is made and changed through it
	Ops      PoolerOps
	Now      func() time.Time
	Log      *slog.Logger
}

// Pooler is the connection poolers of the databases.
type Pooler struct{ d PoolerDeps }

// PoolerSetIn is the input of databases.pooler_set. A setting left out keeps its value (a new
// pooler gets the default), so the service alone is "Update pooler".
type PoolerSetIn struct {
	Service    string `json:"service" doc:"<project>/<service> of the Postgres database"`
	Mode       string `json:"mode,omitempty" doc:"transaction (default; LISTEN, session SET, session advisory locks and temporary tables do not work, prepared statements do) or session"`
	MaxClients int    `json:"max_clients,omitempty" doc:"10 to 2000 client connections (default 200)"`
	PoolSize   int    `json:"pool_size,omitempty" doc:"1 to 50 connections to Postgres (default 10), at most a third of its max_connections"`
}

// Validate implements actions.Validator.
func (in PoolerSetIn) Validate() error {
	if err := validRef(in.Service); err != nil {
		return err
	}
	switch in.Mode {
	case "", poolModeTransaction, poolModeSession:
	default:
		return errors.New("mode must be transaction or session")
	}
	if in.MaxClients != 0 && (in.MaxClients < 10 || in.MaxClients > 2000) {
		return errors.New("max_clients must be 10 to 2000")
	}
	if in.PoolSize != 0 && (in.PoolSize < 1 || in.PoolSize > 50) {
		return errors.New("pool_size must be 1 to 50")
	}
	return nil
}

// PoolerRef is the input of databases.pooler_get and databases.pooler_remove.
type PoolerRef struct {
	Service string `json:"service" doc:"<project>/<service> of the Postgres database"`
}

// Validate implements actions.Validator.
func (in PoolerRef) Validate() error { return validRef(in.Service) }

func validRef(ref string) error {
	if _, _, ok := cut(ref); !ok || len(ref) > 128 {
		return errors.New("service must look like <project>/<service>")
	}
	return nil
}

// PoolerInfo is what the database page shows about its pooler. It holds no password.
type PoolerInfo struct {
	Service string `json:"service" doc:"<project>/<service> of the database"`
	Present bool   `json:"present"`
	Pooler  string `json:"pooler,omitempty" doc:"<project>/<service> of the pooler"`
	Mode    string `json:"mode,omitempty"`
	// MaxClients and PoolSize are the saved settings.
	MaxClients int    `json:"max_clients,omitempty"`
	PoolSize   int    `json:"pool_size,omitempty"`
	DirectURL  string `json:"direct_url" doc:"the connection string to Postgres itself, with the password left as <password>; use it for migrations"`
	PooledURL  string `json:"pooled_url,omitempty" doc:"the connection string through the pooler: only the host differs"`
	Password   string `json:"password_state,omitempty" doc:"of the running pooler: current, old (it still has the old password; until Update pooler the old password still signs in through it), missing (no pooler with a password runs), or unchecked (the database could not be asked)"`
	Update     bool   `json:"update_available" doc:"the pooler's image or files differ from what Update pooler would write"`
	Applied    bool   `json:"applied" doc:"the live pooler runs the saved image and files"`
	// DirectHolders are the services that hold the direct address. ServerDock changes none.
	DirectHolders []string `json:"direct_holders" doc:"services of the project whose variables hold the direct address"`
	PooledHolders []string `json:"pooled_holders" doc:"services of the project whose variables hold the pooled address: they stop working if the pooler is removed"`
}

// PoolerSetOut is the output of databases.pooler_set.
type PoolerSetOut struct {
	Pooler PoolerInfo `json:"pooler"`
	Job    int64      `json:"job" doc:"the pooler's deploy"`
	Notice string     `json:"notice"`
}

// PoolerRemoveOut is the output of databases.pooler_remove.
type PoolerRemoveOut struct {
	Pooler string `json:"pooler"`
	// PooledHolders are the services whose variables still hold the removed address.
	PooledHolders []string `json:"pooled_holders" doc:"services whose variables hold the pooled address, which no longer answers"`
	Job           int64    `json:"job" doc:"the delete of the pooler's service"`
}

// RegisterPooler registers databases.pooler_get, pooler_set and pooler_remove.
func RegisterPooler(r *actions.Registry, d PoolerDeps) *Pooler {
	if d.DB == nil || d.Registry == nil {
		panic("databases: RegisterPooler needs the database and the registry")
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	p := &Pooler{d: d}
	r.SetGuard(p.guard)
	actions.Register(r, actions.Def[PoolerRef, PoolerInfo]{
		Name: "databases.pooler_get", Summary: "A Postgres database's connection pooler: its settings, both connection strings (never a password), whether it has the current password, and which services hold the direct or the pooled address. Each read asks the database: do not poll it. After the password is changed inside the database, the old one still signs in through the pooler until it is updated.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, Target: func(in PoolerRef) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in PoolerRef) (PoolerInfo, error) {
			return p.get(ctx, in.Service)
		},
	})
	actions.Register(r, actions.Def[PoolerSetIn, PoolerSetOut]{
		Name: "databases.pooler_set", Summary: "Add a PgBouncer connection pooler to a Postgres database, change its settings, or update it (after a new password, an upgrade or a ServerDock release). It signs in to the database with the current password first. Needs a signed-in session; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in PoolerSetIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in PoolerSetIn) (PoolerSetOut, error) {
			return p.set(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[PoolerRef, PoolerRemoveOut]{
		Name: "databases.pooler_remove", Summary: "Delete a database's connection pooler. Apps that use the pooled address stop working. Needs a signed-in session and the exact <project>/<service> of the database as Confirm; API tokens are always denied.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, Target: func(in PoolerRef) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in PoolerRef) (PoolerRemoveOut, error) {
			return p.remove(ctx, c, in)
		},
	})
	return p
}

// pooled is one database with what its pooler needs.
type pooled struct {
	Info
	project, name string
	enrolled      bool
	row           *poolerRow // nil: no pooler
}

type poolerRow struct {
	id                   int64
	name                 string
	mode                 string
	maxClients, poolSize int
}

func (x pooled) poolerName() string { return x.name + poolerSuffix }
func (x pooled) poolerRef() string  { return x.project + "/" + x.poolerName() }

func (x pooled) url(host string) string {
	return fmt.Sprintf("postgres://%s:<password>@%s:%d/%s", x.User, host, templates[Postgres].Port, x.DBName)
}

func (p *Pooler) load(ctx context.Context, ref string) (pooled, error) {
	var x pooled
	info, err := LookupRef(ctx, p.d.DB.R, ref)
	if err != nil {
		return x, err
	}
	if info.Engine != Postgres {
		return x, actions.Conflict("a connection pooler is offered for Postgres only")
	}
	x.Info = info
	x.project, x.name, _ = cut(info.Ref)
	if err := p.d.DB.R.QueryRowContext(ctx, `SELECT p.server_name IS NOT NULL FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, info.ServiceID).Scan(&x.enrolled); err != nil {
		return x, err
	}
	var row poolerRow
	err = p.d.DB.R.QueryRowContext(ctx, `SELECT d.service_id, s.name, d.mode, d.max_clients, d.pool_size FROM db_poolers d JOIN services s ON s.id = d.service_id WHERE d.database_id = ?`, info.ServiceID).
		Scan(&row.id, &row.name, &row.mode, &row.maxClients, &row.poolSize)
	switch {
	case err == nil:
		x.row = &row
	case !errors.Is(err, sql.ErrNoRows):
		return x, err
	}
	return x, nil
}

// poolerINI is the pooler's configuration: exactly one database, never "*", no console users,
// no socket, no periodic statistics line.
func poolerINI(dbHost, dbName, mode string, maxClients, poolSize int) string {
	return fmt.Sprintf(`; Written by ServerDock. Change it with the database's pooler settings.
[databases]
%[2]s = host=%[1]s port=5432 dbname=%[2]s

[pgbouncer]
listen_addr = 0.0.0.0
listen_port = 5432
unix_socket_dir =
auth_type = scram-sha-256
auth_file = %[6]s
pool_mode = %[3]s
max_client_conn = %[4]d
default_pool_size = %[5]d
max_db_connections = %[5]d
max_prepared_statements = 200
ignore_startup_parameters = extra_float_digits
log_connections = 0
log_disconnections = 0
log_stats = 0
`, dbHost, dbName, mode, maxClients, poolSize, deploy.PoolerAuthFile)
}

// userlist names the one user and the SCRAM secret copied from Postgres. The database entry
// names no user, so PgBouncer signs in to Postgres with what the client proved.
func userlist(user, secret string) string { return `"` + user + `" "` + secret + `"` + "\n" }

// secretOf reads the SCRAM secret back from a userlist.
func secretOf(list string) string {
	parts := strings.Split(strings.TrimSpace(list), `"`)
	if len(parts) != 5 {
		return ""
	}
	return parts[3]
}

// matchesSecret reports whether password is the one the SCRAM secret was made of.
func matchesSecret(secret, password string) bool {
	rest, ok := strings.CutPrefix(secret, "SCRAM-SHA-256$")
	head, keys, ok2 := strings.Cut(rest, "$")
	iterText, saltText, ok3 := strings.Cut(head, ":")
	storedText, _, ok4 := strings.Cut(keys, ":")
	iter, err := strconv.Atoi(iterText)
	salt, err2 := base64.StdEncoding.DecodeString(saltText)
	stored, err3 := base64.StdEncoding.DecodeString(storedText)
	if !ok || !ok2 || !ok3 || !ok4 || err != nil || err2 != nil || err3 != nil || iter < 1 || iter > 1_000_000 {
		return false
	}
	salted, err := pbkdf2.Key(sha256.New, password, salt, iter, sha256.Size)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, salted)
	mac.Write([]byte("Client Key"))
	sum := sha256.Sum256(mac.Sum(nil))
	return subtle.ConstantTimeCompare(sum[:], stored) == 1
}

// container is the running container of the database's live deploy.
func (p *Pooler) container(ctx context.Context, service int64) (string, error) {
	notRunning := actions.Conflict("the database is not running: deploy it first")
	if p.d.Ops == nil {
		return "", actions.Unavailable("the local agent is not available")
	}
	var dep sql.NullInt64
	if err := p.d.DB.R.QueryRowContext(ctx, `SELECT active_deploy_id FROM services WHERE id = ?`, service).Scan(&dep); err != nil {
		return "", err
	}
	if !dep.Valid {
		return "", notRunning
	}
	list, err := p.d.Ops.ContainerList(ctx)
	if err != nil {
		return "", actions.Unavailable("Docker could not list the containers")
	}
	svc, want := strconv.FormatInt(service, 10), strconv.FormatInt(dep.Int64, 10)
	for _, c := range list.Containers {
		if c.Unowned || c.Labels.Service != svc || c.Labels.Deploy != want {
			continue
		}
		if st, err := p.d.Ops.ContainerInspect(ctx, c.ID); err == nil && st.Owned && st.Running {
			return c.ID, nil
		}
	}
	return "", notRunning
}

// opRefusal words an agent's refusal for the page. The ops never answer with a secret.
func opRefusal(err error) error {
	var oe *agent.OpError
	if errors.As(err, &oe) {
		return actions.Conflict("%s", agent.CleanText(oe.Msg, 240))
	}
	return actions.Unavailable("the database could not be asked")
}

func (p *Pooler) set(ctx context.Context, c actions.Call, in PoolerSetIn) (PoolerSetOut, error) {
	var out PoolerSetOut
	x, err := p.load(ctx, in.Service)
	if err != nil {
		return out, err
	}
	if x.DBName == "pgbouncer" {
		return out, actions.Conflict("a database named pgbouncer cannot have a pooler: PgBouncer keeps that name for itself")
	}
	if x.enrolled {
		return out, actions.Conflict("a connection pooler is not available for a database on an enrolled server")
	}
	if x.row == nil && len(x.poolerName()) > 30 {
		return out, actions.Conflict("the pooler would be named %s, which is longer than 30 characters", x.poolerName())
	}
	if err := p.notDeleting(ctx, p.d.DB.R, x.ServiceID); err != nil {
		return out, err
	}
	env, _, err := deploy.Current(ctx, p.d.DB, p.d.Box, x.ServiceID)
	if err != nil {
		return out, actions.Unavailable("the database's variables cannot be read")
	}
	t := templates[Postgres]
	password := env[t.PassVar]
	if password == "" {
		return out, actions.Conflict("the database has no %s variable", t.PassVar)
	}
	container, err := p.container(ctx, x.ServiceID)
	if err != nil {
		return out, err
	}
	check, err := p.d.Ops.DBCheck(ctx, agentops.DBCheckArgs{Container: container, Service: x.ServiceID, Engine: Postgres,
		Env: agentops.Hide([]string{t.UserVar + "=" + x.User, t.PassVar + "=" + password, t.DBVar + "=" + x.DBName})})
	if err != nil {
		return out, opRefusal(err)
	}
	if !check.OK {
		return out, actions.Conflict("%s", passwordNotAccepted)
	}

	set := poolerRow{mode: poolModeTransaction, maxClients: defaultMaxClients, poolSize: min(defaultPoolSize, max(check.MaxConnections/poolShare, 1))}
	if x.row != nil {
		set = *x.row
	}
	if in.Mode != "" {
		set.mode = in.Mode
	}
	if in.MaxClients != 0 {
		set.maxClients = in.MaxClients
	}
	if in.PoolSize != 0 {
		set.poolSize = in.PoolSize
	}
	if set.poolSize > check.MaxConnections/poolShare {
		return out, actions.InvalidInput("pool_size %d is more than a third of the database's max_connections (%d)", set.poolSize, check.MaxConnections)
	}
	secret, err := p.d.Ops.DBScramSecret(ctx, agentops.DBScramSecretArgs{Container: container, Service: x.ServiceID, User: x.User})
	if err != nil {
		return out, opRefusal(err)
	}

	// From here on something changes. Every step can be run again, so a call that was cut off
	// is finished by the next one.
	ref := x.poolerRef()
	id, err := p.ensureService(ctx, c, x, set)
	if err != nil {
		return out, err
	}
	var memory, cpus sql.NullInt64
	var image string
	var noNewPrivileges bool
	if err := p.d.DB.R.QueryRowContext(ctx, `SELECT memory_mb, cpus_milli, no_new_privileges, image_ref FROM services WHERE id = ?`, id).Scan(&memory, &cpus, &noNewPrivileges, &image); err != nil {
		return out, err
	}
	fail := func(step string, err error) (PoolerSetOut, error) {
		return PoolerSetOut{}, actions.Conflict("the pooler %s is not finished: %s failed: %s. Press Update pooler to try again", ref, step, userText(err))
	}
	// A memory limit somebody chose stays; no-new-privileges is always on.
	if !memory.Valid || memory.Int64 == 0 || !noNewPrivileges {
		limits := map[string]any{"service": ref, "memory_mb": PoolerMemoryMB, "no_new_privileges": true}
		if memory.Int64 > 0 {
			limits["memory_mb"] = memory.Int64
		}
		if cpus.Int64 > 0 {
			limits["cpus_milli"] = cpus.Int64
		}
		if _, err := p.call(ctx, c, "services.set_resources", limits, ""); err != nil {
			return fail("setting its memory limit", err)
		}
	}
	if image != PoolerImage {
		if _, err := p.call(ctx, c, "services.update", map[string]any{"service": ref, "image_ref": PoolerImage}, ""); err != nil {
			return fail("setting its image", err)
		}
	}
	res, err := p.call(ctx, c, "services.files_get", map[string]any{"service": ref}, "")
	if err != nil {
		return fail("reading its files", err)
	}
	files, ok := res.Out.(deploy.FilesGetOut)
	if !ok {
		return fail("reading its files", errors.New("unexpected answer"))
	}
	if _, err := p.call(ctx, c, "services.files_set", deploy.FilesSetIn{Service: ref, BaseVersion: files.Version, Files: []deploy.FileIn{
		{Path: poolerIniFile, Mode: poolerFileMode, Content: poolerINI(x.name, x.DBName, set.mode, set.maxClients, set.poolSize)},
		{Path: deploy.PoolerAuthFile, Mode: poolerFileMode, Secret: true, Content: userlist(x.User, secret.Secret.Get())},
	}}, ""); err != nil {
		return fail("writing its files", err)
	}
	kept, err := deploy.KeptBack(ctx, p.d.DB.R, ref)
	if err != nil {
		return fail("reading whether it is stopped or locked", err)
	}
	switch kept {
	case deploy.KeptStopped:
		out.Notice = "Saved. The pooler is stopped, so it was not deployed and stays stopped."
	case deploy.KeptLocked:
		out.Notice = "Saved. The pooler is locked, so it was not deployed. Deploy it when the lock is lifted."
	default:
		res, err = p.call(ctx, c, "services.deploy", map[string]any{"service": ref}, "")
		if err != nil {
			return fail("queuing its deploy", err)
		}
		if dep, ok := res.Out.(deploy.DeployOut); ok {
			out.Job = dep.Job
		}
		out.Notice = "Saved, and the pooler's deploy is queued. Apps keep the address they have: change them to the pooled one yourself."
	}
	if out.Pooler, err = p.get(ctx, in.Service); err != nil {
		return out, err
	}
	return out, nil
}

// notDeleting refuses a database whose delete is queued or running.
func (p *Pooler) notDeleting(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, service int64) error {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE kind = ? AND lock_key = ? AND state IN ('queued', 'running')`,
		jobs.KindServiceDelete, jobs.LockKey(service)).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return actions.Conflict("the database is being deleted")
	}
	return nil
}

// ensureService makes the pooler's service and its db_poolers row, and saves the settings.
// The row is written before any file, so no secret is ever in a service the database's delete
// does not know.
func (p *Pooler) ensureService(ctx context.Context, c actions.Call, x pooled, set poolerRow) (int64, error) {
	var id int64
	if x.row != nil {
		id = x.row.id
	} else {
		var image string
		var used bool
		find := func() error {
			return p.d.DB.R.QueryRowContext(ctx, `SELECT s.id, s.image_ref, s.env_version_id IS NOT NULL OR s.file_version_id IS NOT NULL OR s.command_json IS NOT NULL
				OR s.before_deploy_json IS NOT NULL OR s.after_deploy_json IS NOT NULL
				OR s.container_port IS NOT NULL OR s.public_port IS NOT NULL OR EXISTS(SELECT 1 FROM domains m WHERE m.service_id = s.id)
				OR EXISTS(SELECT 1 FROM deploys d WHERE d.service_id = s.id) OR EXISTS(SELECT 1 FROM git_sources g WHERE g.service_id = s.id)
				OR EXISTS(SELECT 1 FROM service_volumes v WHERE v.service_id = s.id)
				FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, x.project, x.poolerName()).Scan(&id, &image, &used)
		}
		err := find()
		if errors.Is(err, sql.ErrNoRows) {
			if _, err := p.call(ctx, c, "services.create", map[string]any{"project": x.project, "name": x.poolerName(), "image_ref": PoolerImage, "stop_grace_s": 10}, ""); err != nil {
				return 0, actions.Conflict("the pooler's service could not be created: %s", userText(err))
			}
			err = find()
		}
		if err != nil {
			return 0, err
		}
		// Only a service that was never used and runs the pooler's image is one of ours that
		// was cut off before its row.
		if image != PoolerImage || used {
			return 0, actions.Conflict("a service named %s already exists in this project and is not a pooler of this database", x.poolerName())
		}
	}
	err := p.d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := p.notDeleting(ctx, tx, x.ServiceID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO db_poolers(service_id, database_id, mode, max_clients, pool_size, created_at) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(service_id) DO UPDATE SET mode = excluded.mode, max_clients = excluded.max_clients, pool_size = excluded.pool_size`,
			id, x.ServiceID, set.mode, set.maxClients, set.poolSize, p.d.Now().UTC().Format(timeLayout))
		return err
	})
	return id, err
}

// call runs an action as the same actor.
func (p *Pooler) call(ctx context.Context, c actions.Call, name string, in any, confirm string) (actions.Result, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return actions.Result{}, err
	}
	// The pooler's own changes pass its guard.
	return p.d.Registry.Invoke(context.WithValue(ctx, ownChange{}, true), c.Actor, name, raw, actions.Options{RequestID: c.RequestID, Confirm: confirm})
}

func (p *Pooler) remove(ctx context.Context, c actions.Call, in PoolerRef) (PoolerRemoveOut, error) {
	x, err := p.load(ctx, in.Service)
	if err != nil {
		return PoolerRemoveOut{}, err
	}
	if x.row == nil {
		return PoolerRemoveOut{}, actions.NotFound("%s has no connection pooler", in.Service)
	}
	ref := x.project + "/" + x.row.name
	holders, err := p.holders(ctx, x, x.row.id, x.row.name)
	if err != nil {
		return PoolerRemoveOut{}, err
	}
	res, err := p.call(ctx, c, "services.delete", map[string]any{"service": ref}, ref)
	if err != nil {
		return PoolerRemoveOut{}, actions.Conflict("the pooler %s could not be deleted: %s", ref, userText(err))
	}
	out := PoolerRemoveOut{Pooler: ref, PooledHolders: holders}
	if del, ok := res.Out.(deploy.DeleteOut); ok {
		out.Job = del.Job
	}
	return out, nil
}

func (p *Pooler) get(ctx context.Context, ref string) (PoolerInfo, error) {
	x, err := p.load(ctx, ref)
	if err != nil {
		return PoolerInfo{}, err
	}
	out := PoolerInfo{Service: x.Ref, DirectURL: x.url(x.name), DirectHolders: []string{}, PooledHolders: []string{}}
	poolerID := int64(0)
	if x.row != nil {
		poolerID = x.row.id
	}
	if out.DirectHolders, err = p.holders(ctx, x, poolerID, x.name); err != nil {
		return PoolerInfo{}, err
	}
	if x.row == nil {
		return out, nil
	}
	out.Present, out.Pooler = true, x.project+"/"+x.row.name
	out.Mode, out.MaxClients, out.PoolSize = x.row.mode, x.row.maxClients, x.row.poolSize
	out.PooledURL = x.url(x.row.name)
	if out.PooledHolders, err = p.holders(ctx, x, poolerID, x.row.name); err != nil {
		return PoolerInfo{}, err
	}

	_, files, err := deploy.Current(ctx, p.d.DB, p.d.Box, x.row.id)
	if err != nil {
		return PoolerInfo{}, actions.Unavailable("the pooler's files cannot be read")
	}
	var image string
	if err := p.d.DB.R.QueryRowContext(ctx, `SELECT s.image_ref, EXISTS(SELECT 1 FROM deploys d WHERE d.id = s.active_deploy_id
		AND json_extract(d.snapshot_json, '$.image_ref') = s.image_ref AND ifnull(json_extract(d.snapshot_json, '$.file_version_id'), 0) = ifnull(s.file_version_id, 0))
		FROM services s WHERE s.id = ?`, x.row.id).Scan(&image, &out.Applied); err != nil {
		return PoolerInfo{}, err
	}
	out.Update = image != PoolerImage || files[poolerIniFile] != poolerINI(x.name, x.DBName, x.row.mode, x.row.maxClients, x.row.poolSize)
	// The password is judged by what runs: the files of the live deploy, not the saved ones.
	live, err := deploy.LiveFiles(ctx, p.d.DB, p.d.Box, x.row.id)
	if err != nil {
		return PoolerInfo{}, actions.Unavailable("the pooler's files cannot be read")
	}
	out.Password = p.passwordState(ctx, x, secretOf(live[deploy.PoolerAuthFile]))
	return out, nil
}

// passwordState compares the pooler's copy with the password variable and, when the database
// runs, with the secret Postgres stores now (an upgrade or a switch makes a new one).
func (p *Pooler) passwordState(ctx context.Context, x pooled, secret string) string {
	if secret == "" {
		return PasswordMissing
	}
	env, _, err := deploy.Current(ctx, p.d.DB, p.d.Box, x.ServiceID)
	if err != nil {
		return PasswordUnchecked
	}
	if !matchesSecret(secret, env[templates[Postgres].PassVar]) {
		return PasswordOld
	}
	container, err := p.container(ctx, x.ServiceID)
	if err != nil {
		return PasswordUnchecked
	}
	now, err := p.d.Ops.DBScramSecret(ctx, agentops.DBScramSecretArgs{Container: container, Service: x.ServiceID, User: x.User})
	switch {
	case err != nil:
		return PasswordUnchecked
	case now.Secret.Get() != secret:
		return PasswordOld
	}
	return PasswordCurrent
}

// holds reports whether a variable's value names host as a server: the host of a URL, a
// host= setting, or the bare name with or without the port.
func holds(value, host string) bool {
	if value == host || value == host+":5432" {
		return true
	}
	for _, before := range []string{"@", "//", "host="} {
		for rest := value; ; {
			i := strings.Index(rest, before+host)
			if i < 0 {
				break
			}
			rest = rest[i+len(before)+len(host):]
			if rest == "" || strings.ContainsRune(":/?;, ", rune(rest[0])) {
				return true
			}
		}
	}
	return false
}

// holders are the other services of the project whose variables hold the address of host.
func (p *Pooler) holders(ctx context.Context, x pooled, pooler int64, host string) ([]string, error) {
	rows, err := p.d.DB.R.QueryContext(ctx, `SELECT o.id, o.name FROM services o JOIN services d ON d.project_id = o.project_id
		WHERE d.id = ? AND o.id <> d.id AND o.id <> ? ORDER BY o.name`, x.ServiceID, pooler)
	if err != nil {
		return nil, err
	}
	type other struct {
		id   int64
		name string
	}
	var others []other
	for rows.Next() {
		var o other
		if err := rows.Scan(&o.id, &o.name); err != nil {
			rows.Close()
			return nil, err
		}
		others = append(others, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []string{}
	for _, o := range others {
		env, err := deploy.CurrentResolved(ctx, p.d.DB, p.d.Box, o.id)
		if err != nil {
			continue // lost with the master key: there is nothing to read
		}
		for _, v := range env {
			if holds(v, host) {
				out = append(out, x.project+"/"+o.name)
				break
			}
		}
	}
	slices.Sort(out)
	return out, nil
}
