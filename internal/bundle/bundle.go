// Package bundle builds the support bundle of `serverdock doctor --bundle FILE` (plan 0009
// D15): a tar.gz of facts about the install that is safe to send to someone who helps.
//
// It is fail closed. Nothing here reads a secret file's contents into the bundle; texts
// from the host go through the exact-value redactor (the install's known secrets) and a
// pattern redactor; when the known secrets could not be read the journal is left out and
// the bundle says so; and a last check refuses to write a bundle that still holds a known
// secret. The package does no work at load and starts nothing in the background.
package bundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
)

// Limits.
const (
	MaxJournalLines = 2000
	maxLineBytes    = 2048
	maxEntryBytes   = 4 << 20
	// minSecret is the shortest known secret that is searched for (shorter ones would
	// match ordinary text; the input floor is 8 bytes, see internal/redact).
	minSecret = 8
	// MaxKnownSecrets caps how many known secrets the journal is checked against. The last
	// check costs (parts x secrets x bytes) and the journal is the large part, so with more
	// known secrets than this the bundle fails closed: the journal is left out and the README
	// says why. The small parts are still cleaned of every known secret.
	MaxKnownSecrets = 5000
	// ListMaxEntries and ListMaxDepth bound the DATA listing.
	ListMaxEntries = 2000
	ListMaxDepth   = 3
)

// Excluded names what the bundle never holds, for the README inside it. "agent.token" is a
// file of earlier releases (the shared agent token was removed, plan 0031 D13): it stays
// excluded while it may still exist.
var Excluded = []string{
	"keys/", "pki/", "caddy/", "setup-token", "agent.token", "backups/",
	"deploy-logs/ (contents)", "lifecycle.json", "the database file", "the contents of any file under DATA",
}

// DropIn is one drop-in file of the unit, as read from the host.
type DropIn struct {
	Name string
	Body string
}

// Source is everything the bundle is made of. The caller reads each part from the host;
// this package never reads the host itself, except Create and ListData.
type Source struct {
	Time        time.Time
	VersionJSON string
	StatusJSON  string
	DoctorText  string
	Unit        string // the unit file, "" when there is none
	// UnitStock is true when Unit is byte for byte the unit ServerDock writes. Only then is
	// it included as it is; any other unit is reduced to its directive names (an edited unit
	// can hold a secret in an Environment= line).
	UnitStock bool
	DropIns   []DropIn
	ServerEnv string // the whole file; only its SERVERDOCK_FLAGS= line is kept
	// Journal returns the last lines of the service's journal. It is called only when the
	// known secrets were read.
	Journal       func() (string, error)
	Docker        string
	DataListing   string
	DatabaseFacts string

	// KnownSecrets are the exact values of the install's secrets (from the secret files).
	// SecretsErr is set when they could not be read: the journal is then left out.
	KnownSecrets []string
	SecretsErr   error
}

type entry struct {
	name string
	body []byte
}

