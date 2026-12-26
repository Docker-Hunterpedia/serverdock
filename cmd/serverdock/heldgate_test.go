package main

import (
	"reflect"
	"slices"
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

// Every adoption action is refused for a preview, in code (deploy.previewRules): an action
// added here has to be named, so that nobody forgets it.
func TestEveryAdoptActionIsDecidedForPreviews(t *testing.T) {
	decided := []string{"adopt.close", "adopt.go_back", "adopt.list", "adopt.plan", "adopt.start", "jobs.run_adopt"}
	cfg := serverConfig{Data: newData(t), ControlSocket: shortSock(t)}
	var reg atomic.Pointer[actions.Registry]
	cfg.hooks.Registry = func(r *actions.Registry) { reg.Store(r) }
	_, stop := startServer(t, cfg)
	defer stop()
	var got []string
	for _, a := range reg.Load().List() {
		if strings.Contains(a.Name, "adopt") {
			got = append(got, a.Name)
		}
	}
	for _, name := range got {
		if !deploy.PreviewDecided(name) {
			t.Errorf("%s has no line in deploy.previewRules", name)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, decided) {
		t.Errorf("the adoption actions are %q; decide each for previews (plan 0045) and name it here", got)
	}
}

// Unchanged answers without an audit row and without the guards: who has it is written here.
func TestOnlyPushConfirmAnswersWithoutARecord(t *testing.T) {
	cfg := serverConfig{Data: newData(t), ControlSocket: shortSock(t)}
	var reg atomic.Pointer[actions.Registry]
	cfg.hooks.Registry = func(r *actions.Registry) { reg.Store(r) }
	_, stop := startServer(t, cfg)
	defer stop()
	var have []string
	for _, a := range reg.Load().List() {
		if a.Unchanged {
			have = append(have, a.Name)
		}
	}
	if !slices.Equal(have, []string{"push.confirm"}) {
		t.Errorf("actions with Unchanged: %v", have)
	}
}
