package build

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

// The one way a built image reaches a Docker (plan 0045): for a build on the panel's own
// server and for image_in on an agent, with the same checks and limits.

const (
	// LoadMaxBytes and LoadMaxTime bound one archive; loadStall is how long a read of it may
	// give nothing.
	LoadMaxBytes = 10 << 30
	LoadMaxTime  = time.Hour
	loadStall    = time.Minute
	loadDiskEach = time.Second
	// loadDiskMisses reads of the free space in a row may fail.
	loadDiskMisses = 3
	// unwatchedUnpacked bounds the unpacked bytes where the disk cannot be read.
	unwatchedUnpacked = 40 << 30
	untagBound        = 30 * time.Second
)

// LoadDocker is what a load needs of Docker.
type LoadDocker interface {
	ImageInspect(ctx context.Context, ref string) (dockerapi.ImageInfo, error)
	ImageLoad(ctx context.Context, r io.Reader) (dockerapi.LoadedImage, error)
	ImageUntag(ctx context.Context, ref string) error
	ImageStore(ctx context.Context) (dockerapi.ImageStore, error)
}

// DiskFree reads a file system's free space and size.
type DiskFree func(path string) (free, total uint64, err error)

// LoadOptions is one load.
type LoadOptions struct {
	Ref  string
	Arch string
	// Unpack compares compressed layers with their diff_id; the panel's alone (ADR 0044).
	Unpack unpacker
	// Free is nil for the real one.
	Free DiskFree
	// Unwatched is called when the free space cannot be read and the load goes on all the
	// same; nil: the load is refused.
	Unwatched func()
	// Interrupt ends a pending read of the source.
	Interrupt func(cause error)
	// FromStart starts the clocks now and not at the first byte: the sender of an image_in
	// has the whole archive coming, a build on this server sends it only when it is done.
	FromStart bool

	maxBytes               int64
	stall, maxTime, diskAt time.Duration
}

// Why a load was not done. Every other error of Load is a refusal of the archive (see
// Refused) or what reading the source said.
var (
	ErrLoadTooBig   = errors.New("the image archive is larger than 10 GB")
	ErrLoadTooLong  = errors.New("loading the image took longer than 60 minutes")
	ErrLoadStalled  = errors.New("the image archive stood still for 60 seconds")
	ErrLoadDiskFull = errors.New("not enough free disk space")
	ErrLoadNoDisk   = errors.New("the free disk space cannot be read, so the image was not loaded")
	ErrLoadDocker   = errors.New("docker could not load the image")
	ErrLoadNotExact = errors.New("docker did not load exactly this build's image")
	ErrLoadNotThere = errors.New("the built image is not in Docker after the load")
	ErrLoadLabel    = errors.New("the built image carries a serverdock.* label")
	ErrLoadPlatform = errors.New("the built image is not for this server's processor")
	ErrLoadOtherID  = errors.New("docker holds another image under the build's name than the archive's")
)

// Refused reports that err is a check the archive itself did not pass.
func Refused(err error) bool {
	var r refusedError
	return errors.As(err, &r)
}

// containerdConfig is where a system containerd says where it keeps its data.
var containerdConfig = "/etc/containerd/config.toml"

// imageDirs are the directories a load fills: Docker's data root and, with the containerd
// store, containerd's, unless Docker runs that containerd itself (under the data root).
func imageDirs(s dockerapi.ImageStore) ([]string, error) {
	if s.Root == "" {
		return nil, errors.New("docker names no data root")
	}
	dirs := []string{s.Root}
	if !s.Containerd || strings.HasPrefix(s.Socket, "/run/docker/") || strings.HasPrefix(s.Socket, "/var/run/docker/") {
		return dirs, nil
	}
	root := "/var/lib/containerd"
	raw, err := os.ReadFile(containerdConfig)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			break // the key is a top-level one
		}
		if k, v, ok := strings.Cut(line, "="); ok && strings.TrimSpace(k) == "root" {
			if v = strings.TrimSpace(v); len(v) > 2 && (v[0] == '"' || v[0] == '\'') {
				if end := strings.IndexByte(v[1:], v[0]); end > 0 {
					root = v[1 : 1+end]
				}
			}
		}
	}
	return append(dirs, root), nil
}

