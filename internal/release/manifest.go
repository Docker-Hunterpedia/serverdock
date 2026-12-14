package release

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Limits (plan 0009 D3, D4a): a manifest is at most 16 KiB and its signature at most
// 80 bytes (a DER P-256 signature is at most 72). Every reader stops at the limit + 1.
const (
	MaxManifestSize  = 16 << 10
	MaxSignatureSize = 80

	// HeaderLine is the first line of every manifest of this format.
	HeaderLine = "serverdock-release-manifest 1"

	maxFileSize = 1 << 30 // no artifact is near a gibibyte
)

// Artifact names, with the OS and architecture each is for.
const (
	NameAMD64     = "serverdock-linux-amd64"
	NameARM64     = "serverdock-linux-arm64"
	NameInstaller = "install.sh"
	NameDockerKey = "docker.asc"
)

// artifact is one file name a manifest kind may list, with the OS and architecture its line
// must carry.
type artifact struct{ name, os, arch string }

// allowed lists every file a manifest may name, in the canonical order, with the OS and
// architecture its line must carry. Any other name (a leading "." or "/", a path, a
// different file) is refused.
var allowed = []artifact{
	{NameAMD64, "linux", "amd64"},
	{NameARM64, "linux", "arm64"},
	{NameInstaller, "any", "any"},
	{NameDockerKey, "any", "any"},
}

// AllowedNames returns the artifact names a manifest may list, in canonical order.
func AllowedNames() []string { return namesOf(allowed) }

func namesOf(list []artifact) []string {
	out := make([]string, len(list))
	for i, a := range list {
		out[i] = a.name
	}
	return out
}

// BinaryName is the artifact name for an OS and architecture ("serverdock-linux-amd64").
func BinaryName(goos, goarch string) string { return "serverdock-" + goos + "-" + goarch }

// File is one artifact line.
type File struct {
	Name   string
	OS     string
	Arch   string
	Size   int64
	SHA256 string // 64 lower-case hex digits
}

// Manifest is a parsed release manifest.
type Manifest struct {
	Version string
	Floor   string
	Files   []File
}

// Find returns the file with this name.
func (m *Manifest) Find(name string) (File, bool) {
	for _, f := range m.Files {
		if f.Name == name {
			return f, true
		}
	}
	return File{}, false
}

// FindBinary returns the binary for an OS and architecture.
func (m *Manifest) FindBinary(goos, goarch string) (File, bool) {
	for _, f := range m.Files {
		if f.OS == goos && f.Arch == goarch && strings.HasPrefix(f.Name, "serverdock-") {
			return f, true
		}
	}
	return File{}, false
}

// Marshal writes the canonical text. The files are written in canonical order, so
// ParseManifest(Marshal(m)) round-trips and a manifest generated twice from the same
// artifacts is byte for byte the same.
func (m *Manifest) Marshal() ([]byte, error) {
	return m.marshal(HeaderLine, allowed, ParseManifest)
}

func (m *Manifest) marshal(header string, allowed []artifact, parse func([]byte) (*Manifest, error)) ([]byte, error) {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s\nversion %s\nfloor %s\n", header, m.Version, m.Floor)
	for _, a := range allowed {
		if f, ok := m.Find(a.name); ok {
			fmt.Fprintf(&b, "file %s %s %s %d %s\n", f.Name, f.OS, f.Arch, f.Size, f.SHA256)
		}
	}
	out := b.Bytes()
	if _, err := parse(out); err != nil {
		return nil, fmt.Errorf("release: the manifest would not parse: %w", err)
	}
	return out, nil
}

// ParseManifest parses the strict format. It refuses anything that is not exactly it:
// more than 16 KiB, a byte outside printable ASCII and LF, CR, tabs, double or
// edge spaces, an empty line, a missing final LF, an unknown keyword or one repeated,
// a version or floor that is not SemVer, a floor above the version, a hash that is not
// 64 lower-case hex digits, a size that is not a plain positive number, a file name
// other than the allowed ones (so also a leading "." or "/"), a name with the wrong
// OS or architecture, a repeated name, files out of canonical order, or no file at all.
func ParseManifest(b []byte) (*Manifest, error) { return parseManifest(b, HeaderLine, allowed) }

