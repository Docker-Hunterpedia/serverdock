package hostjob

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// allocated is the memory f takes, in all.
func allocated(f func()) uint64 {
	var a, b runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&a)
	f()
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc
}

// flood is an answer with as many empty entries under key as fit in size bytes.
func flood(before, entry, after string, size int) []byte {
	return []byte(before + strings.Repeat(entry+",", size/(len(entry)+1)) + entry + after)
}

// No decoder unpacks an answer before it has bounded it (review 2, R2).
func TestDecodersAreBounded(t *testing.T) {
	id := strings.Repeat("a", 32)
	for name, c := range map[string]struct {
		size   int
		before string
		entry  string
		after  string
		run    func([]byte)
	}{
		"services":   {500 << 10, `{"services":[`, `{}`, `]}`, func(b []byte) { _, _ = DecodeServices(b) }},
		"lines":      {500 << 10, `{"lines":[`, `{}`, `]}`, func(b []byte) { _, _ = DecodeJournal(b, MaxOutput, MaxAnswerData) }},
		"zones":      {500 << 10, `{"time_zones":[`, `""`, `]}`, func(b []byte) { _, _ = DecodeSettings(b) }},
		"origins":    {500 << 10, `{"auto_updates":{"origins":[`, `""`, `]}}`, func(b []byte) { _, _ = DecodeSettings(b) }},
		"masked":     {500 << 10, `{"auto_updates":{"masked_timers":[`, `""`, `]}}`, func(b []byte) { _, _ = DecodeSettings(b) }},
		"other swap": {500 << 10, `{"swap":{"other":[`, `{}`, `]}}`, func(b []byte) { _, _ = DecodeSettings(b) }},
		"folders":    {500 << 10, `{"backup_folders":[`, `{}`, `]}`, func(b []byte) { _, _ = DecodeSettings(b) }},
		"output":     {380 << 10, `{"output":[`, `""`, `]}`, func(b []byte) { _, _ = DecodeRecordAnswer(b, id, JobSwapMake) }},
		"found": {380 << 10, `{"entry":{"id":"` + id + `","job":"swap.make","state":"running","found":[`, `""`, `]}}`,
			func(b []byte) { _, _ = DecodeRecordAnswer(b, id, JobSwapMake) }},
	} {
		b := flood(c.before, c.entry, c.after, c.size)
		// The kept lines of a journal are about 14 MB in all; unpacking every entry is over 50.
		if n := allocated(func() { c.run(b) }); n > 20<<20 {
			t.Errorf("%s: %d bytes allocated for %d of input", name, n, len(b))
		}
	}
	// Longer than the largest answer of its kind: refused unread.
	big := flood(`{"services":[`, `{}`, `]}`, 1536<<10)
	if _, err := DecodeServices(big); err == nil {
		t.Error("services")
	}
	if _, err := DecodeSettings(big); err == nil {
		t.Error("settings")
	}
	if _, err := DecodeJournal(big, MaxOutput, MaxAnswerData); err == nil {
		t.Error("journal")
	}
}

// The longest list a server may honestly send still fits.
func TestLongestServiceListFits(t *testing.T) {
	in := ServicesData{}
	for i := range MaxServices {
		n := strings.Repeat("u", 180) + "-" + string(rune('a'+i%26)) + strings.Repeat("x", i/26) + ".service"
		if !ValidUnit(n) {
			n = n[len(n)-200:]
		}
		in.Services = append(in.Services, ServiceInfo{Name: n, Description: strings.Repeat("d", 200),
			Active: "activating", Sub: "auto-restart", FileState: "enabled-runtime"})
	}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeServices(b)
	if err != nil || len(got.Services) != MaxServices || got.More {
		t.Errorf("%d of %d bytes: %d %v %v", len(got.Services), len(b), len(got.Services), got.More, err)
	}
}

func TestDecodeServicesListsAUnitOnce(t *testing.T) {
	got, err := DecodeServices([]byte(`{"services":[{"name":"a.service"},{"name":"a.service"}]}`))
	if err != nil || len(got.Services) != 1 {
		t.Errorf("%+v %v", got, err)
	}
}

// Go reads any number of digits after the second (review 2, R4).
func TestJournalTimeIsRewritten(t *testing.T) {
	long := "2026-01-02T03:04:05." + strings.Repeat("1", 1000) + "Z"
	got, err := DecodeJournal([]byte(`{"lines":[{"time":"`+long+`","text":"x"}]}`), MaxOutput, MaxAnswerData)
	if err != nil || got.Lines[0].Time != "2026-01-02T03:04:05.111111111Z" {
		t.Errorf("%+v %v", got, err)
	}
}

// The job that was asked for, not the one the server names, picks how data is read.
func TestRecordAnswerOfAnotherJob(t *testing.T) {
	id := strings.Repeat("a", 32)
	b := []byte(`{"entry":{"id":"` + id + `","job":"unit.stop","state":"running"}}`)
	if _, err := DecodeRecordAnswer(b, id, JobSwapMake); err == nil {
		t.Error("another job was taken")
	}
}

func TestResultThatGrowsWhenEncodedIsRefused(t *testing.T) {
	w := Writer{Dir: t.TempDir() + "/j", UID: os.Geteuid(), GID: os.Getegid()}
	id := strings.Repeat("a", 32)
	data := json.RawMessage(`"` + strings.Repeat("<", 100<<10) + `"`)
	if err := w.WriteResult(id, data, nil); err == nil {
		t.Error("written, and ReadResult would refuse it")
	}
}

func TestHalfWrittenResultsAreRemoved(t *testing.T) {
	w := Writer{Dir: t.TempDir() + "/j", UID: os.Geteuid(), GID: os.Getegid()}
	if err := w.prepare(); err != nil {
		t.Fatal(err)
	}
	left := filepath.Join(w.Dir, ".r-"+strings.Repeat("b", 32)+".json.123.tmp")
	if err := os.WriteFile(left, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Begin(Entry{ID: strings.Repeat("a", 32), Job: JobSwapMake, StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(left); err == nil {
		t.Error("the half written result stays")
	}
}
