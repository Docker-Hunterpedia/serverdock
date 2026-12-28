//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"time"
)

// hostKeysChildArg is the argument of the child that works in a home directory.
const hostKeysChildArg = "host-keys-child"

// execKeysChild runs the task in a process of its own, which gives up root before it looks
// at anything of the account's.
func execKeysChild(ctx context.Context, t keysTask) (keysAnswer, error) {
	in, err := json.Marshal(t)
	if err != nil {
		return keysAnswer{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// The running program itself: the verified copy the unit started.
	cmd := exec.CommandContext(ctx, "/proc/self/exe", hostKeysChildArg)
	cmd.Env, cmd.Dir = []string{"PATH=" + hostEnvPath}, "/"
	cmd.Stdin = bytes.NewReader(in)
	// The account may stop its own process: it is killed at the limit, and waited for no longer.
	cmd.WaitDelay = 5 * time.Second
	out := &cappedBuffer{max: maxKeysAnswer}
	cmd.Stdout = out
	if err := cmd.Run(); err != nil {
		return keysAnswer{}, err
	}
	return decodeKeysAnswer(out.Bytes())
}

// hostKeysChildMain reads one task, becomes the account and does it. Only root's job starts
// it; anyone else who does can do no more than with their own rights.
func hostKeysChildMain(stdin io.Reader, stdout io.Writer) int {
	var t keysTask
	b, err := io.ReadAll(io.LimitReader(stdin, maxKeysTask))
	if err != nil || json.Unmarshal(b, &t) != nil || t.UID < 0 || t.GID < 0 {
		return 2
	}
	// Uid, gid and groups first. Root itself stays root, and walks root's directories only.
	if err := dropRoot(shellAccount{UID: t.UID, GID: t.GID, Groups: t.Groups}); err != nil {
		return 1
	}
	if os.Geteuid() != t.UID {
		return 1
	}
	if json.NewEncoder(stdout).Encode(doKeys(t, nil)) != nil {
		return 1
	}
	return 0
}