// Build writes the bundle (tar.gz) to w. It returns an error, and w may then hold a part,
// so a caller builds into memory first and writes the file only on success.
func Build(w io.Writer, s Source) error {
	var notes []string
	known := usableSecrets(s.KnownSecrets)
	secretsErr := s.SecretsErr
	if secretsErr == nil && len(known) > MaxKnownSecrets {
		// The cap only decides whether the journal comes in. The other parts are small,
		// so they are still cleaned of, and checked against, every known secret.
		secretsErr = fmt.Errorf("there are more than %d known secrets, more than the bundle checks for", MaxKnownSecrets)
	}
	r := NewRedactor(known)
	var es []entry
	add := func(name, text string) {
		es = append(es, entry{name, []byte(r.Text(text))})
	}
	add("version.json", s.VersionJSON)
	add("status.json", s.StatusJSON)
	add("doctor.txt", s.DoctorText)
	switch {
	case s.Unit == "":
		add("unit.txt", "There is no unit file.\n")
	case s.UnitStock:
		add("unit.txt", s.Unit)
	default:
		add("unit.txt", "The unit file is not the one ServerDock writes, so only its section and directive names are listed (never a value).\n"+DropInNames([]DropIn{{Name: "serverdock.service", Body: s.Unit}}))
	}
	add("dropins.txt", DropInNames(s.DropIns))
	add("server.env.txt", ServerEnvLine(s.ServerEnv))
	switch {
	case secretsErr != nil:
		notes = append(notes, "The journal is left out: the install's known secrets could not be read or are too many ("+oneLine(secretsErr.Error())+"), so it could not be checked for them.")
	case s.Journal == nil:
		notes = append(notes, "The journal is not included.")
	default:
		j, err := s.Journal()
		if err != nil {
			notes = append(notes, "The journal is left out: it could not be read ("+oneLine(err.Error())+").")
		} else {
			// The exact secrets come out of the raw text first: the cuts and the control
			// character mapping of CleanJournal could otherwise split a secret in two.
			add("journal.txt", CleanJournal(r.exact.String(j)))
		}
	}
	add("docker.txt", s.Docker)
	add("data-listing.txt", s.DataListing)
	add("database.txt", s.DatabaseFacts)
	add("README.txt", readme(s.Time, notes))

	for i := range es {
		if len(es[i].body) > maxEntryBytes {
			es[i].body = append(es[i].body[:maxEntryBytes], []byte("\n[cut: larger than the bundle's limit]\n")...)
		}
		// The last guard: no known secret may be left in what is written.
		for _, sec := range known {
			if bytes.Contains(es[i].body, []byte(sec)) {
				return fmt.Errorf("bundle: %s still holds a known secret after redaction; no bundle was written", es[i].name)
			}
		}
	}
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	mt := s.Time
	if mt.IsZero() {
		mt = time.Now()
	}
	for _, e := range es {
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o600, Size: int64(len(e.body)), ModTime: mt, Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		if _, err := tw.Write(e.body); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

func readme(t time.Time, notes []string) string {
	var b strings.Builder
	b.WriteString("ServerDock support bundle\n\n")
	if !t.IsZero() {
		fmt.Fprintf(&b, "Made: %s\n\n", t.UTC().Format(time.RFC3339))
	}
	b.WriteString("What is in it: version, status, the doctor report, our unit file, the names of the unit's drop-in\n")
	b.WriteString("directives (never their values), the SERVERDOCK_FLAGS line of server.env, the last journal lines,\n")
	b.WriteString("Docker facts, a listing of DATA (names, sizes, modes, owners) and database facts.\n\n")
	b.WriteString("What is never in it: " + strings.Join(Excluded, ", ") + ".\n\n")
	b.WriteString("Every text was cleaned of the install's known secrets and of common secret shapes (a password in a URL,\n")
	b.WriteString("Authorization, Bearer and cookie values, PEM blocks, ServerDock tokens, common forms of AWS, GitHub,\n")
	b.WriteString("GitLab, Slack and Stripe keys and of JSON Web Tokens, token=, pass=, password= and secret= values).\n")
	b.WriteString("That is a safety net, not a promise: read it before you share it. Values that an app stored encrypted in\n")
	b.WriteString("the database (secret environment variables, secret config files, registry passwords, stored certificate keys) are decrypted\n")
	b.WriteString("in memory only to search for them and remove them; they are never written to the bundle. Not covered:\n")
	b.WriteString("values shorter than 8 bytes, environment variables not marked secret, TOTP seeds, and escaped forms of a\n")
	b.WriteString("secret such as JSON-escaped text.\n")
	for _, n := range notes {
		b.WriteString("\nNote: " + n + "\n")
	}
	return b.String()
}

func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return ' '
		}
		return r
	}, s)
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// ---- redaction ----

// Redactor cleans text: the exact known secrets first, then the patterns.
type Redactor struct {
	exact *redact.Redactor
}

