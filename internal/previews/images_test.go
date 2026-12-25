package previews

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// engine is a Docker of names and images: an image with two names is not removed by id, and
// goes with its last name.
type engine struct {
	names  map[string]string // name -> image id
	inUse  map[string]bool   // image ids a container uses
	refuse error
}

func (e *engine) ImageIDOfTag(_ context.Context, tag string) (string, error) {
	if id := e.names[tag]; id != "" {
		return id, nil
	}
	return "", dockerapi.ErrNotFound
}

func (e *engine) ImageUntag(ctx context.Context, tag string) error {
	id, err := e.ImageIDOfTag(ctx, tag)
	if err != nil {
		return err
	}
	if e.refuse != nil {
		return e.refuse
	}
	if e.inUse[id] && e.named(id) == 1 {
		return dockerapi.ErrConflict
	}
	delete(e.names, tag)
	return nil
}

func (e *engine) ImageInspect(_ context.Context, id string) (dockerapi.ImageInfo, error) {
	if e.named(id) == 0 {
		return dockerapi.ImageInfo{}, dockerapi.ErrNotFound
	}
	return dockerapi.ImageInfo{ID: id}, nil
}

func (e *engine) named(id string) (n int) {
	for _, other := range e.names {
		if other == id {
			n++
		}
	}
	return n
}

// left are the names still there.
func (e *engine) left() string { return fmt.Sprint(slices.Sorted(maps.Keys(e.names))) }

// pushed records a build of service with image n, and its deploy in the given state.
func (s *settleRig) pushed(e *engine, service int64, n int, deploy string, live bool) (tag, image string) {
	s.t.Helper()
	image = "sha256:" + fmt.Sprintf("%064d", n)
	number := s.count("builds WHERE service_id = ?", service)
	tag = fmt.Sprintf("serverdock.invalid/s%d:b%s", service, number)
	s.exec(`INSERT INTO builds(service_id, number, status, trigger, ref, commit_sha, image_tag, image_id, actor_kind, actor_id, created_at)
		VALUES (?1, (SELECT ifnull(MAX(number), 0) + 1 FROM builds WHERE service_id = ?1), 'succeeded', 'webhook', 'feature', ?2, ?3, ?4, 'system', 'system', 'x')`, service, shaA, tag, image)
	s.exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, image_id, status, actor_kind, actor_id, created_at)
		VALUES (?1, (SELECT ifnull(MAX(number), 0) + 1 FROM deploys WHERE service_id = ?1), 'deploy', '{}', ?2, ?3, 'system', 'system', 'x')`, service, image, deploy)
	if live {
		s.exec(`UPDATE services SET active_deploy_id = (SELECT MAX(id) FROM deploys WHERE service_id = ?1) WHERE id = ?1`, service)
	}
	e.names[tag] = image
	return tag, image
}

// Plan 0045, B3: ten pushes leave one image; a failed one goes too; what another service
// uses stays; a delete takes them all and is not done while one cannot go.
func TestPreviewKeepsOneImage(t *testing.T) {
	s := newSettleRig(t, nil)
	s.open()
	e := &engine{names: map[string]string{}, inUse: map[string]bool{}}
	s.p.Images = e
	s.p.run = func(f func()) { f() }
	var h deploy.PreviewHooks
	s.p.Hooks(&h)
	web := s.id("web")
	// The original's image, which a build of the preview may come to the same bytes as.
	original, shared := s.pushed(e, 1, 99, "succeeded", true)
	s.pushed(e, web, 99, "succeeded", false)
	var last string
	for n := range 10 {
		last, _ = s.pushed(e, web, n, "succeeded", true)
		h.Deployed(web, "succeeded")
	}
	s.pushed(e, web, 20, "failed", false)
	h.Deployed(web, "failed")
	queued, _ := s.pushed(e, web, 21, "queued", false)
	s.p.Daily(context.Background())
	if want := fmt.Sprint(slices.Sorted(slices.Values([]string{original, last, queued}))); e.left() != want {
		t.Fatal(e.left(), want)
	}
	if got := s.count("deploys WHERE service_id = ? AND image_id = '"+shared+"' AND image_removed_at IS NOT NULL", web); got != "0" {
		t.Fatal("an image that is still there counts as removed")
	}
	e.refuse = errors.New("docker is away")
	if err := h.BeforeRemove(context.Background(), web); err == nil {
		t.Fatal("the rows would go and the names stay unknown")
	}
	e.refuse = nil
	if err := h.BeforeRemove(context.Background(), web); err != nil || e.left() != fmt.Sprint([]string{original}) {
		t.Fatal(err, e.left())
	}
	// Nothing of another service is touched.
	if err := h.BeforeRemove(context.Background(), 1); err != nil || e.left() != fmt.Sprint([]string{original}) {
		t.Fatal(err, e.left())
	}
}

// The same content built twice (a Rebuild) is one image with two names: both go, and a
// delete is not held by it, nor by a container that still uses the image.
func TestPreviewImageWithTwoNames(t *testing.T) {
	s := newSettleRig(t, nil)
	s.open()
	e := &engine{names: map[string]string{}, inUse: map[string]bool{}}
	s.p.Images = e
	var h deploy.PreviewHooks
	s.p.Hooks(&h)
	web := s.id("web")
	_, image := s.pushed(e, web, 1, "succeeded", false)
	s.pushed(e, web, 1, "succeeded", true)
	// The live image keeps its names.
	s.p.oldImages(context.Background(), web)
	if len(e.names) != 2 {
		t.Fatal(e.left())
	}
	if err := h.BeforeRemove(context.Background(), web); err != nil || len(e.names) != 0 {
		t.Fatal(err, e.left())
	}
	if got := s.count("deploys WHERE service_id = ? AND image_removed_at IS NULL", web); got != "0" {
		t.Fatal("the removed image is not recorded: ", got)
	}
	s.exec(`UPDATE deploys SET image_removed_at = NULL`)
	e.names["serverdock.invalid/s"+fmt.Sprint(web)+":b0"], e.inUse[image] = image, true
	if err := h.BeforeRemove(context.Background(), web); err != nil {
		t.Fatal("a delete waits for a container: ", err)
	}
}
