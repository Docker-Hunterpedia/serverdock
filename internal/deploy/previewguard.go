package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"golang.org/x/net/publicsuffix"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// What plan 0045 refuses through actions: changes in a preview's project that would stand
// beside a stranger's code and go with the pull request, anything else on a server for
// forks, and names under the site of a running fork's preview. settle works through no
// action, so none of this stops it.

type previewRule int

const (
	previewAllowed previewRule = iota + 1
	previewRefused
	// previewSomeRefused is refused for some inputs or states (previewGuard says which).
	previewSomeRefused
)

// previewRules decides every registered action that is not a read and names a service or a
// project. A test goes over the registry, so a new one fails until someone decides here.
var previewRules = map[string]previewRule{
	// Plan 0057: a preview's data is thrown away with it; giving one up is always allowed.
	"loads.begin": previewRefused, "databases.load": previewRefused, "volumes.load": previewRefused, "loads.cancel": previewAllowed,
	"compose.deploy": previewRefused, "services.create": previewRefused, "databases.create": previewRefused,
	"databases.register": previewRefused, "databases.pooler_set": previewRefused,
	"databases.upgrade": previewRefused, "databases.upgrade_try": previewRefused, "databases.upgrade_undo": previewRefused,
	"templates.install": previewRefused, "templates.update": previewRefused, "templates.claimed": previewRefused,
	"projects.clone": previewRefused, "services.promote": previewRefused,
	"projects.about_set": previewRefused, "projects.delete": previewRefused, "projects.layout_set": previewRefused, "projects.variables_set": previewRefused,
	"moves.move": previewRefused, "moves.copy": previewRefused, "moves.go_back": previewRefused,
	"environments.create": previewRefused, "environments.set": previewRefused, "environments.delete": previewRefused,
	// The source, and builds and deploys by hand: ServerDock does them, from the pull request.
	"services.set_source": previewRefused, "services.set_git_source": previewRefused, "services.set_static": previewRefused,
	"services.set_config_file": previewRefused, "services.set_volumes": previewRefused,
	"services.deploy": previewRefused, "services.rollback": previewRefused,
	"services.auto_update_set": previewRefused, "services.auto_update_resume": previewRefused,
	"builds.start": previewRefused, "builds.upload_begin": previewRefused, "builds.start_upload": previewRefused,
	"webhooks.create": previewRefused, "tokens.create": previewRefused,
	"ports.set": previewRefused, "ports.confirm": previewRefused, "services.set_public_port": previewRefused,
	"databases.open_access": previewRefused, "domains.move": previewRefused, "domains.add": previewRefused,
	"volumes.restore": previewRefused, "volumes.switch": previewRefused,
	// Previews of previews are not made, and CI deploys no preview. previews.settings_get,
	// list and compose_diff are reads.
	// A preview runs a pull request: its packages are never sent out (plan 0061).
	"dependencies.set": previewRefused, "dependencies.check": previewRefused,
	"previews.settings_set": previewRefused, "previews.hook_reset": previewRefused, "previews.approve": previewRefused,
	"previews.rebuild": previewRefused, "previews.remove": previewRefused, "previews.event": previewRefused,
	"image_hooks.create": previewRefused, "services.deploy_image": previewRefused, "ci.workflow": previewRefused,

	// A preview is a throwaway copy of an app: it can adopt nothing (plan 0044). adopt.list
	// names nothing.
	// Plan 0053: a preview's own networks may change; a shared one is refused by the action.
	"networks.save": previewAllowed, "networks.delete": previewAllowed, "networks.preset": previewAllowed,
	"services.networks_set": previewAllowed, "networks.test": previewAllowed,
	"adopt.plan": previewRefused, "adopt.start": previewRefused, "adopt.go_back": previewRefused,
	"adopt.close": previewRefused, "jobs.run_adopt": previewRefused, "adopt.list": previewAllowed,

	"services.update": previewSomeRefused, "services.remove_login": previewSomeRefused,
	"services.env_set": previewSomeRefused, "services.files_set": previewSomeRefused,
	// The same image again, which also brings back a container that is gone; not for a
	// preview that is being made or is ending.
	"services.redeploy": previewSomeRefused,
	// Only on a revoked server: with a service gone the preview would still say it is ready.
	"services.delete": previewSomeRefused,

	"image_hooks.delete": previewAllowed, "image_hooks.get": previewAllowed,
	"previews.list": previewAllowed, "previews.compose_diff": previewAllowed, "previews.settings_get": previewAllowed,
	"services.restart": previewAllowed, "services.retry_port": previewAllowed,
	// An admin may run a command in a preview; a terminal there is the same (plan 0047).
	"terminal.open":                previewAllowed,
	"services.set_command":         previewAllowed,
	"services.set_deploy_commands": previewAllowed, "services.set_login": previewAllowed, "services.set_maintenance": previewAllowed,
	"services.set_processes": previewAllowed, "services.set_redirects": previewAllowed, "services.set_resources": previewAllowed,
	"services.set_run_options": previewAllowed, "services.run_command": previewAllowed, "services.command_stop": previewAllowed,
	"services.remove_versions": previewAllowed, "services.auto_update_off": previewAllowed,
	"cron.create": previewAllowed, "cron.update": previewAllowed, "cron.remove": previewAllowed, "cron.run": previewAllowed, "cron.stop": previewAllowed,
	"builds.cancel": previewAllowed, "deploys.cancel": previewAllowed, "updates.check": previewAllowed,
	"domains.set_redirect":   previewAllowed,
	"databases.close_access": previewAllowed, "databases.pooler_remove": previewAllowed, "ports.close": previewAllowed, "webhooks.delete": previewAllowed,
	// A backup would outlive the preview, with what may be a copy of production's data.
	"backups.run": previewRefused, "backups.restore": previewRefused, "backups.schedule_set": previewRefused,
	"backups.target_use": previewAllowed, "backups.test_restore": previewAllowed,
	"volumes.backup": previewRefused, "volumes.schedule_set": previewRefused, "volumes.accept_copy": previewAllowed,
	"volumes.keep_current": previewAllowed, "volumes.remove_kept": previewAllowed,
	"guard.set": previewAllowed, "guard.rules_set": previewAllowed, "guard.attack_set": previewAllowed, "guard.unban": previewAllowed,
	// Plan 0047: a preview's copy of production data is looked at with the same rights.
	"explorer.enable": previewAllowed, "explorer.disable": previewAllowed,
	// Plan 0064: turning slow queries on deploys the database again; a preview is not changed so.
	"databases.slow_queries_set": previewRefused, "databases.health_reset": previewAllowed,
	"notify.set": previewAllowed, "system.lifecycle_recorded": previewAllowed, "system.record_update_rollback": previewAllowed,
	// Jobs that were judged when they were queued, and the system's own work.
	"jobs.run_build": previewAllowed, "jobs.run_deploy": previewAllowed, "jobs.run_data_deploy": previewAllowed,
	"jobs.run_auto_update": previewAllowed, "jobs.run_restore": previewAllowed, "jobs.run_database_load": previewAllowed, "jobs.run_service_delete": previewAllowed,
	"previews.remove_closed":      previewAllowed,
	"jobs.run_move_cleanup":       previewAllowed,
	"reconciler.finish_deploy":    previewAllowed,
	"reconciler.start_outside":    previewAllowed,
	"reconciler.stop_stopped":     previewAllowed,
	"jobs.run_stop":               previewAllowed,
	"jobs.run_start":              previewAllowed,
	"services.lock_deploys":       previewRefused,
	"services.unlock_deploys":     previewRefused,
	"services.stop":               previewRefused,
	"services.start":              previewRefused,
	"reconciler.remove_network":   previewAllowed,
	"reconciler.remove_container": previewAllowed,
}