// usableSecrets drops the values that are too short to search for, and the repeats.
func usableSecrets(in []string) []string {
	seen := make(map[string]bool, len(in))
	var out []string
	for _, s := range in {
		if len(s) >= minSecret && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// NewRedactor makes a Redactor for the known secrets (values under 8 bytes are not used).
func NewRedactor(secrets []string) *Redactor {
	var vals []string
	for _, s := range secrets {
		if len(s) >= minSecret {
			vals = append(vals, s)
		}
	}
	return &Redactor{exact: redact.ForSecrets(vals...)}
}

const placeholder = "[redacted]"

var (
	// A whole PEM block, and one whose end is missing (cut output).
	rePEMFull = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`-----BEGIN [A-Z0-9 ]+-----[\s\S]*?-----END [A-Z0-9 ]+-----`)
	})
	rePEMOpen = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`-----BEGIN [A-Z0-9 ]+-----[\s\S]*`)
	})
	// "://user:password@host" where the password holds "/", "@" or "'": up to the LAST "@".
	// Group 2 is what follows the user's ":".
	reURLPassword = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(://[^\s/:\[\]"'<>?#]*:)([^\s"<>]*)@`)
	})
	// "://token@host" and the other forms without such a password: everything before the @.
	reUserinfo = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(://)[^\s/@"'<>]+@`)
	})
	// Go's MySQL form, "user:password@tcp(host)", which has no "://".
	reDSN = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`([A-Za-z0-9_.-]*:)[^\s"]+(@(?:tcp6?|udp|unix)\()`)
	})
	// A port and a path ("host:443/@types/node") is not a password before an "@".
	rePort = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[0-9]{1,5}(?:[/?#]|$)`)
	})
	// Text before a word that does not glue to it: an escaped newline or tab, a \u escape,
	// a %XX of a URL, the end of a terminal colour code.
	reEscapeEnd = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?:\\[nrt]|\\u[0-9a-fA-F]{4}|%[0-9a-fA-F]{2}|\[[0-9;]*m)$`)
	})
	// An ANSI escape sequence: CSI, OSC, a character set (ESC ( B) or a two-byte one.
	reANSI = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b\n]*(?:\x07|\x1b\\)?|[ -/]+[0-~]|[@-_])`)
	})
)

// StripANSI removes terminal codes, which would otherwise stand between a key and its value.
// Log text goes through it before it is redacted.
func StripANSI(s string) string {
	if strings.IndexByte(s, 0x1b) < 0 {
		return s
	}
	return reANSI().ReplaceAllString(s, "")
}

// shape is one form of secret, found by a fixed word in it. Its pattern is not run over the
// text: the word is searched for (which costs next to nothing) and the pattern is tried only
// where the word stands, so more forms do not make the redactor slower.
type shape struct {
	words []string // every match starts with one of them; in lower case when fold is set
	fold  bool     // the words are searched for without regard to case
	// re is anchored at the word. Without span, group 1 is kept and the rest of the match
	// is replaced.
	re *regexp.Regexp
	// span, when set, says what of the match m at s[i:] to replace: s[from:to], nothing
	// when from == to. The words before to are not tried again.
	span func(s string, i int, m []int) (from, to int)
	// skipRun: after a failed try, the later words in the same run of letters, digits, "_"
	// and "-" fail too, so they are not tried (a long run would else cost its square).
	skipRun bool
}

// token is a shape of a key that is known by its prefix; it starts a word.
func token(pattern string, words ...string) shape {
	return shape{words: words, re: regexp.MustCompile(`^()` + pattern), span: atWordStart}
}

// The forms of key names. assign stands between a key and its value: =, :, := or =>, with
// quotes also escaped as inside JSON.
const (
	quote    = `\\*["']?`
	assignOp = `(?::=|=>|%3[Dd]|[:=])`                // %3D is "=" in a URL
	assign   = quote + `[ \t]*` + assignOp + `[ \t]*` // on one line
	// nextElement stands between two elements of a JSON list, the second one quoted or not yet.
	nextElement = `\\*["'][ \t]*,[ \t]*`
	assignWrap  = quote + `\s*` + assignOp + `\s*` // the value may be on the next line
	secretKeys  = `(?:token|password|passwd|passphrase|secret(?:[_-]?(?:access[_-]?)?key(?:[_-]?base)?(?:[_-](?:prod|production|dev|staging|test|live))?)?|api[_-]?key|(?:private|encryption|access|account)[_-]?key|client[_-]key[_-]data)`
)

