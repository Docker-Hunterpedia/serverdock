// Package lockfile reads the lock files of a repository for the dependency check (plan
// 0061, D3 and D4): names and versions only. Whoever can push writes these files, so they
// are parsed only in a short-lived child process, with limits, and TOML files are never
// given to a TOML library (deeply nested arrays overflow its stack, which ends the
// process): small line readers take the lines that are needed.
//
// Every name and version passes one strict check before it leaves the reader. What does
// not pass is counted and never sent, stored or shown: some files put an address, with a
// password, where a version belongs.
//
// Nothing here runs at load.
package lockfile

import (
	"cmp"
	"errors"
	"io"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
)

// The ecosystems, in OSV's words.
const (
	NPM       = "npm"
	PyPI      = "PyPI"
	Cargo     = "crates.io"
	Packagist = "Packagist"
	Go        = "Go"
)

// The limits.
const (
	MaxPackages = 5000
	maxLine     = 64 << 10
	maxFile     = 8 << 20
)

// Names are the files that are read, in the order of preference within an ecosystem.
var Names = []string{"package-lock.json", "pnpm-lock.yaml", "yarn.lock", "composer.lock", "uv.lock", "poetry.lock", "requirements.txt", "Cargo.lock", "go.mod", "Gemfile.lock"}

var ecosystemOf = map[string]string{"package-lock.json": NPM, "pnpm-lock.yaml": NPM, "yarn.lock": NPM, "composer.lock": Packagist,
	"uv.lock": PyPI, "poetry.lock": PyPI, "requirements.txt": PyPI, "Cargo.lock": Cargo, "go.mod": Go, "Gemfile.lock": "Ruby"}

// Package is one dependency.
type Package struct {
	Ecosystem string `json:"e"`
	Name      string `json:"n"`
	Version   string `json:"v"`
	Dev       bool   `json:"d,omitempty"` // only for development, when the file says so
}

// Why a file gives no packages. Fixed words: they never quote the file.
var (
	ErrForm        = errors.New("could not be read")
	ErrOldNPM      = errors.New("made by an old npm; not read")
	ErrTooMany     = errors.New("too large")
	ErrOtherSource = errors.New("uses another package source")
	ErrNotYet      = errors.New("not read yet")
	ErrUnsafe      = errors.New("cannot read this file safely")
)

type found struct {
	list    []Package
	leftOut int
}

