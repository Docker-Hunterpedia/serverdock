package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// The swap file (plan 0049 D7): one file of ours, written with zeros, with a swap unit of
// ours. /etc/fstab is not touched, and swap that is not ours is left alone. A failure takes
// back what was made; a job that was killed leaves what the next make or remove clears.

const (
	swapFile = checks.HostStateDir + "/swapfile"
	// swapUnit is the unit name systemd derives from swapFile.
	swapUnit     = `var-lib-serverdock\x2dhost-swapfile.swap`
	swapUnitPath = "/etc/systemd/system/" + swapUnit
	procSwaps    = "/proc/swaps"
	procMemInfo  = "/proc/meminfo"

	magicExt = 0xEF53
	magicXFS = 0x58465342

	// swapMargin is the memory that must stay free beside what comes back from the swap.
	swapMargin = 128 << 20
)

const swapUnitText = unitHeader + `
[Unit]
Description=ServerDock: swap file

[Swap]
What=` + swapFile + `

[Install]
WantedBy=swap.target
`

// swaps reads /proc/swaps and says which line is ours.
func (e *installEnv) swaps() (ours *hostjob.Swap, others []hostjob.Swap, err error) {
	b, err := readCapped(e.p(procSwaps), 64<<10)
	if err != nil {
		return nil, nil, err
	}
	for _, s := range hostjob.ParseSwaps(b) {
		if s.Path == swapFile {
			ours = &s
		} else {
			others = append(others, s)
		}
	}
	return ours, others, nil
}

// swapLeft says something of ours is there.
func (e *installEnv) swapLeft() bool {
	_, ferr := os.Lstat(e.p(swapFile))
	exists, ours := e.ourUnitFile(swapUnitPath)
	return ferr == nil || exists && ours
}

// swapOff turns our swap off and removes the unit and the file. It returns a reason when
// the swap has to stay: then nothing of it is removed. With nothing there it does nothing.
func (e *installEnv) swapOff(ctx context.Context, run func(context.Context, ...string) error) string {
	active, _, err := e.swaps()
	if err != nil {
		return hostjob.ReasonUnsupported
	}
	exists, ours := e.ourUnitFile(swapUnitPath)
	if exists && !ours {
		return hostjob.ReasonForeignFile
	}
	if active != nil {
		b, err := readCapped(e.p(procMemInfo), 64<<10)
		if err != nil {
			return hostjob.ReasonSwapMemory
		}
		_, available, ok := hostjob.ParseMemInfo(b)
		if active.Used > 0 && (!ok || active.Used+swapMargin > available) {
			return hostjob.ReasonSwapMemory
		}
		// Stopped, not disabled: swap that stays on must come back after a restart.
		if ours {
			_ = run(ctx, "systemctl", "stop", "--", swapUnit)
		}
		if still, _, err := e.swaps(); err != nil || still != nil {
			_ = run(ctx, "swapoff", "--", swapFile)
		}
		// An active swap file is never removed.
		if still, _, err := e.swaps(); err != nil || still != nil {
			return failedReason(ctx)
		}
	}
	if ours {
		_ = run(ctx, "systemctl", "disable", "--", swapUnit)
		if err := removeIfExists(e.p(swapUnitPath)); err != nil {
			return hostjob.ReasonCommand
		}
	}
	if err := removeIfExists(e.p(swapFile)); err != nil {
		return hostjob.ReasonCommand
	}
	if ours {
		if err := run(ctx, "systemctl", "daemon-reload"); err != nil {
			return failedReason(ctx)
		}
	}
	return ""
}

func (h *hostJobEnv) gib() uint64 {
	if h.GiB > 0 {
		return h.GiB
	}
	return 1 << 30
}

// swapFS says the file system can hold a swap file, and how much is free.
func (h *hostJobEnv) swapFS() (ok bool, free uint64) {
	dir := h.Install.p(checks.HostStateDir)
	if _, err := os.Stat(dir); err != nil {
		dir = filepath.Dir(dir)
	}
	if h.Statfs == nil {
		return false, 0
	}
	typ, free, err := h.Statfs(dir)
	return err == nil && (typ == magicExt || typ == magicXFS), free
}

