package checks

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Package-manager output is untrusted text (plan 0030 D4, D5): a mirror, a repository or a
// package can put any bytes in it. Everything that reaches a file or a screen goes through
// the bounded line reader and SanitizeAptLine first. Nothing here runs at load.

const (
	// MaxAptLine is the longest line the reader holds; the rest of a longer line is discarded.
	MaxAptLine = 8 << 10
	// MaxAptDisplay is the longest sanitized line (characters).
	MaxAptDisplay = 1000
	// MaxPackages is how many pending packages a check keeps.
	MaxPackages = 500
	// maxSimLines bounds the memory of one simulation (32 bytes per line).
	maxSimLines = 100000
)

// ReadAptLines reads r to its end, line by line, and calls fn with each raw line (without its
// newline, at most MaxAptLine bytes). A longer line is cut: fn gets its first MaxAptLine
// bytes, and cutSum is the lower-case hex SHA-256 of the whole raw line (it is "" for a line
// that was not cut). The pipe is always drained to its end, so the program that writes to it
// never blocks on a full pipe. A read error ends the loop and is returned after the drain
// was tried.
func ReadAptLines(r io.Reader, fn func(line, cutSum string)) error {
	return ReadLines(r, MaxAptLine, fn)
}

// ReadLines is ReadAptLines with another bound for one line.
func ReadLines(r io.Reader, max int, fn func(line, cutSum string)) error {
	br := bufio.NewReaderSize(r, max)
	for {
		b, err := br.ReadSlice('\n')
		switch {
		case err == nil:
			fn(strings.TrimSuffix(string(b), "\n"), "")
		case err == bufio.ErrBufferFull:
			h := sha256.New()
			h.Write(b)
			first := string(b)
			var derr error
			for {
				var rest []byte
				rest, derr = br.ReadSlice('\n')
				h.Write(rest)
				if derr != bufio.ErrBufferFull {
					break
				}
			}
			fn(first, hex.EncodeToString(h.Sum(nil)))
			if derr != nil {
				return nilIfEOF(derr)
			}
		default: // io.EOF or a read error: a last line without its newline is still a line
			if len(b) > 0 {
				fn(string(b), "")
			}
			return nilIfEOF(err)
		}
	}
}

func nilIfEOF(err error) error {
	if err == io.EOF {
		return nil
	}
	return err
}

var urlPatterns = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`[A-Za-z0-9_-]{20,}`)
})

func isBidiOrZeroWidth(r rune) bool {
	switch {
	case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069:
		return true
	}
	switch r {
	case 0x200E, 0x200F, 0x200B, 0x200C, 0x200D, 0x2060, 0xFEFF:
		return true
	}
	return false
}

// SanitizeAptLine cleans one line of apt, dpkg or needrestart output for a file or a
// screen (plan 0030 D4). The order is fixed and fuzzed:
//
//  1. the line without its newline;
//  2. only the last carriage-return segment (apt's progress lines);
//  3. CSI and OSC escape sequences as wholes, then every byte below 0x20 except tab,
//     0x7f and U+0080 to U+009F; invalid UTF-8 becomes U+FFFD;
//  4. bidirectional controls and zero-width characters;
//  5. the credentials of every URL on the line (userinfo, query values, long path tokens);
//  6. a cap of 1000 characters.
//
// Step 4 comes before step 5, so a hidden character cannot split a URL and escape it.
func SanitizeAptLine(line string) string {
	out := CleanLine(line)
	if utf8.RuneCountInString(out) > MaxAptDisplay {
		out = string([]rune(out)[:MaxAptDisplay])
	}
	return out
}

// CleanLine is SanitizeAptLine without its cap: one line of another program's text with
// nothing in it that a terminal or a page would act on, and no credential of a URL.
func CleanLine(line string) string {
	line = strings.TrimSuffix(line, "\n")
	line = strings.TrimRight(line, "\r")
	if i := strings.LastIndexByte(line, '\r'); i >= 0 {
		line = line[i+1:]
	}
	line = stripControls(line)
	var b strings.Builder
	b.Grow(len(line))
	for _, r := range line {
		if !isBidiOrZeroWidth(r) {
			b.WriteRune(r)
		}
	}
	out := redactURLs(b.String())
	return out
}