func parseManifest(b []byte, header string, allowed []artifact) (*Manifest, error) {
	if len(b) > MaxManifestSize {
		return nil, fmt.Errorf("manifest is larger than %d bytes", MaxManifestSize)
	}
	if len(b) == 0 || b[len(b)-1] != '\n' {
		return nil, errors.New("manifest must end with a line feed")
	}
	for i, c := range b {
		if c == '\n' || (c >= ' ' && c < 0x7f) {
			continue
		}
		return nil, fmt.Errorf("manifest has a byte that is not printable ASCII at offset %d (no CR, tab or control characters)", i)
	}
	lines := strings.Split(string(b[:len(b)-1]), "\n")
	if lines[0] != header {
		return nil, errors.New("manifest does not start with " + strconv.Quote(header))
	}
	m := &Manifest{}
	seen := map[string]bool{}
	lastFile := -1
	for n, line := range lines[1:] {
		no := n + 2
		if line == "" || line[0] == ' ' || line[len(line)-1] == ' ' || strings.Contains(line, "  ") {
			return nil, fmt.Errorf("line %d: empty line or stray spaces", no)
		}
		f := strings.Split(line, " ")
		switch f[0] {
		case "version", "floor":
			if seen[f[0]] {
				return nil, fmt.Errorf("line %d: %s given twice", no, f[0])
			}
			if len(f) != 2 {
				return nil, fmt.Errorf("line %d: %s takes one value", no, f[0])
			}
			if (f[0] == "version") != (n == 0) || (f[0] == "floor") != (n == 1) {
				return nil, fmt.Errorf("line %d: %s is out of order (the order is version, floor, then files)", no, f[0])
			}
			if _, err := ParseSemVer(f[1]); err != nil {
				return nil, fmt.Errorf("line %d: %s: %w", no, f[0], err)
			}
			seen[f[0]] = true
			if f[0] == "version" {
				m.Version = f[1]
			} else {
				m.Floor = f[1]
			}
		case "file":
			if n < 2 {
				return nil, fmt.Errorf("line %d: file before version and floor", no)
			}
			if len(f) != 6 {
				return nil, fmt.Errorf("line %d: a file line is: file NAME OS ARCH SIZE SHA256", no)
			}
			idx := -1
			for i, a := range allowed {
				if a.name == f[1] {
					idx = i
				}
			}
			if idx < 0 {
				return nil, fmt.Errorf("line %d: %q is not an artifact name a release may have (%s)", no, f[1], strings.Join(namesOf(allowed), ", "))
			}
			if seen["file "+f[1]] {
				return nil, fmt.Errorf("line %d: file %s given twice", no, f[1])
			}
			if idx <= lastFile {
				return nil, fmt.Errorf("line %d: files are out of order (%s)", no, strings.Join(namesOf(allowed), ", "))
			}
			a := allowed[idx]
			if f[2] != a.os || f[3] != a.arch {
				return nil, fmt.Errorf("line %d: %s is for %s %s", no, a.name, a.os, a.arch)
			}
			size, err := parseSize(f[4])
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", no, err)
			}
			if !isLowerHex64(f[5]) {
				return nil, fmt.Errorf("line %d: the hash must be 64 lower-case hex digits", no)
			}
			seen["file "+f[1]] = true
			lastFile = idx
			m.Files = append(m.Files, File{Name: f[1], OS: f[2], Arch: f[3], Size: size, SHA256: f[5]})
		default:
			return nil, fmt.Errorf("line %d: unknown keyword %q", no, f[0])
		}
	}
	if !seen["version"] || !seen["floor"] {
		return nil, errors.New("manifest needs a version line and a floor line")
	}
	if len(m.Files) == 0 {
		return nil, errors.New("manifest lists no file")
	}
	c, err := CompareVersions(m.Floor, m.Version)
	if err != nil {
		return nil, err
	}
	if c > 0 {
		return nil, fmt.Errorf("the floor %s is above the version %s", m.Floor, m.Version)
	}
	return m, nil
}

func parseSize(s string) (int64, error) {
	if s == "" || (len(s) > 1 && s[0] == '0') {
		return 0, fmt.Errorf("size %q is not a plain number", s)
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("size %q is not a plain number", s)
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 1 || n > maxFileSize {
		return 0, fmt.Errorf("size %q is out of range (1 to %d)", s, int64(maxFileSize))
	}
	return n, nil
}

func isLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// SumHex is the lower-case hex SHA-256 of b.
func SumHex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
