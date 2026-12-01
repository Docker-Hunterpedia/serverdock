//go:build testhooks

package deploy

import (
	"errors"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// The enqueue transaction re-reads the configuration and the rollback's token rules: a
// change that lands after the request read the service and before its transaction is
// refused. The seam (testhooks builds) makes that window writable.
func TestEnqueueTransactionRechecksWhatTheRequestRead(t *testing.T) {
	set := func(f func()) {
		enqueueSeam = func(string) { f() }
		t.Cleanup(func() { enqueueSeam = nil })
	}
	newRig := func() *cfgRig {
		c := newCfgRig(t)
		v1 := c.envVersion(1, envDocVar{Name: "A", Value: "one"})
		c.envVersion(2, envDocVar{Name: "A", Value: "two"})
		c.fixture(1, snapWith(sv(v1, 1)), false)
		c.fixture(2, snapWith(sv(v1, 1)), true)
		c.pointAt(v1)
		return c
	}
	changed := func(err error) bool {
		return errors.Is(err, actions.ErrConflict) && strings.Contains(err.Error(), "changed while")
	}
	t.Run("deploy: a volume appears", func(t *testing.T) {
		c := newRig()
		set(func() { c.addVolume("data", "/data", false) })
		if _, err := c.invoke(rigWrite, "services.deploy", m{"service": "p/web"}); !changed(err) {
			t.Fatalf("%v", err)
		}
		if n := countRows(t, c.st, "jobs"); n != 0 {
			t.Errorf("%d jobs", n)
		}
	})
	t.Run("redeploy: the limits change", func(t *testing.T) {
		c := newRig()
		set(func() { mustExec(t, c.st, `UPDATE services SET memory_mb = 64 WHERE id = ?`, c.svc) })
		if _, err := c.invoke(rigWrite, "services.redeploy", m{"service": "p/web"}); !changed(err) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("rollback: the variables are lost", func(t *testing.T) {
		c := newRig()
		set(func() { mustExec(t, c.st, `UPDATE services SET env_lost = 1 WHERE id = ?`, c.svc) })
		if _, err := c.invoke(adminTok, "services.rollback", m{"service": "p/web", "to": 1}); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "lost with the master key") {
			t.Fatalf("%v", err)
		}
	})
	t.Run("rollback by a write token: an env_set lands after the read", func(t *testing.T) {
		c := newRig()
		var v2 int64
		c.st.R.QueryRow(`SELECT id FROM service_env_versions WHERE service_id = ? AND version = 2`, c.svc).Scan(&v2)
		// The target ran version 1, the service's current one when the request read it:
		// allowed. Then the current version becomes 2, and the transaction must refuse.
		set(func() { c.pointAt(v2) })
		_, err := c.invoke(rigWrite, "services.rollback", m{"service": "p/web", "to": 1})
		var de *actions.DeniedError
		if !errors.As(err, &de) || !strings.Contains(de.Reason, "environment variables") {
			t.Fatalf("%v", err)
		}
		if n := countRows(t, c.st, "jobs"); n != 0 {
			t.Errorf("%d jobs", n)
		}
	})
	t.Run("rollback: limits change", func(t *testing.T) {
		c := newRig()
		set(func() { mustExec(t, c.st, `UPDATE services SET cpus_milli = 100 WHERE id = ?`, c.svc) })
		if _, err := c.invoke(adminTok, "services.rollback", m{"service": "p/web", "to": 1}); !changed(err) {
			t.Fatalf("%v", err)
		}
	})
}
