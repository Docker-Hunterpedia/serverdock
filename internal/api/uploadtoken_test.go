package api

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// everyAction is the registry with every action of the server that this package can build.
func everyAction(t *testing.T) (*fixture, *actions.Registry) {
	t.Helper()
	f := newFixture(t, false)
	reg := actions.New(f.sink, slogDiscard(), actions.WithClock(f.clk.Now))
	actions.RegisterBuiltins(reg, actions.Deps{})
	auth.RegisterAuthActions(reg, f.as, auth.ActionDeps{})
	registerServiceActions(reg, f.st, f.clk.Now)
	registerM8Actions(reg, f.st)
	deploy.RegisterJobActions(reg, &deploy.Runner{})
	if _, err := f.st.W.Exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (2, 1, 'other', 'nginx:1', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`); err != nil {
		t.Fatal(err)
	}
	return f, reg
}

// Every action against a token that may only upload to p/x (plan 0044). The list of what
// it may do is written out here, not taken from the code.
func TestAOneAppTokenCanDoNothingElse(t *testing.T) {
	_, reg := everyAction(t)
	may := map[string]bool{
		"builds.upload_begin": true, "builds.start_upload": true,
		"builds.list": true, "builds.get": true, "builds.log": true,
		"deploys.list": true, "deploys.get": true, "deploys.log": true,
	}
	token := actions.TokenActor("1", actions.RoleAdmin, actions.ScopeWrite).WithUploadOnly(1)
	gone := actions.TokenActor("1", actions.RoleAdmin, actions.ScopeWrite).WithUploadOnly(0)
	ctx := context.Background()
	seen := 0
	for _, info := range reg.List() {
		input := validInput(info.Name)
		for in, names := range moreInputs {
			if strings.Contains(" "+names+" ", " "+info.Name+" ") {
				input = in
			}
		}
		err := reg.Authorize(ctx, token, info.Name, []byte(input), actions.Options{})
		if may[info.Name] {
			seen++
			if err != nil {
				t.Errorf("%s for its own app: %v", info.Name, err)
			}
			other := strings.ReplaceAll(input, `"p/x"`, `"p/other"`)
			if other == input {
				t.Fatalf("%s: the input names no app", info.Name)
			}
			if err := reg.Authorize(ctx, token, info.Name, []byte(other), actions.Options{}); !errors.Is(err, actions.ErrDenied) {
				t.Errorf("%s for another app: %v", info.Name, err)
			}
			if err := reg.Authorize(ctx, token, info.Name, []byte(strings.ReplaceAll(input, `"p/x"`, `"p/none"`)), actions.Options{}); !errors.Is(err, actions.ErrDenied) {
				t.Errorf("%s for no app: %v", info.Name, err)
			}
			if err := reg.Authorize(ctx, gone, info.Name, []byte(input), actions.Options{}); !errors.Is(err, actions.ErrDenied) {
				t.Errorf("%s after its app was deleted: %v", info.Name, err)
			}
			continue
		}
		if !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: allowed, or failed before the token was judged: %v", info.Name, err)
		}
	}
	if seen != len(may) {
		t.Errorf("%d of %d allowed actions are registered", seen, len(may))
	}
}

// The held guard (plan 0044) knows a service by "service", "to" or "from", and
// compose.deploy's "project". An action that changes something and names it in none of
// these fields must be listed here with why that is safe: a new one fails until someone
// decides. An upload id alone would slip past the guard.
func TestEveryChangingActionIsJudgedByTheHeldGuard(t *testing.T) {
	_, reg := everyAction(t)
	listed := map[string]string{}
	for why, names := range unguarded {
		for _, n := range strings.Fields(names) {
			listed[n] = why
		}
	}
	for _, info := range reg.List() {
		if info.Risk == actions.RiskRead {
			continue
		}
		// "from" of these two is a project, which the guard does not read: listed.
		named := info.Name == "compose.deploy" || namesAService(info.InputType) && info.Name != "projects.clone" && info.Name != "environments.create"
		switch {
		case named && listed[info.Name] != "":
			t.Errorf("%s names a service and is also listed as unguarded", info.Name)
		case !named && listed[info.Name] == "":
			t.Errorf("%s changes something and names no service in a field the guard reads: give it one, or list it with why", info.Name)
		}
		delete(listed, info.Name)
	}
	if len(listed) != 0 {
		t.Errorf("listed and not registered: %v", listed)
	}
	for _, name := range []string{"builds.upload_begin", "builds.start_upload"} {
		info, ok := reg.Lookup(name)
		if !ok || !namesAService(info.InputType) {
			t.Errorf("%s must carry a service", name)
		}
	}
}

func namesAService(t reflect.Type) bool {
	if t.Kind() != reflect.Struct {
		return false
	}
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Anonymous && namesAService(f.Type) {
			return true
		}
		switch name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name {
		case "service", "to", "from":
			if f.Type.Kind() == reflect.String {
				return true
			}
		}
	}
	return false
}

var unguarded = map[string]string{
	"no service: a setting of the server, a person, a token or a stored object": `
		access.confirm access.disable access.set access.set_hooks acme.set attention.dismiss
		auth.passkey_register auth.passkey_register_begin auth.passkey_remove auth.password_change auth.recovery_regenerate
		auth.sessions_revoke auth.totp_reenrol_dismiss auth.totp_reenroll_begin auth.totp_reenroll_confirm
		backups.target_default backups.target_probe_host backups.target_remove backups.target_set backups.target_test
		builds.clear_cache builds.settings_set certificates.add certificates.delete certificates.replace
		cf_analytics.zone_remove cf_analytics.zone_set cleanup.run dns.address_set dns.confirm_machine dns.sweep_records
		dns.zone_remove dns.zone_set docker.prune domains.pause_acme domains.record_cert_event domains.resume_acme
		git_tokens.delete git_tokens.set github.complete github.disconnect github.manifest guard.settings_set
		host.reboot host.update_recorded host.updates_check host.updates_upgrade
		housekeeping.run_now housekeeping.set housekeeping.set_task
		members.invite members.invite_cancel members.remove members.set_role members.sign_out
		netdata.refresh netdata.remove netdata.run_refresh netdata.set netdata.tor_accept notify.delete notify.test
		panel.dns_set panel.record_keep_ip_flag panel.set_domain panel.set_keep_ip
		registries.delete registries.set registries.set_servers requests.prune
		servers.add servers.renew servers.revoke servers.sync servers.upgrade_agent
		shield.console_apply state.set_passphrase system.update system.update_check
		tokens.create tokens.revoke tunnel.create tunnel.remove tunnel.retry`,
	"asks for an action that is then judged itself": `changes.approve changes.reject`,
	"works through a job, and the queue refuses the jobs of a held service": `
		autoupdate.run backups.run_scheduled backups.run_scheduled_test volumes.run_scheduled
		jobs.run_backup jobs.run_restart jobs.run_restore_test jobs.run_volume_backup jobs.run_volume_restore`,
	// Known gaps (security review of the groundwork, S3): no second check for a change
	// that queues no job.
	"named by a domain: not judged by the guard": `
		domains.dns_fix domains.dns_set domains.finish_moves domains.remove domains.retry domains.set_test_certs
		domains.set_via domains.use_automatic domains.use_certificate`,
	"named by a project: not judged by the guard": `
		databases.create environments.create environments.delete environments.set projects.clone services.create`,
}

// moreInputs are inputs that pass Validate, so that the refusal below is the policy's.
var moreInputs = map[string]string{
	`{"job":1}`: "backups.run_scheduled backups.run_scheduled_test jobs.run_auto_update jobs.run_backup jobs.run_data_deploy jobs.run_deploy " +
		"jobs.run_restart jobs.run_restore_test jobs.run_volume_backup jobs.run_volume_restore volumes.run_scheduled",
	`{"job":1,"service":"p/x"}`:             "jobs.run_build jobs.run_restore jobs.run_service_delete",
	`{"service":"p/x"}`:                     "logs.live metrics.service services.versions requests.search",
	`{"service":"p/x","all_but_live":true}`: "services.remove_versions",
	`{"query":"q"}`:                         "logs.search",
	`{"kind":"build_cache","cutoff":"2026-01-01T00:00:00Z","items":[{"ref":"build_cache","fingerprint":"2026-01-01T00:00:00Z"}]}`: "docker.prune",
	`{"kind":"images"}`: "docker.prune_preview",
	`{"kind":"tor"}`:    "netdata.refresh netdata.remove netdata.set",
	`{"sha256":"abababababababababababababababababababababababababababababababab"}`: "netdata.tor_accept",
	`{"name":"n"}`: "notify.delete notify.test",
	`{"name":"n","kind":"ntfy","server":"https://ntfy.sh","topic":"t"}`: "notify.set",
	`{"name":"web1"}`: "servers.add servers.get servers.renew servers.revoke servers.sync servers.upgrade_agent",
	`{"id":"0123456789abcdef0123456789abcdef"}`:    "requests.trace",
	`{"kind":"check","state":"failed"}`:            "host.update_recorded",
	`{"unban":"203.0.113.1"}`:                      "shield.console_apply",
	`{"kind":"obtained","identifier":"a.example"}`: "domains.record_cert_event",
}
