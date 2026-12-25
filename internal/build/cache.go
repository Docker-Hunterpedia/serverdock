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
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

// PreviewCacheMB caps the cache of a project's previews, and of a fork's build.
const PreviewCacheMB = 2048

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
	var out []string
	for _, v := range list.Items {
		if strings.HasPrefix(v.Name, prefix) && IsCacheVolume(v.Name, b.cfg.Instance) && v.SD.Labels[LabelBuilder] == b.cfg.Instance {
			out = append(out, v.Name)
		}
	}
	return out, nil
}

// dropForkCachesLocked removes the builder, if it still holds one, and every fork's cache:
// this build's, and any that an earlier process could not remove. b.mu is held and no build
// is counted.
func (b *Builder) dropForkCachesLocked(ctx context.Context) error {
	forks, err := b.cacheVolumes(ctx, b.volume()+"-f")
	if err != nil {
		return errors.New("the build caches could not be listed: " + agent.CleanText(err.Error(), 200))
	}
	if len(forks) == 0 {
		return nil
	}
	if err := b.endLocked(ctx); err != nil {
		return err
	}
	// A stopped container keeps its volume in use.
	info, ierr := b.cfg.Docker.ContainerInspect(ctx, b.name())
	if ierr == nil && info.Labels[LabelBuilder] == b.cfg.Instance {
		if err := b.retire(ctx, info); err != nil {
			return err
		}
	}
	var first error
	for _, v := range forks {
		if err := b.cfg.Docker.VolumeRemove(ctx, v); err != nil && !errors.Is(err, dockerapi.ErrNotFound) && first == nil {
			first = errors.New("the cache of a fork's build could not be removed: " + agent.CleanText(err.Error(), 200))
		}
	}
	return first
}

// endFork removes a fork's cache after its build. It does not use the build's context.
func (b *Builder) endFork(ctx context.Context, log *LogBuffer) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active > 0 {
		return // the next start or fork's build removes it
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), clearCacheRemoveBound)
	defer cancel()
	if err := b.dropForkCachesLocked(ctx); err != nil {
		b.cfg.Log.Warn(err.Error())
		log.Line("== note: the cache of this build could not be removed now; it is removed at the next start of ServerDock or with the next build of a fork")
	}
}

// RemoveCache removes the cache of a project's previews, when no preview of it is left.
// removed is false when there was none.
func (b *Builder) RemoveCache(ctx context.Context, project int64) (removed bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active > 0 {
		return false, ErrBuildActive
	}
	if err := b.stopForClearLocked(ctx); err != nil {
		return false, err
	}
	return b.removeCacheVolumeLocked(ctx, b.previewVolume(project))
}
