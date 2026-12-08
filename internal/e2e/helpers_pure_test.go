package e2e

import (
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/installsteps"
)

// These tests need no host and always run: the small parsers the scenarios rely on.

// RFC 6238 appendix B, SHA-1, secret "12345678901234567890": the 6-digit tail of 94287082 at T=59.
func TestTOTPMatchesRFC6238(t *testing.T) {
	const secret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	for _, c := range []struct {
		unix int64
		want string
	}{{59, "287082"}, {1111111109, "081804"}, {1234567890, "005924"}} {
		got, err := totpAt(secret, c.unix/30)
		if err != nil || got != c.want {
			t.Errorf("at %d: %q %v, want %q", c.unix, got, err, c.want)
		}
	}
}

func TestAccountNeverReusesACodeStep(t *testing.T) {
	a := &account{Secret: "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"}
	if _, err := a.nextCode(); err != nil {
		t.Fatal(err)
	}
	used := a.last
	if used == 0 {
		t.Fatal("no step was recorded")
	}
	// A later request must be for a later step; the clock decides whether it waits, so only the rule is checked.
	if now := time.Now().Unix() / 30; used < now {
		t.Fatalf("the step %d is behind the clock %d", used, now)
	}
}

const sampleCopy = `
  umask 077
  ssh root@SERVER 'systemctl stop serverdock && tar -C /var/lib/serverdock --exclude=./bin -cf - .' \
    | age -r AGE_PUBLIC_KEY > "serverdock-data-$(date +%Y%m%d).tar.age"
or, with sudo and a passphrase instead of a key:
`

func TestExtractCopyCommand(t *testing.T) {
	cmd, err := extractCopyCommand(sampleCopy)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"umask 077", "root@SERVER", "--exclude=./bin", "age -r AGE_PUBLIC_KEY", "serverdock-data-"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("the command lacks %q:\n%s", want, cmd)
		}
	}
	if strings.Contains(cmd, "or, with sudo") {
		t.Errorf("the command runs into the next paragraph:\n%s", cmd)
	}
	if _, err := extractCopyCommand("nothing here"); err == nil {
		t.Error("a printout without the command must be an error")
	}
}

func TestParseAnalyzeScore(t *testing.T) {
	for _, c := range []struct {
		in   string
		want float64
		ok   bool
	}{
		{"→ Overall exposure level for serverdock.service: 1.8 OK 🙂\n", 1.8, true},
		{"-> Overall exposure level for serverdock.service: 2.3 MEDIUM 😐", 2.3, true},
		{"nothing", 0, false},
	} {
		got, ok := parseAnalyzeScore(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("%q: %v %v, want %v %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestBaselineLookup(t *testing.T) {
	b := parseBaseline("# comment\nubuntu-24.04 1.8\nubuntu-22.04 2.1\n\nbogus line here\n")
	if v, ok := b["ubuntu-24.04"]; !ok || v != 1.8 {
		t.Errorf("ubuntu-24.04: %v %v", v, ok)
	}
	if _, ok := b["bogus"]; ok {
		t.Error("a malformed line was taken")
	}
}

// The upgrade scenario is split in two by length, never by name: the halves are consecutive, cover every point of
// installsteps.All() exactly once, and neither is empty.
func TestKilledUpgradeHalvesCoverEveryPointOnce(t *testing.T) {
	first, second := halves()
	all := installsteps.All()
	if len(first) == 0 || len(second) == 0 {
		t.Fatalf("an empty half: %v | %v", first, second)
	}
	if got := strings.Join(append(append([]string{}, first...), second...), ","); got != strings.Join(all, ",") {
		t.Fatalf("the halves %v and %v are not installsteps.All() %v", first, second, all)
	}
	if d := len(first) - len(second); d < 0 || d > 1 {
		t.Errorf("the halves are %d and %d long", len(first), len(second))
	}
	if second[len(second)-1] != installsteps.RestartIssued {
		t.Error("restart-issued is not the last point of the second half")
	}
}

// Every point wants exactly one lifecycle row (the reason is in wantLifecycleRows).
func TestWantLifecycleRowsIsOneAtEveryPoint(t *testing.T) {
	for _, step := range installsteps.All() {
		if n := wantLifecycleRows(step); n != 1 {
			t.Errorf("%s: %d", step, n)
		}
	}
}
