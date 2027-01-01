package lockfile

import (
	"bufio"
	"errors"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// eachLine gives each line without its end; a longer one than maxLine ends the reading.
func eachLine(r io.Reader, fn func(string) error) error {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 4<<10), maxLine)
	for s.Scan() {
		if err := fn(strings.TrimSuffix(s.Text(), "\r")); err != nil {
			return err
		}
	}
	if s.Err() != nil {
		return ErrForm
	}
	return nil
}

func unquote(s string) string { return strings.Trim(strings.TrimSpace(s), `"'`) }

// goWord is a path as go.mod writes it: quoted, with Go's escapes, or plain.
func goWord(s string) string {
	if v, err := strconv.Unquote(s); err == nil {
		return v
	}
	return unquote(s)
}

// splitAt splits "name@version" at the last "@" that is not the scope's.
func splitAt(s string) (name, rest string, ok bool) {
	if len(s) < 2 {
		return "", "", false
	}
	i := strings.IndexByte(s[1:], '@')
	if i < 0 {
		return "", "", false
	}
	return s[:i+1], s[i+2:], true
}

// pnpmLock reads the keys of the "packages:" section: "/name/1.0.0" (format 5),
// "/name@1.0.0" (6) and "name@1.0.0" (9), each with an optional list of peers after it.
func pnpmLock(r io.Reader, out *found) error {
	in, seen, version := false, false, ""
	var cur *Package
	proved, other, open := false, false, false // open: in a "resolution:" of several lines
	flush := func() error {
		// The marks end with their entry, also with one whose key was not read.
		p0, public := cur, proved && !other
		cur, proved, other, open = nil, false, false, false
		if p0 == nil {
			return nil
		}
		p := *p0
		if !public {
			out.leftOut++
			return nil
		}
		return out.add(p)
	}
	// integrity: one "integrity: x" and nothing else.
	integrity := func(s string) bool {
		v, ok := strings.CutPrefix(s, "integrity: ")
		return ok && v != "" && !strings.ContainsAny(v, ",{} ")
	}
	err := eachLine(r, func(line string) error {
		if v, ok := strings.CutPrefix(line, "lockfileVersion:"); ok {
			version = unquote(v)
		}
		if line != "" && line[0] != ' ' {
			in = line == "packages:"
			seen = seen || in
			return flush()
		}
		if !in {
			return nil
		}
		// A very long key is written over several lines; it is not read.
		if strings.HasPrefix(line, "  ? ") {
			err := flush()
			out.leftOut++
			return err
		}
		if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") && strings.HasSuffix(line, ":") {
			if err := flush(); err != nil {
				return err
			}
			key := unquote(strings.TrimSuffix(strings.TrimSpace(line), ":"))
			key = strings.TrimPrefix(key, "/")
			key, _, _ = strings.Cut(key, "(")
			var name, v string
			if strings.HasPrefix(version, "5") {
				i := strings.LastIndexByte(key, '/')
				if i < 0 {
					out.leftOut++
					return nil
				}
				name = key[:i]
				v, _, _ = strings.Cut(key[i+1:], "_")
			} else {
				var ok bool
				if name, v, ok = splitAt(key); !ok {
					out.leftOut++
					return nil
				}
			}
			cur = &Package{Ecosystem: NPM, Name: name, Version: v}
			return nil
		}
		t := strings.TrimSpace(line)
		if open && strings.HasPrefix(line, "      ") {
			if integrity(t) {
				proved = true
			} else {
				other = true
			}
			return nil
		}
		open = false
		switch {
		case t == "dev: true" && cur != nil:
			cur.Dev = true
		case t == "resolution:":
			open = true
		case strings.HasPrefix(t, "resolution:"):
			v, ok := strings.CutPrefix(t, "resolution: {")
			v, closed := strings.CutSuffix(v, "}")
			if ok && closed && integrity(v) {
				proved = true
			} else {
				other = true
			}
		// An address or a repository instead of the registry.
		case strings.HasPrefix(t, "tarball:"), strings.HasPrefix(t, "repo:"):
			other = true
		}
		return nil
	})
	if err == nil {
		err = flush()
	}
	if err == nil && !seen && version == "" {
		err = ErrForm
	}
	return err
}

