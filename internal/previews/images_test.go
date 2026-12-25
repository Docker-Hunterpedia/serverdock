package previews

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// pushed records a build of service with image n, and its deploy in the given state.
func (s *settleRig) pushed(service int64, n int, deploy string, live bool) string {
	s.t.Helper()
	image := "sha256:" + fmt.Sprintf("%064d", n)
	s.exec(`INSERT INTO builds(service_id, number, status, trigger, ref, commit_sha, image_id, actor_kind, actor_id, created_at)
		VALUES (?1, (SELECT ifnull(MAX(number), 0) + 1 FROM builds WHERE service_id = ?1), 'succeeded', 'webhook', 'feature', ?2, ?3, 'system', 'system', 'x')`, service, shaA, image)
	s.exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, image_id, status, actor_kind, actor_id, created_at)
		VALUES (?1, (SELECT ifnull(MAX(number), 0) + 1 FROM deploys WHERE service_id = ?1), 'deploy', '{}', ?2, ?3, 'system', 'system', 'x')`, service, image, deploy)
	if live {
		s.exec(`UPDATE services SET active_deploy_id = (SELECT MAX(id) FROM deploys WHERE service_id = ?1) WHERE id = ?1`, service)
	}
	return image
}

// Plan 0045, B3: ten pushes leave one image; a failed one goes too; what another service
// uses stays; a delete takes them all and is not done while one cannot go.
func TestPreviewKeepsOneImage(t *testing.T) {
	s := newSettleRig(t, nil)
	s.open()
	there := map[string]bool{}
	var refuse error
	s.p.RemoveImage = func(_ context.Context, id string) error {
		if refuse != nil {
			return refuse
		}
		delete(there, id)
		return nil
	}
	s.p.run = func(f func()) { f() }
	var h deploy.PreviewHooks
	s.p.Hooks(&h)
	web := s.id("web")
	// The original's image, which a build of the preview may come to the same bytes as.
	shared := s.pushed(1, 99, "succeeded", true)
	there[shared] = true
	there[s.pushed(web, 99, "succeeded", false)] = true
	for n := range 10 {
		there[s.pushed(web, n, "succeeded", true)] = true
		h.Deployed(web, "succeeded")
	}
	broken := s.pushed(web, 20, "failed", false)
	there[broken] = true
	h.Deployed(web, "failed")
	queued := s.pushed(web, 21, "queued", false)
	there[queued] = true
	s.p.Daily(context.Background())
	left := func() []string {
		var out []string
		for id := range there {
			out = append(out, strings.TrimLeft(strings.TrimPrefix(id, "sha256:"), "0"))
		}
		slices.Sort(out)
		return out
	}
	if got := fmt.Sprint(left()); got != "[21 9 99]" {
		t.Fatal(got)
	}
	refuse = errors.New("in use")
	if err := h.BeforeRemove(context.Background(), web); err == nil {
		t.Fatal("the rows would go and the images stay unknown")
	}
	refuse = nil
	if err := h.BeforeRemove(context.Background(), web); err != nil || fmt.Sprint(left()) != "[99]" {
		t.Fatal(err, left())
	}
	// Nothing of another service is touched.
	if err := h.BeforeRemove(context.Background(), 1); err != nil || fmt.Sprint(left()) != "[99]" {
		t.Fatal(err, left())
	}
}
