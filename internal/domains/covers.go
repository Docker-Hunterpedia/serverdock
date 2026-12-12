package domains

import "strings"

// Covers reports whether a certificate whose DNS names are sans can serve host
// (plan 0027, D8). Comparison is on lowercase ASCII names (A-labels); host is a stored
// domains.name.
//
// An exact name matches. A wildcard "*.rest" matches only when host has exactly one more
// non-empty label than rest, and that label is the first: "*.example.com" covers
// "api.example.com" but not "example.com" or "a.b.example.com". A wildcard counts only as
// the whole leftmost label: "w*.example.com" is not one and must match exactly. IP names
// and the Common Name are not looked at (sans holds DNS names only).
func Covers(sans []string, host string) bool {
	host = strings.ToLower(host)
	if host == "" || strings.HasSuffix(host, ".") || strings.HasPrefix(host, ".") || strings.Contains(host, "..") {
		return false
	}
	for _, s := range sans {
		s = strings.ToLower(s)
		if s == "" {
			continue
		}
		if s == host {
			return true
		}
		if !strings.HasPrefix(s, "*.") {
			continue
		}
		rest := s[2:]
		if rest == "" || strings.Contains(rest, "*") || strings.HasPrefix(rest, ".") {
			continue
		}
		i := strings.IndexByte(host, '.')
		if i <= 0 {
			continue
		}
		if host[i+1:] == rest {
			return true
		}
	}
	return false
}
