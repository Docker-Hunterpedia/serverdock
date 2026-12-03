package dockerapi

import "strings"

// Hand-written validators instead of package-level regexps: agent mode links this
// package, and a regexp compiled at load is work and memory every start pays.

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// isName reports ^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,max-1}$: a Docker object name of
// 1 to max bytes.
func isName(s string, max int) bool {
	if len(s) == 0 || len(s) > max || !isAlnum(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if c := s[i]; !isAlnum(c) && c != '_' && c != '.' && c != '-' {
			return false
		}
	}
	return true
}

// isHex64 reports ^[0-9a-f]{64}$.
func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < 64; i++ {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// isImageID reports ^sha256:[0-9a-f]{64}$.
func isImageID(s string) bool {
	rest, ok := strings.CutPrefix(s, "sha256:")
	return ok && isHex64(rest)
}

// endsWithDigest reports @sha256:[0-9a-f]{64}$ (anywhere before the end).
func endsWithDigest(s string) bool {
	const tail = 7 + 64 // "sha256:" + hex
	if len(s) < 1+tail || s[len(s)-tail-1] != '@' {
		return false
	}
	return isImageID(s[len(s)-tail:])
}