// shapes are applied in this order. The headers come first: what another shape replaced
// inside a header would end the header's value early.
var shapes = sync.OnceValue(func() []shape {
	return []shape{
		// An Authorization header or key, with any scheme: the value, or the rest of the line.
		{words: []string{"authorization"}, fold: true, span: headerValue, re: regexp.MustCompile(
			`^((?i:authorization)` + assignWrap + `)`)},
		// Cookie and Set-Cookie: every pair may be a session. Only a value with a "=" (so
		// "cookie: true" stays).
		{words: []string{"cookie"}, fold: true, span: cookieValue, re: regexp.MustCompile(
			`^((?i:cookie)` + assign + `)`)},
		// A Bearer or Basic value that stands without the header name. Before the keys,
		// or "X-Auth-Token: Bearer x" would lose the word Bearer and keep x.
		{words: []string{"bearer", "basic"}, fold: true, span: bearerValue, re: regexp.MustCompile(
			`^((?i:bearer|basic)\s+)[A-Za-z0-9._~+/=-]{8,}`)},
		// {"name":"DB_PASSWORD","value":"x"}, also over two lines as in YAML.
		{words: []string{"name"}, fold: true, span: keyValue, re: regexp.MustCompile(
			`^((?i:name)` + assign + quote + `[A-Za-z0-9_.-]*(?i:pass|pwd|` + secretKeys + `)` + quote +
				`\s*,?\s*` + quote + `(?i:value)` + assignWrap + `)`)},
		// A key that ends in a word that names a secret, whatever stands before it.
		{words: []string{"token", "passw", "passphrase", "secret", "api", "private", "encryption", "access", "account", "client"}, fold: true, span: keyValue,
			re: regexp.MustCompile(`^((?i:` + secretKeys + `)` + assignWrap + `)`)},
		// npm's "_auth=", but not "require_auth".
		{words: []string{"_auth"}, fold: true, span: wordValue, re: regexp.MustCompile(
			`^((?i:_auth)` + assign + `)`)},
		// The value of a flag, after a space or as the next element of a JSON list.
		{words: []string{"--"}, span: flagValue, re: regexp.MustCompile(
			`^(--(?:[A-Za-z0-9]+[-_]){0,4}(?i:password|passwd|passphrase|pass|pwd|token|secret|secret[-_]key|api[-_]?key)` +
				`(?:` + nextElement + `|[ \t]+))`)},
		// "-u user:password" of curl; for other programs -u is a user and a group.
		{words: []string{"-u", "--user"}, span: userValue, re: regexp.MustCompile(
			`^((?:-u|--user)(?:` + nextElement + `|[ \t]+|=|)` + quote + `[A-Za-z0-9_][A-Za-z0-9_.@\\-]*:)[^\s"']+`)},
		// The keys "pass" and "pwd", which are also parts of ordinary words (see passValue).
		{words: []string{"pass", "pwd"}, fold: true, span: passValue, re: regexp.MustCompile(
			`^((?i:pass|pwd)` + assign + `)`)},
		// ServerDock's own tokens.
		token(`sd_[A-Za-z0-9_-]{6,}`, "sd_"),
		// A JSON Web Token: base64 of '{"', then two or more dot-separated parts. It runs
		// before the GitHub form, whose newest installation tokens hold one.
		{words: []string{"eyJ"}, skipRun: true, re: regexp.MustCompile(
			`^()eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*\.[A-Za-z0-9_-]*(?:\.[A-Za-z0-9_-]+){0,2}`)},
		// An AWS access key id: a fixed prefix and exactly 16 upper-case letters or digits.
		token(`(?:AKIA|ASIA|ABIA|ACCA)[A-Z0-9]{16}\b`, "AKIA", "ASIA", "ABIA", "ACCA"),
		// GitHub: the classic and app prefixes (an installation token may hold dots) and
		// fine-grained personal tokens.
		token(`(?:gh[pousr]_[A-Za-z0-9._-]{36,}|github_pat_[A-Za-z0-9_]{22,})`, "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"),
		// GitLab: personal, deploy, runner, trigger and the other prefixed tokens.
		token(`gl(?:pat|dt|rt|ptt|cbt|soat|oas|ft|imt|agent)-[A-Za-z0-9_.-]{20,}`,
			"glpat-", "gldt-", "glrt-", "glptt-", "glcbt-", "glsoat-", "gloas-", "glft-", "glimt-", "glagent-"),
		// Slack: "xox" and one letter, and app tokens.
		token(`(?:xox[a-z]|xapp)-[A-Za-z0-9-]{10,}`, "xox", "xapp-"),
		// Slack: the secret path of an incoming webhook.
		{words: []string{"hooks.slack.com/"}, re: regexp.MustCompile(
			`^(hooks\.slack\.com/(?:services|workflows|triggers)/)[A-Za-z0-9/_-]+`)},
		// Stripe: secret and restricted keys, and webhook signing secrets (pk_ keys are public).
		token(`(?:(?:sk|rk)_(?:live|test)|whsec)_[A-Za-z0-9]{10,}`, "sk_live_", "sk_test_", "rk_live_", "rk_test_", "whsec_"),
		// OpenAI and Anthropic API keys.
		token(`sk-[A-Za-z0-9_-]{20,}`, "sk-"),
		// Google API keys and OAuth client secrets.
		token(`AIza[A-Za-z0-9_-]{30,}`, "AIza"),
		token(`GOCSPX-[A-Za-z0-9_-]{20,}`, "GOCSPX-"),
		// Package and model registries: npm, PyPI, Docker Hub, Hugging Face.
		token(`npm_[A-Za-z0-9]{30,}`, "npm_"),
		token(`pypi-Ag[A-Za-z0-9_-]{30,}`, "pypi-Ag"),
		token(`dckr_pat_[A-Za-z0-9_-]{20,}`, "dckr_pat_"),
		token(`hf_[A-Za-z0-9]{30,}`, "hf_"),
		// SendGrid API keys.
		token(`SG\.[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{16,}`, "SG."),
	}
})

