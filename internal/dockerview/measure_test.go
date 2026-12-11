package dockerview

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// Plan 0022 D4: the cached CLASSIFIED answer at the caps, every text at its maximum length.
// SD_MEASURE=1 go test ./internal/dockerview -run TestMeasureTheCachedAnswerAtTheCaps -v
func TestMeasureTheCachedAnswerAtTheCaps(t *testing.T) {
	if os.Getenv("SD_MEASURE") != "1" {
		t.Skip("set SD_MEASURE=1 to measure")
	}
	long := func(n int, c string) string { return strings.Repeat(c, n) }
	var inv agentops.InventoryResult
	for i := 0; i < dockerapi.InvMaxContainers; i++ {
		c := ctr(i+1, long(128, "c"), "running", fmt.Sprintf("sha256:%064x", i+1), sd("serverdock.instance", install, "serverdock.service", "7"), nil, nil)
		c.Image, c.Status = long(256, "i"), long(64, "s")
		c.Compose = dockerapi.ComposeInfo{Project: long(128, "p"), Service: long(128, "s")}
		for p := 0; p < dockerapi.InvMaxPorts; p++ {
			c.Ports = append(c.Ports, dockerapi.InvPort{IP: "255.255.255.255", Public: 65535, Private: 65535, Type: "tcp"})
		}
		for v := 0; v < dockerapi.InvMaxJoin; v++ {
			c.Volumes = append(c.Volumes, long(120, "v")+fmt.Sprintf("%08d", v))
			c.Networks = append(c.Networks, dockerapi.InvNet{Name: long(128, "n"), ID: hid(v + 1)})
		}
		inv.Containers.Items = append(inv.Containers.Items, c)
	}
	inv.Containers.Total = len(inv.Containers.Items)
	for i := 0; i < dockerapi.InvMaxImages; i++ {
		im := dockerapi.InvImage{ID: fmt.Sprintf("sha256:%064x", i+1), TagsSHA: hid(1), Size: 1 << 30, SharedSize: 1 << 20}
		for k := 0; k < dockerapi.InvMaxTags; k++ {
			im.Tags = append(im.Tags, long(256, "t"))
		}
		inv.Images.Items = append(inv.Images.Items, im)
	}
	inv.Images.Total = len(inv.Images.Items)
	for i := 0; i < dockerapi.InvMaxVolumes; i++ {
		inv.Volumes.Items = append(inv.Volumes.Items, dockerapi.InvVolume{Name: long(120, "v") + fmt.Sprintf("%08d", i), Driver: long(32, "d"), CreatedAt: "2026-01-02T03:04:05Z"})
	}
	inv.Volumes.Total = len(inv.Volumes.Items)
	for i := 0; i < dockerapi.InvMaxNetworks; i++ {
		inv.Networks.Items = append(inv.Networks.Items, dockerapi.InvNetwork{ID: hid(i + 1), Name: long(128, "n"), Driver: long(32, "d")})
	}
	inv.Networks.Total = len(inv.Networks.Items)
	g := newRig(t)
	g.service(7, long(60, "p"), long(60, "s"))
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	out := newSnapshot(inv, Facts{Install: install, Services: map[int64]ServiceLink{7: {Project: long(60, "p"), Service: long(60, "s")}}}).out(g.clk.Now())
	b, _ := json.Marshal(out)
	runtime.GC()
	runtime.ReadMemStats(&after)
	t.Logf("cached classified answer at the caps: %.2f MiB JSON; heap in use after %.1f MiB (before %.1f MiB; the op result is still held)", float64(len(b))/(1<<20), float64(after.HeapInuse)/(1<<20), float64(before.HeapInuse)/(1<<20))
	if len(b) > 2<<20 {
		t.Fatalf("over the 2 MiB target: %d bytes", len(b))
	}
}
