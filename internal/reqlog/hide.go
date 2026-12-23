package reqlog

import (
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// Secrets in paths (plan 0040, section B). Hiding restricts, so a prefix matches when the
// path as written or as the app may read it (decoded, cleaned, lower case) starts with it.

// Hidden stands in a path for what is not written.
const Hidden = "[hidden]"

const (
	secretRunes = 20
	// maxPathIn bounds what is read of a path: whole segments only, so that a secret is
	// never cut into pieces that no longer look like one.
	maxPathIn  = 4 << 10
	maxPathOut = 768
)

// The prefixes after which everything is a secret.
var hiddenPrefixes = []string{"/hooks", "/webhook", "/reset", "/invite", "/verify", "/confirm", "/magic", "/token", "/share", "/unsubscribe"}

// HidePath turns a path as it came (url.URL.EscapedPath: never with a query) into what may
// be written: decoded, without control or bidi characters, secrets replaced. extra are the
// app's own prefixes; showUUIDs keeps a segment that is a UUID.
func HidePath(escaped string, extra []string, showUUIDs bool) string {
	cut := false
	if len(escaped) > maxPathIn {
		i := strings.LastIndexByte(escaped[:maxPathIn], '/')
		escaped, cut = escaped[:i+1], true
	}
	segs := strings.Split(escaped, "/")
	for i, s := range segs {
		if d, err := url.PathUnescape(s); err == nil {
			segs[i] = d
		}
	}
	whole := strings.Join(segs, "/")
	asWritten := pathParts(whole, false)
	cleaned := pathParts(whole, true)
	for _, list := range [2][]string{hiddenPrefixes, extra} {
		for _, prefix := range list {
			p := pathParts(prefix, true)
			if len(p) == 0 {
				continue
			}
			for _, form := range [2][]string{cleaned, asWritten} {
				if len(form) >= len(p) && slices.Equal(form[:len(p)], p) {
					out := "/" + strings.Join(p, "/")
					if len(form) > len(p) || cut {
						out += "/" + Hidden
					}
					return agent.CleanText(out, maxPathOut)
				}
			}
		}
	}
	for i, s := range segs {
		switch q := strings.IndexAny(s, "?#"); {
		case secretSegment(s, showUUIDs):
			segs[i] = Hidden
		case q >= 0: // an encoded "?" in the path: what follows reads as a query
			segs[i] = s[:q+1] + Hidden
		}
	}
	out := strings.Join(segs, "/")
	if cut {
		out += "…"
	}
	return agent.CleanText(out, maxPathOut)
}

// pathParts are the lower-case segments of a path without empty ones; cleaned also reads
// "\" as "/", cuts each segment at ";" and resolves "." and "..".
func pathParts(p string, cleaned bool) []string {
	p = strings.ToLower(p)
	if cleaned {
		p = strings.ReplaceAll(p, `\`, "/")
	}
	var out []string
	for s := range strings.SplitSeq(p, "/") {
		if cleaned {
			s, _, _ = strings.Cut(s, ";")
		}
		switch {
		case s == "" || cleaned && s == ".":
		case cleaned && s == "..":
			out = out[:max(len(out)-1, 0)]
		default:
			out = append(out, s)
		}
	}
	return out
}

// secretSegment: a random (version 4) UUID, or 20 characters or more that mix letters and
// digits.
func secretSegment(s string, showUUIDs bool) bool {
	if isUUID(s) {
		if showUUIDs {
			return false
		}
		if s[14] == '4' && strings.IndexByte("89abAB", s[19]) >= 0 {
			return true
		}
	}
	if utf8.RuneCountInString(s) < secretRunes {
		return false
	}
	letter, digit := false, false
	for _, r := range s {
		letter = letter || unicode.IsLetter(r)
		digit = digit || unicode.IsDigit(r)
	}
	return letter && digit
}

func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
		} else if (c < '0' || c > '9') && (c|0x20 < 'a' || c|0x20 > 'f') {
			return false
		}
	}
	return true
}
