package agent

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
)

// InstanceFile is DATA/instance: the agent's own instance id (plan 0031 D3).
const InstanceFile = "instance"

var instanceIDRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[0-9a-f]{32}$`)
})

// ValidInstanceID reports whether s is a remote agent's instance id: 32 lowercase hex.
func ValidInstanceID(s string) bool { return instanceIDRe().MatchString(s) }

// LoadOrCreateInstance returns the agent's own instance id. It is made once from
// crypto/rand and written with O_EXCL|O_NOFOLLOW (mode 0600), so a pre-planted file
// or symlink is never followed and an existing id is never replaced. It is kept across
// `agent enroll --force` and is never read from a request: every ownership rule on a
// remote server (container, volume and network names and labels, logs, upstream and
// health targets) uses it, never a value the hub sends.
//
// DATA must be a real directory owned by euid; the file must be a regular file owned
// by euid with no group or other permission.
func LoadOrCreateInstance(data string, euid int) (string, error) {
	if data == "" {
		return "", errors.New("--data is required")
	}
	if err := os.MkdirAll(data, 0o700); err != nil {
		return "", err
	}
	st, err := os.Lstat(data)
	if err != nil {
		return "", err
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return "", fmt.Errorf("%s must be a directory, not a symlink", data)
	}
	if err := ownedBy(st, euid, data); err != nil {
		return "", err
	}
	path := filepath.Join(data, InstanceFile)
	for range 2 {
		if id, err := readInstance(path, euid); err == nil {
			return id, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		var raw [16]byte
		if _, err := io.ReadFull(rand.Reader, raw[:]); err != nil {
			return "", err
		}
		err := writeExcl(path, []byte(hex.EncodeToString(raw[:])+"\n"), 0o600)
		if err == nil {
			syncDir(data)
			return hex.EncodeToString(raw[:]), nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
		// Another start made it first: read theirs.
	}
	return "", fmt.Errorf("%s could not be created", path)
}

func readInstance(path string, euid int) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return "", fmt.Errorf("%s must be a regular file, not a symlink", path)
		}
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("%s must be a regular file", path)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s is readable by other users (mode %v); chmod 600 it", path, st.Mode().Perm())
	}
	if err := ownedBy(st, euid, path); err != nil {
		return "", err
	}
	b, err := io.ReadAll(io.LimitReader(f, 128))
	if err != nil {
		return "", err
	}
	id := string(b)
	if n := len(id); n > 0 && id[n-1] == '\n' {
		id = id[:n-1]
	}
	if !ValidInstanceID(id) {
		return "", fmt.Errorf("%s does not hold a 32-character lowercase hex id: remove it only if no ServerDock containers of this agent exist on this host", path)
	}
	return id, nil
}
