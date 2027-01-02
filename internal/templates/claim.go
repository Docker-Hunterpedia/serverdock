package templates

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// accountClosing is what the pages show between the press and the live deploy that closes
// sign-up. It is not stored: the mark stays "unclaimed", so every refusal holds.
const accountClosing = "closing"

// thenService is what a claim looks at for one of its effects.
type thenService struct {
	id, active  int64
	busy        bool
	liveClosed  bool // the live deploy runs with the effect's value
	savedClosed bool // the saved variables have it
}

func (d Deps) thenState(ctx context.Context, project string, e Effect) (thenService, error) {
	var s thenService
	err := d.DB.R.QueryRowContext(ctx, `SELECT s.id, ifnull(s.active_deploy_id, 0),
		EXISTS(SELECT 1 FROM deploys x WHERE x.service_id = s.id AND x.status IN ('queued', 'running'))
		FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, e.Service).Scan(&s.id, &s.active, &s.busy)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil
	}
	if err != nil || d.Box == nil {
		return s, err
	}
	saved, _, err := deploy.Current(ctx, d.DB, d.Box, s.id)
	if err != nil {
		return s, err
	}
	want := effectValues[e.Effect].after
	s.savedClosed = saved[e.Variable] == want
	if s.active != 0 {
		live, err := deploy.EnvOfDeploy(ctx, d.DB, d.Box, s.id, s.active)
		if err != nil {
			return s, err
		}
		s.liveClosed = live[e.Variable] == want
	}
	return s, nil
}

// settle is the state of a project's first account. A claim is complete when the live
// deploy of every service it changes runs with the change: that is written here.
func (d Deps) settle(ctx context.Context, project, template, mark string) (string, error) {
	state := d.accountOf(template, mark)
	if state != "unclaimed" {
		return state, nil
	}
	t, err := d.find(template)
	if err != nil || len(t.FirstAccount.Then) == 0 {
		return state, nil
	}
	saved, live := true, true
	var checked []thenService
	for _, e := range t.FirstAccount.Then {
		s, err := d.thenState(ctx, project, e)
		if err != nil {
			return state, err
		}
		saved = saved && s.savedClosed
		live = live && s.liveClosed && !s.busy
		checked = append(checked, s)
	}
	if !live || !saved {
		if saved {
			return accountClosing, nil
		}
		return state, nil
	}
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		// Still the deploys that were looked at, and nothing on its way.
		for _, s := range checked {
			var same bool
			if err := tx.QueryRowContext(ctx, `SELECT ifnull(active_deploy_id, 0) = ? AND NOT EXISTS(SELECT 1 FROM deploys x WHERE x.service_id = services.id AND x.status IN ('queued', 'running'))
				FROM services WHERE id = ?`, s.active, s.id).Scan(&same); err != nil {
				return err
			}
			if !same {
				return nil
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE compose_stacks SET account = 'claimed' WHERE source = 'template' AND project_id = (SELECT id FROM projects WHERE name = ?)`, project); err != nil {
			return err
		}
		state = "claimed"
		return nil
	})
	return state, err
}

// lookFirst is why an app in maintenance cannot be claimed (security, after a state restore).
const lookFirst = "so nobody can have looked at its account: put a site login on it, end maintenance and check first"

