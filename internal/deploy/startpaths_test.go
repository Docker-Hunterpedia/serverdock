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
		"build/builder.go":           "the build container, not a service's",
		"deploy/reconcileactions.go": "finishDeploy: refuses a stopped service",
		"deploy/rundeploy.go":        "start and create: runDeploy and start() ask stoppedCheck with the job",
		"deploy/restart.go":          "runRestart asks refuseStopped",
		"deploy/stopfirst.go":        "startOldOne asks, and Start uses it after the flag is cleared",
		"localops/convert.go":        "the helper of a data conversion, which a deploy that passed the check runs",
		"siteops/siteops.go":         "the helper that unpacks a static site's files",
		"tunnel/tunnel.go":           "cloudflared, not a service's",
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
		ast.Inspect(f, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
					switch sel.Sel.Name {
					case "ContainerStart", "ContainerRestart", "ContainerCreate":
						got[rel] = true
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if g, w := slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)); !slices.Equal(g, w) {
		t.Errorf("files that start containers:\n got %v\nwant %v\n(see plan 0052 D4)", g, w)
	}
}
