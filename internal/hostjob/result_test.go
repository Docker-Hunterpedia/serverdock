package hostjob

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostbase"
)

func result(w Writer, i int) (JobResult, error) {
	return ReadResult(hostbase.OSFS{}, w.Dir, id(i), uint32(w.UID), uint32(w.GID))
}

// The data and the output are beside the record, bounded, and go with their entry.
func TestResultFile(t *testing.T) {
	w := writer(t)
	if err := w.Begin(entry(1)); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for i := range 3000 {
		lines = append(lines, strings.Repeat("<", 40)+id(i))
	}
	if err := w.WriteResult(id(1), json.RawMessage(`{"a":1}`), lines); err != nil {
		t.Fatal(err)
	}
	r, err := result(w, 1)
	if err != nil || string(r.Data) != `{"a":1}` || len(r.Output) == 0 || r.Output[len(r.Output)-1] != lines[len(lines)-1] {
		t.Fatalf("%v %s %d", err, r.Data, len(r.Output))
	}
	st, err := os.Stat(filepath.Join(w.Dir, "r-"+id(1)+".json"))
	if err != nil || st.Size() > 2*maxResultPart+1024 || st.Mode().Perm() != 0o640 {
		t.Errorf("%d %v %v", st.Size(), st.Mode(), err)
	}
	if rec, err := load(w); err != nil || len(rec.Jobs) != 1 {
		t.Errorf("the record: %v", err)
	}
	if err := w.WriteResult(id(1), json.RawMessage(`"`+strings.Repeat("a", maxResultPart)+`"`), nil); err == nil {
		t.Error("data without a limit")
	}
	if err := w.WriteResult("../../x", nil, nil); err == nil {
		t.Error("a path as an id")
	}
	for i := 2; i <= maxEntries+1; i++ {
		if err := w.Begin(entry(i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := result(w, 1); err == nil {
		t.Error("the result outlives its entry")
	}
}

// The same id again is answered by the record; with another job or value it is refused.
func TestSameIDAgain(t *testing.T) {
	w := writer(t)
	e := entry(1)
	e.Job = JobUnitStop
	e.Hash = RequestHash(JobUnitStop, map[string]string{"unit": "a.service"})
	if err := w.Begin(e); err != nil {
		t.Fatal(err)
	}
	if _, found, err := w.Repeat(id(1), JobUnitStop, map[string]string{"unit": "a.service"}); !found || err != nil {
		t.Errorf("the same: %v %v", found, err)
	}
	for name, c := range map[string]struct {
		job    string
		values map[string]string
	}{"another value": {JobUnitStop, map[string]string{"unit": "b.service"}}, "another job": {JobUnitStart, map[string]string{"unit": "a.service"}},
		"a value more": {JobUnitStop, map[string]string{"unit": "a.service", "allow": "important"}}} {
		if _, found, err := w.Repeat(id(1), c.job, c.values); !found || err == nil {
			t.Errorf("%s: %v %v", name, found, err)
		}
	}
	if _, found, err := w.Repeat(id(2), JobUnitStop, nil); found || err != nil {
		t.Error("an id that was not used")
	}
}

func TestRecordAnswerState(t *testing.T) {
	const boot = "11111111-1111-1111-1111-111111111111"
	e := entry(1)
	e.State, e.BootID = StateRunning, boot
	for name, c := range map[string]struct {
		a    RecordAnswer
		want string
	}{
		"running":           {RecordAnswer{Entry: &e, BootID: boot, Newest: true, Alive: true}, StateRunning},
		"a killed helper":   {RecordAnswer{Entry: &e, BootID: boot, Newest: true}, StateUnknown},
		"not the newest":    {RecordAnswer{Entry: &e, BootID: boot, Alive: true}, StateUnknown},
		"after a restart":   {RecordAnswer{Entry: &e, BootID: "22222222-2222-2222-2222-222222222222", Newest: true}, StateInterrupted},
		"not in the record": {RecordAnswer{BootID: boot}, StateUnknown},
	} {
		if got := c.a.State(id(1)); got != c.want {
			t.Errorf("%s: %s", name, got)
		}
	}
}
