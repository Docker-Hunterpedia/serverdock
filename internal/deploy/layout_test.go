package deploy

import (
	"slices"
	"testing"
)

func TestLayoutSet(t *testing.T) {
	e := newEnvRig(t)
	e.create("p", "api", nil)
	e.create("p", "db", nil)
	e.create("q", "web", nil)
	set := func(in m) (LayoutSetOut, error) {
		return callAs[LayoutSetOut](e.svcRig, adminActor(), "projects.layout_set", in)
	}
	rows := func() (n int) {
		if err := e.st.R.QueryRow(`SELECT count(*) FROM audit_log WHERE action = 'projects.layout_set'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	at := func() []CardPosition {
		return must[ProjectLinksOut](e.svcRig, "projects.links", m{"project": "p"}).Positions
	}

	if _, err := set(m{"project": "p", "positions": []m{{"service": "db", "x": 40, "y": -99999}, {"service": "api", "x": 99999, "y": 2}}}); err != nil {
		t.Fatal(err)
	}
	if want := []CardPosition{{"api", 10000, 2}, {"db", 40, -10000}}; !slices.Equal(at(), want) {
		t.Fatalf("positions %v, want %v (clamped)", at(), want)
	}
	first := rows()
	if first == 0 {
		t.Fatal("the first save is not audited")
	}
	// A repeat in the window adds no row.
	if _, err := set(m{"project": "p", "positions": []m{{"service": "db", "x": 1, "y": 1}}}); err != nil {
		t.Fatal(err)
	}
	if rows() != first {
		t.Fatalf("a repeat wrote audit rows: %d, was %d", rows(), first)
	}
	// Another project is another row.
	if _, err := set(m{"project": "q", "positions": []m{{"service": "web", "x": 1, "y": 1}}}); err != nil || rows() == first {
		t.Fatalf("err %v, rows %d", err, rows())
	}
	// A service of another project, or none, saves nothing at all.
	for _, bad := range []m{
		{"project": "p", "positions": []m{{"service": "api", "x": 5, "y": 5}, {"service": "nope", "x": 5, "y": 5}}},
		{"project": "nope", "arrange": true},
		{"project": "p"},
		{"project": "p", "arrange": true, "positions": []m{{"service": "api"}}},
		{"project": "p", "positions": make([]m, 101)},
	} {
		if _, err := set(bad); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	if got := at(); got[0].X != 10000 {
		t.Fatalf("a refused save changed %v", got)
	}
	if _, err := e.st.W.Exec(`DELETE FROM services WHERE name = 'db'`); err != nil {
		t.Fatal(err)
	}
	if len(at()) != 1 {
		t.Fatalf("a deleted service kept its position: %v", at())
	}
	before := rows()
	if _, err := set(m{"project": "p", "arrange": true}); err != nil || len(at()) != 0 {
		t.Fatalf("arrange: %v %v", err, at())
	}
	// Forgetting everyone's places is not merged into the row of a move.
	var target string
	if err := e.st.R.QueryRow(`SELECT target FROM audit_log WHERE action = 'projects.layout_set' ORDER BY id DESC LIMIT 1`).Scan(&target); err != nil {
		t.Fatal(err)
	}
	if rows() == before || target != "p#arrange" {
		t.Fatalf("arrange has no row of its own: %d rows, was %d, last %q", rows(), before, target)
	}
}