func (d Deps) claimed(ctx context.Context, c actions.Call, in ClaimIn) (ClaimedOut, error) {
	out := ClaimedOut{Project: in.Project, Account: "claimed", Changed: []string{}}
	id, account, err := d.installed(ctx, in.Project)
	if err != nil {
		return out, err
	}
	if account != "unclaimed" {
		return out, actions.Conflict("%s has no first account to claim", in.Project)
	}
	t, err := lookup(d.Files, id)
	if err != nil {
		return out, err
	}
	if t == nil {
		// What the claim would change is not known any more: say so, and let the person go on.
		var closed bool
		if err := d.DB.R.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.maintenance = 1)`, in.Project).Scan(&closed); err != nil {
			return out, err
		}
		if closed {
			return out, actions.Conflict("%s is in maintenance, %s", in.Project, lookFirst)
		}
		if err := d.setAccount(ctx, in.Project, "unclaimed", "claimed"); err != nil {
			return out, err
		}
		out.Notice = "This ServerDock no longer has the template: check yourself that sign-up is closed before you remove the login."
		return out, nil
	}
	if t.FirstAccount.Recipe != "" {
		// There is nothing to confirm: this is "try again".
		if err := d.secure(ctx, in.Project, t); err != nil {
			return out, err
		}
		out.Notice = "The published password is replaced: sign in as admin with the one in the variables of " + in.Project + "/" + t.Web.Service + "."
		return out, nil
	}
	// Nobody can have made an account before the app ran and had an address.
	var live, addressed, closed bool
	err = d.DB.R.QueryRowContext(ctx, `SELECT s.active_deploy_id IS NOT NULL, s.public_port IS NOT NULL OR EXISTS(SELECT 1 FROM domains x WHERE x.service_id = s.id), s.maintenance
		FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, in.Project, t.Web.Service).Scan(&live, &addressed, &closed)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return out, actions.Conflict("%s/%s is gone, so no account can have been made: delete the project's services and install again", in.Project, t.Web.Service)
	case err != nil:
		return out, err
	case closed:
		return out, actions.Conflict("%s/%s is in maintenance, %s", in.Project, t.Web.Service, lookFirst)
	case !live:
		return out, actions.Conflict("%s/%s has never run, so no account can have been made: deploy it first", in.Project, t.Web.Service)
	case !addressed:
		return out, actions.Conflict("%s/%s has no address, so no account can have been made: add a domain first", in.Project, t.Web.Service)
	}
	if in.Address != "" {
		var domain string
		err = d.DB.R.QueryRowContext(ctx, `SELECT x.name FROM domains x JOIN services s ON s.id = x.service_id JOIN projects p ON p.id = s.project_id
			WHERE p.name = ? AND s.name = ? ORDER BY x.id LIMIT 1`, in.Project, t.Web.Service).Scan(&domain)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return out, err
		}
		if !strings.EqualFold(domain, in.Address) {
			return out, actions.ConflictCode("address_changed", "The address of %s/%s is not the one you confirmed: nothing was changed", in.Project, t.Web.Service)
		}
	}
	// Every effect is checked before anything is written.
	type change struct {
		ref string
		s   thenService
		env *deploy.EnvSetIn
	}
	var changes []change
	for _, e := range t.FirstAccount.Then {
		ref := in.Project + "/" + e.Service
		s, err := d.thenState(ctx, in.Project, e)
		if err != nil {
			return out, err
		}
		if s.busy {
			return out, actions.Conflict("%s is being deployed: try again when that has finished", ref)
		}
		if s.active == 0 {
			return out, actions.Conflict("%s has never run: deploy it first", ref)
		}
		res, err := d.call(ctx, c, "services.env_get", map[string]any{"service": ref})
		if err != nil {
			return out, err
		}
		env, ok := res.(deploy.EnvGetOut)
		if !ok {
			return out, errors.New("templates: unexpected answer of services.env_get")
		}
		want := effectValues[e.Effect].after
		set := deploy.EnvSetIn{Service: ref, BaseVersion: env.Version}
		found := false
		for _, v := range env.Vars {
			one := deploy.EnvVarIn{Name: v.Name, Secret: v.Secret, Keep: v.Secret}
			if v.Value != nil {
				one.Value = *v.Value
			}
			if v.Name == e.Variable {
				one, found = deploy.EnvVarIn{Name: v.Name, Value: want}, true
			}
			set.Vars = append(set.Vars, one)
		}
		if !found {
			return out, actions.Conflict("%s has no variable %s, so sign-up cannot be closed: add it with the value %s and press again", ref, e.Variable, want)
		}
		one := change{ref: ref, s: s}
		if !s.savedClosed {
			one.env = &set
		}
		changes = append(changes, one)
	}
	// Plans 0052 and 0074: a stopped or locked service cannot take the closed sign-up, so nothing
	// is changed or reported closed.
	for _, x := range changes {
		switch kept, err := deploy.KeptBack(ctx, d.DB.R, x.ref); {
		case err != nil:
			return out, err
		case kept == deploy.KeptStopped:
			return out, actions.Conflict("%s is stopped, so sign-up cannot be closed: start it and press again", x.ref)
		case kept == deploy.KeptLocked:
			return out, actions.Conflict("%s is locked, so sign-up cannot be closed: lift the lock and press again", x.ref)
		}
	}
	for _, x := range changes {
		if x.env != nil {
			if _, err := d.call(ctx, c, "services.env_set", *x.env); err != nil {
				return out, err
			}
		}
		if x.env != nil || !x.s.liveClosed {
			// Also after a deploy that failed: pressing again queues it again.
			if _, err := d.call(ctx, c, "services.redeploy", map[string]any{"service": x.ref}); err != nil {
				return out, err
			}
			out.Changed = append(out.Changed, x.ref)
		}
	}
	if len(t.FirstAccount.Then) == 0 {
		if err := d.setAccount(ctx, in.Project, "unclaimed", "claimed"); err != nil {
			return out, err
		}
	} else if _, account, err = d.installed(ctx, in.Project); err != nil {
		return out, err
	} else if account == "unclaimed" {
		out.Account = accountClosing
		out.Notice = "Sign-up is closing. The site login stays until the queued deploy has succeeded; if it fails, press again."
		return out, nil
	}
	out.Notice = "The project is an ordinary one now. The site login stays until you remove it."
	return out, nil
}

