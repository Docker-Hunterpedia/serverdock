package vuln

import (
	"bufio"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/debver"
)

// Package is one installed binary package.
type Package struct {
	Name, Version         string
	Source, SourceVersion string
}

// stanzas reads the "Key: value" paragraphs of dpkg's and apt's files and gives the wanted
// keys of each. Continuation lines are skipped; a line beyond 1 MiB ends the reading.
func stanzas(r io.Reader, keys []string, fn func(v []string)) error {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 64<<10), maxToken)
	v := make([]string, len(keys))
	full := false
	end := func() {
		if full {
			fn(v)
			clear(v)
			full = false
		}
	}
	for s.Scan() {
		line := s.Bytes()
		if len(line) == 0 {
			end()
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			continue
		}
		for i, k := range keys {
			if len(line) > len(k)+1 && line[len(k)] == ':' && string(line[:len(k)]) == k {
				v[i] = strings.TrimSpace(string(line[len(k)+1:]))
				full = true
				break
			}
		}
	}
	end()
	return s.Err()
}

// ReadStatus reads dpkg's status file: the packages that are installed (held ones too,
// and ones whose setup did not finish: their files are there), with the source each was
// built from.
func ReadStatus(r io.Reader) ([]Package, error) {
	lr := &io.LimitedReader{R: r, N: maxStatus + 1}
	var out []Package
	err := stanzas(lr, []string{"Package", "Status", "Version", "Source"}, func(v []string) {
		f := strings.Fields(v[1])
		if len(f) != 3 || !onDisk[f[2]] || v[0] == "" || v[2] == "" || len(out) >= maxPackages {
			return
		}
		p := Package{Name: v[0], Version: v[2], Source: v[0], SourceVersion: v[2]}
		if src, rest, ok := strings.Cut(v[3], " "); v[3] != "" {
			p.Source = src
			if ok {
				p.SourceVersion = strings.Trim(rest, "()")
			}
		}
		out = append(out, p)
	})
	if err == nil && lr.N <= 0 {
		err = ErrTooBig
	}
	return out, err
}

// onDisk are dpkg's states of a package whose files are unpacked.
var onDisk = map[string]bool{"installed": true, "half-configured": true, "triggers-pending": true, "triggers-awaited": true}

// Newest is the newest installed version among names that begin with prefix, without them "".
func newest(pkgs []Package, match func(Package) bool) string {
	v := ""
	for _, p := range pkgs {
		if match(p) && (v == "" || debver.Less(v, p.Version)) {
			v = p.Version
		}
	}
	return v
}

// otherRepositories says which installed packages came from a repository that is not the
// distribution's own, by apt's lists: each list's Release file names its origin. ok is
// false when the lists cannot say (none found, or a form that is not read).
func otherRepositories(dir string, pkgs []Package) (names map[string]bool, ok bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, false
	}
	// A repository often lists only its newest version, so a package is another
	// repository's by its name, unless the distribution's own lists have the installed
	// version.
	installed := make(map[string]string, len(pkgs))
	for _, p := range pkgs {
		installed[p.Name] = p.Version
	}
	var others []string // prefixes of the other repositories' lists
	seen := false
	for _, e := range entries {
		n := e.Name()
		prefix, is := strings.CutSuffix(n, "_InRelease")
		if !is {
			prefix, is = strings.CutSuffix(n, "_Release")
		}
		if !is {
			continue
		}
		origin := ""
		f, err := os.Open(filepath.Join(dir, n))
		if err != nil {
			return nil, false
		}
		s := bufio.NewScanner(io.LimitReader(f, 64<<10))
		for s.Scan() {
			if v, ok := strings.CutPrefix(s.Text(), "Origin:"); ok {
				origin = strings.TrimSpace(v)
				break
			}
		}
		_ = f.Close()
		seen = true
		// Ubuntu Pro's two origins are Canonical's own.
		if o := strings.ToLower(origin); o != "ubuntu" && o != "ubuntuesm" && o != "ubuntuesmapps" && !strings.HasPrefix(o, "debian") {
			others = append(others, prefix+"_")
		}
	}
	if !seen {
		return nil, false
	}
	names = map[string]bool{}
	if len(others) == 0 {
		return names, true
	}
	complete := true
	// read gives fn the packages of the lists that are, or are not, another repository's.
	read := func(other bool, fn func(name, version string)) bool {
		for _, e := range entries {
			n := e.Name()
			if !strings.Contains(n, "_Packages") || hasPrefix(others, n) != other {
				continue
			}
			f, err := os.Open(filepath.Join(dir, n))
			if err != nil {
				return false
			}
			var r io.Reader = f
			switch {
			case strings.HasSuffix(n, ".gz"):
				z, err := gzip.NewReader(f)
				if err != nil {
					_ = f.Close()
					return false
				}
				r = z
			case !strings.HasSuffix(n, "_Packages"):
				complete = false
			}
			err = stanzas(io.LimitReader(r, maxList), []string{"Package", "Version"}, func(v []string) { fn(v[0], v[1]) })
			_ = f.Close()
			if err != nil {
				complete = false
			}
		}
		return true
	}
	if !read(true, func(name, _ string) {
		if _, ok := installed[name]; ok {
			names[name] = true
		}
	}) {
		return names, false
	}
	if len(names) > 0 && !read(false, func(name, version string) {
		if names[name] && installed[name] == version {
			delete(names, name)
		}
	}) {
		return names, false
	}
	return names, complete
}

func hasPrefix(prefixes []string, s string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