// yarnLock reads both formats: the classic one (version "x", resolved "url") and the newer
// YAML one (version: x, resolution: "name@npm:x").
func yarnLock(r io.Reader, out *found) error {
	var name, version, resolved, resolution string
	seen := false
	flush := func() error {
		n, v, res, from := name, version, resolved, resolution
		name, version, resolved, resolution = "", "", "", ""
		switch {
		case n == "":
			return nil
		case from != "":
			// After "::" Yarn records where it got the package from instead of the usual
			// place. Only the public registry's address is taken.
			from, extra, more := strings.Cut(from, "::")
			if address, ok := strings.CutPrefix(extra, "__archiveUrl="); more {
				decoded, err := url.QueryUnescape(address)
				if !ok || err != nil || strings.Contains(address, "&") || !publicNPM(decoded) {
					out.leftOut++
					return nil
				}
			}
			i := strings.Index(from, "@npm:")
			if i < 1 {
				out.leftOut++ // a folder of the repository, a patch, a Git address
				return nil
			}
			n = from[:i]
		case !publicNPM(res):
			out.leftOut++
			return nil
		}
		return out.add(Package{Ecosystem: NPM, Name: n, Version: v})
	}
	err := eachLine(r, func(line string) error {
		switch {
		case line == "" || line[0] == '#':
			return nil
		case line[0] != ' ':
			if err := flush(); err != nil {
				return err
			}
			if line == "__metadata:" {
				seen = true
				return nil
			}
			first, _, _ := strings.Cut(strings.TrimSuffix(line, ":"), ",")
			n, rest, ok := splitAt(unquote(first))
			if !ok {
				return ErrForm
			}
			seen = true
			// An alias is its target; a Git or file address is not the registry's.
			if alias, ok := strings.CutPrefix(rest, "npm:"); ok {
				if target, _, has := splitAt(alias); has {
					n = target
				}
			}
			name = n
			if strings.Contains(rest, "://") || strings.HasPrefix(rest, "file:") || strings.HasPrefix(rest, "link:") {
				name = ""
				out.leftOut++
			}
		case strings.HasPrefix(line, "  version"):
			version = unquote(strings.TrimPrefix(strings.TrimPrefix(line, "  version"), ":"))
		case strings.HasPrefix(line, "  resolved "):
			resolved = unquote(strings.TrimPrefix(line, "  resolved "))
			resolved, _, _ = strings.Cut(resolved, "#")
		case strings.HasPrefix(line, "  resolution:"):
			resolution = unquote(strings.TrimPrefix(line, "  resolution:"))
		}
		return nil
	})
	if err == nil {
		err = flush()
	}
	if err == nil && !seen {
		err = ErrForm
	}
	return err
}

// PyPIName is a name in PyPI's normal form.
func PyPIName(s string) string {
	var b strings.Builder
	dash := false
	for _, c := range strings.ToLower(s) {
		if c == '-' || c == '_' || c == '.' {
			dash = true
			continue
		}
		if dash && b.Len() > 0 {
			b.WriteByte('-')
		}
		dash = false
		b.WriteRune(c)
	}
	return b.String()
}

// tomlLock takes the lines of each [[package]] that are needed, and nothing else of TOML.
func tomlLock(file string, r io.Reader, out *found) error {
	eco := PyPI
	if file == "Cargo.lock" {
		eco = Cargo
	}
	var name, version, source, table string
	var kind, address string // poetry's [package.source]
	dev, seen := false, false
	flush := func() error {
		n, v, src, k, a, d := name, version, source, kind, address, dev
		name, version, source, kind, address, dev = "", "", "", "", "", false
		if n == "" {
			return nil
		}
		public := true
		switch file {
		case "Cargo.lock": // without a source it is a folder of the repository
			public = src == `"registry+https://github.com/rust-lang/crates.io-index"` || src == `"sparse+https://index.crates.io/"`
		case "uv.lock":
			public = strings.Contains(src, `registry = "https://pypi.org/simple"`)
		case "poetry.lock":
			public = k == "" || k == "legacy" && strings.HasPrefix(a, "https://pypi.org/")
		}
		if !public {
			out.leftOut++
			return nil
		}
		if eco == PyPI {
			n = PyPIName(n)
		}
		return out.add(Package{Ecosystem: eco, Name: n, Version: v, Dev: d})
	}
	err := eachLine(r, func(line string) error {
		if strings.HasPrefix(line, "[") {
			table = strings.TrimSpace(line)
			if table == "[[package]]" {
				seen = true
				return flush()
			}
			if !strings.HasPrefix(table, "[package.") && !strings.HasPrefix(table, "[[package.") {
				table = ""
				return flush()
			}
			return nil
		}
		key, value, ok := strings.Cut(line, " = ")
		if !ok || table == "" {
			return nil
		}
		switch {
		case table == "[[package]]" && key == "name":
			name = unquote(value)
		case table == "[[package]]" && key == "version":
			version = unquote(value)
		case table == "[[package]]" && key == "source":
			source = value
		case table == "[[package]]" && key == "category":
			dev = unquote(value) == "dev"
		case table == "[package.source]" && key == "type":
			kind = unquote(value)
		case table == "[package.source]" && key == "url":
			address = unquote(value)
		}
		return nil
	})
	if err == nil {
		err = flush()
	}
	// A lock file of a project without dependencies still says what it is.
	if err == nil && !seen {
		err = ErrForm
	}
	return err
}

