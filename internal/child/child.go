// Package child runs a reader of untrusted files in a short-lived process of our own
// program (plan 0059 D3), so that a file built to eat memory ends that process and not the
// panel, and with it every site.
//
// The process gets a fixed environment, the working directory "/", its task on stdin and a
// bounded answer on stdout. It lowers its own priority, makes itself the first to be
// killed for memory, and is ended at 96 MB of private memory, by itself and by its parent.
// It is not a sandbox: it has the service's rights.
package child

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
)

const (
	// MaxPrivate is the private memory (RssAnon) at which a child is ended.
	MaxPrivate = 96 << 20
	softLimit  = 48 << 20
	maxTask    = 64 << 10
	exitMemory = 3
	watchEvery = 50 * time.Millisecond
)

// How a child can end without an answer.
var (
	ErrMemory = errors.New("too little memory")
	ErrTime   = errors.New("it took too long")
	ErrEnded  = errors.New("the reader stopped")
)

// Program is what is started: the running program itself, the verified copy the unit
// started. Tests replace it.
var Program = "/proc/self/exe"

// Run starts the child named arg with the task and decodes its answer into out, refusing
// fields out does not have.
func Run(ctx context.Context, arg string, task, out any, maxAnswer int) error {
	in, err := json.Marshal(task)
	if err != nil || len(in) > maxTask {
		return ErrEnded
	}
	cmd := exec.CommandContext(ctx, Program, arg)
	cmd.Env, cmd.Dir = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin"}, "/"
	cmd.Stdin = bytes.NewReader(in)
	answer := &capped{max: maxAnswer}
	cmd.Stdout = answer
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		return ErrEnded
	}
	done := make(chan struct{})
	over := false
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		t := time.NewTicker(watchEvery)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if Private(cmd.Process.Pid) > MaxPrivate {
					over = true
					_ = cmd.Process.Kill()
					return
				}
			}
		}
	}()
	err = cmd.Wait()
	close(done)
	<-watched
	switch {
	case ctx.Err() != nil:
		return ErrTime
	case over || killed(cmd.ProcessState) || cmd.ProcessState.ExitCode() == exitMemory:
		return ErrMemory
	case err != nil || answer.over:
		return ErrEnded
	}
	d := json.NewDecoder(bytes.NewReader(answer.buf.Bytes()))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil {
		return ErrEnded
	}
	return nil
}

// capped keeps the buffer in a field: an embedded one brings ReadFrom, which copying uses
// and which knows no limit.
type capped struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	if c.buf.Len()+len(p) > c.max {
		c.over = true
		return 0, errors.New("the answer is too large")
	}
	return c.buf.Write(p)
}

// Private is a process's private memory in bytes (RssAnon), 0 when it is not known.
func Private(pid int) int64 {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "RssAnon:"); ok {
			n, _ := strconv.ParseInt(strings.TrimSpace(strings.TrimSuffix(v, "kB")), 10, 64)
			return n << 10
		}
	}
	return 0
}

// Serve is the child's side: it protects the server from itself, reads one task and
// writes fn's answer.
func Serve[T, A any](stdin io.Reader, stdout io.Writer, fn func(T) A) int {
	protect()
	debug.SetMemoryLimit(softLimit)
	go func() {
		for range time.Tick(watchEvery) {
			if Private(os.Getpid()) > MaxPrivate {
				os.Exit(exitMemory)
			}
		}
	}()
	var task T
	d := json.NewDecoder(io.LimitReader(stdin, maxTask))
	d.DisallowUnknownFields()
	if d.Decode(&task) != nil {
		return 2
	}
	if json.NewEncoder(stdout).Encode(fn(task)) != nil {
		return 1
	}
	return 0
}