// stripControls removes escape sequences and control characters and repairs bad UTF-8.
func stripControls(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		c := s[i]
		if c == 0x1b {
			i = skipEscape(s, i)
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		i += n
		switch {
		case r == utf8.RuneError && n <= 1:
			b.WriteRune(unicode.ReplacementChar)
		case r == '\t':
			b.WriteByte('\t')
		case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f:
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// skipEscape returns the index after the escape sequence that starts at s[i] (an ESC).
// CSI ends at a final byte 0x40 to 0x7e, OSC at BEL or ESC \. Any other ESC is dropped
// with the one byte that follows it.
func skipEscape(s string, i int) int {
	i++
	if i >= len(s) {
		return i
	}
	switch s[i] {
	case '[':
		i++
		for i < len(s) {
			c := s[i]
			i++
			if c >= 0x40 && c <= 0x7e {
				break
			}
		}
		return i
	case ']':
		i++
		for i < len(s) {
			if s[i] == 0x07 {
				return i + 1
			}
			if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
				return i + 2
			}
			i++
		}
		return i
	}
	return i + 1
}

// redactURLs redacts every scheme://... run (up to white space) on the line.
func redactURLs(s string) string {
	if !strings.Contains(s, "://") {
		return s
	}
	var out strings.Builder
	for len(s) > 0 {
		i := strings.Index(s, "://")
		if i < 0 {
			out.WriteString(s)
			break
		}
		start := i
		for start > 0 && isSchemeByte(s[start-1]) {
			start--
		}
		end := i + 3
		for end < len(s) {
			r, n := utf8.DecodeRuneInString(s[end:])
			if unicode.IsSpace(r) {
				break
			}
			end += n
		}
		out.WriteString(s[:start])
		out.WriteString(s[start : i+3])
		out.WriteString(redactURLRest(s[i+3 : end]))
		s = s[end:]
	}
	return out.String()
}

func isSchemeByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '+' || c == '.' || c == '-'
}

// redactURLRest redacts what follows "scheme://": userinfo (everything up to the last "@"),
// query values and long tokens in the path.
func redactURLRest(rest string) string {
	// Userinfo first, up to the last "@" of the whole token: a "#" or "?" inside a password
	// ("https://user:p#ss@host/x") must not end the userinfo early and leave half of it visible.
	user := ""
	if i := strings.LastIndexByte(rest, '@'); i >= 0 {
		user, rest = "***@", rest[i+1:]
	}
	frag := ""
	if i := strings.IndexByte(rest, '#'); i >= 0 {
		rest, frag = rest[:i], "#***"
	}
	query := ""
	hasQuery := false
	if i := strings.IndexByte(rest, '?'); i >= 0 {
		rest, query, hasQuery = rest[:i], rest[i+1:], true
	}
	// rest is host and path: the host never holds a token, but a path does.
	host, path := rest, ""
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		host, path = rest[:i], rest[i:]
	}
	path = urlPatterns().ReplaceAllString(path, "***")
	res := user + host + path
	if hasQuery {
		parts := strings.Split(query, "&")
		for j, p := range parts {
			if k, _, ok := strings.Cut(p, "="); ok {
				parts[j] = k + "=***"
			} else if p != "" {
				parts[j] = "***"
			}
		}
		res += "?" + strings.Join(parts, "&")
	}
	return res + frag
}

// PendingPackage is one line of a preview.
type PendingPackage struct {
	Name     string `json:"name"`
	From     string `json:"from,omitempty"`
	To       string `json:"to"`
	Security bool   `json:"security,omitempty"`
}

// CheckResult is what a simulated upgrade found (plan 0030 D3).
type CheckResult struct {
	At         time.Time        `json:"at"`
	Pending    int              `json:"pending"`
	Security   int              `json:"security"`
	Docker     bool             `json:"docker"`
	ListSHA256 string           `json:"list_sha256"`
	Packages   []PendingPackage `json:"packages"`
	More       int              `json:"more,omitempty"`
}