// PreviewDecided reports whether an action that names a service or a project has a decision.
func PreviewDecided(action string) bool { return previewRules[action] != 0 }

// placesOnServer are the actions that put an app or a volume on a server.
var placesOnServer = map[string]bool{
	"services.create": true, "databases.create": true, "compose.deploy": true, "templates.install": true,
	"projects.clone": true, "environments.create": true, "services.promote": true, "services.set_volumes": true,
	"volumes.restore": true, "volumes.switch": true, "volumes.load": true, "databases.pooler_set": true,
	"databases.upgrade": true, "databases.upgrade_try": true, "databases.upgrade_undo": true,
}

const (
	previewMessage = "this is a preview: ServerDock makes it from the pull request, and only removes or rebuilds it"
	// lastPreviewLoginMessage is said by the guard and again in the removal's transaction.
	lastPreviewLoginMessage = "this preview holds a copy of a database, so its last login stays"
	forkServerMessage       = "this server is kept for the previews of forks, so nothing else goes there"
)

// ForkServer reports whether the server is kept for forks' previews: a settings row with
// forks on names it, previews on or off, or a fork's preview that is not closed has its
// project there (plan 0045).
func ForkServer(ctx context.Context, q jobs.RowQuerier, name string) (bool, error) {
	var yes bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM preview_settings WHERE forks = 1 AND server_name = ?1)
		OR EXISTS (SELECT 1 FROM previews v JOIN projects p ON p.id = v.project_id WHERE v.fork = 1 AND v.state <> 'closed' AND p.server_name = ?1)`, name).Scan(&yes)
	return yes, err
}

// RegisterPreviewGuard adds the refusals to the registry.
func RegisterPreviewGuard(r *actions.Registry, db *store.Store) {
	r.SetGuard(func(ctx context.Context, name string, in any) error { return previewGuard(ctx, db.R, name, in) })
}

func previewGuard(ctx context.Context, q queryer, name string, in any) error {
	rule := previewRules[name]
	sited := name == "domains.add" || name == "domains.move" || name == "panel.set_domain" || name == "services.create" || name == "templates.install"
	if rule == 0 && !sited {
		return nil
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return actions.Unavailable("the request could not be checked")
	}
	var f map[string]any
	if json.Unmarshal(raw, &f) != nil {
		return nil // not an object: it names nothing
	}
	word := func(key string) string { s, _ := f[key].(string); return s }
	if sited {
		domain := word("domain")
		if name == "domains.add" || name == "domains.move" {
			domain = word("name")
		}
		if err := forkSiteFree(ctx, q, domain); err != nil {
			return err
		}
	}
	if rule == 0 {
		return nil
	}
	if name == "templates.install" {
		// A preview starts with an empty database: its first visitor could claim a template's
		// first account.
		var on bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM preview_settings x JOIN projects p ON p.id = x.project_id WHERE p.name = ? AND x.enabled = 1)`, word("project")).Scan(&on); err != nil {
			return err
		}
		if on {
			return actions.Conflict("previews are on for this project, and a project from a template has none: switch previews off first")
		}
	}

	// The projects the action names.
	var projects []string
	for _, key := range []string{"service", "to", "from", "upload_service"} {
		if project, _, ok := strings.Cut(word(key), "/"); ok {
			projects = append(projects, project)
		}
	}
	for _, key := range []string{"project", "of"} {
		if p := word(key); p != "" {
			projects = append(projects, p)
		}
	}
	if name == "projects.clone" {
		projects = append(projects, word("from"), word("to"))
	}
	if name == "environments.create" {
		source, err := environmentProject(ctx, q, word("project"), word("from"))
		switch {
		case errors.Is(err, actions.ErrNotFound):
		case err != nil:
			return err
		default:
			projects = append(projects, source)
		}
	}
	preview := false
	for _, p := range projects {
		var yes bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM previews v JOIN projects p ON p.id = v.project_id WHERE p.name = ?)`, p).Scan(&yes); err != nil {
			return err
		}
		preview = preview || yes
	}
	if preview {
		switch rule {
		case previewRefused:
			return actions.Conflict("%s", previewMessage)
		case previewSomeRefused:
			return previewSometimes(ctx, q, name, word("service"), f)
		}
		return nil
	}
	if !placesOnServer[name] {
		return nil
	}
	servers := []string{word("server")}
	for _, p := range projects {
		var server string
		err := q.QueryRowContext(ctx, `SELECT COALESCE(server_name, '') FROM projects WHERE name = ?`, p).Scan(&server)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		servers = append(servers, server)
	}
	for _, s := range servers {
		if s == "" {
			continue
		}
		if yes, err := ForkServer(ctx, q, s); err != nil {
			return err
		} else if yes {
			return actions.Conflict("%s", forkServerMessage)
		}
	}
	return nil
}

// fixedByDeploy are the settings of services.update a redeploy takes from the live version,
// and a new image, which is a new source: a preview has no deploy that would use them.
var fixedByDeploy = []string{"image_ref", "container_port", "health", "drain_s", "stop_grace_s"}

// previewSometimes: none of fixedByDeploy is saved; a fork's preview gets no variable and no
// file from anybody, marked secret or not (a secret can be pasted unmarked); and the last
// login stays while the preview holds a copy of a database.
func previewSometimes(ctx context.Context, q queryer, name, ref string, in map[string]any) error {
	project, service, _ := strings.Cut(ref, "/")
	switch name {
	case "services.delete":
		var revoked bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM projects p JOIN servers s ON s.name = p.server_name COLLATE NOCASE WHERE p.name = ? AND s.state = 'revoked')`, project).Scan(&revoked); err != nil {
			return err
		}
		if !revoked {
			return actions.Conflict("this is a preview: remove it as a whole, with Remove under Services > Previews")
		}
		return nil
	case "services.update":
		if slices.ContainsFunc(fixedByDeploy, func(key string) bool { return in[key] != nil && in[key] != "" }) {
			return actions.Conflict("%s", previewMessage)
		}
		return nil
	case "services.redeploy":
		var ending bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM previews v JOIN projects p ON p.id = v.project_id WHERE p.name = ? AND v.state IN ('creating', 'removing', 'limit'))`, project).Scan(&ending); err != nil {
			return err
		}
		if ending {
			return actions.Conflict("this preview is being made or removed, or is over the limit, so it cannot be redeployed now")
		}
		return nil
	case "services.env_set", "services.files_set":
		var fork bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM previews v JOIN projects p ON p.id = v.project_id WHERE p.name = ? AND v.fork = 1)`, project).Scan(&fork); err != nil {
			return err
		}
		if fork {
			return actions.Conflict("this preview runs a fork's code, so it gets no variables and no files")
		}
		return nil
	}
	var last bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM previews v JOIN projects p ON p.id = v.project_id
		WHERE p.name = ?1 AND (v.seeded_at IS NOT NULL OR v.seed_started_at IS NOT NULL)
		AND (SELECT COUNT(*) FROM site_logins l JOIN services s ON s.id = l.service_id WHERE s.project_id = p.id AND s.name = ?2) <= 1)`, project, service).Scan(&last)
	if err != nil {
		return err
	}
	if last {
		return actions.Conflict("%s", lastPreviewLoginMessage)
	}
	return nil
}

// forkSiteFree refuses a name under the registrable domain of a running fork's preview:
// code there could set cookies for it.
func forkSiteFree(ctx context.Context, q queryer, name string) error {
	n, err := domains.ParseDomainName(name)
	if err != nil {
		return nil // the action refuses it
	}
	site, err := publicsuffix.EffectiveTLDPlusOne(n.ASCII)
	if err != nil {
		return nil // a name with no registrable domain shares no cookies
	}
	// The names a fork's preview has, and the one its names will be under once it is approved.
	rows, err := q.QueryContext(ctx, `SELECT v.number, d.name FROM previews v JOIN services s ON s.project_id = v.project_id
		JOIN domains d ON d.service_id = s.id WHERE v.fork = 1 AND v.state <> 'closed'
		UNION ALL SELECT v.number, x.base_domain FROM previews v JOIN projects b ON b.name = v.base_project JOIN preview_settings x ON x.project_id = b.id
		WHERE v.fork = 1 AND v.state <> 'closed' AND v.approved_sha IS NOT NULL AND x.forks = 1`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var number int
		var other string
		if err := rows.Scan(&number, &other); err != nil {
			return err
		}
		if theirs, err := publicsuffix.EffectiveTLDPlusOne(other); err == nil && theirs == site {
			return actions.Conflict("remove the preview of pull request %d first: it runs a fork's code under %s", number, site)
		}
	}
	return rows.Err()
}

// savedText is the answer to a saved setting: usual, or for a preview that only a redeploy
// uses it (a deploy is refused) and that the next commit writes over it.
func savedText(ctx context.Context, q jobs.RowQuerier, service int64, usual string) string {
	var preview bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM services s JOIN previews v ON v.project_id = s.project_id WHERE s.id = ?)`, service).Scan(&preview); err != nil || !preview {
		return usual
	}
	return "Saved. Redeploy to use it. This is a preview: the next commit of its pull request overwrites it."
}
