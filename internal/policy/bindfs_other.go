//go:build !unix

package policy

import (
	"errors"
	"os"
	"path/filepath"
)

// osBindFS has no owner information off Unix: every Stat fails, so every bind
// root and source is refused there.
type osBindFS struct{}

func (osBindFS) EvalSymlinks(p string) (string, error) { return filepath.EvalSymlinks(p) }
func (osBindFS) Exists(p string) bool                  { _, err := os.Lstat(p); return err == nil }
func (osBindFS) Stat(string) (BindStat, error) {
	return BindStat{}, errors.New("bind mounts need a Unix host")
}

// OSBindFS returns the real filesystem for BindConfig.FS and RunningInContainer.
func OSBindFS() BindFS { return osBindFS{} }
