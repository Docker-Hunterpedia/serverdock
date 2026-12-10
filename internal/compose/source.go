package compose

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Source is where a stack's file comes from (plan 0008 D7). Phase 1 has only an
// inline (pasted or uploaded) file, which can reference no other file. M5 (git) adds a
// checkout: DirSource is that hook, and every file it opens passes InsideDir.
type Source interface {
	// File returns the Compose file itself.
	File() ([]byte, error)
	// Open returns a file the Compose file references (env_file), by the path written
	// in the file. A source without a directory refuses every reference.
	Open(ref string) ([]byte, error)
	// HasDir reports whether references can be opened at all.
	HasDir() bool
}

// MaxFile bounds the Compose file and every file it references.
const MaxFile = 64 << 10

// ErrNoDirectory is the refusal of a file reference from an inline source.
var ErrNoDirectory = errors.New("this stack was pasted or uploaded, so it has no project directory: files it names cannot be read (git sources arrive with M5)")

// Inline is a pasted or uploaded file.
type Inline []byte

// File implements Source.
func (s Inline) File() ([]byte, error) {
	if len(s) > MaxFile {
		return nil, fmt.Errorf("the Compose file is over %d KiB", MaxFile>>10)
	}
	return []byte(s), nil
}

// Open implements Source: an inline file has no directory.
func (Inline) Open(string) ([]byte, error) { return nil, ErrNoDirectory }

// HasDir implements Source.
func (Inline) HasDir() bool { return false }

// DirSource is a Compose file inside a project directory (the hook for git-sourced
// stacks; M5 wires a checkout to it). Name is the file's path relative to Root.
type DirSource struct {
	Root string
	Name string
}

// File implements Source.
func (s DirSource) File() ([]byte, error) { return s.Open(s.Name) }

// HasDir implements Source.
func (DirSource) HasDir() bool { return true }

// Open implements Source: the reference must resolve inside Root (InsideDir).
func (s DirSource) Open(ref string) ([]byte, error) {
	p, err := InsideDir(s.Root, ref)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read", clip(ref, 80))
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxFile+1))
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read", clip(ref, 80))
	}
	if len(b) > MaxFile {
		return nil, fmt.Errorf("%s is over %d KiB", clip(ref, 80), MaxFile>>10)
	}
	return b, nil
}

// InsideDir resolves ref against root and refuses anything that leaves it (plan
// 0002): an absolute path, a ".." element, a URL, and a path whose real location
// (every symlink resolved, the root's own included) is outside the root's real
// location. It returns the resolved real path.
func InsideDir(root, ref string) (string, error) {
	if ref == "" {
		return "", errors.New("an empty path")
	}
	if IsRemote(ref) {
		return "", fmt.Errorf("%s is a remote reference: only files inside the project directory can be used", clip(ref, 80))
	}
	if filepath.IsAbs(ref) || strings.HasPrefix(ref, "/") || strings.HasPrefix(ref, `\`) || filepath.VolumeName(ref) != "" {
		return "", fmt.Errorf("%s is an absolute path: only paths inside the project directory are allowed", clip(ref, 80))
	}
	for _, el := range strings.FieldsFunc(ref, func(r rune) bool { return r == '/' || r == '\\' }) {
		if el == ".." {
			return "", fmt.Errorf("%s leaves the project directory (..)", clip(ref, 80))
		}
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", errors.New("the project directory cannot be read")
	}
	real, err := filepath.EvalSymlinks(filepath.Join(realRoot, filepath.FromSlash(ref)))
	if err != nil {
		return "", fmt.Errorf("%s does not exist in the project directory", clip(ref, 80))
	}
	rel, err := filepath.Rel(realRoot, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%s points outside the project directory (through a symlink)", clip(ref, 80))
	}
	return real, nil
}

// IsRemote reports whether a reference names something to fetch rather than a file:
// any URL scheme, a git address, or a host:path form.
func IsRemote(ref string) bool {
	l := strings.ToLower(strings.TrimSpace(ref))
	if strings.Contains(l, "://") || strings.HasPrefix(l, "git@") || strings.HasPrefix(l, "oci:") || strings.HasPrefix(l, "git:") {
		return true
	}
	return false
}
