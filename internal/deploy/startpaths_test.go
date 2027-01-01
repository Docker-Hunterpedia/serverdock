package deploy

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Plan 0052: nothing starts a stopped service. Every function of the control plane that
// creates, starts or restarts a container is listed here with why a stopped service is safe
// from it. A new one fails until it asks stoppedCheck (or says why it need not).
func TestEveryStartPathKnowsAboutStoppedServices(t *testing.T) {
	want := map[string]string{
		"build/builder.go ensureLocked":           "the build container, not a service's",
		"deploy/networks.go ContainerRestart":     "Nets.Ops: applies networks and passes on; who calls it is listed",
		"deploy/networks.go ContainerStart":       "the same",
		"deploy/outside.go startStoppedOutside":   "asks keptDown",
		"deploy/reconcileactions.go finishDeploy": "refuses a stopped service",
		"deploy/rundeploy.go createWithFiles":     "create: runDeploy asks stoppedCheck with the job",
		"deploy/rundeploy.go start":               "asks stoppedCheck with the job",
		"deploy/restart.go runRestart":            "asks refuseStopped",
		"deploy/stopfirst.go startOldOne":         "asks, and Start uses it after the flag is cleared",
		"localops/convert.go createHelper":        "the helper of a data conversion, which a deploy that passed the check runs",
		"localops/convert.go startHelper":         "the same",
		"siteops/siteops.go createSiteHelper":     "the helper that unpacks a static site's files",
		"tunnel/tunnel.go Ensure":                 "cloudflared, not a service's",
		"tunnel/tunnel.go startNew":               "cloudflared, not a service's",
	}
	got := map[string]bool{}
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		rel := filepath.ToSlash(strings.TrimPrefix(path, ".."+string(filepath.Separator)))
		if err != nil {
			return err
		}
		// The agent does what the control plane asks.
		if d.IsDir() && (rel == "agent" || rel == "agentops") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			// Keyed by the function, so that a second call in a listed file is seen too.
			key := rel + " (package level)"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				key = rel + " " + fn.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
						switch sel.Sel.Name {
						case "ContainerStart", "ContainerRestart", "ContainerCreate":
							got[key] = true
						}
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if g, w := slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)); !slices.Equal(g, w) {
		t.Errorf("functions that start containers:\n got %v\nwant %v\n(see plan 0052 D4)", g, w)
	}
}
