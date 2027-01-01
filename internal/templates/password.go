package templates

// An app that starts with a published password (plan 0044, E): after its first deploy
// ServerDock changes it to the one in the project's variables, proves it, and only then is
// the project an ordinary one. Until then it gets no domain and no port, login or not.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// recipes are the apps whose password ServerDock can change, with the variable of the web
// service that holds the new one. The requests themselves are the agent's.
var recipes = map[string]string{agentops.RecipeUmami: "SERVERDOCK_ADMIN_PASSWORD"}

// The steps templates.status reports while the published password still stands.
const (
	stepWaiting  = "waiting"  // the app is not running yet
	stepChanging = "changing" // ServerDock is at it
	stepTodo     = "todo"     // not done: "try again", with why
)

// changing and problems are what this process knows of the step; after a restart the page
// offers to try again, which is safe to repeat.
var changing, problems, refusedAt sync.Map

const passwordBound = time.Minute

// passwordPause is how long one deploy of an app is left alone after it was asked in vain:
// presses do not run into the app's own lockout (security, Umami point 10).
var passwordPause = 30 * time.Second // tests change it

// dataOnItsWay is true while a job writes data of a project (restore, switch, upgrade): what
// the app signs in with is not settled. Its parameter is the project's id. A job whose own
// outcome is already recorded no longer counts, so that the try after it is not refused by it.
const dataOnItsWay = `EXISTS(SELECT 1 FROM jobs j JOIN services z ON j.lock_key = 'service:' || z.id WHERE z.project_id = %s AND j.state IN ('queued', 'running')
	AND (j.kind = 'restore' AND NOT EXISTS(SELECT 1 FROM restores r WHERE r.job_id = j.id AND r.finished_at IS NOT NULL)
		OR j.kind = 'database_load' AND NOT EXISTS(SELECT 1 FROM loads l WHERE l.job_id = j.id AND l.finished_at IS NOT NULL)
		OR j.kind = 'data_deploy' AND NOT EXISTS(SELECT 1 FROM deploys k WHERE k.job_id = j.id AND k.status NOT IN ('queued', 'running'))))`

var errTooSoon = actions.Conflict("the app was asked less than half a minute ago and it did not work: try again in a moment")

type asked struct {
	live int64
	at   time.Time
}

// secure changes the published password of a project and marks it claimed once proven.
func (d Deps) secure(ctx context.Context, project string, t *Template) error {
	key := installKey{d.DB, project}
	if _, busy := changing.LoadOrStore(key, true); busy {
		return actions.Conflict("the password of %s is being changed", project)
	}
	defer changing.Delete(key)
	err := d.securing(ctx, project, t)
	if errors.Is(err, errTooSoon) {
		return err // what failed before stays what the page shows
	}
	if err != nil {
		problems.Store(key, userText(err))
	} else {
		problems.Delete(key)
	}
	return err
}

