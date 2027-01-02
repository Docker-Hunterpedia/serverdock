package databases

// A pooler is a service that only its database's card changes (plan 0042 E): what another
// action set would stay in it through "Update pooler", with the database's SCRAM secret
// inside. This is the one place that says which actions that is.

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// ownChange marks a context of the pooler's own calls. Nothing outside this package can.
type ownChange struct{}

// What the guard does with a service action on a pooler. A service action without a rule is
// refused: a new one stays refused until somebody decides.
const (
	poolerAllowed = iota + 1
	poolerRefused
	// poolerDeploy is allowed without an image of the caller's choice.
	poolerDeploy
	// poolerPromote is refused unless the promoted version runs exactly PoolerImage.
	poolerPromote
)

// poolerRules decides every service action that is not a read. A test goes over the registered
// actions.
var poolerRules = map[string]int{
	// Plan 0053: its own handler refuses a pooler, which is always in its database's networks.
	// The guard's words would send the person to the card, which has no network setting.
	"services.networks_set": poolerAllowed,
	// Running what is there, its limits and its end.
	"services.create":          poolerAllowed, // of a new service: there is no pooler yet
	"services.delete":          poolerAllowed,
	"services.deploy":          poolerDeploy,
	"services.redeploy":        poolerAllowed,
	"services.rollback":        poolerAllowed, // the card then says what the live one lacks
	"services.restart":         poolerAllowed,
	"services.stop":            poolerAllowed, // an administrator's (services.stop refuses a member)
	"services.lock_deploys":    poolerAllowed,
	"services.unlock_deploys":  poolerAllowed,
	"services.start":           poolerAllowed,
	"services.set_resources":   poolerAllowed,
	"services.remove_versions": poolerAllowed,
	"services.auto_update_off": poolerAllowed,
	"services.run_command":     poolerAllowed,
	"services.command_stop":    poolerAllowed,
	// Plan 0046: it ends a restore's hold and changes nothing of the pooler.
	"services.confirm_restored": poolerAllowed,
	"services.promote":          poolerPromote,
	// What runs, with what, and from where.
	"services.set_source":          poolerRefused,
	"services.set_git_source":      poolerRefused,
	"services.set_command":         poolerRefused,
	"services.set_run_options":     poolerRefused,
	"services.set_config_file":     poolerRefused,
	"services.set_processes":       poolerRefused,
	"services.set_deploy_commands": poolerRefused,
	"services.env_set":             poolerRefused,
	"services.set_volumes":         poolerRefused,
	"services.files_set":           poolerRefused,
	"services.update":              poolerRefused,
	"services.auto_update_set":     poolerRefused,
	"services.auto_update_resume":  poolerRefused,
	// The HTTP proxy's: it gives Postgres no TLS and no address protection.
	"services.set_public_port": poolerRefused,
	"services.retry_port":      poolerRefused,
	"services.set_maintenance": poolerRefused,
	"services.set_login":       poolerRefused,
	"services.remove_login":    poolerRefused,
	"services.set_redirects":   poolerRefused,
	"services.set_static":      poolerRefused,
}

const poolerRefusal = "this service is a database's connection pooler: change it with the Connection pooler card on the database's page"

// guard is the registry's guard (actions.Guard).
func (p *Pooler) guard(ctx context.Context, name string, in any) error {
	rule := poolerRules[name]
	if !strings.HasPrefix(name, "services.") || rule == poolerAllowed || ctx.Value(ownChange{}) != nil {
		return nil
	}
	var refs struct {
		Service string `json:"service"`
		From    string `json:"from"`
		To      any    `json:"to"` // a service for a promote, a number for a rollback
		Image   any    `json:"image_ref"`
	}
	raw, err := json.Marshal(in)
	if err == nil {
		err = json.Unmarshal(raw, &refs)
	}
	if err != nil {
		return actions.Unavailable("the request could not be checked")
	}
	ref := refs.Service
	if rule == poolerPromote {
		ref, _ = refs.To.(string)
	}
	if rule == poolerDeploy && refs.Image == nil {
		return nil
	}
	project, service, ok := cut(ref)
	if !ok {
		return nil // the action refuses it itself
	}
	var pooler bool
	if err := p.d.DB.R.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM db_poolers d JOIN services s ON s.id = d.service_id
		JOIN projects pr ON pr.id = s.project_id WHERE pr.name = ? AND s.name = ?)`, project, service).Scan(&pooler); err != nil {
		return err
	}
	if !pooler {
		return nil
	}
	if rule == poolerPromote && p.liveImage(ctx, refs.From) == PoolerImage {
		return nil
	}
	return actions.Conflict("%s", poolerRefusal)
}

// liveImage is the image reference of the version a service runs now.
func (p *Pooler) liveImage(ctx context.Context, ref string) string {
	project, service, _ := cut(ref)
	var image string
	if err := p.d.DB.R.QueryRowContext(ctx, `SELECT ifnull(json_extract(d.snapshot_json, '$.image_ref'), '') FROM services s
		JOIN projects pr ON pr.id = s.project_id JOIN deploys d ON d.id = s.active_deploy_id WHERE pr.name = ? AND s.name = ?`, project, service).Scan(&image); err != nil {
		return ""
	}
	return image
}
