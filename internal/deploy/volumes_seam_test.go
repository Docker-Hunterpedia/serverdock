//go:build testhooks

package deploy

import (
	"errors"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// A bind mount added AFTER a services.deploy request read the service (and so saw none) is
// seen by the gate in the enqueue transaction.
func TestDeployWithAnImageRefSeesABindAddedDuringTheRequest(t *testing.T) {
	b, l := &fakeBinds{links: map[string]string{}}, &fakeLister{}
	sg := newSvcRig(t, withJobs, func(d *ServiceDeps) { d.Binds, d.Containers = b, l })
	g := &volRig{svcRig: sg, binds: b, list: l}
	g.create("shop", "web", nil)
	enqueueSeam = func(string) {
		enqueueSeam = nil
		if _, err := g.set("shop/web", bind("/srv/bind/b", "/b", false)); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { enqueueSeam = nil })
	// The frozen-configuration check of the same transaction (storage changed) answers first
	// with a conflict; either way nothing is queued and the image is not changed.
	_, err := callAs[any](g.svcRig, writeTok, "services.deploy", m{"service": "shop/web", "image_ref": "nginx:1.28"})
	if err == nil || (!errors.Is(err, actions.ErrDenied) && !errors.Is(err, actions.ErrConflict)) {
		t.Errorf("a bind added during the request: %v", err)
	}
	if got := g.get("shop/web"); got.ImageRef != "nginx:1.27" {
		t.Errorf("the image changed to %s", got.ImageRef)
	}
}