// guard is the source of a load with its limits.
type guard struct {
	r      io.Reader
	o      *LoadOptions
	d      LoadDocker
	ctx    context.Context
	cancel context.CancelCauseFunc

	n       int64
	err     error // what the source said, not io.EOF
	started bool
	clock   *time.Timer
	dirs    []string // nil: not watched
	stop    chan struct{}
	ended   sync.WaitGroup
}

func (g *guard) Read(p []byte) (int, error) {
	if cause := context.Cause(g.ctx); cause != nil {
		return 0, cause
	}
	var quiet *time.Timer
	if g.started || g.o.FromStart {
		quiet = time.AfterFunc(g.o.stall, func() { g.cancel(ErrLoadStalled) })
	}
	n, err := g.r.Read(p)
	if quiet != nil {
		quiet.Stop()
	}
	if n > 0 && !g.started {
		if serr := g.start(); serr != nil {
			g.cancel(serr)
			return 0, serr
		}
	}
	if g.n += int64(n); g.n > g.o.maxBytes {
		g.cancel(ErrLoadTooBig)
		return 0, ErrLoadTooBig
	}
	if err != nil && !errors.Is(err, io.EOF) {
		g.err = err
	}
	return n, err
}

// start looks at the disk before the first byte goes on, and watches it until end.
func (g *guard) start() error {
	g.started = true
	if g.clock == nil {
		g.clock = time.AfterFunc(g.o.maxTime, func() { g.cancel(ErrLoadTooLong) })
	}
	s, err := g.d.ImageStore(g.ctx)
	if err != nil {
		return ErrLoadNoDisk // Docker did not say where it keeps images: nothing to go on
	}
	dirs, err := imageDirs(s)
	if err == nil {
		_, err = g.room(dirs)
	}
	switch {
	case errors.Is(err, ErrLoadDiskFull):
		return err
	case err != nil && g.o.Unwatched == nil:
		return ErrLoadNoDisk
	case err != nil:
		g.o.Unwatched()
		return nil
	}
	g.dirs = dirs
	g.ended.Add(1)
	go func() {
		defer g.ended.Done()
		tick := time.NewTicker(g.o.diskAt)
		defer tick.Stop()
		for misses := 0; ; {
			select {
			case <-g.stop:
				return
			case <-g.ctx.Done():
				return
			case <-tick.C:
			}
			switch _, err := g.room(dirs); {
			case errors.Is(err, ErrLoadDiskFull):
				g.cancel(fmt.Errorf("%w. %s", err, loadLeftover))
				return
			case err != nil:
				if misses++; misses >= loadDiskMisses {
					g.cancel(ErrLoadNoDisk)
					return
				}
			default:
				misses = 0
			}
		}
	}()
	return nil
}

const maxDiskMargin = 5 << 30

// loadLeftover is said when a load ends with part of it unpacked: the containerd store keeps
// that under a lease. From Docker 29.9 the lease lasts 8 hours and docker image prune drops
// it; before, it is containerd's own of 24 hours, which the Docker command line cannot drop.
// ServerDock does not prune by itself, because Docker then drops the leases of every pull and
// load under way, also those of others.
const loadLeftover = "Docker may keep what it had unpacked for up to a day; from Docker 29.9, docker image prune on that server frees it at once"

// room is the least a directory has free above the margin kept.
func (g *guard) room(dirs []string) (uint64, error) {
	least := ^uint64(0)
	for _, dir := range dirs {
		free, total, err := g.o.Free(dir)
		if err != nil {
			return 0, fmt.Errorf("free space: %w", err)
		}
		margin := diskMargin(total)
		if free <= margin {
			return 0, fmt.Errorf("%w: a load keeps %.1f GB free on this disk, and no more than that is left", ErrLoadDiskFull, float64(margin)/(1<<30))
		}
		least = min(least, free-margin)
	}
	return least, nil
}

func (g *guard) maxUnpacked() int64 {
	if g.dirs == nil {
		return unwatchedUnpacked
	}
	room, err := g.room(g.dirs)
	if err != nil {
		return 0
	}
	return int64(min(room, 1<<62))
}

func (g *guard) end() {
	if g.clock != nil {
		g.clock.Stop()
	}
	close(g.stop)
	g.ended.Wait()
}

