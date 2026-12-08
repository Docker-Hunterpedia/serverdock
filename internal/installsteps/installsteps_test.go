package installsteps

import "testing"

func TestAllEndsWithRestartIssuedAndHasNoDuplicates(t *testing.T) {
	all := All()
	if all[len(all)-1] != RestartIssued || len(all) != len(Place)+1 {
		t.Fatalf("All() = %v", all)
	}
	seen := map[string]bool{}
	for _, n := range all {
		if n == "" || seen[n] {
			t.Fatalf("empty or repeated step name %q in %v", n, all)
		}
		seen[n] = true
	}
	// A caller that changes the result must not change the list.
	all[0] = "x"
	if Place[0] == "x" {
		t.Fatal("All() shares memory with Place")
	}
}
