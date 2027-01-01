package debver

import (
	"math/rand/v2"
	"os/exec"
	"strings"
	"testing"
)

func TestCompare(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"1.0", "1.0", 0}, {"1.0", "1.1", -1}, {"1.10", "1.9", 1}, {"2:1.0", "1:9.0", 1}, {"0:1.0", "1.0", 0},
		{"1.0~rc1", "1.0", -1}, {"1.0~~", "1.0~", -1}, {"1.0", "1.0-1", -1}, {"1.0+dfsg", "1.0", 1},
		{"3.0.2-0ubuntu1.15", "3.0.2-0ubuntu1.9", 1}, {"1.3a-3ubuntu0.1~esm1", "1.3a-3ubuntu0.1", -1},
		{"9.2p1-2+deb12u2", "9.2p1-2+deb12u10", -1}, {"1a", "1+", -1}, {"001", "1", 0},
	} {
		if got := Compare(c.a, c.b); got != c.want {
			t.Errorf("Compare(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
		if got := Compare(c.b, c.a); got != -c.want {
			t.Errorf("Compare(%q, %q) = %d, want %d", c.b, c.a, got, -c.want)
		}
	}
}

// TestAgainstDpkg asks dpkg itself for the order of 10,000 made pairs.
func TestAgainstDpkg(t *testing.T) {
	if _, err := exec.LookPath("dpkg"); err != nil {
		t.Skip("no dpkg here")
	}
	r := rand.New(rand.NewPCG(1, 2))
	pick := func(set string) string { return string(set[r.IntN(len(set))]) }
	version := func() string {
		var b strings.Builder
		if r.IntN(5) == 0 {
			b.WriteString(pick("012") + ":")
		}
		b.WriteString(pick("0129"))
		for range r.IntN(5) {
			b.WriteString(pick("012.+~ab"))
		}
		if r.IntN(3) == 0 {
			b.WriteString("-" + pick("12") + pick("0.~+u"))
		}
		return b.String()
	}
	var script strings.Builder
	type pair struct{ a, b string }
	pairs := make([]pair, 10000)
	for i := range pairs {
		pairs[i] = pair{version(), version()}
		a, b := pairs[i].a, pairs[i].b
		script.WriteString("if dpkg --compare-versions '" + a + "' lt '" + b + "'; then echo -1; elif dpkg --compare-versions '" + a + "' eq '" + b + "'; then echo 0; else echo 1; fi\n")
	}
	cmd := exec.Command("sh")
	cmd.Stdin = strings.NewReader(script.String())
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(string(out))
	if len(lines) != len(pairs) {
		t.Fatalf("%d answers for %d pairs", len(lines), len(pairs))
	}
	name := map[int]string{-1: "-1", 0: "0", 1: "1"}
	for i, p := range pairs {
		if got := name[Compare(p.a, p.b)]; got != lines[i] {
			t.Errorf("Compare(%q, %q) = %s, dpkg says %s", p.a, p.b, got, lines[i])
		}
	}
}
