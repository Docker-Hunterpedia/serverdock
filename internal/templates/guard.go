package templates

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// The actions that could open an app whose first account is nobody's yet, or take away
// what stands in front of it. compose.deploy asks the mark itself.
var guarded = map[string]bool{
	"domains.add": true, "domains.move": true, "ports.set": true, "services.create": true,
	"services.remove_login": true, "services.set_public_port": true,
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
	var template, mark string
	var logins int
	err = d.DB.R.QueryRowContext(ctx, `SELECT ifnull(c.template, ''), ifnull(c.account, ''), (SELECT COUNT(*) FROM site_logins l JOIN services s ON s.id = l.service_id WHERE s.project_id = p.id AND s.name = ?)
		FROM projects p JOIN compose_stacks c ON c.project_id = p.id WHERE p.name = ? AND c.source = 'template'`, service, project).Scan(&template, &mark, &logins)
	if errors.Is(err, sql.ErrNoRows) || err == nil && d.accountOf(template, mark) != "unclaimed" {
		return nil
	}
	if err != nil {
		return err
	}
	switch name {
	case "ports.set":
		return actions.Conflict("%s: a port goes past the site login, so none is opened for this project until you claim it", unclaimedMessage)
	case "services.remove_login":
		if logins <= 1 {
			return actions.Conflict("%s: the last site login stays until you claim it", unclaimedMessage)
		}
	case "services.create", "services.set_public_port":
		if f.PublicPort != nil && logins == 0 {
			return actions.Conflict("%s: a port opens only behind a site login", unclaimedMessage)
		}
	default:
		if logins == 0 {
			return actions.Conflict("%s: add a site login to the app first, or claim the account", unclaimedMessage)
		}
	}
	return nil
}
