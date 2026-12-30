package templates

// What the templates page costs: the list, one template, one picture, and what stays.

import (
	"runtime"
	"testing"

	catalogfiles "github.com/Docker-Hunterpedia/serverdock/templates"
)

func BenchmarkTemplatesList(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, err := listed(catalogfiles.FS); err != nil {
			b.Fatal(err)
		}
	}
}

// ids spread over the whole catalog, so that every part and place in a part is opened.
func BenchmarkTemplatesOpenOne(b *testing.B) {
	all, _ := listed(catalogfiles.FS)
	var ids []string
	for i := 0; i < len(all); i += 7 {
		if all[i].Origin == OriginCommunity {
			ids = append(ids, all[i].ID)
		}
	}
	b.ReportAllocs()
	n := 0
	for b.Loop() {
		if x, err := lookup(catalogfiles.FS, ids[n%len(ids)]); err != nil || x == nil {
			b.Fatal(err)
		}
		n++
	}
}

func BenchmarkTemplatesLogo(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, ok, err := Logo(catalogfiles.FS, "n8n"); !ok || err != nil {
			b.Fatal(err)
		}
	}
}

// The heap that stays after the list and every template was opened once.
func TestOpeningTemplatesKeepsNoMemory(t *testing.T) {
	heap := func() uint64 {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	before := heap()
	all, err := listed(catalogfiles.FS)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range all {
		if _, err := lookup(catalogfiles.FS, e.ID); err != nil {
			t.Fatal(err)
		}
	}
	kept := int64(heap()) - int64(before)
	t.Logf("kept heap: %d bytes", kept)
	// The texts are more than 800 KB; none of them may stay.
	if kept > 512<<10 {
		t.Errorf("%d bytes stay after the templates were opened", kept)
	}
}
