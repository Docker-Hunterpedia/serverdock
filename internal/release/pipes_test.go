package release

import (
	"regexp"
	"testing"

	"go.yaml.in/yaml/v3"
)

var checkIntoTee = regexp.MustCompile(`(?m)(\.github/scripts/|\bgo test |\bnpm |\bnpx ).*\|\s*tee\b`)

// GitHub runs a step without a shell of its own as `bash -e`, without pipefail: a check
// piped into tee then never fails its step. The size check of the binaries was such a step.
func TestNoCheckIsHiddenByATee(t *testing.T) {
	type step struct{ Name, Run, Shell string }
	found := 0
	for name, text := range workflowFiles(t) {
		var wf struct {
			Jobs map[string]struct{ Steps []step }
		}
		if err := yaml.Unmarshal([]byte(text), &wf); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for job, j := range wf.Jobs {
			for _, s := range j.Steps {
				run := regexp.MustCompile(`\\\n\s*`).ReplaceAllString(s.Run, " ")
				if !checkIntoTee.MatchString(run) {
					continue
				}
				found++
				if s.Shell != "bash" && !regexp.MustCompile(`pipefail|PIPESTATUS`).MatchString(run) {
					t.Errorf("%s, job %s, step %q: tee hides the check's result: set `shell: bash` or pipefail", name, job, s.Name)
				}
			}
		}
	}
	if found < 5 {
		t.Fatalf("only %d steps with a check piped into tee were found: the pattern no longer fits", found)
	}
}
