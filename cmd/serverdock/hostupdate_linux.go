//go:build linux

package main

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// The request entry of a host update (plan 0030 D2 step 2). Everything goes through
// directory descriptors: the service user owns the request directory, so a name in it can
// be swapped for a link at any moment. The entry itself is never opened, read or followed.

type reqResult int

const (
	reqMissing reqResult = iota // nothing to do: a spurious trigger
	reqFile                     // a regular file: it was unlinked, run
	reqBad                      // the directory or the entry is not what the service writes: refused bad_request
)

// consumeRequest opens dataDir (no link followed), then host-requests inside it (no link
// followed), checks that it is a directory owned by ownerUID that neither group nor others
// can write, and only then handles the entry named kind:
//
//   - missing: reqMissing, nothing is changed;
//   - a regular file: unlinkat, and its change time is returned;
//   - an empty directory: removed (AT_REMOVEDIR), reqBad;
//   - anything else (a link, FIFO, socket): unlinkat removes the entry itself, reqBad;
//   - a directory that is not empty cannot be removed: reqBad.
//
// When the directory check fails nothing is unlinked.
func consumeRequest(dataDir, kind string, ownerUID uint32) (reqResult, time.Time, error) {
	dfd, err := unix.Open(dataDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return reqBad, time.Time{}, nil
	}
	defer unix.Close(dfd)
	rfd, err := unix.Openat(dfd, "host-requests", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return reqMissing, time.Time{}, nil
		}
		return reqBad, time.Time{}, nil
	}
	defer unix.Close(rfd)
	var dst unix.Stat_t
	if err := unix.Fstat(rfd, &dst); err != nil || dst.Mode&unix.S_IFMT != unix.S_IFDIR || dst.Uid != ownerUID || dst.Mode&0o022 != 0 {
		return reqBad, time.Time{}, nil
	}
	var st unix.Stat_t
	if err := unix.Fstatat(rfd, kind, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return reqMissing, time.Time{}, nil
		}
		return reqBad, time.Time{}, nil
	}
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFREG:
		if err := unix.Unlinkat(rfd, kind, 0); err != nil && !errors.Is(err, unix.ENOENT) {
			return reqBad, time.Time{}, nil
		}
		return reqFile, time.Unix(int64(st.Ctim.Sec), int64(st.Ctim.Nsec)), nil //nolint:unconvert // field types differ per arch
	case unix.S_IFDIR:
		_ = unix.Unlinkat(rfd, kind, unix.AT_REMOVEDIR)
	default:
		_ = unix.Unlinkat(rfd, kind, 0)
	}
	return reqBad, time.Time{}, nil
}

// secureDir makes parent/name a directory owned by uid:gid with mode 0700, through
// descriptors only. The service user owns parent (DATA), so name can be swapped for a link at
// any moment: parent is opened without following a link, name is created with mkdirat and
// opened with O_NOFOLLOW|O_DIRECTORY, and the owner and mode are set on that descriptor,
// never on a path.
func secureDir(parent, name string, uid, gid int) error {
	pfd, err := unix.Open(parent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	if err := unix.Mkdirat(pfd, name, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
		return err
	}
	fd, err := unix.Openat(pfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return errors.New(name + " is not a directory (a link or another file is in its place)")
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return errors.New(name + " is not a directory")
	}
	if err := unix.Fchown(fd, uid, gid); err != nil {
		return err
	}
	return unix.Fchmod(fd, 0o700)
}

// holdAlive takes an OFD write lock on path for the whole run and returns the function that
// drops it. The file is root:gid 0640 (set on the descriptor every time, even when it already
// exists), so only root and the service's group can open it. The service only asks
// F_OFD_GETLK and never takes a lock, so it cannot block a run. Without the lock the panel
// could not tell a live run from a dead one, so a failure is an error and the run must not start.
func holdAlive(path string, uid, gid int) (func(), error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW, 0o640)
	if err != nil {
		return nil, err
	}
	if err := f.Chown(uid, gid); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Chmod(0o640); err != nil {
		f.Close()
		return nil, err
	}
	lk := unix.Flock_t{Type: unix.F_WRLCK, Whence: 0}
	if err := unix.FcntlFlock(f.Fd(), unix.F_OFD_SETLK, &lk); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}
