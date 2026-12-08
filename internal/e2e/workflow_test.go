package e2e

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// These tests need no host: they keep .github/workflows/install-e2e.yml honest about this package.

func workflowText(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "install-e2e.yml"))
	if err != nil {
		t.Skipf("no checkout around this test program: %v", err)
	}
	return string(b)
}

// scenarioFunctions lists the TestE2E* functions of this package.
func scenarioFunctions(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("*_test.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no test files: %v", err)
	}
	var out []string
	fset := token.NewFileSet()
	for _, f := range files {
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range af.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && strings.HasPrefix(fd.Name.Name, "TestE2E") {
				out = append(out, fd.Name.Name)
			}
		}
	}
	sort.Strings(out)
	return out
}

// The scenario list of the workflow is exactly the TestE2E* functions: a scenario nobody lists never runs, and a
// listed name that is not a function would run nothing.
func TestWorkflowListsEveryScenario(t *testing.T) {
	text := workflowText(t)
	var listed []string
	for _, m := range regexp.MustCompile(`(?m)^ {10}- (TestE2E\w+)$`).FindAllStringSubmatch(text, -1) {
		listed = append(listed, m[1])
	}
	sort.Strings(listed)
	have := scenarioFunctions(t)
	if strings.Join(listed, ",") != strings.Join(have, ",") {
		t.Fatalf("the workflow lists\n  %s\nbut the package has\n  %s", strings.Join(listed, "\n  "), strings.Join(have, "\n  "))
	}
	// Every name in an exclude or include entry is a scenario too.
	for _, m := range regexp.MustCompile(`scenario: ?"?(TestE2E\w+)`).FindAllStringSubmatch(text, -1) {
		if i := sort.SearchStrings(have, m[1]); i >= len(have) || have[i] != m[1] {
			t.Errorf("the workflow's matrix names %s, which is not a scenario", m[1])
		}
	}
}

// The workflow can go red: bash with pipefail for every run step, the scenario's own PASS line is required, and the
// private signing key is deleted and checked absent before the upload.
func TestWorkflowCanFailAndKeepsTheSigningKeyOut(t *testing.T) {
	text := workflowText(t)
	for _, want := range []string{
		"defaults:\n  run:\n    shell: bash",
		`grep -Eq "^--- PASS: ${SCENARIO} \(`,
		"--- SKIP",
		"no tests to run",
		`rm -f "$RUNNER_TEMP/bundle/release/keys/signing.key"`,
		"-----BEGIN [A-Z ]*PRIVATE KEY-----",
		"github.event.label.name == 'ci:full'",
		"ListenAddress 127.0.0.1",
		"ListenAddress ::1",
		"9DC858229FC7DD38854AE2D88D81803C0EBFCD88",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the workflow lacks %q", want)
		}
	}
	// The uploaded bundle is the one the key was removed from, and nothing else of the build holds the key.
	if strings.Count(text, "signing.key") < 1 || strings.Contains(text, "path: ${{ runner.temp }}/bundle/release/keys") {
		t.Error("the signing key handling changed: check that the key is still not uploaded")
	}
}

// The cut scenarios (every point of the install steps, a fresh VM each) run on ubuntu-24.04 amd64 only: each of
// them is excluded on the other two runners, and the upgrade is two scenarios (halves), not one.
func TestWorkflowRunsTheCutScenariosOnAmd64Ubuntu2404Only(t *testing.T) {
	text := workflowText(t)
	for _, sc := range []string{"TestE2EKilledAfterEachStepFresh", "TestE2EKilledAfterEachStepUpgradeFirstHalf", "TestE2EKilledAfterEachStepUpgradeSecondHalf"} {
		for _, runner := range []string{"ubuntu-22.04", "ubuntu-24.04-arm"} {
			if want := "- {runner: " + runner + ", docker: runner, scenario: " + sc + "}"; !strings.Contains(text, want) {
				t.Errorf("the workflow lacks the exclude %q", want)
			}
		}
	}
	if strings.Contains(text, "TestE2EKilledAfterEachStepUpgrade\n") || strings.Contains(text, "TestE2EKilledAfterEachStepUpgrade}") {
		t.Error("the unsplit upgrade scenario is still named in the workflow")
	}
}
