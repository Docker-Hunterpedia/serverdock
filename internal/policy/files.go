package policy

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Config file rules (plan 0038, track E). The hub checks them when files are saved and
// again at a deploy's check stage; the agent checks each file once more itself.
const (
	// MaxFiles is the most config files one service may have.
	MaxFiles = 20
	// MaxFileBytes is the largest config file.
	MaxFileBytes = 32 << 10
	// MaxFilesBytes is the most all of a service's config files may hold together.
	MaxFilesBytes = 48 << 10
	// MaxFilePath is the longest path of a config file, in bytes.
	MaxFilePath = 255
	// DefaultFileMode is the mode of a file that names none.
	DefaultFileMode = 0o444
)

// ConfigFile is one config file: where it appears in the container, its permission bits
// and its text.
type ConfigFile struct {
	Path    string
	Mode    int
	Content string
}

// ValidateFilePath checks the path of a config file: absolute, clean, printable, not under
// /proc, /sys or /dev, and not a file Docker or the system itself owns.
func ValidateFilePath(p string) error {
	if len(p) < 2 || len(p) > MaxFilePath || p[0] != '/' {
		return fmt.Errorf("a file's path must be an absolute path of at most %d bytes", MaxFilePath)
	}
	if !utf8.ValidString(p) || strings.IndexFunc(p, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return errors.New("a file's path holds printable characters only")
	}
	if path.Clean(p) != p {
		return errors.New("a file's path must be a clean path (no //, ., .. or trailing /)")
	}
	for _, bad := range []string{"/proc", "/sys", "/dev"} {
		if PathWithin(p, bad) {
			return fmt.Errorf("a file may not be %s or under it", bad)
		}
	}
	for _, bad := range []string{"/etc/hosts", "/etc/hostname", "/etc/resolv.conf", "/etc/passwd", "/etc/shadow", "/.dockerenv"} {
		if PathWithin(p, bad) {
			return fmt.Errorf("%s belongs to Docker or the system: a config file may not replace it", bad)
		}
	}
	return nil
}

// KeptFileMode is the mode a config file gets that was made of a file with these permission
// bits (plan 0044, adoption): what may run or be written by others is taken away, and what is
// left is kept when a config file may have it, else the default.
func KeptFileMode(perm int) int {
	if m := perm & 0o644; ValidateFileMode(m) == nil {
		return m
	}
	return DefaultFileMode
}

// ValidateFileMode checks the permission bits of a config file.
func ValidateFileMode(m int) error {
	switch m {
	case 0o400, 0o440, 0o444, 0o600, 0o640, 0o644:
		return nil
	}
	return errors.New("a file's mode must be 0400, 0440, 0444, 0600, 0640 or 0644")
}

// ValidateFile checks one config file. Errors never echo the content.
func ValidateFile(f ConfigFile) error {
	if err := ValidateFilePath(f.Path); err != nil {
		return err
	}
	if err := ValidateFileMode(f.Mode); err != nil {
		return err
	}
	if len(f.Content) > MaxFileBytes {
		return fmt.Errorf("a file holds at most %d KiB", MaxFileBytes>>10)
	}
	if !utf8.ValidString(f.Content) || strings.IndexByte(f.Content, 0) >= 0 {
		return errors.New("a file must be UTF-8 text without NUL")
	}
	return nil
}

// ValidateFileSet checks a service's complete list of config files.
func ValidateFileSet(files []ConfigFile) error {
	if len(files) > MaxFiles {
		return fmt.Errorf("at most %d files", MaxFiles)
	}
	total := 0
	for i, f := range files {
		if err := ValidateFile(f); err != nil {
			return fmt.Errorf("file %q: %w", shown(f.Path), err)
		}
		for _, g := range files[:i] {
			switch {
			case f.Path == g.Path:
				return fmt.Errorf("file %q is listed twice", shown(f.Path))
			case PathWithin(f.Path, g.Path) || PathWithin(g.Path, f.Path):
				return fmt.Errorf("file %q: %q cannot be a file and a directory", shown(f.Path), shown(g.Path))
			}
		}
		total += len(f.Content)
	}
	if total > MaxFilesBytes {
		return fmt.Errorf("the files hold more than %d KiB together", MaxFilesBytes>>10)
	}
	return nil
}

// CheckFileMount refuses a config file inside a mount (it would be written to the volume or
// the host) or above one (the mount would need a directory where the file is).
func CheckFileMount(file, target string) error {
	if PathWithin(file, target) || PathWithin(target, file) {
		return fmt.Errorf("file %q is in the way of the mount at %s: a config file may be neither inside nor above a mount", shown(file), shown(target))
	}
	return nil
}

// PathWithin reports whether the clean path p is dir or under it.
func PathWithin(p, dir string) bool {
	return p == dir || dir == "/" || strings.HasPrefix(p, dir+"/")
}
