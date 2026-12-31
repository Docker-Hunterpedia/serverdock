package deploy

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// The reach rule is said twice, here for the confirmation and in the page's matrix
// (web/src/lib/networks/reach.ts): both are held to one table.
func TestReachRuleMatchesThePagesTable(t *testing.T) {
	raw, err := os.ReadFile("../../web/src/lib/networks/reach-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Networks []struct {
			Shared  bool
			Members []string
		}
		Cases [][]any
	}
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}
	netsOf := func(ref string) (out []int64) {
		for i, n := range table.Networks {
			if slices.Contains(n.Members, ref) {
				out = append(out, int64(i))
			}
		}
		return out
	}
	project := func(ref string) int64 {
		p, _, _ := strings.Cut(ref, "/")
		if p == "shop" {
			return 1
		}
		return 2
	}
	isOwn := func(id int64) bool { return !table.Networks[id].Shared }
	for _, c := range table.Cases {
		a, b, want := c[0].(string), c[1].(string), c[2].(bool)
		if got := reaches(project(a), project(b), netsOf(a), netsOf(b), isOwn); got != want {
			t.Errorf("%s to %s: %v, want %v", a, b, got, want)
		}
	}
}
