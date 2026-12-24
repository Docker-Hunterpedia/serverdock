package deploy

import (
	"strings"
	"testing"
)

func TestSnapshotSwitchIsAbsentUnlessSet(t *testing.T) {
	s := Snapshot{ImageRef: "nginx:1", Health: SnapHealth{Kind: "running", TimeoutS: 60, Passes: 3}, Strategy: "stop_first", DrainS: 10, StopGraceS: 10}
	raw, err := s.Marshal()
	if err != nil || strings.Contains(string(raw), "switch") {
		t.Fatalf("an ordinary deploy: %s %v", raw, err)
	}
	if got, err := ParseSnapshot(string(raw)); err != nil || got.Switch != nil {
		t.Fatal(got.Switch, err)
	}
	s.Switch = &DataSwitch{Reason: SwitchUpgrade, Volume: "data", ToPart: "3f9a1c2e", FromVersion: "17", ToVersion: "18"}
	raw, err = s.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseSnapshot(string(raw))
	if err != nil || got.Switch == nil || *got.Switch != *s.Switch {
		t.Fatal(got.Switch, err)
	}
	for name, f := range map[string]func(*DataSwitch){
		"reason":            func(d *DataSwitch) { d.Reason = "x" },
		"volume":            func(d *DataSwitch) { d.Volume = "../x" },
		"part":              func(d *DataSwitch) { d.ToPart = "XYZ" },
		"the same volume":   func(d *DataSwitch) { d.ToPart = d.FromPart },
		"no version":        func(d *DataSwitch) { d.ToVersion = "" },
		"the same version":  func(d *DataSwitch) { d.ToVersion = "17" },
		"version of letter": func(d *DataSwitch) { d.ToVersion = "18a" },
	} {
		d := *s.Switch
		f(&d)
		bad := s
		bad.Switch = &d
		if bad.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
