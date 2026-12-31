package build

import (
	"slices"
	"strings"
	"testing"
)

// What a helper container said is redacted as whole lines, before anything cuts it, and a
// line the buffer cut is left out.
func TestLimitedBufferRedactsBeforeAnyCut(t *testing.T) {
	const value = "SECRET-XYZ-0123456789"
	hide := func(s string) string { return strings.ReplaceAll(s, value, "[hidden]") }
	whole := limitedBuffer{max: 1 << 10}
	_, _ = whole.Write([]byte("one \x1b[31mSECRET-\x1b[0mXYZ-0123456789\n\n" + strings.Repeat("a", 390) + value + "\n"))
	if got, want := whole.redacted(hide), []string{"one [hidden]", strings.Repeat("a", 390) + "[hidden]"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	cut := limitedBuffer{max: 30}
	_, _ = cut.Write([]byte("first\nsecond key=" + value + "\n"))
	_, _ = cut.Write([]byte("third\n"))
	if got := cut.redacted(hide); !slices.Equal(got, []string{"first"}) {
		t.Errorf("%q", got)
	}
}