// wordValue is the value of a key that starts a word.
func wordValue(s string, i int, m []int) (int, int) {
	end := i + m[3]
	if i > 0 && (isAlnum(s[i-1]) || s[i-1] == '_') {
		return end, end
	}
	return valueAt(s, end)
}

// flagValue is the value after a flag: not the next flag, and not "--secret id=name" of a
// container build, which names a secret and holds none.
func flagValue(s string, i int, m []int) (int, int) {
	end := i + m[3]
	rest := strings.TrimLeft(s[end:min(end+8, len(s))], `\"'`) // a JSON element opens with a quote
	if strings.HasPrefix(rest, "-") || strings.HasPrefix(rest, "id=") {
		return end, end
	}
	return valueAt(s, end)
}

// userValue is the password of "-u user:password" shortly after the word curl: "docker run
// -u node:node" and "rsync -u host:/srv" hold none. "//" starts the address of a URL.
func userValue(s string, i int, m []int) (int, int) {
	from, to := i+m[3], i+m[1]
	if (i > 0 && strings.IndexByte(" \t\n\"'[", s[i-1]) < 0) || strings.HasPrefix(s[from:to], "//") ||
		!strings.Contains(asciiLower(s[max(0, i-200):i]), "curl") {
		return to, to
	}
	return from, to
}

// namedPass says whether "pass" at s[i:] ends one of the names written without a "_", which
// are listed by name: any "...PASS" would take COMPASS along. With ":" only when written in
// capitals or quoted, or "sshpass: command not found" would lose a word.
func namedPass(s string, i int, sep string) bool {
	before := asciiLower(s[max(0, i-3):i])
	if !strings.HasSuffix(before, "db") && !strings.HasSuffix(before, "ssh") && !strings.HasSuffix(before, "pg") {
		return false
	}
	return strings.EqualFold(sep[:4], "pass") && (strings.HasPrefix(sep, "PASS") || strings.ContainsAny(sep, "=\"'") || strings.Contains(sep, "%3"))
}

// glued says whether the text before s[i] is an escape that only looks like part of the word.
func glued(s string, i int) bool {
	return reEscapeEnd().MatchString(s[max(0, i-16):i])
}

// reKeyWord is a word that names a secret, in "basic password: x".
var reKeyWord = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)(?:pass|pwd|` + secretKeys + `)=?$`)
})

// bearerValue is atWordStart, but the word after "basic" may be the key of a value that
// follows, as in "HTTP basic password: x": that is left to the shapes of the keys.
func bearerValue(s string, i int, m []int) (int, int) {
	from, to := atWordStart(s, i, m)
	rest := s[to:]
	if from < to && (strings.HasPrefix(rest, ":") || strings.HasPrefix(rest, `"`) && !closesText(rest[1:])) && reKeyWord().MatchString(s[from:to]) {
		return from, from
	}
	return from, to
}

// atWordStart keeps group 1 and replaces the rest, when a word starts at s[i].
func atWordStart(s string, i int, m []int) (int, int) {
	if i > 0 && (isAlnum(s[i-1]) || s[i-1] == '_') && !glued(s, i) {
		return i + m[1], i + m[1]
	}
	return i + m[3], i + m[1]
}

