package deploy

import (
	"context"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Pin is the exact image one deploy takes: the digest that was tested for one tag of one
// service (the image lock of a template, plan 0044 E).
type Pin struct {
	Service string // <project>/<service>
	Image   string // the image reference, with its tag, that Digest was tested for
	Digest  string // sha256:...
	// MajorOK lets the app's image move to a new major version. It never counts for a
	// database: one that Database says, or one that is registered.
	MajorOK  bool
	Database bool
}

// pinKey carries the pins of the deploys that are queued with a context.
type pinKey struct{}

// WithPins makes a services.deploy invoked with ctx pull the digest of the pin that names
// its service and the image the service has at that moment. Like WithAfter it is in the
// input of no action and in no job's arguments: only code of this process can set it. The
// pin is frozen in the deploy's snapshot, so a deploy that waits keeps it, and no later
// deploy inherits it (pinned() clears it).
func WithPins(ctx context.Context, pins ...Pin) context.Context {
	return context.WithValue(ctx, pinKey{}, pins)
}

// pinFrom writes into snap the pin ctx has for service, if any was made for the image
// snap runs. from is the image the service has now.
func (d *svcDeps) pinFrom(ctx context.Context, service int64, name, from string, snap *Snapshot) error {
	pins, _ := ctx.Value(pinKey{}).([]Pin)
	for _, p := range pins {
		if p.Service != name || p.Image != snap.ImageRef || !policy.SameRepository(from, snap.ImageRef) {
			continue
		}
		snap.PinDigest, snap.FromRef = p.Digest, from
		if !p.MajorOK || p.Database {
			return nil
		}
		engine, err := databaseEngine(ctx, d.DB.R, service)
		if err != nil {
			return err
		}
		snap.MajorOK = engine == ""
		return nil
	}
	return nil
}
