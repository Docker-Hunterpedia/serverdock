package deploy

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
)

// Plan 0053 D4: a container is brought to its service's networks before the control plane
// starts it. Every call that starts one goes through the ops that do that (Nets.Ops, given to
// the runner, the reconciler and a server's jobs), so a new caller is looked at here: it
// must use those ops.
func TestEveryStartOfTheControlPlaneIsKnown(t *testing.T) {
	call := regexp.MustCompile(`\.(ContainerStart|ContainerRestart|TaskStart)\(`)
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range files {
		if regexp.MustCompile(`_test\.go$`).MatchString(f) {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for range call.FindAll(src, -1) {
			got = append(got, f)
		}
	}
	want := []string{
		"networks.go", "networks.go", "networks.go", // the ops themselves
		// outside.go (plan 0054) starts through the ops its callers hand it: the wrapped ones.
		"outside.go", "reconcileactions.go", "restart.go", "rundeploy.go", "stopfirst.go", "tasks.go",
	}
	if !slices.Equal(got, want) {
		t.Errorf("starts are called from %v, want %v: check that a new one applies the networks first", got, want)
	}
}
