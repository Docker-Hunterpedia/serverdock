package lockfile

import (
	"bufio"
	"io"
	"net/url"
	"regexp"
	"strings"
	"sync"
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

// requirements is not a lock file: only the lines with "==" count. With another package
// source in it, nothing is sent at all, and the address is never kept: it may hold a
// password. Where pip's joining of lines could be read two ways, every line is also looked
// at by itself.
func requirements(r io.Reader, out *found) error {
	logical := ""
	first, other := true, false
	one := func(line string) error {
		line = strings.TrimSpace(comment(line))
		if line == "" || line[0] == '#' {
			return nil
		}
		if otherSource(line) {
			other = true
			return nil
		}
		line, _, _ = strings.Cut(line, " --hash")
		m := pinned().FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			if !strings.HasPrefix(line, "--") || strings.HasPrefix(line, "--requirement") || strings.HasPrefix(line, "--constraint") || strings.HasPrefix(line, "--ed") {
				out.leftOut++
			}
			return nil
		}
		return out.add(Package{Ecosystem: PyPI, Name: PyPIName(m[1]), Version: m[3]})
	}
	err := eachLine(r, func(line string) error {
		if first {
			line, first = strings.TrimPrefix(line, "\ufeff"), false // Windows editors write it
		}
		// A comment is never continued, and ends the line before it.
		isComment := strings.HasPrefix(strings.TrimSpace(line), "#")
		if !isComment && otherSource(strings.TrimSuffix(strings.TrimSpace(comment(line)), `\`)) {
			other = true
		}
		if v, ok := strings.CutSuffix(line, `\`); ok && !isComment {
			if len(logical)+len(v) > maxLine {
				return ErrForm
			}
			logical += v + " "
			return nil
		}
		if isComment {
			line = ""
		}
		line, logical = logical+line, ""
		return one(line)
	})
	if err == nil && logical != "" {
		err = one(logical) // the file ends in a continued line
	}
	if err == nil && other {
		out.list = nil
		err = ErrOtherSource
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
		f := strings.Fields(line)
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
			module = unquote(f[0])
		case verb == "require" && len(f) == 2:
			if len(required) >= 4*MaxPackages {
				return ErrTooMany
			}
			required = append(required, Package{Ecosystem: Go, Name: unquote(f[0]), Version: strings.TrimPrefix(f[1], "v")})
		case verb == "replace" && len(f) > 0:
			replaced[unquote(f[0])] = true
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
