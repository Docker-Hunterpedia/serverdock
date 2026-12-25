package agentops

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/datadir"
)

// Plan 0046 C: an enrolled server's "own list", the images this agent brought. It is the
// images it pulled that were not there before (own-images.json, beside pulled.json) and the
// built images it loaded (built.json). Only these does the panel see in the mode own, and only
// these can image_remove take; docker_remove_foreign refuses them in every mode.

func ownImagesFile(pulledFile string) string {
	if pulledFile == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(pulledFile), "own-images.json")
}

// imagesBefore is the ids Docker has now; known is false when it cannot be said of every id,
// and then nothing pulled counts as brought.
func (h *handlers) imagesBefore(ctx context.Context) (ids map[string]bool, known bool) {
	list, truncated, err := h.Docker.ImageList(ctx)
	if err != nil || truncated {
		return nil, false
	}
	ids = make(map[string]bool, len(list))
	for _, i := range list {
		ids[i.ID] = true
	}
	return ids, true
}

// isOwnImage reports whether this agent brought the image with this id and these tags.
func (h *handlers) isOwnImage(id string, tags []string) bool {
	if h.own.has(id) || h.built.hasID(id) {
		return true
	}
	return slices.ContainsFunc(tags, func(t string) bool {
		e, ok := h.built.get(t)
		return ok && !e.notOurs(id)
	})
}

// loadingName reports whether one of the names belongs to a load that may still be going on.
func (h *handlers) loadingName(tags []string) bool {
	return slices.ContainsFunc(tags, func(t string) bool {
		e, ok := h.built.get(t)
		return ok && e.unsure()
	})
}

// ownIDs is the own list by id, for the panel's classification.
func (h *handlers) ownIDs() []string {
	ids := h.own.all()
	for _, e := range h.built.all() {
		if strings.HasPrefix(e.ID, "sha256:") && !slices.Contains(ids, e.ID) {
			ids = append(ids, e.ID)
		}
	}
	return ids
}

func (p *pulledSet) all() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.ids)
}

// forgetGone drops from the list the pulled images Docker no longer has: root removed them, and
// one that comes back was brought by somebody else. The list is read before Docker's, so an
// image pulled meanwhile is not looked for.
func (h *handlers) forgetGone(ctx context.Context) {
	was := h.own.all()
	if len(was) == 0 {
		return
	}
	now, known := h.imagesBefore(ctx)
	if !known {
		return
	}
	if gone := slices.DeleteFunc(was, func(id string) bool { return now[id] }); len(gone) > 0 {
		if err := h.own.drop(gone...); err != nil {
			h.Log.Warn("the list of pulled images could not be saved", "err", agent.CleanText(err.Error(), 128))
		}
	}
}

// drop forgets images that were removed: one that comes back was brought by somebody else.
func (p *pulledSet) drop(ids ...string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ids = slices.DeleteFunc(slices.Clone(p.ids), func(x string) bool { return slices.Contains(ids, x) })
	if p.path == "" {
		return nil
	}
	raw, _ := json.Marshal(p.ids)
	return datadir.WriteAtomic(p.path, raw, 0o600)
}
