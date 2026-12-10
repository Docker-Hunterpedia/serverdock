package policy

import (
	"strings"
	"testing"
)

func TestValidateCommand(t *testing.T) {
	good := [][]string{nil, {"app"}, {"redis-server", "--requirepass", "$(REDIS_PASSWORD)"}, {"echo", "$$(not a ref)"}, {"a=$(X)$(Y_2)"}}
	for _, c := range good {
		if err := ValidateCommand(c); err != nil {
			t.Errorf("%q: %v", c, err)
		}
	}
	long := make([]string, MaxCommandArgs+1)
	for i := range long {
		long[i] = "x"
	}
	bad := [][]string{{""}, {"a\x00b"}, {"a\nb"}, {"$(unclosed"}, {"$(1BAD)"}, {"$(SD_DEPLOY_ID)"}, long, {strings.Repeat("x", MaxCommandArg+1)}, {"\xff"}}
	for _, c := range bad {
		if err := ValidateCommand(c); err == nil {
			t.Errorf("%q accepted", c)
		}
	}
}

func TestExpandCommand(t *testing.T) {
	vars := []EnvVar{{Name: "P", Value: "pw"}, {Name: "Q", Value: "$(P)"}}
	got, err := ExpandCommand([]string{"x", "--p=$(P)", "$(Q)", "$$(P)"}, vars)
	if err != nil {
		t.Fatal(err)
	}
	// A value is never expanded again ($(Q) yields its literal value).
	if strings.Join(got, " ") != "x --p=pw $(P) $(P)" {
		t.Fatalf("%q", got)
	}
	if refs, _ := CommandRefs([]string{"$(P)", "$(Q)$(P)"}); strings.Join(refs, ",") != "P,Q" {
		t.Fatalf("refs %q", refs)
	}
}