var pinned = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*)\s*(\[[A-Za-z0-9._,\s-]*\])?\s*==\s*([A-Za-z0-9.+_!-]+)\s*(;.*)?$`)
})

// otherSource: a line with an option that may name a package source other than PyPI's.
// pip takes several options on a line and shortened names, so every word is looked at, and
// what is not exactly PyPI's index counts as another source.
func otherSource(line string) bool {
	words := strings.Fields(line)
	for i, w := range words {
		if !strings.HasPrefix(w, "-") || strings.HasPrefix(w, "--ed") {
			continue
		}
		name, value, has := strings.Cut(w, "=")
		switch {
		case name == "--no-index":
			return true
		case strings.HasPrefix(name, "--tr"): // a host to trust is written for a private index
			if !has && i+1 < len(words) {
				value = words[i+1]
			}
			if value != "pypi.org" && value != "files.pythonhosted.org" && value != "pypi.python.org" {
				return true
			}
			continue
		case strings.HasPrefix(name, "--i"), strings.HasPrefix(name, "--e"), strings.HasPrefix(name, "--f"):
		case strings.HasPrefix(w, "-i"), strings.HasPrefix(w, "-f"): // also "-ihttps://..."
			value, has = w[2:], len(w) > 2
		default:
			continue
		}
		if !has && i+1 < len(words) {
			value = words[i+1]
		}
		if strings.TrimSuffix(value, "/") != "https://pypi.org/simple" {
			return true
		}
	}
	return false
}

// comment cuts what follows a "#" after a space, as pip does.
func comment(line string) string {
	for i := 1; i < len(line); i++ {
		if line[i] == '#' && (line[i-1] == ' ' || line[i-1] == '\t') {
			return line[:i]
		}
	}
	return line
}

// The forms of a requirements.txt that are read. Anything else could be read by pip in a
// way this reader does not know, so it makes the whole file unreadable.
type forms struct {
	// hash: the line pip-compile writes below a requirement it continued.
	hash,
	// other: a requirement without one exact version, an address or a folder.
	other,
	coding *regexp.Regexp
}

var requirementForms = sync.OnceValue(func() forms {
	const extras = `(\[[A-Za-z0-9._, -]*\])?`
	const version = `\s*(===|==|~=|!=|<=|>=|<|>)\s*[A-Za-z0-9.*+_!-]+`
	const marker = `(\s*;[^\\]*)?`
	const address = `([a-z]+\+)?[a-z]+://[^\s"'\\]+`
	return forms{
		hash: regexp.MustCompile(`^--hash=[a-z0-9]+:[0-9a-fA-F]+(\s+--hash=[a-z0-9]+:[0-9a-fA-F]+)*$`),
		other: regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*\s*` + extras + `(` + version + `(\s*,` + version + `)*)?` + marker +
			`|([A-Za-z0-9][A-Za-z0-9._-]*\s*` + extras + `\s*@\s*)?` + address + marker +
			`|\.{0,2}/[^\s"'\\]*` + marker + `|\.` + extras + `)$`),
		coding: regexp.MustCompile(`^[ \t\f]*#.*?coding[:=][ \t]*([-_.A-Za-z0-9]+)`),
	}
})

// oneByteLines: every line ends in "\n" or "\r\n" for pip too. pip ends one at each
// character Python's splitlines knows, and reads the file in the encoding a comment names.
func oneByteLines(line string, top bool) bool {
	if !utf8.ValidString(line) {
		return false
	}
	for _, c := range line {
		if c != '\t' && unicode.IsControl(c) || c == '\u2028' || c == '\u2029' {
			return false
		}
	}
	if m := requirementForms().coding.FindStringSubmatch(line); top && m != nil {
		switch strings.ReplaceAll(strings.ToLower(m[1]), "_", "-") {
		case "utf-8", "utf8", "us-ascii", "ascii":
		default:
			return false
		}
	}
	return true
}

// optionLine reads a line of options. leftOut: it names more requirements, which are not
// read. ok: every option and value is one that is known to name no other source.
func optionLine(words []string) (leftOut, ok bool) {
	for i := 0; i < len(words); i++ {
		w := words[i]
		name, value, has := strings.Cut(w, "=")
		if len(w) > 2 && w[0] == '-' && w[1] != '-' { // "-rfile.txt"
			name, value, has = w[:2], w[2:], true
		}
		switch name {
		case "--pre", "--prefer-binary", "--require-hashes":
			if has {
				return false, false
			}
			continue
		case "-r", "-c", "-e", "--requirement", "--constraint", "--editable":
			leftOut = true
		case "-i", "--index-url", "--extra-index-url", "--no-binary", "--only-binary", "--trusted-host", "--use-feature":
		default:
			return false, false
		}
		if !has {
			if i++; i == len(words) || strings.HasPrefix(words[i], "-") {
				return false, false
			}
			value = words[i]
		}
		if strings.ContainsAny(value, `"'\$`) {
			return false, false
		}
		if (name == "-i" || strings.HasSuffix(name, "index-url")) && strings.TrimSuffix(value, "/") != "https://pypi.org/simple" {
			return false, false
		}
	}
	return leftOut, true
}

