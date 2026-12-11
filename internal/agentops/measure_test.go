package agentops

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"testing"
)

// Plan 0022 D4: the memory cost at the caps, with every text field at its maximum
// length. Gated: SD_MEASURE=1 go test ./internal/agentops -run TestMeasureInventoryAtTheCaps -v
//
// A fake daemon streams generated JSON (1,000 real images with maximum-length names are
// slow to create). It measures the op result's size (the 4 MiB MaxResult must hold) and
// the heap in use after the op against the heap before it.
func TestMeasureInventoryAtTheCaps(t *testing.T) {
	if os.Getenv("SD_MEASURE") != "1" {
		t.Skip("set SD_MEASURE=1 to measure")
	}
	long := func(n int, c string) string { return strings.Repeat(c, n) }
	m := http.NewServeMux()
	m.HandleFunc("GET /containers/json", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "[")
		for i := 0; i < 1100; i++ {
			if i > 0 {
				io.WriteString(w, ",")
			}
			var ports, vols []string
			for p := 0; p < 8; p++ {
				ports = append(ports, fmt.Sprintf(`{"IP":"255.255.255.255","PrivatePort":65535,"PublicPort":65535,"Type":"tcp"}`))
				vols = append(vols, fmt.Sprintf(`{"Type":"volume","Name":"%s"}`, long(120, "v")+fmt.Sprintf("%08d", p)))
			}
			var nets []string
			for n := 0; n < 8; n++ {
				nets = append(nets, fmt.Sprintf(`"%s":{"NetworkID":"%s"}`, long(120, "n")+fmt.Sprintf("%08d", n), hexid(n+1)))
			}
			fmt.Fprintf(w, `{"Id":"%s","Names":["/%s"],"Image":"%s","ImageID":"%s","State":"running","Status":"%s","Created":1700000000,
			"Labels":{"com.docker.compose.project":"%s","com.docker.compose.service":"%s","serverdock.instance":"%s","serverdock.service":"7"},
			"Ports":[%s],"Mounts":[%s],"NetworkSettings":{"Networks":{%s}}}`,
				hexid(i+1), long(128, "c"), long(256, "i"), imgID, long(64, "s"), long(128, "p"), long(128, "s"), testInstance,
				strings.Join(ports, ","), strings.Join(vols, ","), strings.Join(nets, ","))
		}
		io.WriteString(w, "]")
	})
	m.HandleFunc("GET /images/json", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "[")
		for i := 0; i < 1100; i++ {
			if i > 0 {
				io.WriteString(w, ",")
			}
			var tags []string
			for t := 0; t < 6; t++ {
				tags = append(tags, `"`+long(240, "t")+fmt.Sprintf("%08d", t)+`"`)
			}
			fmt.Fprintf(w, `{"Id":"sha256:%s","RepoTags":[%s],"RepoDigests":["a"],"Size":1000,"SharedSize":10,"Created":5}`, hexid(i+1), strings.Join(tags, ","))
		}
		io.WriteString(w, "]")
	})
	m.HandleFunc("GET /volumes", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"Volumes":[`)
		for i := 0; i < 1100; i++ {
			if i > 0 {
				io.WriteString(w, ",")
			}
			fmt.Fprintf(w, `{"Name":"%s%08d","Driver":"%s","CreatedAt":"2026-01-02T03:04:05Z","Scope":"local"}`, long(120, "v"), i, long(32, "d"))
		}
		io.WriteString(w, `]}`)
	})
	m.HandleFunc("GET /networks", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "[")
		for i := 0; i < 300; i++ {
			if i > 0 {
				io.WriteString(w, ",")
			}
			fmt.Fprintf(w, `{"Id":"%s","Name":"%s","Driver":"bridge","Scope":"local","Created":"2026-01-02T03:04:05.123456789Z"}`, hexid(i+1), long(128, "n"))
		}
		io.WriteString(w, "]")
	})
	r := newRig(t)
	r.fd.extra = m
	var before, peak, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	{
		var parts InventoryResult
		parts.Containers, _ = r.deps.Docker.ContainerListAll(t.Context())
		parts.Images, _ = r.deps.Docker.ImageListShared(t.Context())
		parts.Volumes, _ = r.deps.Docker.VolumeListAll(t.Context())
		parts.Networks, _ = r.deps.Docker.NetworkListAll(t.Context())
		size := func(v any) float64 { b, _ := json.Marshal(v); return float64(len(b)) / (1 << 20) }
		t.Logf("by list: containers %.2f MiB, images %.2f, volumes %.2f, networks %.2f", size(parts.Containers), size(parts.Images), size(parts.Volumes), size(parts.Networks))
	}
	res, err := r.cl.Inventory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&peak)
	b, _ := json.Marshal(res)
	res = InventoryResult{}
	runtime.GC()
	runtime.ReadMemStats(&after)
	t.Logf("op result at the caps: %.2f MiB JSON (MaxResult 4 MiB); heap before %.1f MiB, peak in use %.1f MiB (cumulative alloc %.1f MiB), after GC %.1f MiB",
		float64(len(b))/(1<<20), float64(before.HeapInuse)/(1<<20), float64(peak.HeapInuse)/(1<<20), float64(peak.TotalAlloc-before.TotalAlloc)/(1<<20), float64(after.HeapInuse)/(1<<20))
	if len(b) > 4<<20-64 {
		t.Fatalf("the result is over MaxResult: %d bytes", len(b))
	}
}
