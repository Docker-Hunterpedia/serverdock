package dockerapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

const secretSentinel = "SENTINEL-s3cr3t-value"

func cid(n int) string { return fmt.Sprintf("%064x", n) }

func containerJSON(n int, extra string) string {
	return fmt.Sprintf(`{"Id":"%s","Names":["/web-%d"],"Image":"nginx:1","ImageID":"sha256:%s","State":"running","Status":"Up 3 hours (healthy)","Created":1700000000,
	"Ports":[{"IP":"0.0.0.0","PrivatePort":80,"PublicPort":8080,"Type":"tcp"},{"PrivatePort":9000,"Type":"tcp"}],
	"Labels":{"com.docker.compose.project":"blog","com.docker.compose.service":"web","secret_token":"%s"},
	"Command":"run --password=%s","Env":["DATABASE_URL=%s"],
	"Mounts":[{"Type":"bind","Source":"/home/%s","Name":""},{"Type":"volume","Name":"data%d","Source":"/var/lib/docker/volumes/x"}],
	"NetworkSettings":{"Networks":{"bridge":{"NetworkID":"%s"}}}%s}`,
		cid(n), n, strings.Repeat("a", 64), secretSentinel, secretSentinel, secretSentinel, secretSentinel, n, cid(900), extra)
}

func TestContainerListStreamsOnlyWhatIsNeeded(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /containers/json", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("all") != "1" {
			t.Errorf("query %q", r.URL.RawQuery)
		}
		io.WriteString(w, "["+containerJSON(1, "")+"]")
	})
	c := startHKDocker(t, mux)
	l, err := c.ContainerListAll(context.Background())
	if err != nil || len(l.Items) != 1 || l.Total != 1 || l.Truncated {
		t.Fatalf("%+v %v", l, err)
	}
	x := l.Items[0]
	if x.Name != "web-1" || x.Compose.Project != "blog" || x.Compose.Service != "web" || len(x.Ports) != 1 || x.Ports[0].Public != 8080 ||
		len(x.Volumes) != 1 || x.Volumes[0] != "data1" || len(x.Networks) != 1 || x.Networks[0].ID != cid(900) || x.SD.Any {
		t.Fatalf("%+v", x)
	}
	raw, _ := json.Marshal(l)
	for _, bad := range []string{secretSentinel, "DATABASE_URL", "--password", "/home/", "secret_token", "/var/lib/docker"} {
		if strings.Contains(string(raw), bad) {
			t.Fatalf("the result carries %q: %s", bad, raw)
		}
	}
}

func TestSDFlagCatchesCaseVariantsAndDroppedLabels(t *testing.T) {
	for _, k := range []string{"ServerDock.instance", "SERVERDOCK.x", "ſerverdock.y"} {
		f := sdFacts(map[string]string{k: "v"})
		if !f.Any || !f.Dropped || len(f.Labels) != 0 {
			t.Errorf("%q: %+v", k, f)
		}
	}
	f := sdFacts(map[string]string{"serverdock.instance": "ok\x07bell"})
	if !f.Any || !f.Dropped {
		t.Errorf("unclean value: %+v", f)
	}
	f = sdFacts(map[string]string{"serverdock.instance": "ok", "other": "x"})
	if !f.Any || f.Dropped || f.Labels["serverdock.instance"] != "ok" || len(f.Labels) != 1 {
		t.Errorf("clean: %+v", f)
	}
	if f := sdFacts(map[string]string{"com.docker.compose.project": "p"}); f.Any || f.Labels != nil {
		t.Errorf("foreign: %+v", f)
	}
}

func TestListCapsKeepTheNewestAndCountTheRest(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("[")
	for i := 0; i < InvMaxContainers+5; i++ {
		if i > 0 {
			sb.WriteString(",")
		}
		sb.WriteString(containerJSON(i+1, ""))
	}
	sb.WriteString("]")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /containers/json", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, sb.String()) })
	c := startHKDocker(t, mux)
	l, err := c.ContainerListAll(context.Background())
	if err != nil || len(l.Items) != InvMaxContainers || l.Total != InvMaxContainers+5 || !l.Truncated || l.Items[0].ID != cid(1) {
		t.Fatalf("%d items, total %d, truncated %v, %v", len(l.Items), l.Total, l.Truncated, err)
	}
}

