package hostfw

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// The files (D4): root:serverdock, 0750 and 0640, written without links, to a temporary file
// that is synced and renamed. The service only reads them.

// ErrForeign: a file is not what root writes.
var ErrForeign = errors.New("the firewall's files are not what root writes")

func readState(fsys checks.FS, path string, dirs []string, uid, gid uint32, v any) error {
	for _, d := range dirs {
		st, err := fsys.Lstat(d)
		if err != nil {
			return err
		}
		if !st.IsDir() || st.UID != uid || st.GID != gid || st.Mode.Perm() != 0o750 {
			return ErrForeign
		}
	}
	st, err := fsys.Lstat(path)
	if err != nil {
		return err
	}
	if !st.IsRegular() || st.UID != uid || st.GID != gid || st.Mode.Perm() != 0o640 {
		return ErrForeign
	}
	b, err := fsys.ReadFileNoFollow(path, maxFile)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(v); err != nil || len(bytes.TrimSpace(b[dec.InputOffset():])) != 0 {
		return ErrForeign
	}
	return nil
}

func (s *Settings) valid() error {
	if s.Format < 1 || s.Format > Format {
		return ErrForeign
	}
	if _, err := CheckRule(s.On, s.SSH, s.Addresses, s.Keep); err != nil {
		return ErrForeign
	}
	for _, p := range append(append([]int{}, s.Found.SSH...), s.Found.WireGuard...) {
		if p < 1 || p > 65535 {
			return ErrForeign
		}
	}
	for _, n := range append(append([]string{}, s.Found.Own...), s.Found.Proxy...) {
		if _, _, ok := ParsePort(n); !ok {
			return ErrForeign
		}
	}
	return nil
}

// ReadSettings reads settings.json. Without the file the firewall was never turned on.
func ReadSettings(fsys checks.FS, uid, gid uint32) (Settings, error) {
	return readSettingsFile(fsys, SettingsFile, uid, gid)
}

func readSettingsFile(fsys checks.FS, name string, uid, gid uint32) (Settings, error) {
	var s Settings
	err := readState(fsys, Dir+"/"+name, []string{Dir}, uid, gid, &s)
	if errors.Is(err, fs.ErrNotExist) && name == SettingsFile {
		return DefaultSettings(), nil
	}
	if err != nil {
		return Settings{}, err
	}
	return s, s.valid()
}

// ReadPending reads the change that waits. ok is false when there is none for this boot: a
// leftover of an earlier boot blocks nothing. An error says it cannot be told, which counts
// as waiting.
func ReadPending(fsys checks.FS, uid, gid uint32, bootID string) (c Change, s Settings, ok bool, err error) {
	dirs := []string{Dir, PendingDir}
	switch err = readState(fsys, PendingDir+"/"+ChangeFile, dirs, uid, gid, &c); {
	case errors.Is(err, fs.ErrNotExist):
		return c, s, false, nil
	case err != nil:
		return c, s, false, err
	}
	if bootID == "" || c.BootID != bootID {
		return Change{}, s, false, nil
	}
	// During a Keep that was cut short these may be gone already.
	if err = readState(fsys, PendingDir+"/"+SettingsFile, dirs, uid, gid, &s); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return c, s, false, err
	}
	return c, s, true, nil
}

// prepare makes the two folders with their owner and mode.
func (h *Host) prepare(dir string) error {
	base := h.Sys.P(Dir)
	if err := os.MkdirAll(filepath.Dir(base), 0o755); err != nil {
		return err
	}
	for _, d := range []string{base, h.Sys.P(dir)} {
		if err := os.Mkdir(d, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		st, err := os.Lstat(d)
		if err != nil {
			return err
		}
		sys, ok := st.Sys().(*syscall.Stat_t)
		if !ok || !st.IsDir() || int(sys.Uid) != h.Sys.RootUID {
			return fmt.Errorf("%s is not a folder of root's", d)
		}
		if err := os.Lchown(d, h.Sys.RootUID, h.Sys.GID); err != nil {
			return err
		}
		if err := os.Chmod(d, 0o750); err != nil {
			return err
		}
	}
	return nil
}

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// write replaces the file name of dir atomically.
func (h *Host) write(dir, name string, b []byte) error {
	if err := h.prepare(dir); err != nil {
		return err
	}
	to := filepath.Join(h.Sys.P(dir), name)
	tmp := filepath.Join(h.Sys.P(dir), fmt.Sprintf(".%s.%d.tmp", name, os.Getpid()))
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	err = f.Chown(h.Sys.RootUID, h.Sys.GID)
	if err == nil {
		err = f.Chmod(0o640)
	}
	if err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, to); err != nil {
		return err
	}
	return syncDir(h.Sys.P(dir))
}

func (h *Host) writeJSON(dir, name string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return h.write(dir, name, append(b, '\n'))
}

func (h *Host) rename(from, to string) error {
	if err := os.Rename(h.Sys.P(from), h.Sys.P(to)); err != nil {
		return err
	}
	return syncDir(h.Sys.P(filepath.Dir(to)))
}

// commit puts rules and their settings in place. A kill between the two is put right by
// recover, by the settings that were written beforehand.
func (h *Host) commit(rules []byte, s Settings) error {
	s.Rules = Digest(rules)
	if err := h.writeJSON(Dir, NextSettingsFile, s); err != nil {
		return err
	}
	if err := h.write(Dir, ActiveFile, rules); err != nil {
		return err
	}
	if err := h.hook("rules-written"); err != nil {
		return err
	}
	return h.rename(Dir+"/"+NextSettingsFile, Dir+"/"+SettingsFile)
}

// recover finishes a commit that was cut short.
func (h *Host) recover() {
	rules, err := h.Sys.read(Dir+"/"+ActiveFile, maxFile)
	if err != nil {
		return
	}
	s, err := h.settings()
	if err == nil && s.Rules == Digest(rules) {
		return
	}
	next, err := readSettingsFile(h.fsys(), NextSettingsFile, uint32(h.Sys.RootUID), uint32(h.Sys.GID))
	if err == nil && next.Rules == Digest(rules) {
		_ = h.rename(Dir+"/"+NextSettingsFile, Dir+"/"+SettingsFile)
	}
}

func (h *Host) fsys() checks.FS { return checks.OSFS{Root: h.Sys.Root} }

func (h *Host) settings() (Settings, error) {
	return ReadSettings(h.fsys(), uint32(h.Sys.RootUID), uint32(h.Sys.GID))
}

func (h *Host) pending() (Change, Settings, bool, error) {
	return ReadPending(h.fsys(), uint32(h.Sys.RootUID), uint32(h.Sys.GID), h.BootID())
}
