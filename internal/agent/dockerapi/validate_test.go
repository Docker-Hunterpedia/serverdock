package dockerapi

import (
	"math/rand"
	"regexp"
	"strings"
	"testing"
)

// The hand-written validators accept exactly what the regexps they replaced did.
func TestValidatorsMatchTheRegexpsTheyReplaced(t *testing.T) {
	name64 := regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)
	name128 := regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	hex64 := regexp.MustCompile(`^[0-9a-f]{64}$`)
	imageID := regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	digest := regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)
	h := strings.Repeat("ab", 32)
	cases := []string{"", "a", "-a", "_a", ".a", "a-b_c.d", "a b", "a/b", "a\n", "a\nb", "é", "A9", strings.Repeat("a", 63), strings.Repeat("a", 64), strings.Repeat("a", 65),
		strings.Repeat("a", 128), strings.Repeat("a", 129), h, h + "0", h[:63], strings.ToUpper(h), "g" + h[1:], h + "\n",
		"sha256:" + h, "sha256:" + h + "\n", "sha256:" + h[:63], "sha512:" + h, "x@sha256:" + h, "@sha256:" + h, "sha256:" + h + "x", "x@@sha256:" + h, "a:b@sha256:" + h, "x@sha256:" + strings.ToUpper(h)}
	alphabet := "ab09-_. /@:\nAZgf"
	rnd := rand.New(rand.NewSource(1))
	for i := 0; i < 20000; i++ {
		n := rnd.Intn(80)
		b := make([]byte, n)
		for j := range b {
			b[j] = alphabet[rnd.Intn(len(alphabet))]
		}
		cases = append(cases, string(b))
	}
	for _, s := range cases {
		if isName(s, 64) != name64.MatchString(s) || isName(s, 128) != name128.MatchString(s) ||
			isHex64(s) != hex64.MatchString(s) || isImageID(s) != imageID.MatchString(s) || endsWithDigest(s) != digest.MatchString(s) {
			t.Fatalf("validators and regexps disagree on %q", s)
		}
	}
}
