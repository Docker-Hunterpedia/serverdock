package bundle

import (
	"strings"
	"testing"
)

func benchText(b *testing.B, block string) {
	s := strings.Repeat(block, (1<<20)/len(block)+1)[:1<<20]
	r := NewRedactor(nil)
	b.SetBytes(int64(len(s)))
	b.ResetTimer()
	for range b.N {
		_ = r.Text(s)
	}
}

// BenchmarkRedactPlain is log text that holds none of the words the new patterns look for.
func BenchmarkRedactPlain(b *testing.B) {
	benchText(b, "2026-12-08T10:00:00 h app[1]: GET /api/items/42 200 12ms request_id=3f2b8c1e9d4a user=alice\n#8 exporting manifest sha256:0a1b2c3d0a1b2c3d done\n")
}

// BenchmarkRedactBusy holds those words, so every new pattern runs over the whole text.
func BenchmarkRedactBusy(b *testing.B) {
	benchText(b, "2026-12-08T10:00:00 h app[1]: GET /api/items/42 200 12ms request_id=3f2b8c1e9d4a user=alice\n--- PASS: TestLogin PWD=/app cookie-parser@1.4.6 glpat- ghp_ AKIA eyJ xox sk_live_ hooks.slack\n")
}

// BenchmarkRedactLines is the way build logs use it: one line at a time.
func BenchmarkRedactLines(b *testing.B) {
	r := NewRedactor(nil)
	line := "#12 4.021 added 212 packages, and audited 213 packages in 4s"
	b.SetBytes(int64(len(line)))
	for range b.N {
		_ = r.Text(line)
	}
}
