package checks

import (
	"strings"
	"testing"
)

func TestParseLoadavg(t *testing.T) {
	good := map[string][3]float64{
		"0.24 0.31 0.28 1/200 12345\n": {0.24, 0.31, 0.28},
		"0.00 0.00 0.00":               {0, 0, 0},
		"12.5 3 1e1 x":                 {12.5, 3, 10},
	}
	for in, want := range good {
		if got, ok := ParseLoadavg([]byte(in)); !ok || got != want {
			t.Errorf("%q: %v %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "1 2", "NaN 1 2", "1 -1 2", "1 2 Inf", "a b c", "1 2 +Inf", strings.Repeat("9", 400) + " 1 2"} {
		if got, ok := ParseLoadavg([]byte(in)); ok || got != ([3]float64{}) {
			t.Errorf("%q must give nothing: %v %v", in, got, ok)
		}
	}
}

func TestParseUptime(t *testing.T) {
	if v, ok := ParseUptime([]byte("276480.55 500000.10\n")); !ok || v != 276480.55 {
		t.Errorf("%v %v", v, ok)
	}
	for _, in := range []string{"", "x 1", "-1 5", "NaN 1", "Inf 1"} {
		if _, ok := ParseUptime([]byte(in)); ok {
			t.Errorf("%q must fail", in)
		}
	}
}

func TestParseCPUList(t *testing.T) {
	good := map[string]int{"0": 1, "0-3": 4, "0-3,6,8-9": 7, "0-1\n": 2, "2,4": 2}
	for in, want := range good {
		if n, ok := ParseCPUList([]byte(in)); !ok || n != want {
			t.Errorf("%q: %d %v", in, n, ok)
		}
	}
	for _, in := range []string{"", "\n", "x", "3-1", "0-", "-1", "0,,1", "0-99999999", "1-2-3", "0 1"} {
		if n, ok := ParseCPUList([]byte(in)); ok {
			t.Errorf("%q must fail, got %d", in, n)
		}
	}
}

func TestParseOSReleaseNameForms(t *testing.T) {
	cases := []struct{ in, want string }{
		{"NAME=\"Ubuntu\"\nPRETTY_NAME=\"Ubuntu 24.04.1 LTS\"\n", "Ubuntu 24.04.1 LTS"},
		{"PRETTY_NAME=Debian GNU/Linux 12\n", "Debian GNU/Linux 12"},
		{"PRETTY_NAME='Alpine Linux v3.20'\n", "Alpine Linux v3.20"},
		{"PRETTY_NAME=\"Say \\\"hi\\\"\"\n", `Say "hi"`},
		{"NAME=Fedora\n", "Fedora"},
		{"ID=x\n", ""},
		{"", ""},
	}
	for _, c := range cases {
		if got := ParseOSRelease([]byte(c.in)).OSName(); got != c.want {
			t.Errorf("%q: got %q want %q", c.in, got, c.want)
		}
	}
}

func TestParseMeminfoSwap(t *testing.T) {
	m := ParseMeminfo([]byte("MemTotal: 10 kB\nSwapTotal: 2048 kB\nSwapFree: 1024 kB\n"))
	if !m.HasSwapTotal || !m.HasSwapFree || m.SwapTotal != 2048<<10 || m.SwapFree != 1024<<10 {
		t.Errorf("%+v", m)
	}
	if m := ParseMeminfo([]byte("SwapTotal: 0 kB\nSwapFree: 0 kB\n")); !m.HasSwapTotal || m.SwapTotal != 0 || !m.HasSwapFree {
		t.Errorf("a total of 0 is present: %+v", m)
	}
	if m := ParseMeminfo([]byte("SwapTotal: 5 kB\n")); m.HasSwapFree {
		t.Errorf("free is missing: %+v", m)
	}
}
