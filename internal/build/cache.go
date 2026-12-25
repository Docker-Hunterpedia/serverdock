package build

// The build caches (plan 0045, C5). Production keeps the one volume it always had. The
// previews of one project share a volume of their own, and a fork's build gets a fresh
// one that is removed at its end, so that nothing a preview's code writes into a cache is
// read by production, by another project or by the next fork. Each has the builder label,
// and one BuildKit container runs at a time: a change of cache replaces it.

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

// PreviewCacheMB caps the cache of a project's previews, and of a fork's build; a smaller
// build cache size of the operator counts instead.
const PreviewCacheMB = 2048

// previewCaches is how many projects keep a cache of their previews at a time: BuildKit
// trims only the cache it has open, so without a count the disk grows with the projects.
const previewCaches = 2

// sweepBound bounds what Sweep does while it holds the builder: stopping what an earlier
// process left, and listing the volumes.
const sweepBound = 20 * time.Second

// IsCacheVolume reports whether name is a build cache volume of the install: production's,
// or one of a preview. Who owns a volume of that name is told by its builder label.
func IsCacheVolume(name, instance string) bool {
	base := CacheVolumeName(instance)
	return name == base || strings.HasPrefix(name, base+"-")
}

func (b *Builder) previewVolume(project int64) string {
	return b.volume() + "-p" + strconv.FormatInt(project, 10)
}

// cacheFor is the volume the build of a preview uses, or production's for nil.
func (b *Builder) cacheFor(p *Preview) string {
	switch {
	case p == nil:
		return b.volume()
	case p.Fork:
		return b.volume() + "-f" + strings.ToLower(rand.Text()[:16])
	}
	return b.previewVolume(p.Project)
}

// cacheVolumes are ServerDock's cache volumes that exist and whose name starts with prefix.
func (b *Builder) cacheVolumes(ctx context.Context, prefix string) ([]string, error) {
	list, err := b.cfg.Docker.VolumeListAll(ctx)
	if err != nil {
		return nil, err
	}
	if list.Truncated {
		b.cfg.Log.Warn("there are too many volumes to list all of them: a build cache may be missed")
	}
	var out []string
	for _, v := range list.Items {
		if strings.HasPrefix(v.Name, prefix) && IsCacheVolume(v.Name, b.cfg.Instance) && v.SD.Labels[LabelBuilder] == b.cfg.Instance {
			out = append(out, v.Name)
		}
	}
	return out, nil
}

// trimPreviewCaches removes, before volume is used, the caches of other projects' previews
// beyond previewCaches, those made first first. b.mu is held, no build is counted and no
// container has one of them. What cannot be removed is logged: the build goes on.
func (b *Builder) trimPreviewCaches(ctx context.Context, volume string) {
	prefix := b.volume() + "-p"
	if !strings.HasPrefix(volume, prefix) {
		return
	}
	list, err := b.cfg.Docker.VolumeListAll(ctx)
	if err != nil {
		b.cfg.Log.Warn("the caches of previews could not be counted", "err", agent.CleanText(err.Error(), 200))
		return
	}
	var others []dockerapi.InvVolume
	for _, v := range list.Items {
		if v.Name != volume && strings.HasPrefix(v.Name, prefix) && v.SD.Labels[LabelBuilder] == b.cfg.Instance {
			others = append(others, v)
		}
	}
	made := func(v dockerapi.InvVolume) time.Time {
		t, _ := time.Parse(time.RFC3339Nano, v.CreatedAt)
		return t
	}
	slices.SortFunc(others, func(x, y dockerapi.InvVolume) int { return made(x).Compare(made(y)) })
	for _, v := range others[:max(0, len(others)-(previewCaches-1))] {
		if _, err := b.removeCacheVolumeLocked(ctx, v.Name); err != nil {
			b.cfg.Log.Warn(err.Error())
		}
	}
}

// staleForksLocked lists the caches of forks' builds that are there while none runs, and
// ends the builder, which keeps its own in use. b.mu is held and no build is counted. A
// fork's cache has a random name that is never used again, so the caller removes them
// without b.mu: a build that waits for that lock cannot be cancelled.
func (b *Builder) staleForksLocked(ctx context.Context) ([]string, error) {
	forks, err := b.cacheVolumes(ctx, b.volume()+"-f")
	if err != nil {
		return nil, errors.New("the build caches could not be listed: " + agent.CleanText(err.Error(), 200))
	}
	if len(forks) == 0 {
		return nil, nil
	}
	if err := b.endLocked(ctx); err != nil {
		return nil, err
	}
	// A stopped container keeps its volume in use.
	info, ierr := b.cfg.Docker.ContainerInspect(ctx, b.name())
	if ierr == nil && info.Labels[LabelBuilder] == b.cfg.Instance {
		if err := b.retire(ctx, info); err != nil {
			return nil, err
		}
	}
	return forks, nil
}

// removeForks removes the caches staleForksLocked named, under a bound of their own.
func (b *Builder) removeForks(ctx context.Context, forks []string) error {
	ctx, cancel := context.WithTimeout(ctx, clearCacheRemoveBound)
	defer cancel()
	var first error
	for _, v := range forks {
		if err := b.cfg.Docker.VolumeRemove(ctx, v); err != nil && !errors.Is(err, dockerapi.ErrNotFound) && first == nil {
			first = errors.New("the cache of a fork's build could not be removed: " + agent.CleanText(err.Error(), 200))
		}
	}
	return first
}

// endFork removes a fork's cache after its build. When ctx has ended (a cancel, a shutdown)
// the volume is left, and Sweep removes it: deleting it can take minutes.
func (b *Builder) endFork(ctx context.Context, log *LogBuffer) {
	const later = "== note: the cache of this build could not be removed now; it is tried again"
	if ctx.Err() != nil {
		log.Line("== note: the cache of this build is removed later")
		return
	}
	b.mu.Lock()
	if b.active > 0 {
		b.mu.Unlock()
		return // the next start or fork's build removes it
	}
	sctx, cancel := context.WithTimeout(ctx, sweepBound)
	forks, err := b.staleForksLocked(sctx)
	cancel()
	b.mu.Unlock()
	if err == nil {
		err = b.removeForks(ctx, forks)
	}
	if err != nil {
		b.cfg.Log.Warn(err.Error())
		log.Line(later)
	}
}

// RemoveUnused removes the cache of the previews of every project that is not in keep. With
// none to remove it does nothing, and the builder is not stopped.
func (b *Builder) RemoveUnused(ctx context.Context, keep []int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	there, err := b.cacheVolumes(ctx, b.volume()+"-p")
	if err != nil {
		return errors.New("the build caches could not be listed: " + agent.CleanText(err.Error(), 200))
	}
	there = slices.DeleteFunc(there, func(v string) bool {
		return slices.ContainsFunc(keep, func(project int64) bool { return v == b.previewVolume(project) })
	})
	if len(there) == 0 {
		return nil
	}
	if b.active > 0 {
		return ErrBuildActive
	}
	if err := b.stopForClearLocked(ctx); err != nil {
		return err
	}
	var first error
	for _, v := range there {
		if _, err := b.removeCacheVolumeLocked(ctx, v); err != nil && first == nil {
			first = err
		}
	}
	return first
}
