package build

import (
	"strings"
	"testing"
)

func TestIsImageTagAndDigest(t *testing.T) {
	sum := "@sha256:" + strings.Repeat("a", 64)
	for ref, want := range map[string]bool{
		ImageTag(1, 1):                           true,
		ImageTag(42, 100):                        true,
		"":                                       false,
		"serverdock.invalid/s1:latest":           false,
		"serverdock.invalid/s0:b1":               false,
		"serverdock.invalid/s1:b0":               false,
		"serverdock.invalid/s1:b1x":              false,
		"serverdock.invalid/x/s1:b1":             false,
		"serverdock.invalid/s1":                  false,
		"serverdockxinvalid/s1:b1":               false,
		"evil.example/serverdock.invalid/s1:b1":  false,
		"docker.io/serverdock.invalid/s1:b1":     false,
		"serverdock.invalid/s1:b1\nnginx:latest": false,
		"serverdock.invalid/s1" + sum:            false,
	} {
		if IsImageTag(ref) != want {
			t.Errorf("IsImageTag(%q) = %v", ref, !want)
		}
	}
	for ref, want := range map[string]bool{
		"serverdock.invalid/s1" + sum:  true,
		"serverdock.invalid/s42" + sum: true,
		"":                             false,
		"nginx" + sum:                  false,
		"serverdock.invalid/s0" + sum:  false,
		"serverdock.invalid/app" + sum: false,
		"evil.example/serverdock.invalid/s1" + sum: false,
		"serverdock.invalid/s1" + sum + "0":        false,
		"serverdock.invalid/s1@sha256:abc":         false,
		ImageTag(1, 1):                             false,
	} {
		if IsImageDigest(ref) != want {
			t.Errorf("IsImageDigest(%q) = %v", ref, !want)
		}
	}
}
