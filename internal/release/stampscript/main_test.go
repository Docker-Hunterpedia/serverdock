package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
)

func TestStampscriptRefusesPlaceholdersAndStampsRealKeys(t *testing.T) {
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in.sh"), filepath.Join(dir, "out.sh")
	os.WriteFile(in, []byte("F='@@FLOOR@@'\nA='@@KEY_CURRENT@@'\nB='@@KEY_NEXT@@'\n"), 0o644)
	ph := []byte(release.PlaceholderMarker)
	var so, se bytes.Buffer
	if code := run([]string{"--floor", "0.1.0", "--in", in, "--out", out}, &so, &se, func() ([]byte, []byte, error) { return ph, ph, nil }); code == 0 {
		t.Fatal("placeholder keys must be refused")
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("nothing may be written for placeholder keys")
	}
	if !strings.Contains(se.String(), "placeholder") {
		t.Fatalf("the refusal must say why: %s", se.String())
	}
	k1, k2 := releasetest.NewKey(t), releasetest.NewKey(t)
	se.Reset()
	if code := run([]string{"--floor", "0.1.0", "--in", in, "--out", out}, &so, &se, func() ([]byte, []byte, error) { return k1.PublicPEM, k2.PublicPEM, nil }); code != 0 {
		t.Fatalf("%d %s", code, se.String())
	}
	b, _ := os.ReadFile(out)
	if bytes.Contains(b, []byte("@@")) || bytes.Count(b, []byte("BEGIN PUBLIC KEY")) != 2 {
		t.Fatalf("%s", b)
	}
	if code := run([]string{}, &so, &se, nil); code != 2 {
		t.Fatalf("usage: %d", code)
	}
}
