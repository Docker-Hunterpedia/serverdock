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
	"sort"
	"strings"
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
	b.WriteString("Authorization and Bearer values, PEM blocks, ServerDock tokens, token=, password= and secret= values).\n")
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
	rePEMFull  = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]+-----[\s\S]*?-----END [A-Z0-9 ]+-----`)
	rePEMOpen  = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]+-----[\s\S]*`)
	reUserinfo = regexp.MustCompile(`(://)[^\s/@"'<>]+@`)
	reAuth     = regexp.MustCompile(`(?i)(authorization["']?\s*[:=]\s*["']?)(?:(?:bearer|basic|token)\s+)?[^\s"',;]+`)
	reBearer   = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	reSDToken  = regexp.MustCompile(`\bsd_[A-Za-z0-9_-]{6,}`)
	reKeyValue = regexp.MustCompile(`(?i)([a-z0-9_.-]*(?:token|password|passwd|secret|api[_-]?key))(["']?\s*[:=]\s*["']?)[^\s"',;&]+`)
)

// Text removes the known secrets and the secret shapes from s.
func (r *Redactor) Text(s string) string {
	s = r.exact.String(s)
	s = rePEMFull.ReplaceAllString(s, "[redacted PEM block]")
	s = rePEMOpen.ReplaceAllString(s, "[redacted PEM block]")
	s = reUserinfo.ReplaceAllString(s, "${1}"+placeholder+"@")
	s = reAuth.ReplaceAllString(s, "${1}"+placeholder)
	s = reBearer.ReplaceAllString(s, "${1} "+placeholder)
	s = reSDToken.ReplaceAllString(s, placeholder)
	s = reKeyValue.ReplaceAllString(s, "${1}${2}"+placeholder)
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
				if ok && directiveRe.MatchString(name) {
					fmt.Fprintf(&b, "    %s= (value not included)\n", name)
				} else {
					b.WriteString("    (a line that is not a directive; not included)\n")
				}
			}
		}
	}
	return b.String()
}

var directiveRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,63}$`)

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
		if secret[top] && p == top && d.IsDir() {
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
