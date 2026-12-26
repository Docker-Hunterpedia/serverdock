package dockerapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Plan 0019 D8: /system/df as aggregates.

const dfInst = "0123456789abcdef0123456789abcdef"

func dfCache() string { return "serverdock-buildkit-cache-" + dfInst[:12] }

func dfImg(c string, size, shared, containers int) string {
	return fmt.Sprintf(`{"Id":"sha256:%s","Size":%d,"SharedSize":%d,"Containers":%d,"RepoTags":["secret-foreign/repo:tag"]}`, strings.Repeat(c, 64), size, shared, containers)
}

func dfFixture() string {
	return `{"LayersSize":900,"Images":[` + dfImg("a", 500, 100, 1) + `,` + dfImg("b", 400, 100, 0) + `,{"Id":"junk","Size":1}],
	"Containers":[
		{"Id":"c1","Names":["/foreign-name"],"SizeRw":10,"State":"running","Labels":{"x":"y"}},
		{"Id":"c2","SizeRw":20,"State":"exited","Labels":{"serverdock.instance":"` + dfInst + `"}},
		{"Id":"c3","State":"exited","Labels":{"serverdock.instance":"` + dfInst + `"}},
		{"Id":"c4","SizeRw":5,"State":"exited"}],
	"Volumes":[
		{"Name":"` + dfCache() + `","Labels":{"serverdock.builder":"` + dfInst + `"},"UsageData":{"Size":300,"RefCount":0}},
		{"Name":"foreign-vol","UsageData":{"Size":40,"RefCount":1}},
		{"Name":"foreign-unused","UsageData":{"Size":60,"RefCount":0}},
		{"Name":"nonlocal","UsageData":{"Size":-1,"RefCount":-1}},
		{"Name":"` + dfCache() + `x","Labels":{"serverdock.builder":"` + dfInst + `"},"UsageData":{"Size":7,"RefCount":0}},
		{"Name":"app-data","Labels":{"serverdock.instance":"` + dfInst + `"},"UsageData":{"Size":11,"RefCount":1}}],
	"BuildCache":[{"InUse":false,"Shared":false,"Size":100},{"InUse":true,"Size":7},{"InUse":false,"Shared":true,"Size":3}]}`
}

func TestDiskUsageDecodesAggregatesAndKeepsNoForeignNames(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /system/df", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, dfFixture()) })
	c := startHKDocker(t, mux)
	u, err := c.DiskUsage(context.Background(), dfInst, dfCache(), "serverdock.builder")
	if err != nil {
		t.Fatal(err)
	}
	if u.LayersSize != 900 || len(u.Images) != 2 || u.Images[0].Size != 500 || u.Images[1].Containers != 0 {
		t.Fatalf("images %+v layers %d", u.Images, u.LayersSize)
	}
	// Containers: ours (2, one with no size reported, both stopped), others (2, one stopped).
	if o := u.OurContainers; o.Count != 2 || o.Stopped != 2 || o.SizeRw != 20 || o.Unknown != 1 || o.StoppedSizeRw != 20 {
		t.Fatalf("ours %+v", o)
	}
	if o := u.OtherContainers; o.Count != 2 || o.Stopped != 1 || o.SizeRw != 15 || o.StoppedSizeRw != 5 {
		t.Fatalf("others %+v", o)
	}
	// The cache volume only by exact name AND label; the same-name-prefix volume with the
	// label goes to "other", and the size -1 volume is unknown, never 0.
	if v := u.BuildCacheVolume; v.Count != 1 || v.Size != 300 || v.Unused != 300 {
		t.Fatalf("cache volume %+v", v)
	}
	if v := u.OtherVolumes; v.Count != 4 || v.Size != 107 || v.Unknown != 1 || v.Unused != 67 {
		t.Fatalf("other volumes %+v", v)
	}
	if v := u.OurVolumes; v.Count != 1 || v.Size != 11 || v.Unused != 0 {
		t.Fatalf("our volumes %+v", v)
	}
	if b := u.BuildCache; b.Entries != 3 || b.Total != 110 || b.Reclaimable != 100 {
		t.Fatalf("build cache %+v", b)
	}
	raw, _ := json.Marshal(u)
	for _, foreign := range []string{"foreign-name", "foreign-vol", "foreign-unused", "nonlocal", "secret-foreign", "app-data"} {
		if strings.Contains(string(raw), foreign) {
			t.Fatalf("the result carries %q", foreign)
		}
	}
}

