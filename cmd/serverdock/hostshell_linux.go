//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

type linuxShell struct {
	master *os.File
	pid    int
	exited chan struct{}
}

func (s *linuxShell) Read(p []byte) (int, error)  { return s.master.Read(p) }
func (s *linuxShell) Write(p []byte) (int, error) { return s.master.Write(p) }
func (s *linuxShell) Close() error                { return s.master.Close() }
func (s *linuxShell) Exited() <-chan struct{}     { return s.exited }
func (s *linuxShell) Kill()                       { killGroup(s.pid, s.exited) }

// control runs one ioctl without taking the file out of Go's poller, so that Close still
// wakes a Read.
func control(f *os.File, fn func(fd int) error) error {
	c, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var ierr error
	if err := c.Control(func(fd uintptr) { ierr = fn(int(fd)) }); err != nil {
		return err
	}
	return ierr
}

func (s *linuxShell) Resize(cols, rows int) error {
	return control(s.master, func(fd int) error {
		return unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Col: uint16(cols), Row: uint16(rows)})
	})
}

// startShell opens a pseudo-terminal and starts the account's login shell on it, as the
// account. ttyGID is the group of terminals (0: unknown, the account's own).
func startShell(a shellAccount, ttyGID int) (ptyShell, error) {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			master.Close()
		}
	}()
	var n int
	if err := control(master, func(fd int) (err error) {
		if err = unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
			return err
		}
		n, err = unix.IoctlGetInt(fd, unix.TIOCGPTN)
		return err
	}); err != nil {
		return nil, fmt.Errorf("pseudo-terminal: %w", err)
	}
	slave, err := os.OpenFile("/dev/pts/"+strconv.Itoa(n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	defer slave.Close()
	attr := &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if os.Geteuid() == 0 {
		gid := ttyGID
		if gid == 0 {
			gid = a.GID
		}
		if err := slave.Chown(a.UID, gid); err != nil {
			return nil, err
		}
		if err := slave.Chmod(0o620); err != nil {
			return nil, err
		}
		groups := make([]uint32, len(a.Groups))
		for i, g := range a.Groups {
			groups[i] = uint32(g)
		}
		attr.Credential = &syscall.Credential{Uid: uint32(a.UID), Gid: uint32(a.GID), Groups: groups}
	}
	_ = control(master, func(fd int) error {
		return unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Col: 80, Row: 24})
	})
	syscall.Umask(0o022) // the wrapper set 077 for its own files
	cmd := exec.Command(a.Shell)
	cmd.Args = []string{"-" + path.Base(a.Shell)} // a login shell
	cmd.Env = shellEnv(a)
	cmd.Dir = a.Home
	if st, err := os.Stat(a.Home); err != nil || !st.IsDir() {
		cmd.Dir = "/"
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = attr
	if err := cmd.Start(); err != nil {
		// A home the account may not enter fails only now.
		if cmd.Dir == "/" {
			return nil, err
		}
		retry := exec.Command(a.Shell)
		retry.Args, retry.Env, retry.Dir, retry.SysProcAttr = cmd.Args, cmd.Env, "/", attr
		retry.Stdin, retry.Stdout, retry.Stderr = slave, slave, slave
		if err := retry.Start(); err != nil {
			return nil, err
		}
		cmd = retry
	}
	s := &linuxShell{master: master, pid: cmd.Process.Pid, exited: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(s.exited)
	}()
	ok = true
	return s, nil
}

// dropRoot gives this process, every thread of it, the account's ids. An account that is
// root keeps them.
func dropRoot(a shellAccount) error {
	if a.UID == 0 {
		return nil
	}
	if err := syscall.Setgroups(a.Groups); err != nil {
		return fmt.Errorf("setgroups: %w", err)
	}
	if err := syscall.Setgid(a.GID); err != nil {
		return fmt.Errorf("setgid: %w", err)
	}
	if err := syscall.Setuid(a.UID); err != nil {
		return fmt.Errorf("setuid: %w", err)
	}
	if os.Getuid() != a.UID || os.Geteuid() != a.UID {
		return errors.New("root was not given up")
	}
	return nil
}

// dropToUser gives up root for the user uid with gid as its only group, and checks that no
// capability is left (plan 0049 D1).
func dropToUser(uid, gid int) error {
	if uid == 0 || gid == 0 {
		return errors.New("that user is root")
	}
	if err := dropRoot(shellAccount{UID: uid, GID: gid, Groups: []int{gid}}); err != nil {
		return err
	}
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&hdr, &data[0]); err != nil {
		return fmt.Errorf("capget: %w", err)
	}
	for _, d := range data {
		if d.Effective != 0 || d.Permitted != 0 {
			return errors.New("a capability is left")
		}
	}
	return nil
}

func peerUID(c *net.UnixConn) (int, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return -1, err
	}
	var cred *unix.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) { cred, cerr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) }); err != nil {
		return -1, err
	}
	if cerr != nil {
		return -1, cerr
	}
	return int(cred.Uid), nil
}

func hostShellSessionMain(stderr io.Writer) int {
	log := func(format string, a ...any) { fmt.Fprintf(stderr, format+"\n", a...) }
	nc, err := net.FileConn(stdinSocket())
	conn, ok := nc.(*net.UnixConn)
	if err != nil || !ok {
		log("host-shell-session: standard input is not the socket; only systemd runs this")
		return 2
	}
	env, err := realInstallEnv(stderr, installOpts{})
	if err != nil {
		log("host-shell-session: %v", err)
		return 1
	}
	ttyGID := 0
	if groups, err := env.groups(); err == nil {
		ttyGID = groups["tty"].gid
	}
	return runHostSession(context.Background(), env, conn, sessionSys{
		PeerUID: func() (int, error) { return peerUID(conn) },
		Start:   func(a shellAccount) (ptyShell, error) { return startShell(a, ttyGID) },
		Drop:    dropRoot,
	}, log)
}
