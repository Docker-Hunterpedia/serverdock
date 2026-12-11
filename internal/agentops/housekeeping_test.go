package agentops

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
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

func TestDiskUsageThroughTheAgent(t *testing.T) {
	r := newRig(t)
	vol := "serverdock-buildkit-cache-" + testInstance[:12]
	r.fd.dfJSON = `{"LayersSize":10,"Images":[{"Id":"` + imgID + `","Size":10,"SharedSize":0,"Containers":1}],
		"Volumes":[{"Name":"` + vol + `","Labels":{"serverdock.builder":"` + testInstance + `"},"UsageData":{"Size":99,"RefCount":0}},{"Name":"someone-else","UsageData":{"Size":5,"RefCount":0}}]}`
	u, err := r.cl.DiskUsage(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(u.Images) != 1 || u.BuildCacheVolume.Size != 99 || u.OtherVolumes.Size != 5 || u.OtherVolumes.Count != 1 {
		t.Fatalf("%+v", u)
	}
	// A bad request body is refused by the agent.
	if _, err := r.rawCall(agent.OpDiskUsage, map[string]any{"x": 1}); !IsCode(err, agent.CodeInvalid) {
		t.Fatalf("unexpected args: %v", err)
	}
}

func TestCheckDiskUsageRefusesBadNumbers(t *testing.T) {
	good := DiskUsageResult{LayersSize: -1, Images: []dockerapi.DFImage{{ID: imgID, Size: 1, SharedSize: -1, Containers: -1}}}
	if err := checkDiskUsage(good); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(*DiskUsageResult){
		"layers":          func(r *DiskUsageResult) { r.LayersSize = -2 },
		"image size":      func(r *DiskUsageResult) { r.Images[0].Size = -1 },
		"image id":        func(r *DiskUsageResult) { r.Images[0].ID = "nginx" },
		"container size":  func(r *DiskUsageResult) { r.OurContainers.SizeRw = -1 },
		"volume size":     func(r *DiskUsageResult) { r.OtherVolumes.Size = -1 },
		"volume unknown":  func(r *DiskUsageResult) { r.BuildCacheVolume.Unknown = -1 },
		"cache total":     func(r *DiskUsageResult) { r.BuildCache.Total = -5 },
		"cache reclaimed": func(r *DiskUsageResult) { r.BuildCache.Reclaimable = -5 },
		"too many images": func(r *DiskUsageResult) {
			r.Images = make([]dockerapi.DFImage, MaxImageList+1)
			for i := range r.Images {
				r.Images[i] = dockerapi.DFImage{ID: imgID}
			}
		},
	} {
		r := good
		r.Images = append([]dockerapi.DFImage(nil), good.Images...)
		mod(&r)
		if err := checkDiskUsage(r); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestDiskUsageOpTableEntry(t *testing.T) {
	s, ok := agent.SpecFor(agent.OpDiskUsage)
	if !ok || s.MaxResult != 1<<20 || s.Timeout != 60*time.Second || s.RemoteOK {
		t.Fatalf("%+v (found %v)", s, ok)
	}
}
