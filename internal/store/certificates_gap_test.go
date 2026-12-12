package store

import "testing"

// Migration 0017 (plan 0027, D6): the runner refuses it without 0016 (a gap in the numbers),
// and the file is registered under its number and name.
func TestMigration0017NeedsTheEarlierOnes(t *testing.T) {
	if len(builtin) < 17 || builtin[16].Version != 17 || builtin[16].Name != "0017_certificates" && builtin[16].Name != "0017_certificates.sql" {
		t.Fatalf("builtin[16]: %+v", builtin[16].Name)
	}
	l := append([]Migration(nil), builtin[:15]...)
	l = append(l, builtin[16])
	if err := checkList(l); err == nil {
		t.Fatal("0017 without 0016 was accepted")
	}
	if err := checkList(builtin[:17]); err != nil {
		t.Fatal(err)
	}
}
