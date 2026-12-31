package main

import (
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// The bind rule (plan 0005, QM3b-11): beside a bind mount, whoever chooses what runs can read
// the host's files, so that takes a person with a fresh code. Every action whose input can carry
// a command, an image, a build or a file for a service's container stands in one of the two
// lists below. A new one fails TestEveryActionThatChoosesWhatRunsIsDecided until it does.
var runsInContainer = regexp.MustCompile(`command|image|build|file|compose|process|script|entrypoint|argv|repo|branch|commit|context|deploy|yaml|^from$|^ref$|^before$|^after$|^vars$`)

// gatedActions ask who is there, each by what is written here.
var gatedActions = map[string]string{
	"builds.start":                 "bindGate",
	"compose.deploy":               "runs the services actions as the same caller; needs a fresh code itself",
	"cron.create":                  "commandGate",
	"cron.update":                  "commandGate",
	"services.deploy":              "bindGate on another image",
	"services.env_set":             "bindGate on a variable that can run code",
	"services.files_set":           "bindGate",
	"services.promote":             "bindGate",
	"services.rollback":            "bindGate on another repository",
	"services.run_command":         "commandGate",
	"services.set_command":         "bindGate",
	"services.set_deploy_commands": "bindGate",
	"services.set_git_source":      "needs a fresh code on every service",
	"services.set_processes":       "bindGate on a new or changed command",
	"services.set_run_options":     "bindGate",
	"services.set_source":          "bindGate",
	"services.set_volumes":         "adds the mount: needs a fresh code on every service",
	"services.update":              "bindGate on another image",
	"templates.update":             "runs the services actions as the same caller; needs a fresh code itself",
}

// exemptActions need no such question.
var exemptActions = map[string]string{
	"builds.log":                    "reads",
	"ci.workflow":                   "writes the text of a file a person saves in their repository; it changes nothing",
	"services.deploy_image":         "only the app's deploy hook runs it, for an image of the app's own repository; an app with a mounted folder is refused",
	"cf_analytics.lookup":           "reads",
	"compose.check":                 "reads",
	"databases.create":              "a new service has no bind mount; needs a fresh code",
	"docker.prune":                  "only removes",
	"projects.about_set":            "labels of a project: nothing runs from them",
	"environments.create":           "a copy gets no bind mount",
	"environments.diff":             "reads",
	"logs.search":                   "reads",
	"notify.set":                    "from is a mail address",
	"networks.test":                 "from and to name services; a fixed helper opens one connection",
	"previews.event":                "a pull request event names its repository to be compared with the settings; it sets nothing that runs",
	"previews.settings_set":         "a preview is a copy, and a copy gets no bind mount; needs a fresh code",
	"push.subscribe":                "a browser's push address: it chooses nothing that runs",
	"projects.clone":                "a copy gets no bind mount",
	"reconciler.finish_deploy":      "system only: finishes a deploy that was already allowed",
	"reconciler.start_outside":      "system only: starts what its own failed deploy had stopped",
	"reconciler.remove_container":   "system only: removes",
	"requests.search":               "reads",
	"services.create":               "a new service has no bind mount",
	"services.redeploy":             "the live version again; deploy is only the number of the one that was seen, which can refuse the call and choose nothing",
	"services.remove_versions":      "only removes",
	"services.set_redirects":        "from is a URL path",
	"system.lifecycle_recorded":     "ServerDock's own version, not a service's container",
	"system.record_update_rollback": "ServerDock's own version, not a service's container",
	"templates.install":             "a new project from the built-in catalog, whose templates have no bind mount",
	"templates.update_check":        "reads",
}

// inputNames is every JSON field name of an action's input, nested ones too.
func inputNames(t reflect.Type, seen map[reflect.Type]bool, out map[string]bool) {
	for t != nil && (t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map) {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Struct || seen[t] {
		return
	}
	seen[t] = true
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" || !f.IsExported() && !f.Anonymous {
			continue
		}
		if name != "" {
			out[strings.ToLower(name)] = true
		} else if !f.Anonymous {
			out[strings.ToLower(f.Name)] = true
		}
		inputNames(f.Type, seen, out)
	}
}

func TestEveryActionThatChoosesWhatRunsIsDecided(t *testing.T) {
	cfg := serverConfig{Data: newData(t), ControlSocket: shortSock(t)}
	var reg atomic.Pointer[actions.Registry]
	cfg.hooks.Registry = func(r *actions.Registry) { reg.Store(r) }
	_, stop := startServer(t, cfg)
	defer stop()
	registered := map[string]bool{}
	for _, a := range reg.Load().List() {
		registered[a.Name] = true
		names := map[string]bool{}
		inputNames(a.InputType, map[reflect.Type]bool{}, names)
		var hit []string
		for n := range names {
			if runsInContainer.MatchString(n) {
				hit = append(hit, n)
			}
		}
		slices.Sort(hit)
		gated, exempt := gatedActions[a.Name] != "", exemptActions[a.Name] != ""
		if len(hit) > 0 && gated == exempt {
			t.Errorf("%s takes %v: list it once, in gatedActions (and ask the bind rule in it) or in exemptActions with the reason", a.Name, hit)
		}
	}
	for _, list := range []map[string]string{gatedActions, exemptActions} {
		for name := range list {
			if !registered[name] {
				t.Errorf("%s is listed and not registered", name)
			}
		}
	}
}
