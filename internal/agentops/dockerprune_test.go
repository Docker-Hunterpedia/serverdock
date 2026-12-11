package agentops

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

func TestVolumeSizesOpAndLocalOnly(t *testing.T) {
	for _, op := range []string{agent.OpDockerVolumeSizes, agent.OpDockerPrunePreview} {
		if s, ok := agent.SpecFor(op); !ok || s.RemoteOK || s.Timeout < 2*time.Minute {
			t.Errorf("%s: %+v", op, s)
		}
	}
	r := newRig(t)
	m := http.NewServeMux()
	m.HandleFunc("GET /system/df", func(w http.ResponseWriter, req *http.Request) {
		io.WriteString(w, `{"Volumes":[{"Name":"a","Mountpoint":"/secret/path","UsageData":{"Size":7,"RefCount":0}},{"Name":"b","UsageData":{"Size":-1,"RefCount":-1}}]}`)
	})
	r.fd.extra = m
	res, err := r.cl.VolumeSizes(t.Context())
	if err != nil || len(res.Volumes) != 2 || res.Volumes[0].Size != 7 || res.Volumes[1].SizeKnown {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := r.rawCall(agent.OpDockerVolumeSizes, map[string]any{"x": 1}); !IsCode(err, agent.CodeInvalid) {
		t.Fatalf("unknown argument: %v", err)
	}
}

func TestPreviewBuildCacheCountsExactlyWhatThePruneSelects(t *testing.T) {
	r := newRig(t)
	m := http.NewServeMux()
	m.HandleFunc("GET /system/df", func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Query().Get("type") != "build-cache" {
			t.Errorf("query %q", req.URL.RawQuery)
		}
		io.WriteString(w, `{"BuildCache":[
		{"ID":"a","InUse":false,"Shared":false,"Size":10,"CreatedAt":"2026-01-01T00:00:00Z","LastUsedAt":"2026-01-02T00:00:00Z","Description":"RUN echo SENTINEL"},
		{"ID":"b","InUse":false,"Shared":true,"Type":"internal","Size":20,"CreatedAt":"2026-01-03T00:00:00Z"},
		{"ID":"c","InUse":true,"Size":40,"CreatedAt":"2026-01-01T00:00:00Z"},
		{"ID":"d","InUse":false,"Size":80,"CreatedAt":"2026-01-01T00:00:00Z","LastUsedAt":"2026-06-01T00:00:00Z"}]}`)
	})
	r.fd.extra = m
	s, err := r.cl.PreviewBuildCache(t.Context(), time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || s.Entries != 2 || s.Bytes != 30 || s.Oldest != "2026-01-02T00:00:00Z" || s.Newest != "2026-01-03T00:00:00Z" {
		t.Fatalf("%+v %v", s, err)
	}
	if _, err := r.rawCall(agent.OpDockerPrunePreview, PreviewArgs{What: "build_cache", Cutoff: "yesterday"}); !IsCode(err, agent.CodeInvalid) {
		t.Fatalf("bad cutoff: %v", err)
	}
}

func TestPreviewUsersIgnoresDescendantsAndValidatesRefs(t *testing.T) {
	r := newRig(t)
	var queries []string
	m := http.NewServeMux()
	m.HandleFunc("GET /containers/json", func(w http.ResponseWriter, req *http.Request) {
		queries = append(queries, req.URL.Query().Get("filters"))
		// `ancestor` also matches containers of descendant images: only the exact ImageID is a user.
		fmt.Fprintf(w, `[{"Id":"%s","Names":["/exact"],"ImageID":"%s"},{"Id":"%s","Names":["/child"],"ImageID":"%s"}]`, hexid(1), imgID, hexid(2), otherImgID)
	})
	r.fd.extra = m
	users, err := r.cl.PreviewUsers(t.Context(), KindImages, []string{imgID})
	if err != nil || len(users) != 1 || users[0].Count != 1 || users[0].Names[0] != "exact" {
		t.Fatalf("%+v %v", users, err)
	}
	if !strings.Contains(queries[0], "ancestor") {
		t.Fatalf("filter %q", queries[0])
	}
	if _, err := r.cl.PreviewUsers(t.Context(), KindVolumes, []string{"../etc"}); err == nil {
		t.Fatal("a bad volume ref was accepted")
	}
	if _, err := r.cl.PreviewUsers(t.Context(), "containers", []string{hexid(1)}); err == nil {
		t.Fatal("a bad kind was accepted")
	}
	if _, err := r.cl.PreviewUsers(t.Context(), KindNetworks, nil); err == nil {
		t.Fatal("no refs were accepted")
	}
}

func TestPreviewStoppedListsWithSizes(t *testing.T) {
	r := newRig(t)
	m := http.NewServeMux()
	m.HandleFunc("GET /containers/json", func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Query().Get("size") != "1" {
			t.Errorf("query %q", req.URL.RawQuery)
		}
		fmt.Fprintf(w, `[{"Id":"%s","Names":["/old"],"ImageID":"%s","State":"exited","Status":"Exited (0)","SizeRw":2048,"Created":5}]`, hexid(1), imgID)
	})
	r.fd.extra = m
	l, err := r.cl.PreviewStopped(t.Context())
	if err != nil || len(l.Items) != 1 || l.Items[0].SizeRw != 2048 {
		t.Fatalf("%+v %v", l, err)
	}
}
