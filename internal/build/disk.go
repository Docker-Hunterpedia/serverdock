package build

// A preview builds what a branch or a stranger's pull request holds, and BuildKit fetches and
// checks all of it out before exportMax sees a byte: a small repository can unpack to more
// than the disk holds, which the database and the apps live on too (plan 0045, C5). So the
// disk of Docker's data root is watched while a preview builds.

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

// diskMargin is what a load leaves free on a disk: 5 % of it, at least 1 GB and at most
// 5 GB, so that a large disk does not refuse a load while gigabytes are free.
func diskMargin(total uint64) uint64 { return min(max(total/20, 1<<30), 5<<30) }

// diskLow says what is too low on the disk of dir ("": nothing); err: it cannot be read.
func (b *Builder) diskLow(dir string) (string, error) {
	free, total, err := b.cfg.freeDisk(dir)
	if err != nil {
		return "", err
	}
	if margin := diskMargin(total); free <= margin {
		return fmt.Sprintf("only %.1f GB were free on Docker's disk, and a preview's build keeps %.1f GB free", float64(free)/(1<<30), float64(margin)/(1<<30)), nil
	}
	if n, ok := b.cfg.freeInodes(dir); ok && n < previewInodes {
		return fmt.Sprintf("only %d more files fit on Docker's disk (free inodes)", n), nil
	}
	return "", nil
}

// watchDisk looks at the disk now and then every diskEach until the returned stop, and
// cancels the build when too little is left, or when the disk can no longer be read. A
// ServerDock that runs in a container cannot see the host's disk: that is noted in log.
func (b *Builder) watchDisk(ctx context.Context, cancel context.CancelCauseFunc, log *LogBuffer) (stop func(), err error) {
	unread := &Failure{Code: CodeBuild, Msg: "the free space of Docker's disk cannot be read, so the preview was not built"}
	full := func(why string) *Failure {
		return &Failure{Code: CodeBuild, Msg: "the preview's build was stopped: " + why}
	}
	root, err := b.cfg.Docker.DataRoot(ctx)
	var low string
	if err == nil {
		low, err = b.diskLow(root)
	}
	switch {
	case err != nil && b.cfg.InContainer:
		log.Line("== note: ServerDock runs in a container and cannot read the free space of Docker's disk, so it is not watched during this build")
		return func() {}, nil
	case err != nil:
		return nil, unread
	case low != "":
		return nil, full(low)
	}
	done, ended := make(chan struct{}), make(chan struct{})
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
			switch low, err := b.diskLow(root); {
			case low != "":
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
	return func() { close(done); <-ended }, nil
}
