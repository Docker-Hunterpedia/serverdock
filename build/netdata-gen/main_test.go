package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGenerate(t *testing.T) {
	dir := t.TempDir()
	var in strings.Builder
	in.WriteString(`{"prefixes":[{"ipv4Prefix":"8.8.4.0/24"}`)
	for range 60 {
		in.WriteString(`,{"ipv6Prefix":"2600::/32"}`)
	}
	in.WriteString(`]}`)
	path := filepath.Join(dir, "googlebot.json")
	if err := os.WriteFile(path, []byte(in.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	src := sources()
	for _, s := range src {
		if s.flag == "googlebot" {
			s.from = path
		}
	}
	if err := generate(src, dir, "2026-12-23"); err != nil {
		t.Fatal(err)
	}
	note, _ := os.ReadFile(filepath.Join(dir, "sources.txt"))
	bin, _ := os.ReadFile(filepath.Join(dir, "search.bin"))
	if !strings.Contains(string(note), "2026-12-23") || !strings.Contains(string(note), "61 prefixes from https://developers.google.com") || len(bin) != 12+8+16 {
		t.Error(string(note), len(bin))
	}
	// One bad entry refuses the run.
	_ = os.WriteFile(path, []byte(strings.Replace(in.String(), "8.8.4.0/24", "10.0.0.0/8", 1)), 0o600)
	if err := generate(src, dir, "2026-12-23"); err == nil {
		t.Error("a private range was accepted")
	}
}
