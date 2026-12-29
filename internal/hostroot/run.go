package hostroot

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// The new program's own check, the question to its sockets, and helper.update (plan 0062 D3).

const (
	runLimit = 30 * time.Second
	// updateStamp holds when helper.update last started.
	updateStamp = "/etc/serverdock-agent/host-updated"
	updateEvery = 10 * time.Minute
)

// maxStamp bounds what is read of a program's own check.
const maxStamp = 256

// capped keeps the first bytes written to it, one more than maxStamp at most.
type capped struct{ b []byte }

func (c *capped) Write(p []byte) (int, error) {
	c.b = append(c.b, p[:min(len(p), maxStamp+1-len(c.b))]...)
	return len(p), nil
}

func run(ctx context.Context, cred *syscall.Credential, path, command string, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, runLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, command)
	cmd.Env, cmd.Dir = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}, "/"
	cmd.WaitDelay = 5 * time.Second
	if cred != nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: cred}
	}
	cmd.Stdout = out // nil: what it prints is not read
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s failed: %w", command, err)
	}
	return nil
}

// SelfCheck runs the new program's own check, which prints "VERSION OS ARCH".
func SelfCheck(ctx context.Context, path string) (Stamp, error) {
	var out capped
	if err := run(ctx, nil, path, "selfcheck", &out); err != nil {
		return Stamp{}, err
	}
	f := strings.Fields(string(out.b))
	if len(out.b) > maxStamp || len(f) != 3 {
		return Stamp{}, errors.New("selfcheck did not say what the program is")
	}
	return Stamp{f[0], f[1], f[2]}, nil
}

// PingAs runs `ping` of the program at path in a child that has given up root for the
// agent's user and group, with no other groups. Root itself is refused.
func PingAs(path string, uid, gid uint32) func(context.Context) error {
	return func(ctx context.Context) error {
		if uid == 0 || gid == 0 {
			return errors.New("the agent's user must not be root")
		}
		return run(ctx, &syscall.Credential{Uid: uid, Gid: gid, Groups: []uint32{}}, path, "ping", nil)
	}
}

const pingTries = 3

// pingPause is between two tries; a test shortens it.
var pingPause = time.Second

// PingSockets asks each socket for "ping" and wants an answer from all. A socket has few
// places, so one dropped or busy connection is asked again.
func PingSockets(ctx context.Context, sockets ...string) error {
	for _, s := range sockets {
		for try := 1; ; try++ {
			again, err := ping(ctx, s)
			if err == nil {
				break
			}
			if !again || try == pingTries {
				return fmt.Errorf("%s: %w", s, err)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(pingPause):
			}
		}
	}
	return nil
}

// ping asks one socket; again says that asking once more may help.
func ping(ctx context.Context, socket string) (again bool, err error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, hostjob.ReadTimeout)
	defer cancel()
	res, err := hostjob.Call(ctx, socket, hostjob.Request{ID: hex.EncodeToString(b), Job: hostjob.ReadPing}, nil)
	if err != nil {
		return errors.Is(err, hostjob.ErrNoAnswer), err
	}
	if res.State != hostjob.StateSucceeded {
		return res.Reason == hostjob.ReasonBusy, fmt.Errorf("%s %s", res.State, res.Reason)
	}
	return false, nil
}

// Update is the job helper.update: Install, at most once in 10 minutes.
func (u *Updater) Update(ctx context.Context, now time.Time) error {
	// A run that cannot download does not count against the 10 minutes.
	if err := u.Fetch.Check(); err != nil {
		return err
	}
	if b, err := u.Gate.rootFile(updateStamp); err == nil {
		last, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
		if err == nil {
			if since := now.Sub(time.Unix(last, 0)); since >= 0 && since < updateEvery {
				return refusal(hostjob.ReasonTooSoon)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// Written before the run: a run that fails counts too.
	if err := writeRootFile(u.Gate.p(updateStamp), strconv.FormatInt(now.Unix(), 10)+"\n"); err != nil {
		return err
	}
	return u.Install(ctx)
}

// CheckList says every name a connected server allows is one this program can parse: a part
// of the program's own check.
func CheckList() error {
	known := slices.Concat(hostjob.Jobs(), hostjob.Reads(), []string{hostjob.JobHelperUpdate})
	for _, name := range Allowed(LevelCare) {
		if !slices.Contains(known, name) {
			return errors.New("the list names something unknown: " + name)
		}
	}
	if len(Allowed(LevelUpdates)) == 0 {
		return errors.New("the list is empty")
	}
	return nil
}
