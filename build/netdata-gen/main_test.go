package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGenerate(t *testing.T) {
	dir := t.TempDir()
	var in strings.Builder
	in.WriteString(`{"prefixes":[{"ipv4Prefix":"8.8.4.0/24"}`)
	for i := range 30 {
		fmt.Fprintf(&in, `,{"ipv4Prefix":"9.0.%d.0/28"},{"ipv6Prefix":"2600::/64"}`, i)
	}
	in.WriteString(`]}`)
	path := filepath.Join(dir, "googlebot.json")
	if err := os.WriteFile(path, []byte(in.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := generate(path, dir, "2026-12-23"); err != nil {
		t.Fatal(err)
	}
	note, _ := os.ReadFile(filepath.Join(dir, "sources.txt"))
	bin, _ := os.ReadFile(filepath.Join(dir, "search.bin"))
	if !strings.Contains(string(note), "2026-12-23") || !strings.Contains(string(note), "CC BY 4.0") || !strings.Contains(string(note), "61 prefixes") || len(bin) != 12+31*8+16 {
		t.Error(string(note), len(bin))
	}
	// One bad entry refuses the run.
	_ = os.WriteFile(path, []byte(strings.Replace(in.String(), "8.8.4.0/24", "10.0.0.0/8", 1)), 0o600)
	if err := generate(path, dir, "2026-12-23"); err == nil {
		t.Error("a private range was accepted")
	}
	// Too much for a crawler list: it would exempt all of it from bans.
	_ = os.WriteFile(path, []byte(strings.Replace(in.String(), "8.8.4.0/24", "11.0.0.0/8", 1)), 0o600)
	if err := generate(path, dir, "2026-12-23"); err == nil {
		t.Error("a list that covers too much was accepted")
	}
}
