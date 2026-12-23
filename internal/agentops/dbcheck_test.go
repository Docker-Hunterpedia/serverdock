package agentops

import (
	"strings"
	"testing"
)

func TestDBCheckResultIsBoundedAndCleaned(t *testing.T) {
	r := DBCheckResult{Databases: make([]string, MaxCheckItems+1), Roles: []string{"a\x1b[31m\nb" + strings.Repeat("r", 500)}}
	r.clean()
	if len(r.Databases) != MaxCheckItems || !r.Truncated {
		t.Error(len(r.Databases), r.Truncated)
	}
	if n := r.Roles[0]; len(n) > MaxCheckName || strings.ContainsAny(n, "\x1b\n") {
		t.Errorf("%q", n)
	}
	whole := DBCheckResult{Settings: []string{"work_mem"}}
	whole.clean()
	if whole.Truncated || whole.Settings[0] != "work_mem" {
		t.Error(whole)
	}
}
