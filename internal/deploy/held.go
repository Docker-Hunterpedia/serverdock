package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// How an action that changes something, and has no "service" in its input, names what it
// changes. A service in "service", "to" or "from" is always looked at; this is what else is.
type heldRef int

const (
	heldNone    heldRef = iota + 1 // no app of its own, or covered by "from" and "to"
	heldProject                    // "project": every service of it
	heldFrom                       // "from": a project that is copied
	heldDomain                     // "name": the app a domain sends to
	heldMembers                    // "members": the services put in a shared network
	heldNetwork                    // "network": the services that are in it
)

// heldRules holds every registered action that is not a read and takes no "service". A test
// goes over the registry, so a new one fails until someone decides here.
var heldRules = map[string]heldRef{
	// Plan 0057: they name an upload, which is of one app; loads.begin names it.
	"loads.cancel": heldNone,
	// Plan 0053: a held app's networks are not changed.
	"networks.save": heldProject, "networks.delete": heldProject, "networks.preset": heldProject,
	"networks.shared_create": heldMembers, "networks.shared_delete": heldNetwork, "networks.test": heldNone,
	"compose.deploy":      heldProject,
	"databases.create":    heldProject,
	"services.create":     heldProject,
	"templates.claimed":   heldProject,
	"templates.install":   heldProject,
	"templates.update":    heldProject,
	"environments.create": heldProject, // and the environment it copies
	"environments.delete": heldProject,
	"environments.set":    heldProject,
	"projects.clone":      heldFrom,
	"projects.layout_set": heldNone,    // layout only
	"projects.about_set":  heldNone,    // labels only
	"projects.delete":     heldProject, // it deletes every service
	// Plan 0051: it changes what a next deploy gets, and a held app is not deployed by it.
	"projects.variables_set": heldNone,

	"domains.dns_fix":         heldDomain,
	"domains.dns_set":         heldDomain,
	"domains.finish_moves":    heldDomain,
	"domains.move":            heldDomain, // it has a service too: the one it moves to
	"domains.remove":          heldDomain,
	"domains.retry":           heldDomain,
	"domains.set_redirect":    heldDomain,
	"domains.set_test_certs":  heldDomain,
	"domains.set_via":         heldDomain,
	"domains.use_automatic":   heldDomain,
	"domains.use_certificate": heldDomain,
	// Plan 0046 D: they change which certificate the app's name is served with.
	"certificates.site_request": heldDomain,
	"certificates.site_install": heldDomain,
	// Plan 0046 G.
	"domains.use_internal_ca":     heldDomain,
	"certificates.renew_internal": heldDomain,
	"auth.login_reset":            heldNone, // one person's login, console only
	"internal_ca.create":          heldNone,
	"internal_ca.replace":         heldNone,
	"internal_ca.remove":          heldNone,
	"internal_ca.confirm_server":  heldNone,
	"internal_ca.confirm":         heldNone,

	"services.promote": heldNone, // "from" and "to" are services

	"state.outside_remove":      heldNone, // an app without a row
	"services.confirm_restored": heldNone, // ends a restore's hold only; the resync still leaves a held app alone
	"missed_pushes.run":         heldNone, // system only; what it deploys goes through builds.start, which asks

	// Previews (plan 0045): previews copy a project, so they are not set up on a held one.
	// An event and a new hook secret change no service (settle asks before it copies).
	"previews.settings_set": heldProject, "previews.hook_reset": heldNone, "previews.event": heldNone,
	"previews.approve": heldNone, "previews.rebuild": heldNone, "previews.remove": heldNone,
	"terminal.end":       heldNone, // it names a terminal; terminal.open names its app in "service"
	"terminal.open_host": heldNone, // the server, no app
	// Adoption's own actions: start makes a new project, and the others are the ways out of
	// the hold.
	"moves.cancel": heldNone, // ends a move; a held app is not moved
	"adopt.start":  heldNone, "adopt.go_back": heldNone, "adopt.close": heldNone, "jobs.run_adopt": heldNone,

	// The server, the panel, accounts and settings: no app.
	"security.check": heldNone, "security.set_daily": heldNone, "security.run_check": heldNone, // the server, no app
	"dependencies.run_check": heldNone, // the job names its app itself
	"access.confirm":         heldNone, "access.disable": heldNone, "access.set": heldNone, "access.set_hooks": heldNone,
	"acme.set": heldNone, "attention.dismiss": heldNone,
	"auth.passkey_register": heldNone, "auth.passkey_register_begin": heldNone, "auth.passkey_remove": heldNone,
	"auth.password_change": heldNone, "auth.recovery_regenerate": heldNone, "auth.sessions_revoke": heldNone,
	"auth.totp_reenrol_dismiss": heldNone, "auth.totp_reenroll_begin": heldNone, "auth.totp_reenroll_confirm": heldNone,
	"backups.target_default": heldNone, "backups.target_probe_host": heldNone, "backups.target_remove": heldNone,
	"backups.target_set": heldNone, "backups.target_test": heldNone,
	"builds.upload_info": heldNone, "builds.clear_cache": heldNone, "builds.settings_set": heldNone, "builds.set_builders": heldNone,
	"certificates.add": heldNone, "certificates.delete": heldNone, "certificates.replace": heldNone,
	"cf_analytics.zone_remove": heldNone, "cf_analytics.zone_set": heldNone,
	"changes.approve": heldNone, "changes.reject": heldNone, // what is approved is asked here again
	"cleanup.run": heldNone, "docker.prune": heldNone, "requests.prune": heldNone,
	"dns.address_set": heldNone, "dns.confirm_machine": heldNone, "dns.sweep_records": heldNone,
	"dns.zone_remove": heldNone, "dns.zone_set": heldNone,
	"domains.pause_acme": heldNone, "domains.record_cert_event": heldNone, "domains.resume_acme": heldNone,
	"git_tokens.delete": heldNone, "git_tokens.set": heldNone,
	"github.complete": heldNone, "github.disconnect": heldNone, "github.manifest": heldNone,
	"guard.settings_set": heldNone, "shield.console_apply": heldNone, "state.set_passphrase": heldNone,
	"state.upload_begin": heldNone, "state.restore_try": heldNone, "state.restore": heldNone, "state.restore_back": heldNone,
	"host.reboot": heldNone, "host.jobs_enable": heldNone, "host.job_recorded": heldNone,
	"host.autoupdates_set": heldNone, "host.disk_clean_logs": heldNone, "host.disk_clean_packages": heldNone,
	"host.service_control": heldNone, "host.service_control_important": heldNone, "host.swap_make": heldNone,
	"host.swap_remove": heldNone, "host.timezone_set": heldNone, "host.updates_set": heldNone,
	"host.ssh_set": heldNone, "host.ssh_keep": heldNone, "host.ssh_back": heldNone,
	"host.ssh_key_add": heldNone, "host.ssh_key_remove": heldNone, "host.terminal_on": heldNone, "host.terminal_off": heldNone,
	"host.folder_allow": heldNone, "host.folder_remove": heldNone, "host.repair_serverdock": heldNone, "host.repair_packages": heldNone,
	"host.firewall_set": heldNone, "host.firewall_keep": heldNone, "host.firewall_back": heldNone, "host.firewall_recorded": heldNone,
	"host.update_recorded": heldNone, "host.updates_check": heldNone, "host.updates_upgrade": heldNone,
	"housekeeping.run_now": heldNone, "housekeeping.set": heldNone, "housekeeping.set_task": heldNone,
	"members.invite": heldNone, "members.invite_cancel": heldNone, "members.remove": heldNone,
	"members.set_role": heldNone, "members.sign_out": heldNone,
	"netdata.refresh": heldNone, "netdata.remove": heldNone, "netdata.run_refresh": heldNone, "netdata.set": heldNone, "netdata.tor_accept": heldNone,
	"notify.delete": heldNone, "notify.set": heldNone, "notify.test": heldNone,
	// A person's own devices (plan 0047).
	"push.confirm": heldNone, "push.remove": heldNone, "push.subscribe": heldNone, "push.test": heldNone, "push.update": heldNone,
	"panel.dns_set": heldNone, "panel.record_keep_ip_flag": heldNone, "panel.set_domain": heldNone, "panel.set_keep_ip": heldNone,
	"registries.delete": heldNone, "registries.set": heldNone, "registries.set_servers": heldNone,
	"servers.add": heldNone, "servers.remove": heldNone, "servers.renew": heldNone, "servers.revoke": heldNone, "servers.sync": heldNone, "servers.upgrade_agent": heldNone,
	"system.docker_ack": heldNone, "system.lifecycle_recorded": heldNone, "system.record_update_rollback": heldNone,
	"system.restart_check": heldNone, "system.restart_recorded": heldNone, "system.update": heldNone, "system.update_check": heldNone,
	"tokens.create": heldNone, "tokens.revoke": heldNone,
	"tunnel.create": heldNone, "tunnel.remove": heldNone, "tunnel.retry": heldNone,
	// Only the scheduler runs these, for a job that was judged when it was queued and picked.
	"backups.run_scheduled": heldNone, "backups.run_scheduled_test": heldNone, "volumes.run_scheduled": heldNone, "autoupdate.run": heldNone,
	"jobs.run_backup": heldNone, "jobs.run_restart": heldNone, "jobs.run_stop": heldNone, "jobs.run_start": heldNone, "jobs.run_restore_test": heldNone,
	"jobs.run_volume_backup": heldNone, "jobs.run_volume_restore": heldNone, "jobs.run_volume_load": heldNone, "jobs.run_preview_step": heldNone,
	"reconciler.remove_network": heldNone, "reconciler.finish_deploy": heldNone, "reconciler.stop_stopped": heldNone, "reconciler.remove_container": heldNone, // the resync leaves a held app alone
	"reconciler.start_outside": heldNone, // it starts only what its own deploy stopped
}

