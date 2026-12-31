package databases

import (
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// Plan 0051 D6: an app whose variables refer to shared ones is not registered as a database.
func TestRegisterRefusesSharedReferences(t *testing.T) {
	g := newRig(t)
	RegisterRegistration(g.reg, Deps{DB: g.st, Registry: g.reg})
	if _, err := g.call(admin(), "services.create", map[string]any{"project": "shop", "name": "pg", "image_ref": "postgres:17", "container_port": 5432}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.call(actions.UserSessionActor("1", "s", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour)), "services.env_set", map[string]any{"service": "shop/pg", "base_version": 0, "vars": []map[string]any{{"name": "POSTGRES_PASSWORD", "value": "${{project.PW}}", "secret": true}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.call(admin(), "databases.register", map[string]any{"service": "shop/pg"}); err == nil || !strings.Contains(err.Error(), "uses shared variables") {
		t.Fatal(err)
	}
}
