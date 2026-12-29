package hostroot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// Root downloads with curl (plan 0062, security review 3), in a process without root: TLS and
// HTTP of a foreign address are parsed by nobody. curl gets no file: it writes into a pipe,
// and root takes no more than the manifest allows, hashing while it writes. Trust does not
// come from here: signature, floor, size, hash and the program's own check are checked by
// the caller and below.

const (
	curlPath = "/usr/bin/curl"
	// nobody is the user and group of the download: not the agent's, not the journal's.
	nobody = 65534
)

// ErrNoCurl: there is no curl that root may run. The helper in place goes on working.
var ErrNoCurl = errors.New("curl is missing on this server, so the helper cannot be downloaded: install curl with the server's package manager")

// Curl is the program's Fetcher.
type Curl struct {
	// Log gets what curl says of a failure: root's journal only, never an answer.
	Log io.Writer
	// Set by tests only.
	path  string
	trust func(string) (string, error)
	cred  *syscall.Credential
	extra []string
}

// trustedProgram resolves p and wants a regular file of uid that nobody else can write, in
// folders of the same kind up to top.
func trustedProgram(p, top string, uid int) (string, error) {
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	top, err = filepath.EvalSymlinks(top)
	if err != nil {
		return "", err
	}
	for at := real; ; at = filepath.Dir(at) {
		st, err := os.Lstat(at)
		if err != nil {
			return "", err
		}
		sys, ok := st.Sys().(*syscall.Stat_t)
		file := at == real
		if !ok || int(sys.Uid) != uid || st.Mode().Perm()&0o022 != 0 || file != st.Mode().IsRegular() || !file && !st.IsDir() {
			return "", fmt.Errorf("%s can be changed by another account than root", at)
		}
		if at == top || at == filepath.Dir(at) {
			return real, nil
		}
	}
}

func (c *Curl) program() (string, error) {
	p := c.path
	if p == "" {
		p = curlPath
	}
	trust := c.trust
	if trust == nil {
		trust = func(p string) (string, error) { return trustedProgram(p, "/", 0) }
	}
	real, err := trust(p)
	if err != nil {
		return "", fmt.Errorf("%w (%s: %v)", ErrNoCurl, p, err)
	}
	return real, nil
}

// Check says whether there is a curl to download with.
func (c *Curl) Check() error {
	_, err := c.program()
	return err
}

// command is the one way curl is run. The arguments are readable by everyone on the server:
// the address holds no user, password or query (release.ValidateBaseURL).
func (c *Curl) command(ctx context.Context, program, url string, limit int64, longest time.Duration) *exec.Cmd {
	// -q first: else a .curlrc is read.
	args := []string{"-q", "--fail", "--silent", "--show-error", "--location", "--max-redirs", "5",
		"--proto", "=https", "--proto-redir", "=https", "--tlsv1.2", "--globoff", "--noproxy", "*",
		"--connect-timeout", "15", "--max-time", strconv.Itoa(int(longest.Seconds())),
		"--speed-limit", "1024", "--speed-time", "60", "--max-filesize", strconv.FormatInt(limit, 10),
		"--user-agent", "serverdock-host"}
	args = append(append(args, c.extra...), "--url", url)
	cmd := exec.CommandContext(ctx, program, args...)
	// Made from nothing: no proxy, no other list of authorities, no file of a user.
	cmd.Env, cmd.Dir = []string{"LC_ALL=C", "HOME=/nonexistent"}, "/"
	cred := c.cred
	if cred == nil {
		cred = &syscall.Credential{Uid: nobody, Gid: nobody, Groups: []uint32{}}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: cred, Pdeathsig: syscall.SIGKILL}
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

// bounded passes on at most left bytes and stops the download that sends more.
type bounded struct {
	w    io.Writer
	left int64
	over bool
	stop func()
}

var errTooLong = errors.New("more than the download may hold")

func (b *bounded) Write(p []byte) (int, error) {
	if int64(len(p)) > b.left {
		b.over = true
		b.stop()
		return 0, errTooLong
	}
	b.left -= int64(len(p))
	return b.w.Write(p)
}

// download writes at most limit bytes of url to w. whole is the time the download has.
func (c *Curl) download(ctx context.Context, url string, limit int64, whole time.Duration, w io.Writer) error {
	name := path.Base(url)
	if !strings.HasPrefix(url, "https://") {
		return errors.New(name + " is downloaded over https only")
	}
	program, err := c.program()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, whole)
	defer cancel()
	// curl stops itself a little before it is stopped.
	cmd := c.command(ctx, program, url, limit, whole-whole/12)
	out := &bounded{w: w, left: limit, stop: cancel}
	var said capped
	cmd.Stdout, cmd.Stderr = out, &said
	// Pdeathsig follows the thread that started the child.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	err = cmd.Run()
	switch {
	case out.over:
		return fmt.Errorf("%s is larger than %d bytes", name, limit)
	case err != nil:
		if c.Log != nil && len(said.b) > 0 {
			fmt.Fprintf(c.Log, "serverdock-host: curl: %s\n", bytes.TrimSpace(said.b))
		}
		return fmt.Errorf("%s could not be downloaded: %w", name, err)
	}
	return nil
}

// FetchSmall downloads at most limit bytes.
func (c *Curl) FetchSmall(ctx context.Context, url string, limit int64) ([]byte, error) {
	var b bytes.Buffer
	if err := c.download(ctx, url, limit, release.LimitFetchSmall, &b); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// FetchBinary downloads the program into dest, which only root can open, and keeps it only
// with the size and the SHA-256 the manifest lists.
func (c *Curl) FetchBinary(ctx context.Context, url, dest string, f release.File) (err error) {
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o700)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(dest)
		}
	}()
	h := sha256.New()
	if err := c.download(ctx, url, f.Size, release.LimitFetchBinary, io.MultiWriter(out, h)); err != nil {
		return err
	}
	st, err := out.Stat()
	switch {
	case err != nil:
		return err
	case st.Size() != f.Size:
		return fmt.Errorf("the program is %d bytes, the manifest lists %d (the download was cut off)", st.Size(), f.Size)
	case hex.EncodeToString(h.Sum(nil)) != f.SHA256:
		return errors.New("the downloaded program does not have the SHA-256 the signed manifest lists")
	}
	return out.Sync()
}
