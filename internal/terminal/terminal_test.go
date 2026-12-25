package terminal

import (
	"slices"
	"testing"
)

func TestEndFor(t *testing.T) {
	var r Registry
	var ended []string
	add := func(i Info) func() {
		return r.Add(i, func(why Reason) { ended = append(ended, i.ID+" "+string(why)) })
	}
	add(Info{ID: "a", Session: "s1", User: 1, Service: 5})
	add(Info{ID: "b", Session: "s2", User: 1, Service: 6})
	add(Info{ID: "c", Session: "s3", User: 2, Service: 5})
	gone := add(Info{ID: "d", Session: "s1", User: 1})
	gone()
	check := func(o Of, want ...string) {
		t.Helper()
		ended = nil
		r.EndFor(o, SignedOut)
		slices.Sort(ended)
		if !slices.Equal(ended, want) {
			t.Errorf("%+v ended %v, want %v", o, ended, want)
		}
	}
	check(Of{})
	check(Of{ExceptSession: "s1"}) // nothing is selected, so nothing is left out of it
	check(Of{User: 1, ExceptSession: "s1"}, "b signed_out")
	check(Of{Session: "s1"}, "a signed_out")
	check(Of{Service: 5}, "c signed_out")
	check(Of{User: 1}) // each ended once
	var none *Registry
	none.EndFor(Of{User: 1}, SignedOut)
}