// valueAt is the value that starts at s[v]. A quoted one (also as \"x\" inside JSON) ends at
// the quote of the same escape level, or with its line. A bare one ends at a space, a quote,
// ",", ";" or "&"; one that starts with "=" is a comparison ("==") and is none.
func valueAt(s string, v int) (from, to int) {
	if v >= len(s) || s[v] == '=' {
		return v, v
	}
	k := 0
	for v+k < len(s) && s[v+k] == '\\' {
		k++
	}
	if v+k < len(s) && (s[v+k] == '"' || s[v+k] == '\'') {
		q, start := s[v+k], v+k+1
		if closesText(s[start:]) {
			return v, v
		}
		n := 0 // backslashes just before s[j]
		for j := start; j < len(s); j++ {
			switch {
			case s[j] == '\n':
				return start, j
			case s[j] == q && n%(2*(k+1)) == k:
				return start, j - k
			case s[j] == '\\':
				n++
				continue
			}
			n = 0
		}
		return start, len(s)
	}
	if j := strings.IndexAny(s[v:], " \t\r\n\f\v\"',;&"); j >= 0 {
		return v, v + j
	}
	return v, len(s)
}

// closesText says whether the quote before rest ends a text instead of opening a value, as
// in "enter password:", or "PASSWORD=" + x.
func closesText(rest string) bool {
	if strings.HasPrefix(rest, " + ") {
		return true
	}
	if rest == "" || strings.IndexByte(",)}]\r\n", rest[0]) < 0 {
		return false
	}
	return rest[0] == ',' || len(rest) == 1 || strings.IndexByte(" ,)}]\r\n", rest[1]) >= 0
}

// reKeyLabel is a key that names a secret and nothing more, as "password:" asked twice.
var reKeyLabel = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^(?i:[A-Za-z0-9_.-]*(?:pass|pwd|` + secretKeys + `)):$`)
})

func keyValue(s string, i int, m []int) (int, int) {
	from, to := valueAt(s, i+m[3])
	if reKeyLabel().MatchString(s[from:to]) {
		return from, from // the value follows the second label, which is tried next
	}
	return from, to
}

func lineEnd(s string, from int) int {
	if j := strings.IndexAny(s[from:], "\r\n"); j >= 0 {
		return from + j
	}
	return len(s)
}

// headerValue is a header's value: a quoted one up to its quote, any other one (and a quoted
// one with more after a ";") to the end of the line, which hides too much rather than too little.
func headerValue(s string, i int, m []int) (int, int) {
	v := i + m[3]
	if v >= len(s) || s[v] == '=' {
		return v, v
	}
	if c := strings.TrimLeft(s[v:min(v+8, len(s))], `\`); c != "" && (c[0] == '"' || c[0] == '\'') {
		from, to := valueAt(s, v)
		rest := strings.TrimLeft(s[to:min(to+8, len(s))], `\"'`)
		if !strings.HasPrefix(rest, ";") {
			return from, to
		}
		return from, lineEnd(s, to)
	}
	to := lineEnd(s, v)
	// "Authorization:", the scheme and the token on lines of their own: the token is the
	// next line that holds something.
	if w := strings.TrimRight(s[v:to], " \t"); strings.EqualFold(w, "bearer") || strings.EqualFold(w, "basic") || strings.EqualFold(w, "token") {
		if rest := strings.TrimLeft(s[to:], " \t\r\n"); rest != "" {
			to = lineEnd(s, len(s)-len(rest))
		}
	}
	return v, to
}

func cookieValue(s string, i int, m []int) (int, int) {
	from, to := headerValue(s, i, m)
	if strings.IndexByte(s[from:to], '=') < 0 {
		return to, to
	}
	return from, to
}

