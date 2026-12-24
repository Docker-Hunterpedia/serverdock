package policy

import "testing"

// Plan 0043: both checks accept CapDrop ["NET_RAW"] and nothing else in it.
func TestCapDropIsNetRawOrNothing(t *testing.T) {
	drop := func(v any, withInstance bool) []byte {
		m := tree(t, withInstance)
		if v != nil {
			sub(m, "HostConfig")["CapDrop"] = v
		}
		return enc(m)
	}
	for what, v := range map[string]any{"ALL": []string{"ALL"}, "more": []string{"NET_RAW", "CHOWN"}, "twice": []string{"NET_RAW", "NET_RAW"},
		"other spelling": []string{"CAP_NET_RAW"}, "empty": []string{}, "string": "NET_RAW"} {
		if CheckCreateAgent(drop(v, true), goodExp()) == nil {
			t.Errorf("agent: %s was accepted", what)
		}
	}
	for _, v := range []any{nil, []string{"NET_RAW"}} { // an older server sends none
		if err := CheckCreateAgent(drop(v, true), goodExp()); err != nil {
			t.Errorf("agent, %v: %v", v, err)
		}
	}
	// The control plane knows which it sent.
	exp := goodExp()
	exp.Exact = &ExactCreate{}
	if CheckCreateControlPlane(drop([]string{"NET_RAW"}, false), exp) == nil || CheckCreateControlPlane(drop(nil, false), exp) != nil {
		t.Error("a drop that was not asked for")
	}
	exp.Exact.NoRaw = true
	if CheckCreateControlPlane(drop(nil, false), exp) == nil {
		t.Error("a missing drop was accepted")
	}
	if err := CheckCreateControlPlane(drop([]string{"NET_RAW"}, false), exp); err != nil {
		t.Error(err)
	}
}
