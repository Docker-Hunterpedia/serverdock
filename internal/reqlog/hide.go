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

// secretWords are the words after whose segment everything is a secret, at any depth. A
// segment holds one alone or between "-" and "_" ("password-reset").
var secretWords = map[string]bool{"hooks": true, "webhook": true, "webhooks": true, "reset": true, "invite": true,
	"invites": true, "invitations": true, "activate": true, "verify": true, "confirm": true, "confirmation": true,
	"magic": true, "token": true, "share": true, "unsubscribe": true}

// afterWord looks for the first segment with one of secretWords that has something after it;
// a segment ends at ";". n is how many of parts may be shown.
func afterWord(parts []string) (n int, found bool) {
	for i, s := range parts {
		s, _, _ = strings.Cut(s, ";")
		if holdsSecretWord(s) {
			if slices.ContainsFunc(parts[i+1:], func(r string) bool { return r != "" }) {
				return i + 1, true
			}
			// Nothing follows: there is nothing to hide.
			return 0, false
		}
	}
	return 0, false
}

func holdsSecretWord(segment string) bool {
	for w := range strings.FieldsFuncSeq(segment, func(r rune) bool { return r == '-' || r == '_' }) {
		if secretWords[strings.ToLower(w)] {
			return true
		}
	}
	return false
}

// Clean is edgepolicy.VisitorText's cleaning with another bound: control and format
// characters out, cut at max bytes. Text that is plain already is returned as it is.
func Clean(s string, max int) string {
	if len(s) <= max {
		i := 0
		for i < len(s) && s[i] >= 0x20 && s[i] < 0x7f {
			i++
		}
		if i == len(s) {
			return s
		}
	}
	return agent.CleanText(s, max)
}

// HidePath turns a path as it came (url.URL.EscapedPath: never with a query) into what may
// be written: decoded, without control or bidi characters, secrets replaced. extra are the
// app's own prefixes (at the start of the path); showUUIDs keeps a segment that is a UUID.
func HidePath(escaped string, extra []string, showUUIDs bool) string {
	cut := false
	if len(escaped) > maxPathIn {
		i := strings.LastIndexByte(escaped[:maxPathIn], '/')
		escaped, cut = escaped[:i+1], true
	}
	var segBuf, cleanBuf, writtenBuf [12]string
	segs, changed := segBuf[:0], false
	for s := range strings.SplitSeq(escaped, "/") {
		if strings.IndexByte(s, '%') >= 0 {
			if d, err := url.PathUnescape(s); err == nil {
				s, changed = d, true
			}
		}
		segs = append(segs, s)
	}
	whole := escaped
	if changed {
		whole = strings.Join(segs, "/")
	}
	cleaned := pathParts(cleanBuf[:0], whole, true)
	asWritten := cleaned
	if strings.ContainsAny(whole, `;.\`) {
		asWritten = pathParts(writtenBuf[:0], whole, false)
	}
	// As the app may read it: "\" and an encoded "/" separate too.
	var partBuf [12]string
	parts := partBuf[:0]
	readable := whole
	if strings.IndexByte(readable, '\\') >= 0 {
		readable = strings.ReplaceAll(readable, `\`, "/")
	}
	for s := range strings.SplitSeq(readable, "/") {
		parts = append(parts, s)
	}
	word, isWord := afterWord(parts)
	hidden := func(p []string) (string, bool) {
		for _, form := range [2][]string{cleaned, asWritten} {
			if len(p) > 0 && len(form) >= len(p) && slices.Equal(form[:len(p)], p) {
				out := "/" + strings.Join(p, "/")
				if len(form) > len(p) || cut {
					out += "/" + Hidden
				}
				return Clean(out, maxPathOut), true
			}
		}
		return "", false
	}
	for _, prefix := range extra {
		// The app's own prefix, unless a word before its end hides more.
		if p := pathParts(nil, prefix, true); !isWord || len(p) < word {
			if out, ok := hidden(p); ok {
				return out
			}
		}
	}
	if isWord {
		shown := parts[:word]
		shown[word-1], _, _ = strings.Cut(shown[word-1], ";")
		for i, s := range shown {
			if secretSegment(s, showUUIDs) {
				shown[i] = Hidden
			} else if q := strings.IndexAny(s, "?#"); q >= 0 {
				return Clean(strings.Join(shown[:i], "/")+"/"+s[:q+1]+Hidden, maxPathOut)
			}
		}
		return Clean(strings.Join(shown, "/")+"/"+Hidden, maxPathOut)
	}
	for i, s := range segs {
		switch q := strings.IndexAny(s, "?#"); {
		case secretSegment(s, showUUIDs):
			segs[i], changed = Hidden, true
		case q >= 0: // an encoded "?" in the path: what follows reads as a query
			segs[i], changed = s[:q+1]+Hidden, true
		}
	}
	out := whole
	if changed {
		out = strings.Join(segs, "/")
	}
	if cut {
		out += "…"
	}
	return Clean(out, maxPathOut)
}

// pathParts appends to out the lower-case segments of a path without empty ones; cleaned
// also reads "\" as "/", cuts each segment at ";" and resolves "." and "..".
func pathParts(out []string, p string, cleaned bool) []string {
	p = strings.ToLower(p)
	if cleaned && strings.IndexByte(p, '\\') >= 0 {
		p = strings.ReplaceAll(p, `\`, "/")
	}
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

// secretSegment: a random (version 4) UUID; 20 digits in a row, or 20 letters in a row in
// both cases; or 20 characters or more that mix letters and digits and are not ordinary
// words.
func secretSegment(s string, showUUIDs bool) bool {
	if isUUID(s) {
		if showUUIDs {
			return false
		}
		if s[14] == '4' && strings.IndexByte("89abAB", s[19]) >= 0 {
			return true
		}
	}
	if len(s) < secretRunes {
		return false
	}
	letter, digit, upper, lower := false, false, false, false
	runes, letters, digits := 0, 0, 0
	for _, r := range s {
		runes++
		if unicode.IsLetter(r) {
			letter, letters = true, letters+1
			upper, lower = upper || unicode.IsUpper(r), lower || unicode.IsLower(r)
		} else {
			letters, upper, lower = 0, false, false
		}
		if unicode.IsDigit(r) {
			digit, digits = true, digits+1
		} else {
			digits = 0
		}
		if digits >= secretRunes || letters >= secretRunes && upper && lower {
			return true
		}
	}
	return runes >= secretRunes && letter && digit && !ordinaryWords(s)
}

// maxHashPiece is the longest build hash a file name of words may hold.
const maxHashPiece = 8

// ordinaryWords: pieces between "-", "_", "." and " " of which at least two are words
// (lower case, or one capital first) and the others numbers, but for one short piece of
// letters and digits: a slug, a date, a file name with a build hash.
func ordinaryWords(s string) bool {
	words, hashes := 0, 0
	for p := range strings.FieldsFuncSeq(s, func(r rune) bool { return r == '-' || r == '_' || r == '.' || r == ' ' }) {
		digits, inner := 0, false
		for i, r := range p {
			switch {
			case unicode.IsDigit(r):
				digits++
			case unicode.IsUpper(r):
				inner = inner || i > 0
			case !unicode.IsLetter(r):
				return false
			}
		}
		switch {
		case digits == utf8.RuneCountInString(p):
		case digits == 0 && !inner:
			if len(p) > 1 {
				words++
			}
		case len(p) <= maxHashPiece:
			hashes++
		default:
			return false
		}
	}
	return words >= 2 && hashes <= 1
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