func TestPerContainerCapsAndText(t *testing.T) {
	var ports, vols, nets []string
	for i := 0; i < 12; i++ {
		ports = append(ports, fmt.Sprintf(`{"PrivatePort":%d,"PublicPort":%d,"Type":"tcp"}`, i+1, i+1000))
		vols = append(vols, fmt.Sprintf(`{"Type":"volume","Name":"v%d"}`, i))
		nets = append(nets, fmt.Sprintf(`"n%d":{"NetworkID":"%s"}`, i, cid(i+1)))
	}
	body := fmt.Sprintf(`[{"Id":"%s","Names":["/%s"],"Image":"i","ImageID":"sha256:%s","State":"exited","Status":"%s‮Evil","Created":1,
	"Ports":[%s],"Mounts":[%s],"NetworkSettings":{"Networks":{%s}}}]`, cid(1), strings.Repeat("n", 300), strings.Repeat("b", 64), "Exited\\u001b[31m (0)", strings.Join(ports, ","), strings.Join(vols, ","), strings.Join(nets, ","))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /containers/json", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) })
	c := startHKDocker(t, mux)
	l, err := c.ContainerListAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	x := l.Items[0]
	if len(x.Ports) != InvMaxPorts || x.PortsMore != 4 || len(x.Volumes) != InvMaxJoin || x.VolumesMore != 4 || len(x.Networks) != InvMaxJoin || x.NetworksMore != 4 {
		t.Fatalf("%+v", x)
	}
	if len(x.Name) != 128 || strings.ContainsAny(x.Status, "\x1b‮") {
		t.Fatalf("name %d status %q", len(x.Name), x.Status)
	}
}

func TestMalformedElementFailsTheWholeList(t *testing.T) {
	for name, body := range map[string]string{
		"truncated json": `[` + containerJSON(1, "") + `,{"Id":`,
		"bad id":         `[{"Id":"short","Names":["/a"]}]`,
		"not an array":   `{"a":1}`,
		"wrong type":     `[{"Id":"` + cid(1) + `","Created":"yesterday"}]`,
	} {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /containers/json", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) })
		c := startHKDocker(t, mux)
		if l, err := c.ContainerListAll(context.Background()); err == nil {
			t.Errorf("%s: no error, %+v", name, l)
		}
	}
}

func TestBodyOverSixteenMiBIsRefused(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /containers/json", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "[")
		pad := strings.Repeat("x", 1<<20)
		for i := 0; i < 20; i++ {
			if i > 0 {
				io.WriteString(w, ",")
			}
			fmt.Fprintf(w, `{"Id":"%s","Names":["/a"],"Image":"%s"}`, cid(i+1), pad)
		}
		io.WriteString(w, "]")
	})
	c := startHKDocker(t, mux)
	if _, err := c.ContainerListAll(context.Background()); err == nil {
		t.Fatal("a body over 16 MiB was accepted")
	}
}