func (d Deps) securing(ctx context.Context, project string, t *Template) error {
	web := project + "/" + t.Web.Service
	if d.Password == nil || d.Box == nil {
		return actions.Unavailable("the password cannot be changed right now")
	}
	var service, live int64
	var ip string
	var port int
	var busy, writing bool
	err := d.DB.R.QueryRowContext(ctx, `SELECT s.id, ifnull(d.id, 0), ifnull(d.ip, ''), ifnull(json_extract(d.snapshot_json, '$.container_port'), 0),
		EXISTS(SELECT 1 FROM deploys x JOIN services y ON y.id = x.service_id WHERE y.project_id = s.project_id AND x.status IN ('queued', 'running')),
		`+fmt.Sprintf(dataOnItsWay, "s.project_id")+`
		FROM services s JOIN projects p ON p.id = s.project_id LEFT JOIN deploys d ON d.id = s.active_deploy_id WHERE p.name = ? AND s.name = ?`,
		project, t.Web.Service).Scan(&service, &live, &ip, &port, &busy, &writing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return actions.Conflict("%s is not there: delete the project's services and install again", web)
	case err != nil:
		return err
	case busy:
		return actions.Conflict("%s is being deployed: try again when that has finished", project)
	case writing:
		return actions.Conflict("data of %s is being restored: try again when that has finished", project)
	case live == 0 || ip == "" || port == 0:
		return actions.Conflict("%s is not running yet: deploy it first", web)
	}
	env, _, err := deploy.Current(ctx, d.DB, d.Box, service)
	if err != nil {
		return err
	}
	name := recipes[t.FirstAccount.Recipe]
	if len(env[name]) < 12 {
		return actions.Conflict("%s needs the variable %s, with at least 12 characters: it becomes the admin password", web, name)
	}
	key := installKey{d.DB, project}
	if last, ok := refusedAt.Load(key); ok && last.(asked).live == live && time.Since(last.(asked).at) < passwordPause {
		return errTooSoon
	}
	res, err := d.Password(ctx, agentops.AppPasswordArgs{Target: net.JoinHostPort(ip, strconv.Itoa(port)), Recipe: t.FirstAccount.Recipe, Password: env[name]})
	if err != nil || res.State != agentops.PasswordOurs {
		refusedAt.Store(key, asked{live, time.Now()})
	}
	switch {
	case err != nil:
		// The agent's own words can name addresses: only that it failed is said.
		return actions.Conflict("the app at %s could not be asked: try again", web)
	case res.State == agentops.PasswordOther:
		return actions.Conflict("the admin password of %s is neither the published one nor %s: set that variable to the password it has, then try again", web, name)
	case res.State != agentops.PasswordOurs:
		return actions.Conflict("nothing is proven: %s", res.Err)
	}
	return d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		// Still the deploy that was asked, and nothing on its way.
		var same bool
		if err := tx.QueryRowContext(ctx, `SELECT ifnull(active_deploy_id, 0) = ? AND NOT EXISTS(SELECT 1 FROM deploys x JOIN services y ON y.id = x.service_id
			WHERE y.project_id = services.project_id AND x.status IN ('queued', 'running')) AND NOT `+fmt.Sprintf(dataOnItsWay, "services.project_id")+`
			FROM services WHERE id = ?`, live, service).Scan(&same); err != nil {
			return err
		}
		if !same {
			return actions.Conflict("%s changed while it was being asked: try again", web)
		}
		_, err := tx.ExecContext(ctx, `UPDATE compose_stacks SET account = 'claimed' WHERE source = 'template' AND project_id = (SELECT project_id FROM services WHERE id = ?)`, service)
		return err
	})
}

// recipeOf is the template of a project whose password ServerDock changes, else nil, with
// the state of its account.
func (d Deps) recipeOf(ctx context.Context, project string) (*Template, string, error) {
	var id, mark string
	err := d.DB.R.QueryRowContext(ctx, `SELECT ifnull(c.template, ''), ifnull(c.account, '') FROM compose_stacks c JOIN projects p ON p.id = c.project_id
		WHERE p.name = ? AND c.source = 'template'`, project).Scan(&id, &mark)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	t, err := d.find(id)
	if err != nil || t.FirstAccount.Recipe == "" {
		return nil, "", nil
	}
	return t, d.accountOf(id, mark), nil
}