// passValue is the value of "pass" or "pwd" at s[i:], when that is a key that holds a
// secret: the whole key, its end after "_", "-" or ".", or a camel-case word of it
// ("dbPass"), so not "bypass" or "compass", and no part of a path. A bare ":" (no space, no
// quote) counts only in "X_PASS:x" and "map[pass:x]", so an image "high-pass:latest" stays.
// What stays besides: "PASS: TestName" of a test run; a bare "pass" with a number of up to
// four digits, true or false (a count of tests); the working directory, a bare "PWD" whose
// value is a path or a shell expression.
func passValue(s string, i int, m []int) (int, int) {
	end := i + m[3]
	no := func() (int, int) { return end, end }
	var prefix byte // what joins the key to the words before it
	switch {
	case i == 0 || glued(s, i):
	case strings.IndexByte("_.-", s[i-1]) >= 0:
		prefix = s[i-1]
	case (s[i-1] >= 'a' && s[i-1] <= 'z' || s[i-1] >= '0' && s[i-1] <= '9') && s[i] == 'P':
		prefix = 'P' // camel case
	case namedPass(s, i, s[i:end]):
		prefix = 'N'
	case isAlnum(s[i-1]):
		return no()
	}
	start := i
	if prefix != 0 {
		for start > 0 && (isAlnum(s[start-1]) || strings.IndexByte("_.-", s[start-1]) >= 0) {
			start--
		}
	}
	if start > 0 && (s[start-1] == '/' || s[start-1] == '\\') && !glued(s, start) && !glued(s, start+1) {
		return no()
	}
	sep := s[i:end]
	if sep[len(sep)-1] == ':' && !strings.ContainsAny(sep, " \t\"'") && end < len(s) && s[end] != '"' && s[end] != '\'' && s[end] != '\\' {
		if prefix != '_' && prefix != 'P' && (start == 0 || s[start-1] != '[') {
			return no()
		}
	}
	// Decided before the value is read, which may be the next key: "PASS: DB_PASS=x".
	if rest := s[i+4 : end]; prefix == 0 && s[i:i+4] == "PASS" && (strings.HasPrefix(rest, ":") || strings.HasPrefix(rest, " :")) {
		return no()
	}
	from, to := valueAt(s, end)
	if from == to || prefix != 0 {
		return from, to
	}
	if strings.EqualFold(s[i:i+3], "pwd") {
		if s[from] == '/' || s[from] == '$' {
			return to, to
		}
		return from, to
	}
	if isCount(strings.TrimRight(s[from:to], ").]}>:")) {
		return to, to
	}
	return from, to
}

