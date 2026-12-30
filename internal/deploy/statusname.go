package deploy

// A status page's name is a domain like any other to the certificates, and no app's (plan 0063,
// D8): the actions that change a domain refuse it with one sentence, here and only here. The
// status page's own actions add and remove it.

import (
	"context"
	"encoding/json"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

// statusRefusedActions change a domain, or what serves it, and name it in the field "name".
var statusRefusedActions = map[string]bool{
	"domains.remove": true, "domains.move": true, "domains.set_test_certs": true, "domains.use_automatic": true,
	"domains.use_certificate": true, "domains.use_internal_ca": true, "domains.set_redirect": true, "domains.set_via": true,
	"domains.dns_set": true, "domains.dns_fix": true, "certificates.site_request": true, "certificates.site_install": true,
}

const statusNameMessage = "%s is the address of a status page: change it on the status page"

func (d *svcDeps) statusNameGuard(ctx context.Context, action string, in any) error {
	if !statusRefusedActions[action] {
		return nil
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return actions.Unavailable("the request could not be checked")
	}
	var f struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(raw, &f) != nil {
		return nil
	}
	n, err := domains.ParseDomainName(f.Name)
	if err != nil {
		return nil // the action refuses it
	}
	var yes bool
	if err := d.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM domains WHERE name = ? AND kind = 'status')`, n.ASCII).Scan(&yes); err != nil {
		return err
	}
	if yes {
		return actions.Conflict(statusNameMessage, n.ASCII)
	}
	return nil
}
