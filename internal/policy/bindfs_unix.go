//go:build unix

package policy

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// osBindFS is the real filesystem.
type osBindFS struct{}

func (osBindFS) EvalSymlinks(p string) (string, error) { return filepath.EvalSymlinks(p) }

func (osBindFS) Exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func (osBindFS) Stat(p string) (BindStat, error) {
	fi, err := os.Stat(p)
	if err != nil {
		return BindStat{}, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return BindStat{}, errors.New("no owner information")
	}
	acl, err := hasAccessACL(p)
	if err != nil {
		return BindStat{}, err
	}
	return BindStat{IsDir: fi.IsDir(), Mode: fi.Mode().Perm(), UID: st.Uid, GID: st.Gid, HasACL: acl}, nil
}

// OSBindFS returns the real filesystem for BindConfig.FS and RunningInContainer.
func OSBindFS() BindFS { return osBindFS{} }
