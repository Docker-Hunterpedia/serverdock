package release

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Generate reads the four artifacts from dir (every name in AllowedNames must be a
// regular file there, not a link) and returns the canonical manifest for them. The same
// artifacts, version and floor always give the same bytes: it is what the maintainer's
// rebuild is compared with (plan 0009 D21).
func Generate(version, floor, dir string) ([]byte, error) {
	m := &Manifest{Version: version, Floor: floor}
	for _, a := range allowed {
		size, sum, err := hashFile(filepath.Join(dir, a.name))
		if err != nil {
			return nil, fmt.Errorf("release: %s: %w", a.name, err)
		}
		m.Files = append(m.Files, File{Name: a.name, OS: a.os, Arch: a.arch, Size: size, SHA256: sum})
	}
	return m.Marshal()
}

func hashFile(path string) (int64, string, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return 0, "", err
	}
	if !st.Mode().IsRegular() {
		return 0, "", fmt.Errorf("not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return 0, "", err
	}
	if n < 1 || n > maxFileSize {
		return 0, "", fmt.Errorf("size %d is out of range", n)
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}
