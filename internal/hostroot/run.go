package hostroot

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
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

func run(ctx context.Context, cred *syscall.Credential, path, command string) error {
	ctx, cancel := context.WithTimeout(ctx, runLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, command)
	cmd.Env, cmd.Dir = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}, "/"
	cmd.WaitDelay = 5 * time.Second
	if cred != nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: cred}
	}
	// What it prints is not passed on.
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s failed: %w", command, err)
	}
	return nil
}

// SelfCheck runs the new program's own check.
func SelfCheck(ctx context.Context, path string) error { return run(ctx, nil, path, "selfcheck") }

// PingAs runs `ping` of the program at path in a child that has given up root for the
// agent's user and group, with no other groups. Root itself is refused.
func PingAs(path string, uid, gid uint32) func(context.Context) error {
	return func(ctx context.Context) error {
		if uid == 0 || gid == 0 {
			return errors.New("the agent's user must not be root")
		}
		return run(ctx, &syscall.Credential{Uid: uid, Gid: gid, Groups: []uint32{}}, path, "ping")
	}
}

// PingSockets asks each socket for "ping" and wants an answer from all.
func PingSockets(ctx context.Context, sockets ...string) error {
	for _, s := range sockets {
		b := make([]byte, 16)
		if _, err := rand.Read(b); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, hostjob.ReadTimeout)
		res, err := hostjob.Call(ctx, s, hostjob.Request{ID: hex.EncodeToString(b), Job: hostjob.ReadPing}, nil)
		cancel()
		if err != nil {
			return fmt.Errorf("%s: %w", s, err)
		}
		if res.State != hostjob.StateSucceeded {
			return fmt.Errorf("%s: %s %s", s, res.State, res.Reason)
		}
	}
	return nil
}

// Update is the job helper.update: Install, at most once in 10 minutes.
func (u *Updater) Update(ctx context.Context, now time.Time) error {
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
