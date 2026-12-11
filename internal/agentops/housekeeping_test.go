package agentops

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// Plan 0019 round 2: image_list says when a cap cut the list, so cleanup never marks an
// image removed because a cut list does not show it. The op table has no build_cache.
func TestImageListPassesTruncatedThrough(t *testing.T) {
	r := newRig(t)
	entry := func(i int) string {
		return `{"Id":"sha256:` + strings.Repeat("a", 60) + fmt.Sprintf("%04d", i) + `","Size":1,"RepoTags":["x:1"]}`
	}
	var small, big []string
	for i := 0; i < 3; i++ {
		small = append(small, entry(i))
	}
	for i := 0; i < MaxImageList+3; i++ {
		big = append(big, entry(i))
	}
	r.fd.imagesJSON = "[" + strings.Join(small, ",") + "]"
	res, err := r.cl.ImageList(t.Context())
	if err != nil || len(res.Images) != 3 || res.Truncated {
		t.Fatalf("small list: %d images, truncated %v, %v", len(res.Images), res.Truncated, err)
	}
	r.fd.imagesJSON = "[" + strings.Join(big, ",") + "]"
	res, err = r.cl.ImageList(t.Context())
	if err != nil || len(res.Images) != MaxImageList || !res.Truncated {
		t.Fatalf("big list: %d images, truncated %v, %v", len(res.Images), res.Truncated, err)
	}
}

func TestBuildCacheOpIsGone(t *testing.T) {
	if _, ok := agent.SpecFor("build_cache"); ok {
		t.Fatal("the build_cache op is still in the op table (plan 0019 D3a)")
	}
	r := newRig(t)
	if _, err := r.rawCall("build_cache", Empty{}); err == nil {
		t.Fatal("an old client's build_cache call was accepted")
	}
}
