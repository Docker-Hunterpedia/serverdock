package deploy

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
)

const (
	blockValue = "first-part-Aa11\nsecond-part-Bb22\nthird-part-Cc33\nfourth-part-Dd44\nfifth-part-Ee55"
	blockLong  = "one-line-secret-Zz99-one-line-secret-Zz99-one-line-secret-Zz99-one-line-secret-Zz99"
)

// What must not be left, whatever stands around it.
var blockPieces = []string{"first-part-Aa11", "second-part-Bb22", "third-part-Cc33", "fourth-part-Dd44", "fifth-part-Ee55",
	"one-line-secret", "Zz99", "wrapped-value-Qq7", "named-value-Ww8", "flag-value-Rr9"}

// The forms that are put in: a secret over several lines, a long one on one line, and forms
// whose key and value stand lines apart.
var blockPuts = map[string][]string{
	"a value of five lines": strings.Split("x "+blockValue+" y", "\n"),
	"a long value":          {"x " + blockLong + " y"},
	"a password below":      {"password:", "", "", "   ", "wrapped-value-Qq7"},
	"a name and its value":  {`{"name":"DB_PASSWORD",`, "", "", `"value":"named-value-Ww8"}`},
	"curl, lines above":     {"curl https://example.org \\", "  -H x \\", "  -u admin:flag-value-Rr9"},
}

// A secret must not slip through where one block ends and the next begins (plan 0047,
// footprint's review): each form is put at every line of a text that is cleaned in small
// blocks, and the result is that of cleaning the text in one piece.
func TestAICleanBlocksAtEveryEdge(t *testing.T) {
	rd, ok := redact.ForOutside([]string{blockValue, blockLong}, nil)
	if !ok {
		t.Fatal("no redactor")
	}
	filler := func(i int) string { return fmt.Sprintf("GET /orders/%d from 10.0.0.7 by a.b@example.com", i) }
	for name, put := range blockPuts {
		for at := 0; at <= 40; at++ {
			var texts []string
			for i := range 40 {
				texts = append(texts, filler(i))
			}
			texts = append(texts[:at:at], append(append([]string{}, put...), texts[at:]...)...)
			whole := strings.Split(aiClean(strings.Join(texts, "\n"), rd), "\n")
			// Blocks of one line, of a few and of many; nothing around them but what the
			// longest secret and the lines that are not blank ask for.
			for _, block := range []int{1, 60, 200, 700} {
				lines := make([]aiLine, len(texts))
				for i, s := range texts {
					lines[i] = aiLine{text: s}
				}
				if !aiCleanBlocks(context.Background(), lines, rd, block, 1) {
					t.Fatal("out of time")
				}
				for i, l := range lines {
					if l.text != whole[i] {
						t.Fatalf("%s at line %d, blocks of %d: line %d is %q, cleaned in one piece %q", name, at, block, i, l.text, whole[i])
					}
					for _, piece := range blockPieces {
						if strings.Contains(l.text, piece) {
							t.Fatalf("%s at line %d, blocks of %d: %q is left in %q", name, at, block, piece, l.text)
						}
					}
				}
			}
		}
	}
}

// The same through a whole read, at the real block size: the secret of five lines starts at
// each of the lines around the first edge.
func TestAISearchCleansAcrossItsBlocks(t *testing.T) {
	r := newAIRig(t)
	rd, _ := redact.ForOutside([]string{blockValue}, nil)
	r.l.ProjectSecrets = func(context.Context, string) (*redact.Redactor, error) { return rd, nil }
	line := strings.Repeat("m", 1023)
	edge := aiBlock / 1024
	for at := edge - 6; at <= edge+1; at++ {
		var lines []string
		for range at {
			lines = append(lines, line)
		}
		lines = append(lines, strings.Split(blockValue, "\n")...)
		lines = append(lines, "newest")
		r.src.out[r.web] = stamped(lines...)
		got := strings.Join(r.search(t, "web", "").Lines, "\n")
		for _, piece := range blockPieces[:5] {
			if strings.Contains(got, piece) {
				t.Fatalf("the value from line %d: %q is left", at, piece)
			}
		}
		if !strings.Contains(got, "newest") || !strings.Contains(got, redact.Placeholder) {
			t.Fatalf("from line %d: the answer is not what was expected", at)
		}
	}
}
