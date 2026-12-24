package deploy

import (
	"context"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// Static sites (plan 0043, C) are track 43-C's: everything here is its stub.

// staticUnavailable is why a static site can be neither created nor deployed yet.
const staticUnavailable = "static sites are not available yet"

// unservedStatic refuses a deploy of a static site while nothing publishes one.
func unservedStatic(s *StaticSpec) error {
	if s != nil {
		return errors.New(staticUnavailable)
	}
	return nil
}

// StaticCreate is the part of services.create that makes a static site. Track 43-C gives
// it the field `Static *StaticSpec` (json "static"), which staticSpec then returns.
type StaticCreate struct{}

func (StaticCreate) staticSpec() *StaticSpec { return nil }

// checkStaticCreate is what services.create asks before it saves a static site.
func (d *svcDeps) checkStaticCreate(_ context.Context, _ ServiceCreateIn) error {
	return actions.Unavailable("%s", staticUnavailable)
}

// registerStaticActions registers services.set_static.
func registerStaticActions(_ *actions.Registry, _ *svcDeps) {}

// static is the whole path of a static site's deploy, from after the pull: check,
// before_deploy, extract, health, switch, commit and stop_old.
func (rn *run) static(_ context.Context) *failure {
	return &failure{code: CodePolicy, msg: staticUnavailable}
}

// staticRef is what a route or a domain of the service serves when it is a static site;
// nil for an app with containers, and while an override shows a page instead.
func (r *Routes) staticRef(_ context.Context, _ int64) (*proxyspec.SiteRef, error) {
	return nil, nil
}

// removeSite removes every folder of a site whose service is being deleted.
func (r *Runner) removeSite(_ context.Context, _ int64) error { return nil }

// resyncSites publishes again the live folder of a site that is missing.
func (rc *Reconciler) resyncSites(_ context.Context) {}
