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

// The workflow runs a part of the scenarios. Every name it lists is a TestE2E* function (another name would run
// nothing), and the list is not empty.
func TestWorkflowListsRealScenarios(t *testing.T) {
	text := workflowText(t)
	listed := regexp.MustCompile(`(?m)^ {10}- (TestE2E\w+)$`).FindAllStringSubmatch(text, -1)
	if len(listed) == 0 {
		t.Fatal("the workflow lists no scenario")
	}
	have := scenarioFunctions(t)
	for _, m := range listed {
		if i := sort.SearchStrings(have, m[1]); i >= len(have) || have[i] != m[1] {
			t.Errorf("the workflow lists %s, which is not a scenario", m[1])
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