var aptPatterns = sync.OnceValue(func() [4]*regexp.Regexp {
	return [4]*regexp.Regexp{
		regexp.MustCompile(`^Inst (\S+)(?: \[([^\]]*)\])? \((\S+) ([^)]*)\)\s*$`),
		regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]{0,99}$`),
		regexp.MustCompile(`^[A-Za-z0-9.+~:-]{1,100}$`),
		regexp.MustCompile(`^[0-9a-f]{64}$`),
	}
})

// ValidPackageName reports whether s is a Debian package name as the preview accepts it.
func ValidPackageName(s string) bool { return aptPatterns()[1].MatchString(s) }

// ValidPackageVersion reports whether s is a version string as the preview accepts it.
func ValidPackageVersion(s string) bool { return aptPatterns()[2].MatchString(s) }

func validSHA256(s string) bool { return aptPatterns()[3].MatchString(s) }

// dockerPackages are the packages whose upgrade restarts Docker.
var dockerPackages = map[string]bool{"docker-ce": true, "docker.io": true, "containerd.io": true, "containerd": true}

// SimParser reads the lines of `apt-get -s upgrade` one at a time (plan 0030 D5). It keeps
// at most 500 packages and one 32-byte digest per Inst line.
type SimParser struct {
	sums     [][32]byte
	overflow bool
	pending  int
	security int
	docker   bool
	pkgs     []PendingPackage
	more     int
}

// Line feeds one raw line (as ReadAptLines gives it). cutSum is ReadAptLines' second
// argument. The digest of an Inst line is taken over the raw line, before any length cap
// and before sanitizing, so a change in any byte of it, in a line the parser then drops
// too, changes ListSHA256.
func (p *SimParser) Line(raw, cutSum string) {
	if !strings.HasPrefix(raw, "Inst ") {
		return
	}
	if len(p.sums) >= maxSimLines {
		p.overflow = true
		return
	}
	in := raw
	if cutSum != "" {
		in = "cut:" + cutSum
	}
	p.sums = append(p.sums, sha256.Sum256([]byte(in)))
	p.pending++
	m := aptPatterns()[0].FindStringSubmatch(SanitizeAptLine(raw))
	if m == nil || !ValidPackageName(m[1]) || !ValidPackageVersion(m[3]) {
		p.more++
		return
	}
	pk := PendingPackage{Name: m[1], To: m[3]}
	if ValidPackageVersion(m[2]) {
		pk.From = m[2]
	}
	pk.Security = strings.Contains(m[4], "-security") || strings.Contains(m[4], "Debian-Security")
	if pk.Security {
		p.security++
	}
	if dockerPackages[pk.Name] {
		p.docker = true
	}
	if len(p.pkgs) >= MaxPackages {
		p.more++
		return
	}
	p.pkgs = append(p.pkgs, pk)
}

// Result is the finished preview, stamped with at.
func (p *SimParser) Result(at time.Time) CheckResult {
	sums := make([][32]byte, len(p.sums))
	copy(sums, p.sums)
	sort.Slice(sums, func(i, j int) bool { return string(sums[i][:]) < string(sums[j][:]) })
	h := sha256.New()
	for _, s := range sums {
		h.Write(s[:])
	}
	if p.overflow {
		h.Write([]byte("overflow"))
	}
	pk := p.pkgs
	if pk == nil {
		pk = []PendingPackage{}
	}
	return CheckResult{At: at, Pending: p.pending, Security: p.security, Docker: p.docker,
		ListSHA256: hex.EncodeToString(h.Sum(nil)), Packages: pk, More: p.more}
}

// ParseAptSimulate parses the whole output of `apt-get -s upgrade` (the tests' entry; the
// runner feeds SimParser line by line).
func ParseAptSimulate(out string, at time.Time) CheckResult {
	var p SimParser
	_ = ReadAptLines(strings.NewReader(out), p.Line)
	return p.Result(at)
}