// isCount says whether v is true, false or a number of one to four digits.
func isCount(v string) bool {
	if v == "true" || v == "false" {
		return true
	}
	return len(v) >= 1 && len(v) <= 4 && strings.Trim(v, "0123456789") == ""
}

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// asciiLower lowers A to Z only, so every byte keeps its place.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// apply replaces the secrets of this shape in s; low is asciiLower(s).
func (p *shape) apply(s, low string) string {
	hay := s
	if p.fold {
		hay = low
	}
	var at []int // where a word stands
	for _, w := range p.words {
		for from := 0; ; {
			j := strings.Index(hay[from:], w)
			if j < 0 {
				break
			}
			at = append(at, from+j)
			from += j + len(w)
		}
	}
	slices.Sort(at)
	var b strings.Builder
	last, next := 0, 0 // copied up to last; words before next are not tried
	for _, i := range at {
		if i < next {
			continue
		}
		m := p.re.FindStringSubmatchIndex(s[i:])
		if m == nil {
			if p.skipRun {
				for next = i; next < len(s) && (isAlnum(s[next]) || s[next] == '_' || s[next] == '-'); next++ {
				}
			}
			continue
		}
		from, to := i+m[3], i+m[1]
		if p.span != nil {
			from, to = p.span(s, i, m)
		}
		next = to
		if from >= to {
			continue
		}
		b.WriteString(s[last:from])
		b.WriteString(placeholder)
		last = to
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// Exact removes only the known secrets, as they are written. A caller that cleans a text
// before Text does this first, so that the cleaning cannot change a secret out of reach.
func (r *Redactor) Exact(s string) string { return r.exact.String(s) }

// Text removes the known secrets and the secret shapes from s.
func (r *Redactor) Text(s string) string {
	s = r.exact.String(s)
	s = rePEMFull().ReplaceAllString(s, "[redacted PEM block]")
	s = rePEMOpen().ReplaceAllString(s, "[redacted PEM block]")
	if strings.Contains(s, "://") {
		s = reURLPassword().ReplaceAllStringFunc(s, func(u string) string {
			m := reURLPassword().FindStringSubmatch(u)
			if rePort().MatchString(m[2]) {
				return u
			}
			return m[1][:strings.Index(m[1], "://")+3] + placeholder + "@"
		})
		s = reUserinfo().ReplaceAllString(s, "${1}"+placeholder+"@")
	}
	if strings.Contains(s, "@tcp") || strings.Contains(s, "@unix(") || strings.Contains(s, "@udp(") {
		s = reDSN().ReplaceAllString(s, "${1}"+placeholder+"${2}")
	}
	low := asciiLower(s)
	for i := range shapes() {
		if out := shapes()[i].apply(s, low); out != s {
			s, low = out, asciiLower(out)
		}
	}
	return s
}

// ---- the parts ----

// DropInNames lists drop-in file names and the section and directive NAMES in each, never a value.
func DropInNames(ds []DropIn) string {
	if len(ds) == 0 {
		return "No drop-ins.\n"
	}
	sorted := append([]DropIn(nil), ds...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	var b strings.Builder
	for _, d := range sorted {
		fmt.Fprintf(&b, "%s\n", oneLine(d.Name))
		for _, line := range strings.Split(d.Body, "\n") {
			l := strings.TrimSpace(line)
			switch {
			case l == "" || strings.HasPrefix(l, "#") || strings.HasPrefix(l, ";"):
			case strings.HasPrefix(l, "[") && strings.HasSuffix(l, "]") && len(l) <= 64:
				fmt.Fprintf(&b, "  %s\n", oneLine(l))
			default:
				name, _, ok := strings.Cut(l, "=")
				name = strings.TrimSpace(name)
				if ok && directiveRe().MatchString(name) {
					fmt.Fprintf(&b, "    %s= (value not included)\n", name)
				} else {
					b.WriteString("    (a line that is not a directive; not included)\n")
				}
			}
		}
	}
	return b.String()
}

var directiveRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,63}$`)
})

// ServerEnvLine keeps only the SERVERDOCK_FLAGS= line of server.env.
func ServerEnvLine(raw string) string {
	for _, line := range strings.Split(raw, "\n") {
		if strings.HasPrefix(line, "SERVERDOCK_FLAGS=") {
			return strings.TrimRight(line, "\r") + "\n"
		}
	}
	return "No SERVERDOCK_FLAGS= line.\n"
}

// CleanJournal keeps the last MaxJournalLines lines, each cut at 2 KiB, with control
// characters turned into spaces.
func CleanJournal(raw string) string {
	lines := strings.Split(strings.TrimRight(raw, "\n"), "\n")
	if len(lines) > MaxJournalLines {
		lines = lines[len(lines)-MaxJournalLines:]
	}
	var b strings.Builder
	for _, l := range lines {
		if len(l) > maxLineBytes {
			l = l[:maxLineBytes] + " [cut]"
		}
		b.WriteString(strings.Map(func(r rune) rune {
			if r == '\t' || (r >= ' ' && r != 0x7f) {
				return r
			}
			return ' '
		}, l))
		b.WriteByte('\n')
	}
	return b.String()
}

// ListData lists DATA with names, sizes, modes and owners, never contents. It goes through
// os.Root, so a link is listed as a link and never followed. A secret path (SecretPaths) is
// listed as one line and not entered. It stops at ListMaxEntries and ListMaxDepth.
func ListData(r *os.Root, secretPaths []string) string {
	secret := map[string]bool{}
	for _, p := range secretPaths {
		secret[strings.TrimSuffix(p, "/")] = true
	}
	var b strings.Builder
	n := 0
	walkErr := fs.WalkDir(r.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			fmt.Fprintf(&b, "%s: could not be listed\n", oneLine(p))
			return nil
		}
		if p == "." {
			return nil
		}
		if n++; n > ListMaxEntries {
			b.WriteString("[listing stopped: too many entries]\n")
			return fs.SkipAll
		}
		info, ierr := d.Info()
		if ierr != nil {
			fmt.Fprintf(&b, "%s: could not be listed\n", oneLine(p))
			return nil
		}
		uid := -1
		if sys, ok := info.Sys().(*syscall.Stat_t); ok {
			uid = int(sys.Uid)
		}
		note := ""
		top := strings.SplitN(p, "/", 2)[0]
		if secret[p] && d.IsDir() {
			note = " (contents not listed)"
		}
		fmt.Fprintf(&b, "%s %s %d owner %d%s\n", info.Mode(), oneLine(p), info.Size(), uid, note)
		if d.IsDir() {
			if note != "" || secret[top] || strings.Count(p, "/") >= ListMaxDepth-1 {
				if note == "" && strings.Count(p, "/") >= ListMaxDepth-1 && !secret[top] {
					b.WriteString("  (deeper entries not listed)\n")
				}
				return fs.SkipDir
			}
		}
		return nil
	})
	if walkErr != nil && !errors.Is(walkErr, fs.SkipAll) {
		fmt.Fprintf(&b, "[listing stopped: %s]\n", oneLine(walkErr.Error()))
	}
	return b.String()
}

// Create opens the output file for writing: new (O_EXCL), never through a link (O_NOFOLLOW),
// mode 0600.
func Create(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
}