func TestImageListSharedSizeAbsentIsUnknownAndTagsAreHashed(t *testing.T) {
	var many []string
	for i := 0; i < 40; i++ {
		many = append(many, fmt.Sprintf(`"r/x:%d"`, i))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /images/json", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("shared-size") != "1" {
			t.Errorf("query %q", r.URL.RawQuery)
		}
		fmt.Fprintf(w, `[{"Id":"sha256:%s","RepoTags":["b:1","a:1"],"RepoDigests":["a@sha256:%s"],"Size":100,"Created":5,"Labels":{"x":"%s"}},
		{"Id":"sha256:%s","RepoTags":null,"Size":50,"SharedSize":20,"Created":4,"Labels":{"serverdock.x":"1"}},
		{"Id":"sha256:%s","RepoTags":[%s],"Size":1,"Created":3},
		{"Id":"sha256:%s","RepoTags":["<none>:<none>"],"Size":1,"SharedSize":-1,"Created":2}]`,
			strings.Repeat("a", 64), strings.Repeat("c", 64), secretSentinel, strings.Repeat("b", 64), strings.Repeat("d", 64), strings.Join(many, ","), strings.Repeat("e", 64))
	})
	c := startHKDocker(t, mux)
	l, err := c.ImageListShared(context.Background())
	if err != nil || len(l.Items) != 4 {
		t.Fatalf("%+v %v", l, err)
	}
	if l.Items[0].SharedSize != -1 || l.Items[1].SharedSize != 20 || l.Items[3].SharedSize != -1 {
		t.Fatalf("shared sizes %d %d %d", l.Items[0].SharedSize, l.Items[1].SharedSize, l.Items[3].SharedSize)
	}
	if l.Items[0].TagsSHA != TagsHash([]string{"a:1", "b:1"}) || l.Items[1].TagsSHA != TagsHash(nil) || l.Items[3].TagsSHA != TagsHash(nil) {
		t.Fatalf("hashes %s", l.Items[0].TagsSHA)
	}
	if !l.Items[1].SD.Any || l.Items[0].SD.Any {
		t.Fatalf("sd flags")
	}
	if x := l.Items[2]; len(x.Tags) != InvMaxTags || x.TagsMore != 36 || x.TagsSHA != TagsHash(tags40()) {
		t.Fatalf("40 tags: %d shown, more %d", len(x.Tags), x.TagsMore)
	}
	raw, _ := json.Marshal(l)
	if strings.Contains(string(raw), secretSentinel) {
		t.Fatal("an image label value leaked")
	}
	if l.Items[0].Digests != 1 || strings.Contains(string(raw), "@sha256") {
		t.Fatal("digests are counted, not listed")
	}
}

func tags40() []string {
	var out []string
	for i := 0; i < 40; i++ {
		out = append(out, fmt.Sprintf("r/x:%d", i))
	}
	return out
}

