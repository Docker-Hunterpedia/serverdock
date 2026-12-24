package main

import (
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// hasServiceField: the input has a field "service" that the held guard reads by itself.
func hasServiceField(t reflect.Type) bool {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Struct {
		return false
	}
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "service" && f.Type.Kind() == reflect.String || f.Anonymous && hasServiceField(f.Type) {
			return true
		}
	}
	return false
}

// An action that changes something and names an app some other way than in "service" slips
// past the adoption's guard unless somebody says how it names it (plan 0044).
func TestEveryChangingActionIsKnownToTheHeldGuard(t *testing.T) {
	cfg := serverConfig{Data: newData(t), ControlSocket: shortSock(t)}
	var reg atomic.Pointer[actions.Registry]
	cfg.hooks.Registry = func(r *actions.Registry) { reg.Store(r) }
	_, stop := startServer(t, cfg)
	defer stop()
	for _, a := range reg.Load().List() {
		if a.Risk != actions.RiskRead && !hasServiceField(a.InputType) && !deploy.HeldDecided(a.Name) {
			t.Errorf("%s has no \"service\" in its input: say in deploy.heldRules what it names", a.Name)
		}
	}
}