var patterns = sync.OnceValue(func() map[string]*regexp.Regexp {
	return map[string]*regexp.Regexp{
		NPM:       regexp.MustCompile(`^(@[A-Za-z0-9~-][A-Za-z0-9._~-]*/)?[A-Za-z0-9~_-][A-Za-z0-9._~-]*$`),
		PyPI:      regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`),
		Cargo:     regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`),
		Packagist: regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*/[a-z0-9][a-z0-9_.-]*$`),
		Go:        regexp.MustCompile(`^[a-z0-9][a-z0-9-]*(\.[a-z0-9-]+)+(/[A-Za-z0-9._~-]+)*$`),
		"version": regexp.MustCompile(`^[A-Za-z0-9.+_~!-]{1,128}$`),
	}
})

// ValidName reports whether name may be sent for the ecosystem.
func ValidName(ecosystem, name string) bool {
	re := patterns()[ecosystem]
	return re != nil && len(name) <= 256 && re.MatchString(name)
}

// ValidVersion reports whether v is a version: no "/", ":", "@" or space, so no address.
func ValidVersion(v string) bool { return patterns()["version"].MatchString(v) }

// add takes a package that passes the check, and counts one that does not.
func (f *found) add(p Package) error {
	if !ValidName(p.Ecosystem, p.Name) || !ValidVersion(p.Version) {
		f.leftOut++
		return nil
	}
	if len(f.list) >= 4*MaxPackages {
		return ErrTooMany
	}
	f.list = append(f.list, p)
	return nil
}

// unique sorts and joins equal entries: a package used in production is not "only for
// development".
func (f *found) unique() error {
	sort.Slice(f.list, func(i, j int) bool {
		a, b := f.list[i], f.list[j]
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.Version, b.Version), boolOrder(a.Dev, b.Dev)) < 0
	})
	f.list = slices.CompactFunc(f.list, func(a, b Package) bool { return a.Name == b.Name && a.Version == b.Version })
	if len(f.list) > MaxPackages {
		return ErrTooMany
	}
	return nil
}

func boolOrder(a, b bool) int {
	switch {
	case a == b:
		return 0
	case b:
		return -1
	}
	return 1
}

// File is one file to read.
type File struct {
	Name string `json:"name"`
	Root bool   `json:"root,omitempty"`
	Path string `json:"path"`
	Why  string `json:"why,omitempty"` // why the builder did not take it
}

// Read is what was made of one file.
type Read struct {
	Name     string `json:"name"`
	Packages int    `json:"packages"`
	Why      string `json:"why,omitempty"`
}

// Task is what the panel asks the child.
type Task struct {
	Files []File `json:"files"`
	// Owner is "host/owner" of the app's repository: Go modules under it are not sent.
	Owner string `json:"owner"`
}

// Answer is what the child says.
type Answer struct {
	Files     []Read    `json:"files"`
	Packages  []Package `json:"packages"`
	LeftOut   int       `json:"left_out"`
	WholeRepo bool      `json:"whole_repo,omitempty"`
}

// Run reads the files of the app's folder, or without any there those of the root: one for
// each ecosystem.
func Run(t Task) Answer {
	a := Answer{Files: []Read{}, Packages: []Package{}}
	app := slices.ContainsFunc(t.Files, func(f File) bool { return !f.Root })
	a.WholeRepo = !app && len(t.Files) > 0
	done := map[string]bool{}
	for _, name := range Names {
		i := slices.IndexFunc(t.Files, func(f File) bool { return f.Name == name && f.Root != app })
		if i < 0 || done[ecosystemOf[name]] {
			continue
		}
		done[ecosystemOf[name]] = true
		f := t.Files[i]
		r := Read{Name: name, Why: f.Why}
		if f.Why == "" && name == "Gemfile.lock" {
			r.Why = ErrNotYet.Error()
		} else if f.Why == "" {
			got, err := readFile(name, f.Path, t.Owner)
			if err == nil {
				err = got.unique()
			}
			switch {
			case err == nil && len(a.Packages)+len(got.list) > MaxPackages:
				r.Why = ErrTooMany.Error()
			case err == nil:
				r.Packages = len(got.list)
				a.Packages = append(a.Packages, got.list...)
				a.LeftOut += got.leftOut
			default:
				r.Why = ErrForm.Error()
				for _, known := range []error{ErrOldNPM, ErrTooMany, ErrOtherSource, ErrUnsafe} {
					if errors.Is(err, known) {
						r.Why = known.Error()
					}
				}
			}
		}
		a.Files = append(a.Files, r)
	}
	return a
}

func readFile(name, path, owner string) (*found, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return Parse(name, io.LimitReader(f, maxFile), owner)
}

// Parse reads one file by its name.
func Parse(name string, r io.Reader, owner string) (*found, error) {
	out := &found{}
	var err error
	switch name {
	case "package-lock.json":
		err = npmLock(r, out)
	case "pnpm-lock.yaml":
		err = pnpmLock(r, out)
	case "yarn.lock":
		err = yarnLock(r, out)
	case "composer.lock":
		err = composerLock(r, out)
	case "uv.lock", "poetry.lock", "Cargo.lock":
		err = tomlLock(name, r, out)
	case "requirements.txt":
		err = requirements(r, out)
	case "go.mod":
		err = goMod(r, out, owner)
	default:
		err = ErrForm
	}
	return out, err
}