// HeldDecided reports whether the guard knows how a changing action without a "service" in
// its input names what it changes.
func HeldDecided(action string) bool { return heldRules[action] != 0 }

// heldGuard refuses every change of a service that an adoption holds (plan 0044, jobs.Held):
// its settings, cron jobs, one-off commands, addresses and ports, a copy of its project, and
// whatever queues work for it. One place for all of them, so that a new action is held too
// (heldRules). A service is held from the transaction that makes it, so nothing can slip in
// before. Deleting a returned app and stopping a command stay possible.
// actionServices are the apps an action names, as its input and heldRules say it: for the
// guards of an adoption and of a move.
func (d *svcDeps) actionServices(ctx context.Context, name string, in any) ([]int64, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, actions.Unavailable("the request could not be checked")
	}
	var refs map[string]any
	if json.Unmarshal(raw, &refs) != nil {
		return nil, nil // not an object: it names nothing
	}
	var services []int64
	add := func(query string, args ...any) error {
		rows, err := d.DB.R.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			services = append(services, id)
		}
		return rows.Err()
	}
	ofProject := func(project string) error {
		return add(`SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ?`, project)
	}
	// A ref that finds nothing is refused by the action itself.
	for _, key := range []string{"service", "to", "from"} {
		ref, _ := refs[key].(string)
		if project, service, ok := strings.Cut(ref, "/"); ok {
			if err := add(`SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, service); err != nil {
				return nil, err
			}
		}
	}
	switch heldRules[name] {
	case heldProject:
		project, _ := refs["project"].(string)
		if err := ofProject(project); err != nil {
			return nil, err
		}
		if name == "networks.save" { // it may name a service of another project
			join, _ := refs["join"].([]any)
			leave, _ := refs["leave"].([]any)
			for _, m := range slices.Concat(join, leave) {
				f, _ := m.(map[string]any)
				other, _ := f["project"].(string)
				service, _ := f["service"].(string)
				if other == "" {
					continue // a service of the project, taken above
				}
				if err := add(`SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, other, service); err != nil {
					return nil, err
				}
			}
		}
		if name == "environments.create" {
			from, _ := refs["from"].(string)
			source, err := environmentProject(ctx, d.DB.R, project, from)
			switch {
			case errors.Is(err, actions.ErrNotFound):
			case err != nil:
				return nil, err
			default:
				if err := ofProject(source); err != nil {
					return nil, err
				}
			}
		}
	case heldNetwork:
		id, _ := refs["network"].(float64)
		if err := add(`SELECT service_id FROM network_members WHERE network_id = ?`, int64(id)); err != nil {
			return nil, err
		}
	case heldMembers:
		members, _ := refs["members"].([]any)
		for _, m := range members {
			f, _ := m.(map[string]any)
			project, _ := f["project"].(string)
			service, _ := f["service"].(string)
			if err := add(`SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, service); err != nil {
				return nil, err
			}
		}
	case heldFrom:
		from, _ := refs["from"].(string)
		if err := ofProject(from); err != nil {
			return nil, err
		}
	case heldDomain:
		raw, _ := refs["name"].(string)
		if n, err := domains.ParseDomainName(raw); err == nil {
			if err := add(`SELECT service_id FROM domains WHERE name = ? AND service_id IS NOT NULL`, n.ASCII); err != nil {
				return nil, err
			}
		}
	}
	return services, nil
}

func (d *svcDeps) heldGuard(ctx context.Context, name string, in any) error {
	if name == "services.command_stop" {
		return nil
	}
	services, err := d.actionServices(ctx, name, in)
	if err != nil {
		return err
	}
	for _, id := range services {
		err := jobs.Held(ctx, d.DB.R, id, 0)
		var h *jobs.HeldError
		switch {
		case errors.As(err, &h):
			if h.State == jobs.AdoptionReturned && deletesReturned(name) {
				continue
			}
			return actions.Conflict("%s", h.Error())
		case err != nil:
			return err
		}
	}
	return nil
}

// deletesReturned: what stays possible for an app that was given back, the only way out of
// that adoption. The job of a delete runs through the registry too.
func deletesReturned(action string) bool {
	return action == "services.delete" || action == "jobs.run_service_delete" || action == "environments.delete" || action == "projects.delete"
}
