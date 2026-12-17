package agentops

import (
	"os/exec"
	"strings"
	"testing"
)

// go list shows the file set: the default build has acmehook_off.go only, the tag build the opposite.
func TestACMEHookFileSet(t *testing.T) {
	out, err := exec.Command("go", "list", "-f", "{{join .GoFiles \",\"}}", ".").Output()
	if err != nil {
		t.Skipf("go list: %v", err)
	}
	if strings.Contains(string(out), "acmehook_on.go") || !strings.Contains(string(out), "acmehook_off.go") {
		t.Errorf("the default build's files: %s", out)
	}
	tagged, err := exec.Command("go", "list", "-tags", "testhooks", "-f", "{{join .GoFiles \",\"}}", ".").Output()
	if err == nil && (!strings.Contains(string(tagged), "acmehook_on.go") || strings.Contains(string(tagged), "acmehook_off.go")) {
		t.Errorf("the testhooks build's files: %s", tagged)
	}
}