// requirements is not a lock file: only the lines with "==" count. With another package
// source in it, or with anything outside the forms below, nothing is sent at all. The
// address of a source is never kept: it may hold a password.
func requirements(r io.Reader, out *found) error {
	f := requirementForms()
	n, continued, other, unsafe := 0, false, false, false
	err := eachLine(r, func(line string) error {
		if n++; n == 1 {
			line = strings.TrimPrefix(line, "\ufeff") // Windows editors write it
		}
		if !oneByteLines(line, n <= 2) {
			unsafe = true
		}
		whole := strings.Trim(line, " \t")
		// A comment is never continued, and ends the line before it.
		if whole == "" || whole[0] == '#' {
			continued = false
			return nil
		}
		code := strings.TrimRight(comment(whole), " \t")
		commented := len(code) != len(strings.TrimRight(whole, " \t"))
		// A continued line ends in a space and "\", and has no comment.
		next := false
		if v, ok := strings.CutSuffix(line, `\`); ok && !commented && (strings.HasSuffix(v, " ") || strings.HasSuffix(v, "\t")) {
			code, next = strings.TrimRight(strings.TrimSuffix(code, `\`), " \t"), true
		}
		if otherSource(code) {
			other = true
			return nil
		}
		for _, c := range code {
			if c > unicode.MaxASCII {
				unsafe = true
			}
		}
		if continued { // only the checksums of the requirement above
			continued = next
			unsafe = unsafe || !f.hash.MatchString(code)
			return nil
		}
		continued = next
		if strings.HasPrefix(code, "-") {
			leftOut, ok := optionLine(strings.Fields(code))
			unsafe = unsafe || !ok || next
			if leftOut {
				out.leftOut++
			}
			return nil
		}
		// The checksums may stand on the line of the requirement.
		if i := strings.Index(code, " --hash="); i >= 0 {
			unsafe = unsafe || !f.hash.MatchString(code[i+1:])
			code = strings.TrimRight(code[:i], " \t")
		}
		// pip reads an option wherever a word begins with "-".
		for _, w := range strings.Split(code, " ") {
			if strings.HasPrefix(w, "-") {
				unsafe = true
			}
		}
		if m := pinned().FindStringSubmatch(code); m != nil {
			return out.add(Package{Ecosystem: PyPI, Name: PyPIName(m[1]), Version: m[3]})
		}
		if !f.other.MatchString(code) {
			unsafe = true
		}
		out.leftOut++
		return nil
	})
	switch {
	case err != nil:
	case other:
		err = ErrOtherSource
	case unsafe:
		err = ErrUnsafe
	}
	if errors.Is(err, ErrOtherSource) || errors.Is(err, ErrUnsafe) {
		out.list = nil
	}
	return err
}

// goMod reads the required modules. Not sent: the file's own module, modules under the
// owner of the app's repository, and replaced ones.
func goMod(r io.Reader, out *found, owner string) error {
	block, module := "", ""
	var required []Package
	replaced := map[string]bool{}
	err := eachLine(r, func(line string) error {
		line, _, _ = strings.Cut(line, "//")
		f := strings.Fields(strings.ReplaceAll(line, "(", " ( ")) // also "replace("
		if len(f) == 0 {
			return nil
		}
		verb := block
		switch {
		case block != "" && f[0] == ")":
			block = ""
			return nil
		case block == "" && len(f) == 2 && f[1] == "(":
			block = f[0]
			return nil
		case block == "":
			verb, f = f[0], f[1:]
		}
		switch {
		case verb == "module" && len(f) == 1:
			module = goWord(f[0])
		case verb == "require" && len(f) == 2:
			if len(required) >= 4*MaxPackages {
				return ErrTooMany
			}
			required = append(required, Package{Ecosystem: Go, Name: goWord(f[0]), Version: strings.TrimPrefix(f[1], "v")})
		case verb == "replace" && len(f) > 0:
			replaced[goWord(f[0])] = true
		}
		return nil
	})
	if err != nil {
		return err
	}
	if module == "" {
		return ErrForm
	}
	under := func(name, prefix string) bool {
		return prefix != "" && (strings.EqualFold(name, prefix) || len(name) > len(prefix) && strings.EqualFold(name[:len(prefix)+1], prefix+"/"))
	}
	for _, p := range required {
		if under(p.Name, module) || under(p.Name, owner) || replaced[p.Name] {
			out.leftOut++
			continue
		}
		if err := out.add(p); err != nil {
			return err
		}
	}
	return nil
}
