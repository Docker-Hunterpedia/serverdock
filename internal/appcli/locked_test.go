package appcli

import (
	"net/http"
	"strings"
	"testing"
)

// Plan 0074, D7: a locked app ends the command with 1 and says who, since when and why. In a CI
// job, whose log may be public, neither the reason nor the name is printed.
func TestADeployOfALockedApp(t *testing.T) {
	const full = "shop/web is locked by Anna since 23 December: 'No deploys before the fair'."
	for _, c := range []struct{ ci, want string }{
		{"", full + " Lift it in the dashboard."},
		{"true", "shop/web: the service is locked. Lift it in the dashboard."},
	} {
		t.Setenv("CI", c.ci)
		p := newPanel(t)
		p.raw = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(409)
			_, _ = w.Write([]byte(`{"error":{"code":"service_locked","message":"` + full + `"},"service":"shop/web","public":"the service is locked"}`))
		}
		r := signedIn(t, p)
		if code := r.run([]string{"deploy", "shop/web", "--image", "x:1"}); code != 1 {
			t.Fatalf("exit %d", code)
		}
		got := r.stderr.String()
		if !strings.Contains(got, c.want) {
			t.Errorf("CI=%q: %q", c.ci, got)
		}
		if c.ci != "" && (strings.Contains(got, "Anna") || strings.Contains(got, "fair") || strings.Contains(r.stdout.String(), "fair")) {
			t.Errorf("a CI log says: %q", got)
		}
	}
}

func TestInfoSaysThatAnAppIsLocked(t *testing.T) {
	for _, ci := range []string{"", "1"} {
		t.Setenv("CI", ci)
		p := newPanel(t).on("services.get", m{"service": "shop/web", "state": "running",
			"lock": m{"at": "2026-12-23T10:00:00Z", "reason": "No deploys before the fair"}})
		r := signedIn(t, p)
		if code := r.run([]string{"info", "shop/web"}); code != 0 {
			t.Fatal(code, r.stderr.String())
		}
		out := r.stdout.String()
		if !strings.Contains(out, "locked") || strings.Contains(out, "fair") != (ci == "") {
			t.Errorf("CI=%q: %s", ci, out)
		}
	}
}

// --json in a CI job leaves the reason and the name out as well, in a list too, and keeps the rest.
func TestJSONInACIJobKeepsNoWordsOfALock(t *testing.T) {
	for _, ci := range []string{"", "1"} {
		t.Setenv("CI", ci)
		lock := m{"at": "2026-12-23T10:00:00Z", "by": "Anna", "by_admin": true, "reason": "No deploys before the fair"}
		p := newPanel(t).on("services.get", m{"service": "shop/web", "size": 9007199254740993, "lock": lock, "others": []m{{"lock": lock}}})
		r := signedIn(t, p)
		if code := r.run([]string{"info", "shop/web", "--json"}); code != 0 {
			t.Fatal(code, r.stderr.String())
		}
		out := r.stdout.String()
		for _, word := range []string{"fair", "Anna"} {
			if strings.Contains(out, word) != (ci == "") {
				t.Errorf("CI=%q, %s: %s", ci, word, out)
			}
		}
		if !strings.Contains(out, "2026-12-23T10:00:00Z") || !strings.Contains(out, "by_admin") || !strings.Contains(out, "9007199254740993") {
			t.Errorf("CI=%q: %s", ci, out)
		}
	}
}