func TestVolumeAndNetworkListsNeverReadOptionsOrMountpoints(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /volumes", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"Volumes":[{"Name":"v1","Driver":"local","CreatedAt":"2026-01-02T03:04:05Z","Scope":"local","Mountpoint":"/var/lib/docker/volumes/v1/_data",
		"Options":{"o":"password=%s"},"Labels":{"serverdock.instance":"i"}},{"Name":"v2","Driver":"nfs"}],"Warnings":null}`, secretSentinel)
	})
	mux.HandleFunc("GET /networks", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `[{"Id":"%s","Name":"net","Driver":"bridge","Scope":"local","Internal":true,"Created":"2026-01-02T03:04:05.5Z","Options":{"x":"%s"},"Labels":{"k":"%s"}}]`, cid(7), secretSentinel, secretSentinel)
	})
	c := startHKDocker(t, mux)
	v, err := c.VolumeListAll(context.Background())
	if err != nil || len(v.Items) != 2 || v.Items[0].CreatedAt == "" || v.Items[1].CreatedAt != "" || v.Items[0].SD.Labels["serverdock.instance"] != "i" {
		t.Fatalf("%+v %v", v, err)
	}
	n, err := c.NetworkListAll(context.Background())
	if err != nil || len(n.Items) != 1 || !n.Items[0].Internal {
		t.Fatalf("%+v %v", n, err)
	}
	for _, l := range []any{v, n} {
		raw, _ := json.Marshal(l)
		for _, bad := range []string{secretSentinel, "password", "Mountpoint", "/var/lib"} {
			if strings.Contains(string(raw), bad) {
				t.Fatalf("carries %q", bad)
			}
		}
	}
}

func TestNetworkCapIsTwoFifty(t *testing.T) {
	var parts []string
	for i := 0; i < InvMaxNetworks+3; i++ {
		parts = append(parts, fmt.Sprintf(`{"Id":"%s","Name":"n%d","Driver":"bridge"}`, cid(i+1), i))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /networks", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "["+strings.Join(parts, ",")+"]") })
	c := startHKDocker(t, mux)
	n, err := c.NetworkListAll(context.Background())
	if err != nil || len(n.Items) != InvMaxNetworks || n.Total != InvMaxNetworks+3 || !n.Truncated {
		t.Fatalf("%d %d %v %v", len(n.Items), n.Total, n.Truncated, err)
	}
}

func TestStoppedListAsksForSizesOnTheStoppedOnly(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /containers/json", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("size") != "1" || !strings.Contains(q.Get("filters"), `"exited"`) {
			t.Errorf("query %q", r.URL.RawQuery)
		}
		io.WriteString(w, "["+containerJSON(1, `,"SizeRw":4096`)+"]")
	})
	c := startHKDocker(t, mux)
	l, err := c.ContainerListStopped(context.Background())
	if err != nil || l.Items[0].SizeRw != 4096 {
		t.Fatalf("%+v %v", l, err)
	}
}

func TestVolumeSizesNeverReportMinusOneAsZero(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /system/df", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("type") != "volume" {
			t.Errorf("query %q", r.URL.RawQuery)
		}
		io.WriteString(w, `{"LayersSize":1,"Volumes":[{"Name":"a","UsageData":{"Size":10,"RefCount":0}},{"Name":"b","UsageData":{"Size":-1,"RefCount":-1}},{"Name":"c"}]}`)
	})
	c := startHKDocker(t, mux)
	v, _, err := c.VolumeSizes(context.Background())
	if err != nil || len(v) != 3 || !v[0].SizeKnown || v[0].Size != 10 || v[1].SizeKnown || v[2].SizeKnown {
		t.Fatalf("%+v %v", v, err)
	}
}

func TestBuildRecordHasNoDescriptionAndSelectionMatchesThePruneFlags(t *testing.T) {
	if _, ok := reflect.TypeOf(BuildRecord{}).FieldByName("Description"); ok {
		t.Fatal("BuildRecord has a Description field")
	}
	body := `{"BuildCache":[
	{"ID":"a","InUse":false,"Shared":false,"Type":"regular","Size":10,"CreatedAt":"2026-01-01T00:00:00Z","LastUsedAt":"2026-01-02T00:00:00Z","Description":"RUN echo ` + secretSentinel + `"},
	{"ID":"b","InUse":false,"Shared":true,"Type":"internal","Size":20,"CreatedAt":"2026-01-01T00:00:00Z","LastUsedAt":null},
	{"ID":"c","InUse":true,"Size":40,"CreatedAt":"2026-01-01T00:00:00Z"},
	{"ID":"d","InUse":false,"Size":80,"CreatedAt":"2026-01-01T00:00:00Z","LastUsedAt":"2026-06-01T00:00:00Z"}]}`
	recs, err := decodeBuildRecords(strings.NewReader(body))
	if err != nil || len(recs) != 4 {
		t.Fatalf("%+v %v", recs, err)
	}
	cutoff := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	var n int
	var bytes int64
	for _, r := range recs {
		if r.Selected(cutoff) {
			n++
			bytes += r.Size
		}
	}
	// a (used before), b (shared and internal, never used: created before): both; c in use; d used after.
	if n != 2 || bytes != 30 {
		t.Fatalf("selected %d records, %d bytes", n, bytes)
	}
	raw, _ := json.Marshal(recs)
	if strings.Contains(string(raw), secretSentinel) {
		t.Fatal("a description leaked")
	}
}

func TestBuildCachePruneUntilSendsAllTrueAndOnlyAnUntilFilter(t *testing.T) {
	var q string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /build/prune", func(w http.ResponseWriter, r *http.Request) {
		q = r.URL.RawQuery
		io.WriteString(w, `{"CachesDeleted":["a","b"],"SpaceReclaimed":123}`)
	})
	c := startHKDocker(t, mux)
	res, err := c.BuildCachePruneUntil(context.Background(), 90*time.Second)
	if err != nil || res.Removed != 2 || res.SpaceReclaimed != 123 {
		t.Fatalf("%+v %v", res, err)
	}
	if !strings.Contains(q, "all=true") || !strings.Contains(q, "until") || !strings.Contains(q, "90s") {
		t.Fatalf("query %q", q)
	}
	for _, no := range []string{"shared", "private", "type", "inuse", "keep-storage", "id"} {
		if strings.Contains(q, no) {
			t.Fatalf("query %q has %q", q, no)
		}
	}
}

func TestRemovalCallsNeverForceAndKeepAnonymousVolumes(t *testing.T) {
	var calls []string
	mux := http.NewServeMux()
	mux.HandleFunc("DELETE /containers/{id}", func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, "c?"+r.URL.RawQuery)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("DELETE /images/{ref...}", func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, "i "+r.PathValue("ref")+"?"+r.URL.RawQuery)
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, "[]")
	})
	mux.HandleFunc("DELETE /networks/{id}", func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, "n "+r.PathValue("id"))
		w.WriteHeader(http.StatusNoContent)
	})
	c := startHKDocker(t, mux)
	ctx := context.Background()
	if err := c.ContainerRemoveKeep(ctx, cid(1)); err != nil {
		t.Fatal(err)
	}
	if err := c.ImageUntag(ctx, "registry.example.com/team/app:1.2"); err != nil {
		t.Fatal(err)
	}
	if err := c.NetworkRemoveForeign(ctx, cid(2)); err != nil {
		t.Fatal(err)
	}
	if calls[0] != "c?v=0&force=0" || !strings.Contains(calls[1], "force=0") || !strings.HasPrefix(calls[1], "i registry.example.com/team/app:1.2?") || calls[2] != "n "+cid(2) {
		t.Fatalf("%v", calls)
	}
	for _, bad := range []string{"../x", "a b:1", "x@sha256:" + strings.Repeat("a", 64), ""} {
		if err := c.ImageUntag(ctx, bad); err == nil {
			t.Errorf("untag %q accepted", bad)
		}
	}
	if err := c.ContainerRemoveKeep(ctx, "web"); err == nil {
		t.Error("a name was accepted as a container id")
	}
}

func FuzzContainerListStream(f *testing.F) {
	f.Add([]byte(`[` + containerJSON(1, "") + `]`))
	f.Add([]byte(`[{"Id":"` + cid(1) + `","Mounts":null,"Ports":[{}],"NetworkSettings":null}]`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, b []byte) {
		l, err := decodeContainers(json.NewDecoder(limitBody(strings.NewReader(string(b)))), InvMaxContainers)
		if err == nil && len(l.Items) > InvMaxContainers {
			t.Fatal("cap")
		}
	})
}

func FuzzImageListStream(f *testing.F) {
	f.Add([]byte(`[{"Id":"sha256:` + strings.Repeat("a", 64) + `","RepoTags":["a:1"],"Size":1}]`))
	f.Add([]byte(`[{"Id":"x"}]`))
	f.Fuzz(func(t *testing.T, b []byte) {
		out := InvList[InvImage]{Items: []InvImage{}}
		_ = decodeImages(json.NewDecoder(limitBody(strings.NewReader(string(b)))), &out)
		if len(out.Items) > InvMaxImages {
			t.Fatal("cap")
		}
	})
}

func FuzzVolumeListStream(f *testing.F) {
	f.Add([]byte(`{"Volumes":[{"Name":"a","Driver":"local","CreatedAt":"2026-01-02T03:04:05Z"}],"Warnings":null}`))
	f.Add([]byte(`{"Volumes":null}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		out := InvList[InvVolume]{Items: []InvVolume{}}
		_ = decodeVolumes(json.NewDecoder(limitBody(strings.NewReader(string(b)))), &out)
		if len(out.Items) > InvMaxVolumes {
			t.Fatal("cap")
		}
	})
}

func FuzzNetworkListStream(f *testing.F) {
	f.Add([]byte(`[{"Id":"` + cid(1) + `","Name":"n","Driver":"bridge","Created":"2026-01-02T03:04:05Z"}]`))
	f.Add([]byte(`[{"Id":"x"}]`))
	f.Fuzz(func(t *testing.T, b []byte) {
		out := InvList[InvNetwork]{Items: []InvNetwork{}}
		_ = decodeNetworks(json.NewDecoder(limitBody(strings.NewReader(string(b)))), &out)
		if len(out.Items) > InvMaxNetworks {
			t.Fatal("cap")
		}
	})
}
