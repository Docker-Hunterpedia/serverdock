package api

import (
	"context"
	"errors"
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
		"builds.upload_info": true, "builds.upload_begin": true, "builds.start_upload": true,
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

// moreInputs are inputs that pass Validate, so that the refusal below is the policy's.
var moreInputs = map[string]string{
	`{"job":1}`: "backups.run_scheduled backups.run_scheduled_test jobs.run_auto_update jobs.run_backup jobs.run_data_deploy jobs.run_deploy " +
		"jobs.run_preview_step jobs.run_restart jobs.run_start jobs.run_stop jobs.run_restore_test jobs.run_volume_backup jobs.run_volume_restore volumes.run_scheduled",
	`{"job":1,"service":"p/x"}`:             "jobs.run_build jobs.run_move_cleanup jobs.run_restore jobs.run_service_delete previews.remove_closed",
	`{"service":"p/x"}`:                     "services.stop services.start logs.live metrics.service services.versions requests.search builds.upload_info moves.back_plan",
	`{"service":"p/x","all_but_live":true}`: "services.remove_versions",
	`{"query":"q"}`:                         "logs.search",
	`{"kind":"build_cache","cutoff":"2026-01-01T00:00:00Z","items":[{"ref":"build_cache","fingerprint":"2026-01-01T00:00:00Z"}]}`: "docker.prune",
	`{"kind":"images"}`: "docker.prune_preview",
	`{"kind":"tor"}`:    "netdata.refresh netdata.remove netdata.set",
	`{"sha256":"abababababababababababababababababababababababababababababababab"}`: "netdata.tor_accept",
	`{"name":"n"}`:                    "notify.delete notify.test",
	`{"service":"p/x","instance":""}`: "terminal.open",
	`{"id":1,"name":"x"}`:             "state.outside_remove",
	`{"size":1}`:                      "state.upload_begin",
	`{"source":"kept","name":"n"}`:    "state.restore_try",
	`{"try":"00000000000000000000000000000000","name":"n","code":"000000"}`: "state.restore state.restore_back",
	`{"id":"abcdefghijklmnopqrstuvwx"}`:                                     "terminal.end",
	`{"code":"123456"}`:                                                     "terminal.open_host",
	`{"name":"n","kind":"ntfy","server":"https://ntfy.sh","topic":"t"}`:     "notify.set",
	`{"name":"web1"}`: "servers.add servers.get servers.remove servers.renew servers.revoke servers.sync servers.upgrade_agent",
	`{"id":"0123456789abcdef0123456789abcdef"}`:    "requests.trace",
	`{"kind":"check","state":"failed"}`:            "host.update_recorded",
	`{"unban":"203.0.113.1"}`:                      "shield.console_apply",
	`{"kind":"obtained","identifier":"a.example"}`: "domains.record_cert_event",
}
