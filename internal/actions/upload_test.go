package actions

import "testing"

func TestHideNamesTakesOnlyWholeNames(t *testing.T) {
	names := []string{"p/other-2", "p/other"}
	for in, want := range map[string]string{
		"not started: p/other did not succeed":   "not started: another app did not succeed",
		"p/other-2 and p/other.":                 "another app and another app.",
		`{"text":"a\np/other failed"}`:           `{"text":"a\nanother app failed"}`,
		"p/others, up/other and xp/other-2 stay": "p/others, up/other and xp/other-2 stay",
		"(p/other)":                              "(another app)",
	} {
		if got := hideNames(in, names); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}
