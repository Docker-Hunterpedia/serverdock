package deploy

import "testing"

// A container keeps its name when two projects swap theirs (plan 0046): the service and the
// deploy are compared, the project is not.
func TestRuntimeNameOK(t *testing.T) {
	for name, want := range map[string]bool{
		"sd-shop-api-d12-a1":       true,
		"sd-shop-2-api-d12-a1-i3":  true,
		"sd-my-project-api-d12-a2": true,
		"sd-shop-api-d13-a1":       false,
		"sd-shop-web-d12-a1":       false,
		"sd--api-d12-a1":           false,
		"sd-api-d12-a1":            false,
		"xx-shop-api-d12-a1":       false,
		"sd-shop-api-d12-a1x":      false,
		"sd-shop-api-d12-a1-i1":    false,
		"sd-shop-api-d123-a1":      false,
	} {
		if got := runtimeNameOK(name, "api", 12); got != want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
