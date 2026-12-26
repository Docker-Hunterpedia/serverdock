package build

// A preview builds what a branch or a stranger's pull request holds, and BuildKit fetches and
// checks all of it out before exportMax sees a byte: a small repository can unpack to more
// than the disk holds, which the database and the apps live on too (plan 0045, C5). So the
// disks a load would fill (imageDirs: Docker's data root and a system containerd's) are
// watched while a preview builds, and while Railpack builds anything: its base images are
// large and what it downloads is not capped.

import (
	"context"
	"fmt"
	"time"
)

const (
	diskEach      = time.Second
	diskMisses    = 3
	previewInodes = 100_000 // the fewest files a preview's build leaves free
)

// dropFilledCache removes the cache of a project's previews after its build was stopped for
// a full disk: it holds what was fetched, and would keep the disk full. Never production's; a
// fork's is removed by endFork. It runs after the builder is given back.
func (b *Builder) dropFilledCache(ctx context.Context, project int64, log *LogBuffer) {
	if err := b.removeCache(ctx, project); err != nil {
		b.cfg.Log.Warn("the cache of a preview that filled the disk could not be removed", "err", err.Error())
		log.Line("== note: the cache of this project's previews could not be removed; Clear build cache removes it")
		return
	}
	log.Line("== the cache of this project's previews was removed, to give the disk back")
}

// removeCache removes the cache of one project's previews, unless a build runs.
func (b *Builder) removeCache(ctx context.Context, project int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active > 0 {
		return ErrBuildActive
	}
	if err := b.stopForClearLocked(ctx); err != nil {
		return err
	}
	_, err := b.removeCacheVolumeLocked(ctx, b.previewVolume(project))
	return err
}

// diskMargin is what a load leaves free on a disk: 5 % of it, at least 1 GB and at most
// 5 GB, so that a large disk does not refuse a load while gigabytes are free.
func diskMargin(total uint64) uint64 { return min(max(total/20, 1<<30), maxDiskMargin) }

// RoomMargin is diskMargin for a disk that something else is to fill (plan 0046, a move's
// volumes). A total of 0 is a size the server did not say: the margin is then the largest.
func RoomMargin(total uint64) uint64 {
	if total == 0 {
		return maxDiskMargin
	}
	return diskMargin(total)
}

// diskLow says what is too low on the disk of dir ("": nothing); err: it cannot be read.
func (b *Builder) diskLow(dir string) (string, error) {
	free, total, err := b.cfg.freeDisk(dir)
	if err != nil {
		return "", err
	}
	if margin := diskMargin(total); free <= margin {
		return fmt.Sprintf("only %.1f GB were free on Docker's disk, and this build keeps %.1f GB free", float64(free)/(1<<30), float64(margin)/(1<<30)), nil
	}
	if n, ok := b.cfg.freeInodes(dir); ok && n < previewInodes {
		return fmt.Sprintf("only %d more files fit on Docker's disk (free inodes)", n), nil
	}
	return "", nil
}

// watchDisk looks at the disk now and then every diskEach until the returned stop, and
// cancels the build when too little is left, or when the disk can no longer be read; stop
// says whether it was the first. A
// ServerDock that runs in a container cannot see the host's disk: that is noted in log.
func (b *Builder) watchDisk(ctx context.Context, cancel context.CancelCauseFunc, log *LogBuffer, preview bool) (stop func() (filled bool), err error) {
	refused, stopped := "so the app was not built", "the build was stopped: "
	if preview {
		refused, stopped = "so the preview was not built", "the preview's build was stopped: "
	}
	unread := &Failure{Code: CodeBuild, Msg: "the free space of Docker's disk cannot be read, " + refused}
	// A preview's full cache is dropped by itself; an app's is kept, and the build before may
	// have filled the disk with it, so the way out is named.
	way := ". Clear build cache frees what earlier builds kept"
	if preview {
		way = ""
	}
	full := func(why string) *Failure {
		return &Failure{Code: CodeBuild, Msg: stopped + why + way}
	}
	var dirs []string
	store, err := b.cfg.Docker.ImageStore(ctx)
	if err == nil {
		dirs, err = imageDirs(store)
	}
	lowest := func() (string, error) {
		for _, dir := range dirs {
			if low, err := b.diskLow(dir); low != "" || err != nil {
				return low, err
			}
		}
		return "", nil
	}
	var low string
	if err == nil {
		low, err = lowest()
	}
	switch {
	case err != nil && b.cfg.InContainer:
		log.Line("== note: ServerDock runs in a container and cannot read the free space of Docker's disk, so it is not watched during this build")
		return func() bool { return false }, nil
	case err != nil:
		return nil, unread
	case low != "":
		return nil, full(low)
	}
	done, ended := make(chan struct{}), make(chan struct{})
	filled := false // read after ended is closed
	go func() {
		defer close(ended)
		tick := time.NewTicker(b.cfg.diskEach)
		defer tick.Stop()
		for misses := 0; ; {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			switch low, err := lowest(); {
			case low != "":
				filled = true
				cancel(full(low))
				return
			case err != nil:
				if misses++; misses >= diskMisses {
					cancel(unread)
					return
				}
			default:
				misses = 0
			}
		}
	}()
	return func() bool { close(done); <-ended; return filled }, nil
}
