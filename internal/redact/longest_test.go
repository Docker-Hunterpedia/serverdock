package redact

import (
	"math/rand/v2"
	"strings"
	"testing"
)

// linear is String as it was before the lookup: every value tried in turn, longest first.
func linear(r *Redactor, s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		matched := ""
		for _, v := range r.values {
			if strings.HasPrefix(s[i:], v) {
				matched = v
				break
			}
		}
		if matched == "" {
			b.WriteByte(s[i])
			i++
			continue
		}
		b.WriteString(Placeholder)
		i += len(matched)
	}
	return b.String()
}

// A small alphabet makes values that overlap, hold one another and share their starts.
func TestLookupGivesWhatTryingEveryValueGave(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	word := func(n int, alphabet string) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = alphabet[rng.IntN(len(alphabet))]
		}
		return string(b)
	}
	for round := range 3000 {
		alphabet := []string{"ab", "abc\n", "aab \x00\xc3\xa9"}[round%3]
		values := make([]string, rng.IntN(60))
		for i := range values {
			values[i] = word(rng.IntN(12), alphabet)
			if i > 0 && rng.IntN(3) == 0 {
				values[i] = values[rng.IntN(i)] + word(rng.IntN(4), alphabet)
			}
		}
		r := New(values...)
		text := word(rng.IntN(200), alphabet)
		for range 5 {
			if len(values) > 0 {
				at := rng.IntN(len(text) + 1)
				text = text[:at] + values[rng.IntN(len(values))] + text[at:]
			}
		}
		want := linear(r, text)
		if got := r.String(text); got != want {
			t.Fatalf("values %q text %q: got %q, want %q", values, text, got, want)
		}
		if r.MaxLen() < 2 {
			continue // the Writer passes such a text through, as it did before
		}
		var b strings.Builder
		w := r.Writer(&b)
		for rest := text; rest != ""; {
			n := 1 + rng.IntN(len(rest))
			if _, err := w.Write([]byte(rest[:n])); err != nil {
				t.Fatal(err)
			}
			rest = rest[n:]
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if b.String() != want {
			t.Fatalf("writer: values %q text %q: got %q, want %q", values, text, b.String(), want)
		}
	}
}

// The Writer does not replace values of 1 byte (see Writer): String does.
func TestWriterPassesOneByteValuesThrough(t *testing.T) {
	r := New("a")
	var b strings.Builder
	w := r.Writer(&b)
	if _, err := w.Write([]byte("banana")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil || b.String() != "banana" || r.String("banana") == "banana" {
		t.Errorf("%q %v", b.String(), err)
	}
}
