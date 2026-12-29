package compose

import (
	"strings"
	"testing"
)

// A reference is written with two dollars; with one the refusal says so (plan 0051 D6).
func TestSharedReferenceInFile(t *testing.T) {
	ip := newInterpolator(nil)
	got, _, err := ip.expand("db://$${{project.PW}}@h")
	if err != nil || got != "db://${{project.PW}}@h" {
		t.Fatalf("%q %v", got, err)
	}
	if _, _, err := ip.expand("${{environment.PW}}"); err == nil || !strings.Contains(err.Error(), "$${{environment.NAME}}") {
		t.Fatalf("%v", err)
	}
}
