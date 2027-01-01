//go:build unix

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostssh"
)

// An account's key files (plan 0049 D8). The home directory is the person's: a name in it
// can be a link, or be swapped for one at any moment. So the work is done by a child of the
// job that has given up uid, gid and groups first, and it still follows no link below the
// home: every step goes through a directory descriptor. Only for root itself does the child
// stay root, and then every directory from / must be root's and closed to others.

// keysTask is what the child is asked.
type keysTask struct {
	Op string `json:"op"` // read, add or remove
	// Root is the prefix of a test's file system ("" on a server); Home is as in /etc/passwd.
	Root    string `json:"root,omitempty"`
	Home    string `json:"home"`
	UID     int    `json:"uid"`
	GID     int    `json:"gid"`
	Groups  []int  `json:"groups,omitempty"`
	RootUID int    `json:"root_uid"`
	// Files are the key files below the home that sshd reads (read).
	Files []string `json:"files,omitempty"`
	// Line is the key to add, Fingerprint the key to remove.
	Line        string `json:"line,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

// keysFile is one key file as the child found it.
type keysFile struct {
	Name string `json:"name"`
	// ID is the file's device and inode: two accounts that read one file are seen.
	ID    string            `json:"id,omitempty"`
	Keys  []hostssh.KeyLine `json:"keys,omitempty"`
	Other int               `json:"other,omitempty"`
	// Unreadable: not a file that is read (a link, too large, not a plain file).
	Unreadable bool `json:"unreadable,omitempty"`
	// Unsafe: sshd's StrictModes would ignore it.
	Unsafe bool `json:"unsafe,omitempty"`
}

// keysAnswer is what the child says. Root treats it as untrusted.
type keysAnswer struct {
	Reason string     `json:"reason,omitempty"`
	Files  []keysFile `json:"files,omitempty"`
}

const (
	keysRead   = "read"
	keysAdd    = "add"
	keysRemove = "remove"

	// keysTemp is the one temporary file of a change: a job that was killed leaves it, and the
	// next change takes it away.
	keysTemp = ".serverdock-authorized_keys.tmp"
)

// runBounded runs a child until ctx ends, and then kills it: SIGKILL reaches a stopped
// process. One that the kernel holds in an uninterruptible sleep is not waited for.
func runBounded(ctx context.Context, cmd *exec.Cmd) error {
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	case <-ctx.Done():
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
	return ctx.Err()
}

var errNotPlain = errors.New("not a plain file or directory")

// openRootChain opens abs below base, one part at a time and through no link: each directory
// from base on must belong to rootUID and be closed to writing by others.
func openRootChain(base, abs string, rootUID int) (*os.File, error) {
	if base == "" {
		base = "/"
	}
	if !path.IsAbs(abs) || path.Clean(abs) != abs {
		return nil, errNotPlain
	}
	const flags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Open(base, flags, 0)
	if err != nil {
		return nil, err
	}
	var parts []string
	if abs != "/" {
		parts = strings.Split(abs[1:], "/")
	}
	for i := 0; ; i++ {
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil || int(st.Uid) != rootUID || uint32(st.Mode)&0o022 != 0 {
			unix.Close(fd)
			return nil, errNotPlain
		}
		if i == len(parts) {
			return os.NewFile(uintptr(fd), abs), nil
		}
		next, err := unix.Openat(fd, parts[i], flags, 0)
		unix.Close(fd)
		if err != nil {
			return nil, err
		}
		fd = next
	}
}

// openDirAt opens a directory below dir, never a link.
func openDirAt(dir *os.File, name string) (*os.File, error) {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

// fstat of an open file: its owner, mode and more.
func fstat(f *os.File) (st unix.Stat_t, err error) {
	err = unix.Fstat(int(f.Fd()), &st)
	return st, err
}

// strictOK is what sshd asks of a home, of .ssh and of the file with StrictModes.
func strictOK(st unix.Stat_t, uid, rootUID int) bool {
	return (int(st.Uid) == uid || int(st.Uid) == rootUID) && uint32(st.Mode)&0o022 == 0
}

// keyContent is a key file as it was read.
type keyContent struct {
	b      []byte
	st     unix.Stat_t
	exists bool
}

// readKeyFile reads name in dir: a plain file of at most MaxKeyFile bytes, through no link.
// A missing file is empty.
func readKeyFile(dir *os.File, name string) (keyContent, error) {
	var c keyContent
	// O_NONBLOCK: a FIFO in its place must not hold the child.
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	if c.st, err = fstat(f); err != nil {
		return c, err
	}
	if uint32(c.st.Mode)&unix.S_IFMT != unix.S_IFREG || c.st.Size > hostjob.MaxKeyFile {
		return c, errNotPlain
	}
	b, err := io.ReadAll(io.LimitReader(f, hostjob.MaxKeyFile+1))
	if err != nil || len(b) > hostjob.MaxKeyFile || bytes.IndexByte(b, 0) >= 0 {
		return c, errNotPlain
	}
	c.b, c.exists = b, true
	return c, nil
}

// openHome opens the account's home. For root it is reached through root's directories only.
func (t keysTask) openHome() (*os.File, error) {
	if !path.IsAbs(t.Home) || path.Clean(t.Home) != t.Home || t.Home == "/" {
		return nil, errNotPlain
	}
	if t.UID == 0 {
		return openRootChain(t.Root, t.Home, t.RootUID)
	}
	// As the account: what is above the home may hold links of root's (/home on another disk).
	fd, err := unix.Open(t.Root+t.Home, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), t.Home), nil
}

// doKeys does one task, as whoever the process is. beforeRename is a test's hook.
func doKeys(t keysTask, beforeRename func()) keysAnswer {
	switch t.Op {
	case keysRead:
		return t.read()
	case keysAdd, keysRemove:
		return keysAnswer{Reason: t.change(beforeRename)}
	}
	return keysAnswer{Reason: hostjob.ReasonBadValue}
}

func (t keysTask) read() keysAnswer {
	var a keysAnswer
	unreadable := func() keysAnswer {
		for _, name := range t.Files {
			a.Files = append(a.Files, keysFile{Name: name, Unreadable: true})
		}
		return a
	}
	home, err := t.openHome()
	if errors.Is(err, unix.ENOENT) {
		return a // no home: no keys
	}
	if err != nil {
		return unreadable()
	}
	defer home.Close()
	hst, err := fstat(home)
	if err != nil {
		return unreadable()
	}
	dir, err := openDirAt(home, ".ssh")
	if errors.Is(err, unix.ENOENT) {
		return a
	}
	if err != nil {
		return unreadable()
	}
	defer dir.Close()
	dst, err := fstat(dir)
	if err != nil {
		return unreadable()
	}
	safe := strictOK(hst, t.UID, t.RootUID) && strictOK(dst, t.UID, t.RootUID)
	for _, name := range t.Files {
		if name != hostjob.KeyFile && name != hostjob.KeyFile2 {
			continue
		}
		c, err := readKeyFile(dir, path.Base(name))
		switch {
		case err != nil:
			a.Files = append(a.Files, keysFile{Name: name, Unreadable: true})
		case c.exists:
			keys, other := hostssh.ParseAuthorizedKeys(c.b)
			a.Files = append(a.Files, keysFile{Name: name, ID: fmt.Sprintf("%d:%d", uint64(c.st.Dev), uint64(c.st.Ino)), Keys: keys, Other: other, Unsafe: !safe || !strictOK(c.st, t.UID, t.RootUID)})
		}
	}
	return a
}

// change adds or removes one line of authorized_keys and keeps every other byte.
func (t keysTask) change(beforeRename func()) (reason string) {
	var key hostssh.NewKey
	if t.Op == keysAdd {
		var err error
		if key, err = hostssh.ParseNewKey(t.Line); err != nil || key.Line != t.Line {
			return hostjob.ReasonBadValue
		}
		t.Fingerprint = key.Fingerprint
	}
	home, err := t.openHome()
	if err != nil {
		return hostjob.ReasonKeyFile
	}
	defer home.Close()
	hst, err := fstat(home)
	if err != nil {
		return hostjob.ReasonKeyFile
	}
	if !strictOK(hst, t.UID, t.RootUID) {
		return hostjob.ReasonKeyModes
	}
	made := false
	if t.Op == keysAdd {
		switch err := unix.Mkdirat(int(home.Fd()), ".ssh", 0o700); {
		case err == nil:
			made = true
		case !errors.Is(err, unix.EEXIST):
			return hostjob.ReasonKeyFile
		}
	}
	if made {
		// Ours to take back, whatever fails below.
		defer func() {
			if reason != "" {
				_ = unix.Unlinkat(int(home.Fd()), ".ssh", unix.AT_REMOVEDIR)
			}
		}()
	}
	dir, err := openDirAt(home, ".ssh")
	if errors.Is(err, unix.ENOENT) && t.Op == keysRemove {
		return hostjob.ReasonNoKey
	}
	if err != nil {
		return hostjob.ReasonKeyFile
	}
	defer dir.Close()
	if made {
		// The mode whatever the umask.
		if err := dir.Chmod(0o700); err != nil {
			return hostjob.ReasonKeyFile
		}
	}
	dst, err := fstat(dir)
	if err != nil || int(dst.Uid) != t.UID {
		return hostjob.ReasonKeyFile
	}
	if !strictOK(dst, t.UID, t.RootUID) {
		return hostjob.ReasonKeyModes
	}
	name := path.Base(hostjob.KeyFile)
	old, err := readKeyFile(dir, name)
	if err != nil || old.exists && int(old.st.Uid) != t.UID {
		return hostjob.ReasonKeyFile
	}
	if old.exists && !strictOK(old.st, t.UID, t.RootUID) {
		return hostjob.ReasonKeyModes
	}
	keys, _ := hostssh.ParseAuthorizedKeys(old.b)
	var held []hostssh.KeyLine
	for _, k := range keys {
		if k.Fingerprint == t.Fingerprint {
			held = append(held, k)
		}
	}
	var next []byte
	if t.Op == keysAdd {
		if len(held) > 0 {
			for _, k := range held {
				if !k.Restricted {
					return "" // there already
				}
			}
			return hostjob.ReasonKeyThere
		}
		next = append(next, old.b...)
		if len(next) > 0 && next[len(next)-1] != '\n' {
			next = append(next, '\n')
		}
		next = append(append(next, key.Line...), '\n')
		if len(next) > hostjob.MaxKeyFile {
			return hostjob.ReasonKeyFile
		}
	} else {
		switch {
		case len(held) == 0:
			return hostjob.ReasonNoKey
		case len(held) > 1:
			return hostjob.ReasonKeyTwice
		}
		next = append(append(next, old.b[:held[0].Start]...), old.b[held[0].End:]...)
	}
	return replaceKeyFile(dir, name, old, next, beforeRename)
}

// writeTemp writes b to the temporary file, with the mode and group of the file it replaces.
func writeTemp(dir *os.File, old keyContent, b []byte) error {
	fd := int(dir.Fd())
	if err := unix.Unlinkat(fd, keysTemp, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	tfd, err := unix.Openat(fd, keysTemp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(tfd), keysTemp)
	defer f.Close()
	mode := os.FileMode(0o600)
	if old.exists {
		mode = os.FileMode(uint32(old.st.Mode) & 0o777)
		st, err := fstat(f)
		if err != nil {
			return err
		}
		if st.Gid != old.st.Gid {
			if err := unix.Fchown(tfd, -1, int(old.st.Gid)); err != nil {
				return err
			}
		}
	}
	if err := f.Chmod(mode); err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return f.Close()
}

// unchanged says the file is still the one that was read.
func unchanged(dir *os.File, name string, old keyContent) bool {
	now, err := readKeyFile(dir, name)
	if err != nil || now.exists != old.exists {
		// A link in its place gives an error too.
		return false
	}
	return !old.exists || now.st.Ino == old.st.Ino && bytes.Equal(now.b, old.b)
}

// replaceKeyFile puts next in the file's place and reads it back. When what is there then is
// not what was written, the old bytes are put back.
func replaceKeyFile(dir *os.File, name string, old keyContent, next []byte, beforeRename func()) string {
	fd := int(dir.Fd())
	defer func() { _ = unix.Unlinkat(fd, keysTemp, 0) }()
	if err := writeTemp(dir, old, next); err != nil {
		return hostjob.ReasonKeyFile
	}
	if beforeRename != nil {
		beforeRename()
	}
	if !unchanged(dir, name, old) {
		return hostjob.ReasonKeyFile
	}
	if err := unix.Renameat(fd, keysTemp, fd, name); err != nil {
		return hostjob.ReasonKeyFile
	}
	_ = dir.Sync()
	now, err := readKeyFile(dir, name)
	if err == nil && now.exists && bytes.Equal(now.b, next) {
		return ""
	}
	switch {
	case !old.exists:
		_ = unix.Unlinkat(fd, name, 0)
	case writeTemp(dir, old, old.b) == nil:
		_ = unix.Renameat(fd, keysTemp, fd, name)
	}
	return hostjob.ReasonNotAsAsked
}