// The caches of previews count with the build cache.
func TestDiskUsageCountsEveryBuildCache(t *testing.T) {
	vol := func(n string) string {
		return `{"Name":"` + n + `","Labels":{"serverdock.builder":"` + dfInst + `"},"UsageData":{"Size":5,"RefCount":0}}`
	}
	body := `{"Volumes":[` + vol(dfCache()) + "," + vol(dfCache()+"-p7") + "," + vol(dfCache()+"-fabc") + `]}`
	u, err := decodeDiskUsage(strings.NewReader(body), dfInst, dfCache(), "serverdock.builder")
	if err != nil || u.BuildCacheVolume.Count != 3 || u.BuildCacheVolume.Size != 15 || u.OtherVolumes.Count != 0 {
		t.Fatalf("%+v %v", u, err)
	}
}

// A same-name volume without the label is not ServerDock's cache.
func TestDiskUsageSameNameWithoutLabelIsOther(t *testing.T) {
	body := `{"Volumes":[{"Name":"` + dfCache() + `","Labels":{"x":"y"},"UsageData":{"Size":5,"RefCount":0}}]}`
	u, err := decodeDiskUsage(strings.NewReader(body), dfInst, dfCache(), "serverdock.builder")
	if err != nil || u.BuildCacheVolume.Count != 0 || u.OtherVolumes.Count != 1 {
		t.Fatalf("%+v %v", u, err)
	}
	// Absent arrays (null) are fine.
	u, err = decodeDiskUsage(strings.NewReader(`{"Images":null,"Volumes":null,"Containers":null,"BuildCache":null,"LayersSize":0}`), dfInst, dfCache(), "serverdock.builder")
	if err != nil || len(u.Images) != 0 || u.LayersSize != 0 {
		t.Fatalf("%+v %v", u, err)
	}
}

func TestDiskUsageRefusesABodyOver16MiBAndCapsImages(t *testing.T) {
	big := `{"Images":[],"Pad":"` + strings.Repeat("x", 17<<20) + `"}`
	mux := http.NewServeMux()
	mux.HandleFunc("GET /system/df", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, big) })
	c := startHKDocker(t, mux)
	if _, err := c.DiskUsage(context.Background(), dfInst, dfCache(), "serverdock.builder"); err == nil {
		t.Fatal("a body over 16 MiB was accepted")
	}
	var b strings.Builder
	b.WriteString(`{"Images":[`)
	for i := 0; i < maxImages+3; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(fmt.Sprintf(`{"Id":"sha256:%s%04d","Size":1}`, strings.Repeat("a", 60), i))
	}
	b.WriteString(`]}`)
	u, err := decodeDiskUsage(strings.NewReader(b.String()), dfInst, dfCache(), "serverdock.builder")
	if err != nil || len(u.Images) != maxImages || !u.ImagesTruncated {
		t.Fatalf("%d images, truncated %v, %v", len(u.Images), u.ImagesTruncated, err)
	}
	for _, bad := range []string{`[]`, `{"Images":{}}`, `{"Images":[{"Id":`, ``} {
		if _, err := decodeDiskUsage(strings.NewReader(bad), dfInst, dfCache(), "serverdock.builder"); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if DiskUsageTimeout != 60*time.Second {
		t.Fatalf("the df deadline is %v", DiskUsageTimeout)
	}
	if _, err := c.DiskUsage(context.Background(), "", dfCache(), "serverdock.builder"); err == nil {
		t.Fatal("no install id accepted")
	}
}