// deployed is told how every deploy ended. Every healthy one of such an app is followed by
// one try, no loop: an app that starts on empty data has its published password again. On a
// claimed project an app that signs in with neither password changes nothing.
func (d Deps) deployed(service int64, status string) {
	if status != "succeeded" || d.DB == nil {
		return
	}
	run := func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, passwordBound)
		defer cancel()
		var project string
		if err := d.DB.R.QueryRowContext(ctx, `SELECT p.name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, service).Scan(&project); err != nil {
			return
		}
		if t, account, err := d.recipeOf(ctx, project); err == nil && t != nil && account != "" {
			_ = d.secure(ctx, project, t) // why it failed is what the page shows
		}
	}
	if d.Background == nil {
		go run(context.Background())
		return
	}
	d.Background.start(run)
}

// Restoring is what a database restore tells: replacing runs right before the data is
// replaced and marks the account unclaimed again, restored runs when the job has ended,
// however it ended, and starts the same one try as a deploy (security M1).
func Restoring(d Deps) (replacing func(context.Context, int64) error, restored func(int64)) {
	replacing = func(ctx context.Context, service int64) error {
		project, err := d.projectOf(ctx, service)
		if err != nil || project == "" {
			return err
		}
		t, account, err := d.recipeOf(ctx, project)
		if err != nil || t == nil {
			return err
		}
		// An address added while the job waited, after a step that was just finishing.
		open, err := d.openAt(ctx, project, false)
		if err != nil {
			return err
		}
		if open != "" {
			return actions.Conflict("the data that comes can have the published password of %s: remove the project's domain and ports first (now: %s)", t.Name, open)
		}
		if account != "claimed" {
			return nil
		}
		return d.setAccount(ctx, project, "claimed", "unclaimed")
	}
	restored = func(service int64) {
		if project, err := d.projectOf(context.Background(), service); err == nil && project != "" {
			refusedAt.Delete(installKey{d.DB, project})
			d.deployed(service, "succeeded")
		}
	}
	return replacing, restored
}

func (d Deps) projectOf(ctx context.Context, service int64) (string, error) {
	var project string
	err := d.DB.R.QueryRowContext(ctx, `SELECT p.name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, service).Scan(&project)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return project, err
}

// recipeGuard judges the actions of a project whose password ServerDock changes.
func (d Deps) recipeGuard(ctx context.Context, name, project string, publishes bool) error {
	t, account, err := d.recipeOf(ctx, project)
	if err != nil || t == nil {
		return err
	}
	switch name {
	case "backups.restore", "volumes.restore", "volumes.switch", "databases.upgrade_undo", "services.set_volumes", "databases.load", "volumes.load":
		// Old or empty data has the published password again.
		open, err := d.openAt(ctx, project, false)
		if err != nil {
			return err
		}
		if open != "" {
			return actions.Conflict("the data that comes can have the published password of %s: remove the project's domain and ports first (now: %s); ServerDock changes the password again afterwards", t.Name, open)
		}
		if account == "claimed" {
			return d.setAccount(ctx, project, "claimed", "unclaimed")
		}
	default:
		if account == "unclaimed" && publishes {
			return actions.Conflict("%s: %s still has its published password, so it gets no domain and no port", unclaimedMessage, project)
		}
	}
	return nil
}

// openAt is the first way to a project from outside, else "". behindLogin leaves out the
// domains of a service with a site login.
func (d Deps) openAt(ctx context.Context, project string, behindLogin bool) (string, error) {
	var at string
	err := d.DB.R.QueryRowContext(ctx, `WITH s AS (SELECT s.* FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ?1)
		SELECT 'the domain ' || x.name FROM domains x JOIN s ON s.id = x.service_id WHERE NOT (?2 AND EXISTS(SELECT 1 FROM site_logins l WHERE l.service_id = s.id))
		UNION ALL SELECT 'the public port ' || s.public_port FROM s WHERE s.public_port IS NOT NULL
		UNION ALL SELECT 'the port ' || f.proto || '/' || f.public_port FROM port_forwards f JOIN s ON s.id = f.service_id
		LIMIT 1`, project, behindLogin).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return at, err
}

// passwordStep is what templates.status says about the change.
func (d Deps) passwordStep(project string, out StatusOut) (step, note string) {
	key := installKey{d.DB, project}
	if _, busy := changing.Load(key); busy {
		return stepChanging, ""
	}
	for _, s := range out.States {
		if s.Service == out.Web && !s.Live {
			return stepWaiting, ""
		}
	}
	if why, ok := problems.Load(key); ok {
		return stepTodo, why.(string)
	}
	return stepTodo, ""
}