// Load checks the archive from src and loads it into Docker under o.Ref, and returns the
// image's id as Docker reports it. After a failure the name is removed again, by name and
// unforced, if it was not there before. ctx ends the load; so does every limit (but see
// NameMayAppear).
func Load(ctx context.Context, d LoadDocker, src io.Reader, o LoadOptions) (id string, err error) {
	if o.Free == nil {
		o.Free = diskFree
	}
	if o.maxBytes == 0 {
		o.maxBytes = LoadMaxBytes
	}
	if o.stall == 0 {
		o.stall = loadStall
	}
	if o.maxTime == 0 {
		o.maxTime = LoadMaxTime
	}
	if o.diskAt == 0 {
		o.diskAt = loadDiskEach
	}
	_, ierr := d.ImageInspect(ctx, o.Ref)
	absent := errors.Is(ierr, dockerapi.ErrNotFound)

	lctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	g := &guard{r: src, o: &o, d: d, ctx: lctx, cancel: cancel, stop: make(chan struct{})}
	defer g.end()
	if o.FromStart {
		g.clock = time.AfterFunc(o.maxTime, func() { cancel(ErrLoadTooLong) })
	}
	if o.Interrupt != nil {
		unhook := context.AfterFunc(lctx, func() { o.Interrupt(context.Cause(lctx)) })
		defer unhook()
	}
	defer func() {
		if err != nil && absent {
			uctx, ucancel := context.WithTimeout(context.WithoutCancel(ctx), untagBound)
			defer ucancel()
			if uerr := d.ImageUntag(uctx, o.Ref); uerr != nil && !errors.Is(uerr, dockerapi.ErrNotFound) {
				err = &leftError{err}
			}
		}
	}()

	pr, pw := io.Pipe()
	type loadRes struct {
		names []string
		err   error
	}
	loaded := make(chan loadRes, 1)
	go func() {
		li, err := d.ImageLoad(lctx, pr)
		pr.CloseWithError(errors.New("load ended"))
		loaded <- loadRes{li.Names, err}
	}()
	image, rerr := relay(lctx, pw, g, relayOptions{Tag: o.Ref, Arch: o.Arch, Unpack: o.Unpack, MaxUnpacked: g.maxUnpacked})
	if rerr != nil {
		pw.CloseWithError(rerr) // Docker never sees a whole archive
	} else {
		_ = pw.Close()
	}
	lr := <-loaded

	switch cause := context.Cause(lctx); {
	case cause != nil && rerr == nil:
		// Docker had the whole archive: its older image store loads it all the same.
		return "", &lateError{cause}
	case cause != nil:
		return "", cause
	case rerr != nil && g.err != nil: // what the source said is the reason
		return "", g.err
	case rerr != nil && Refused(rerr):
		return "", rerr
	case lr.err != nil:
		return "", fmt.Errorf("%w: %w", ErrLoadDocker, lr.err)
	case rerr != nil:
		return "", refusedError("the image archive cannot be read: " + rerr.Error())
	case !loadedOK(lr.names, o.Ref):
		return "", ErrLoadNotExact
	}
	info, err := d.ImageInspect(lctx, o.Ref)
	switch {
	case err != nil:
		return "", ErrLoadNotThere
	case info.HasReservedLabel:
		return "", ErrLoadLabel
	case info.OS != "linux" || info.Architecture != o.Arch:
		return "", ErrLoadPlatform
	case info.ID != image.manifest && info.ID != image.config:
		return "", ErrLoadOtherID
	}
	return info.ID, nil
}

// leftError is a failed load whose name could not be removed again.
type leftError struct{ err error }

func (e *leftError) Error() string { return e.err.Error() }
func (e *leftError) Unwrap() error { return e.err }

// lateError is a load ended after Docker had the whole archive.
type lateError struct{ err error }

func (e *lateError) Error() string { return e.err.Error() }
func (e *lateError) Unwrap() error { return e.err }

// NameMayAppear reports that a failed Load can still leave an image under its name, after
// Load has returned: Docker's older image store does not stop a load that it has in full.
func NameMayAppear(err error) bool {
	var l *lateError
	return errors.As(err, &l)
}

// NameLeft reports that a failed Load could not remove what it left under its name.
func NameLeft(err error) bool {
	var l *leftError
	return errors.As(err, &l)
}

// DiskSpace is the free and whole size of the disk that holds path.
func DiskSpace(path string) (free, total uint64, err error) { return diskFree(path) }
