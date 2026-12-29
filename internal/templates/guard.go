package templates

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// The actions that could open an app whose first account is nobody's yet, or take away
// what stands in front of it. compose.deploy asks the mark itself.
var guarded = map[string]bool{
	"domains.add": true, "domains.move": true, "ports.set": true, "services.create": true,
	"services.remove_login": true, "services.set_public_port": true, "services.rollback": true,
	"backups.restore": true, "volumes.restore": true, "volumes.switch": true,
	"databases.upgrade_undo": true, "services.set_volumes": true,
	"databases.load": true, "volumes.load": true, "services.set_maintenance": true,
}

const unclaimedMessage = "the first account of this template is not claimed yet"

// guard holds a project shut until its first account is claimed (plan 0044, E).
func (d Deps) guard(ctx context.Context, name string, in any) error {
	if !guarded[name] || d.DB == nil {
		return nil
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return err
	}
	var f struct {
		Service    string `json:"service"`
		Project    string `json:"project"`
		Name       string `json:"name"`
		PublicPort *int   `json:"public_port"`
		Domain     string `json:"domain"`
		To         int    `json:"to"`
		On         bool   `json:"on"`
		Volumes    []struct {
			Name   string `json:"name"`
			Path   string `json:"path"`
			Target string `json:"target"`
		} `json:"volumes"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return err
	}
	project, service, ok := strings.Cut(f.Service, "/")
	if name == "services.create" {
		project, service, ok = f.Project, f.Name, true
	}
	if !ok {
		return nil // the action refuses it
	}
	if name == "services.set_maintenance" && f.On {
		return nil // closing is always right; ending it is judged like a domain
	}
	if name == "services.set_volumes" {
		want := []string{}
		for _, v := range f.Volumes {
			want = append(want, v.Name+v.Path+":"+v.Target)
		}
		changed, err := d.otherVolumes(ctx, project, service, want)
		if err != nil || !changed {
			return err
		}
	}
	publishes := name == "domains.add" || name == "domains.move" || name == "ports.set" || f.PublicPort != nil || f.Domain != ""
	if err := d.recipeGuard(ctx, name, project, publishes); err != nil {
		return err
	}
	switch name {
	case "backups.restore", "volumes.restore", "volumes.switch", "databases.upgrade_undo", "databases.load", "volumes.load":
		return nil
	case "services.set_volumes":
		return d.emptied(ctx, project)
	}
	if name == "services.rollback" {
		return d.reopens(ctx, f.Service, project, service, f.To)
	}
	var template, mark string
	var logins int
	err = d.DB.R.QueryRowContext(ctx, `SELECT ifnull(c.template, ''), ifnull(c.account, ''), (SELECT COUNT(*) FROM site_logins l JOIN services s ON s.id = l.service_id WHERE s.project_id = p.id AND s.name = ?)
		FROM projects p JOIN compose_stacks c ON c.project_id = p.id WHERE p.name = ? AND c.source = 'template'`, service, project).Scan(&template, &mark, &logins)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// A claim whose deploy has become live is complete from here on.
	state, err := d.settle(ctx, project, template, mark)
	if err != nil {
		return err
	}
	if state != "unclaimed" && state != accountClosing {
		if name == "services.remove_login" && logins <= 1 {
			return d.closedInWhatRuns(ctx, project, template, service)
		}
		return nil
	}
	switch name {
	case "ports.set":
		return actions.Conflict("%s: a port goes past the site login, so none is opened for this project until you claim it", unclaimedMessage)
	case "services.remove_login":
		if logins <= 1 {
			return actions.Conflict("%s: the last site login stays until you claim it", unclaimedMessage)
		}
	case "services.create", "services.set_public_port":
		// A new service has no login yet, so it gets no address with it.
		if (f.PublicPort != nil || f.Domain != "") && logins == 0 {
			return actions.Conflict("%s: a port or a domain opens only behind a site login", unclaimedMessage)
		}
	default:
		if logins == 0 {
			return actions.Conflict("%s: add a site login to the app first, or claim the account", unclaimedMessage)
		}
	}
	return nil
}

// otherVolumes is true when something the service mounts now is not in want: the app then starts on
// data that may be empty.
func (d Deps) otherVolumes(ctx context.Context, project, service string, want []string) (bool, error) {
	var has string
	err := d.DB.R.QueryRowContext(ctx, `SELECT ifnull((SELECT json_group_array(ifnull(v.name, '') || ifnull(v.host_path, '') || ':' || v.target)
			FROM service_volumes v WHERE v.service_id = s.id AND v.detached_at IS NULL), '[]')
		FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, service).Scan(&has)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var now []string
	if err := json.Unmarshal([]byte(has), &now); err != nil {
		return false, err
	}
	// A volume that goes away or changes; one more, as a template update adds it, takes
	// nothing away, unless it is mounted inside one that is there and hides what it holds.
	target := func(v string) string { return v[strings.LastIndex(v, ":")+1:] }
	hides := func(w string) bool {
		return !slices.Contains(now, w) && slices.ContainsFunc(now, func(v string) bool {
			return strings.HasPrefix(target(w), strings.TrimSuffix(target(v), "/")+"/")
		})
	}
	return slices.ContainsFunc(now, func(v string) bool { return !slices.Contains(want, v) }) || slices.ContainsFunc(want, hides), nil
}

// emptied handles other volumes for a claimed app whose first account the first visitor
// makes: with nothing but logins in front it becomes unclaimed again (security S2).
func (d Deps) emptied(ctx context.Context, project string) error {
	var mark string
	err := d.DB.R.QueryRowContext(ctx, `SELECT ifnull(c.account, '') FROM compose_stacks c JOIN projects p ON p.id = c.project_id
		WHERE p.name = ? AND c.source = 'template'`, project).Scan(&mark)
	if errors.Is(err, sql.ErrNoRows) || err == nil && mark != "claimed" {
		return nil
	}
	if err != nil {
		return err
	}
	open, err := d.openAt(ctx, project, true)
	if err != nil {
		return err
	}
	if open != "" {
		return actions.Conflict("an app on other volumes can start over, with its first account open: put a site login on it or remove what opens it first (now: %s)", open)
	}
	return d.setAccount(ctx, project, "claimed", "unclaimed")
}

// closedInWhatRuns refuses to take the last login from an app whose running version still
// has sign-up open, whatever the mark says (security S1).
func (d Deps) closedInWhatRuns(ctx context.Context, project, template, service string) error {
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
		if !s.liveClosed || s.busy {
			return actions.Conflict("what runs of %s/%s can have sign-up open: set %s to %s and deploy the current settings first", project, service, e.Variable, effectValues[e.Effect].after)
		}
	}
	return nil
}
