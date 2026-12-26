package agentops

import (
	"fmt"
	"slices"
	"testing"
)

// Plan 0041: with no room for the block rows in the saved file, the wildcards leave it, so that a
// restart from it never gives a refused name to a wildcard's app.
func TestSavedStateWithNoRoomForBlockRowsDropsTheWildcards(t *testing.T) {
	s := NewProxyStateStore(t.TempDir())
	a := ApplyArgs{Domains: []DomainSpec{{Host: "*.example.com", Page: PageMaintenance}}}
	for i := range MaxDomains - 1 {
		a.Domains = append(a.Domains, DomainSpec{Host: fmt.Sprintf("n%d.example.org", i), Page: PageMaintenance})
	}
	if err := s.write(a); err != nil {
		t.Fatal(err)
	}
	s.block([]string{"one.example.com", "two.example.com"})
	got, found, err := s.load()
	if err != nil || !found {
		t.Fatal(found, err)
	}
	if len(got.Domains) > MaxDomains || slices.ContainsFunc(got.Domains, func(d DomainSpec) bool { return d.Host == "*.example.com" }) {
		t.Errorf("%d rows, first %+v", len(got.Domains), got.Domains[0])
	}
}
