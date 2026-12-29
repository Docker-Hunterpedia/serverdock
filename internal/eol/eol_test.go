package eol

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// TestMake writes dates.json from a downloaded list: EOL_FROM=products.json go test -run Make.
func TestMake(t *testing.T) {
	from := os.Getenv("EOL_FROM")
	if from == "" {
		t.Skip("EOL_FROM is not set")
	}
	f, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	d, err := Reduce(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("dates.json", append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBuiltIn(t *testing.T) {
	d := BuiltIn()
	if _, err := time.Parse(time.DateOnly, d.Date); err != nil {
		t.Fatal(d.Date)
	}
	for _, c := range []struct{ product, version, want string }{
		{"ubuntu", "24.04", "24.04"}, {"debian", "12", "12"}, {"postgresql", "17", "17"}, {"mysql", "8.4", "8.4"},
		{"docker-engine", "29.10.1", "29"}, {"docker-engine", "26.1.4", "26.1"}, {"nodejs", "22.12.0", "22"},
		{"python", "3.13.1", "3.13"}, {"php", "8.3.14", "8.3"}, {"redis", "7.4", "7.4"}, {"mongodb", "8.0", "8.0"},
	} {
		r, ok := d.Find(c.product, c.version)
		if !ok || r.Name != c.want {
			t.Errorf("%s %s: %v %v", c.product, c.version, r, ok)
		}
	}
	if _, ok := d.Find("nodejs", "999"); ok {
		t.Error("a release that is not listed is found")
	}
	deb, _ := d.Find("debian", "12")
	if deb.Regular != "2026-07-11" || deb.End != "2028-06-30" {
		t.Errorf("debian 12: %+v", deb)
	}
}

func TestState(t *testing.T) {
	r := Release{Name: "1", End: "2027-06-30"}
	at := func(s string) time.Time { x, _ := time.Parse(time.DateOnly, s); return x }
	for when, want := range map[string]string{"2027-03-31": Supported, "2027-04-01": Ending, "2027-06-30": Ending, "2027-07-01": Ended, "2040-01-01": Ended} {
		if got := r.State(at(when)); got != want {
			t.Errorf("%s: %s, want %s", when, got, want)
		}
	}
	if (Release{Name: "1"}).State(at("2040-01-01")) != Supported || (Release{Name: "1", Ended: true}).State(at("2000-01-01")) != Ended {
		t.Error("no date")
	}
	if (Dates{Date: "2026-12-29"}).Old(at("2027-03-01")) || !(Dates{Date: "2026-12-29"}).Old(at("2027-08-01")) {
		t.Error("old")
	}
}

func TestReduceRefuses(t *testing.T) {
	for _, s := range []string{"", "<html>", `{"result":[]}`, `{"generated_at":"2026-12-29T00:00:00Z","result":[{"name":"ubuntu"`} {
		if _, err := Reduce(strings.NewReader(s)); err == nil {
			t.Errorf("%q is accepted", s)
		}
	}
}

func TestAListWithoutDatesIsRefused(t *testing.T) {
	s := `{"generated_at":"2026-12-29","result":[{"name":"ubuntu","releases":[{"name":"24.04","endOfLife":"2029-05-31"}]},
		{"name":"debian","releases":[{"name":"12","eolFrom":"2028-06-30"}]},{"name":"docker-engine","releases":[{"name":"29","eolFrom":"2028-01-01"}]}]}`
	if _, err := Reduce(strings.NewReader(s)); err == nil {
		t.Fatal("no error")
	}
}
