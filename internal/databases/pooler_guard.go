package databases

// A pooler is a service that only its database's card changes (plan 0042 E): what another
// action set would stay in it through "Update pooler", with the database's SCRAM secret
// inside. This is the one place that says which actions that is.

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// ownChange marks a context of the pooler's own calls. Nothing outside this package can.
type ownChange struct{}

// What the guard does with a service action on a pooler.
const (
	poolerAllowed = iota + 1
	poolerRefused
	// poolerPromote is refused unless the promoted version is of the pooler's repository.
	poolerPromote
)

// poolerRules decides every service action that is not a read. A test goes over the registered
// actions, so a new one needs a decision here.
var poolerRules = map[string]int{
	// What runs, with what, and from where.
	"services.set_source":          poolerRefused,
	"services.set_git_source":      poolerRefused,
	"services.set_command":         poolerRefused,
	"services.set_deploy_commands": poolerRefused,
	"services.env_set":             poolerRefused,
	"services.set_volumes":         poolerRefused,
	"services.files_set":           poolerRefused,
	"services.update":              poolerRefused,
	"services.auto_update_set":     poolerRefused,
	"services.auto_update_resume":  poolerRefused,
	"services.promote":             poolerPromote,
	// Running what is there, its limits, its address and its end.
	"services.create":          poolerAllowed, // of a new service: there is no pooler yet
	"services.delete":          poolerAllowed,
	"services.deploy":          poolerAllowed,
	"services.redeploy":        poolerAllowed,
	"services.rollback":        poolerAllowed, // the card then says what the live one lacks
	"services.restart":         poolerAllowed,
	"services.set_resources":   poolerAllowed,
	"services.set_public_port": poolerAllowed,
	"services.retry_port":      poolerAllowed,
	"services.set_maintenance": poolerAllowed,
	"services.set_login":       poolerAllowed,
	"services.remove_login":    poolerAllowed,
	"services.set_redirects":   poolerAllowed,
	"services.remove_versions": poolerAllowed,
	"services.auto_update_off": poolerAllowed,
	"services.run_command":     poolerAllowed,
	"services.command_stop":    poolerAllowed,
}

const poolerRefusal = "this service is a database's connection pooler: change it with the Connection pooler card on the database's page"

// guard is the registry's guard (actions.Guard).
func (p *Pooler) guard(ctx context.Context, name string, in any) error {
	rule := poolerRules[name]
	if rule != poolerRefused && rule != poolerPromote || ctx.Value(ownChange{}) != nil {
		return nil
	}
	var refs struct {
		Service string `json:"service"`
		From    string `json:"from"`
		To      string `json:"to"`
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
		ref = refs.To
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
	if rule == poolerPromote && p.liveRepository(ctx, refs.From) == repository(PoolerImage) {
		return nil
	}
	return actions.Conflict("%s", poolerRefusal)
}

// repository is an image reference without its tag and digest ("" when it cannot be read).
func repository(image string) string {
	ref, err := policy.ParseRef(image)
	if err != nil {
		return ""
	}
	ref.Tag, ref.Digest = "", ""
	return strings.TrimPrefix(ref.String(), "docker.io/")
}

// liveRepository is the repository of the version a service runs now.
func (p *Pooler) liveRepository(ctx context.Context, ref string) string {
	project, service, _ := cut(ref)
	var image string
	if err := p.d.DB.R.QueryRowContext(ctx, `SELECT ifnull(json_extract(d.snapshot_json, '$.image_ref'), '') FROM services s
		JOIN projects pr ON pr.id = s.project_id JOIN deploys d ON d.id = s.active_deploy_id WHERE pr.name = ? AND s.name = ?`, project, service).Scan(&image); err != nil {
		return "no version"
	}
	return repository(image)
}