// writeZeros creates the file and fills it: a swap file must have no holes.
func writeZeros(ctx context.Context, path string, size uint64) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	buf := make([]byte, 1<<20)
	for left := size; left > 0; {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := min(left, uint64(len(buf)))
		if _, err := f.Write(buf[:n]); err != nil {
			return err
		}
		left -= n
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return f.Close()
}

func runSwapMake(ctx context.Context, h *hostJobEnv, v map[string]string, step func(string), out *hostjob.Output) string {
	e := h.Install
	n, err := strconv.ParseUint(v["size"], 10, 8)
	if err != nil {
		return hostjob.ReasonBadValue
	}
	size := n * h.gib()
	ours, others, err := e.swaps()
	if err != nil {
		return hostjob.ReasonUnsupported
	}
	if exists, mine := e.ourUnitFile(swapUnitPath); exists && !mine {
		return hostjob.ReasonForeignFile
	}
	enable := func() bool {
		if err := e.writeSystemFile(swapUnitPath, []byte(swapUnitText), 0o644); err != nil {
			return false
		}
		return h.do(ctx, out, "systemctl", "daemon-reload") == nil && h.do(ctx, out, "systemctl", "enable", "--now", "--", swapUnit) == nil
	}
	if ours != nil {
		// Asked twice, or killed after the swap went on: the same size is done.
		st, err := os.Lstat(e.p(swapFile))
		switch {
		case err != nil || uint64(st.Size()) != size:
			return hostjob.ReasonSwapOurs
		case !enable():
			return failedReason(ctx)
		}
		return ""
	}
	if len(others) > 0 {
		return hostjob.ReasonSwapExists
	}
	if err := os.MkdirAll(e.p(checks.HostStateDir), 0o755); err != nil {
		return hostjob.ReasonCommand
	}
	if ok, _ := h.swapFS(); !ok {
		return hostjob.ReasonSwapFS
	}
	// What an earlier run left half made goes first, so that its space counts as free.
	if r := e.swapOff(ctx, h.runner(out)); r != "" {
		return r
	}
	if _, free := h.swapFS(); free < size+2*h.gib() {
		return hostjob.ReasonSwapSpace
	}
	step(hostjob.StepWorking)
	err = writeZeros(ctx, e.p(swapFile), size)
	if err == nil {
		err = h.do(ctx, out, "mkswap", "--", swapFile)
	}
	if err == nil && !enable() {
		err = errExit
	}
	if err == nil {
		if now, _, serr := e.swaps(); serr != nil || now == nil {
			err = errExit
		}
	}
	if err == nil {
		return ""
	}
	out.Add(err.Error())
	reason := failedReason(ctx)
	if errors.Is(err, syscall.ENOSPC) {
		reason = hostjob.ReasonSwapSpace
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupLimit)
	defer cancel()
	if r := e.swapOff(cctx, h.runner(out)); r != "" {
		e.say("host-job: what was made of the swap file could not all be removed (%s): %s", r, swapFile)
	}
	return reason
}

func runSwapRemove(ctx context.Context, h *hostJobEnv, _ map[string]string, step func(string), out *hostjob.Output) string {
	step(hostjob.StepWorking)
	return h.Install.swapOff(ctx, h.runner(out))
}

// swapSettings is the swap as the pages show it.
func (h *hostJobEnv) swapSettings() hostjob.SwapState {
	e := h.Install
	s := hostjob.SwapState{Other: []hostjob.SwapInfo{}}
	ours, others, _ := e.swaps()
	s.Active = ours != nil
	if st, err := os.Lstat(e.p(swapFile)); err == nil {
		s.SizeBytes, s.Leftover = uint64(st.Size()), ours == nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		s.Leftover = true
	}
	for _, o := range others {
		s.Other = append(s.Other, hostjob.SwapInfo{Path: hostjob.Clean(strings.ReplaceAll(o.Path, `\040`, " "), 200), SizeBytes: o.Size})
	}
	s.Supported, s.Free = h.swapFS()
	if b, err := readCapped(e.p(procMemInfo), 64<<10); err == nil {
		s.Memory, _, _ = hostjob.ParseMemInfo(b)
	}
	return s
}