// reopens refuses a rollback that would open a closed sign-up with nothing in front of it.
func (d Deps) reopens(ctx context.Context, ref, project, service string, to int) error {
	var template, mark string
	err := d.DB.R.QueryRowContext(ctx, `SELECT ifnull(c.template, ''), ifnull(c.account, '') FROM compose_stacks c JOIN projects p ON p.id = c.project_id
		WHERE p.name = ? AND c.source = 'template'`, project).Scan(&template, &mark)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	t, err := d.find(template)
	if err != nil || d.Box == nil {
		return nil
	}
	for _, e := range t.FirstAccount.Then {
		if e.Service != service {
			continue
		}
		s, err := d.thenState(ctx, project, e)
		if err != nil {
			return err
		}
		if !s.savedClosed {
			continue
		}
		var target int64
		var logins int
		err = d.DB.R.QueryRowContext(ctx, `SELECT x.id, (SELECT COUNT(*) FROM site_logins l WHERE l.service_id = x.service_id) FROM deploys x
			WHERE x.service_id = ? AND x.number = ?`, s.id, to).Scan(&target, &logins)
		if errors.Is(err, sql.ErrNoRows) || err == nil && logins > 0 {
			continue
		}
		if err != nil {
			return err
		}
		env, err := deploy.EnvOfDeploy(ctx, d.DB, d.Box, s.id, target)
		if err != nil {
			return err
		}
		if env[e.Variable] != effectValues[e.Effect].after {
			return actions.Conflict("deploy #%d of %s ran with sign-up open, and nothing stands in front of the app: add a site login first", to, ref)
		}
	}
	return nil
}

// Resets says which variables of a template's project a copy starts over with.
func Resets(files fs.FS) func(template string) map[string]map[string]string {
	return func(template string) map[string]map[string]string {
		t, err := Deps{Files: files}.find(template)
		if err != nil {
			return nil
		}
		out := map[string]map[string]string{}
		for _, e := range t.FirstAccount.Then {
			if out[e.Service] == nil {
				out[e.Service] = map[string]string{}
			}
			out[e.Service][e.Variable] = effectValues[e.Effect].before
		}
		return out
	}
}
