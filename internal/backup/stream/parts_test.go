package stream

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// Above the estimate the parts are twice as large, and the one part in memory is what an
// upload costs (plan 0042).
func TestLargeParts(t *testing.T) {
	var biggest int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		biggest = max(biggest, n)
		if r.URL.Query().Has("uploads") {
			_, _ = io.WriteString(w, "<InitiateMultipartUploadResult><UploadId>u</UploadId></InitiateMultipartUploadResult>")
			return
		}
		w.Header().Set("ETag", strconv.Quote("e"))
		if r.Method == http.MethodPost {
			_, _ = io.WriteString(w, "<CompleteMultipartUploadResult></CompleteMultipartUploadResult>")
		}
	}))
	defer srv.Close()
	chunk := []byte(strings.Repeat("x", 32<<10))
	heap := map[int64]int64{}
	for _, c := range []struct{ estimate, part int64 }{{0, PartSize}, {LargeFrom, PartSize}, {LargeFrom + 1, LargePartSize}} {
		s, err := NewS3(S3Config{Endpoint: srv.URL, Region: "r", Bucket: "b", AccessKey: "a", SecretKey: "s", PathStyle: true, AllowHTTP: true}, nil)
		if err != nil {
			t.Fatal(err)
		}
		Expect(s, c.estimate)
		biggest = 0
		var before, during runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		up, err := s.NewUpload(context.Background(), "k")
		if err != nil {
			t.Fatal(err)
		}
		for range 3 * LargePartSize / len(chunk) {
			if _, err := up.Write(chunk); err != nil {
				t.Fatal(err)
			}
		}
		runtime.GC()
		runtime.ReadMemStats(&during)
		if err := up.Close(); err != nil {
			t.Fatal(err)
		}
		s.Close()
		if biggest != c.part {
			t.Errorf("estimate %d: parts of %d bytes, want %d", c.estimate, biggest, c.part)
		}
		heap[c.part] = int64(during.HeapAlloc) - int64(before.HeapAlloc)
	}
	t.Logf("live heap during an upload: %.1f MiB with 8 MiB parts, %.1f MiB with 16 MiB", float64(heap[PartSize])/(1<<20), float64(heap[LargePartSize])/(1<<20))
	if more := heap[LargePartSize] - heap[PartSize]; more > 10<<20 {
		t.Errorf("16 MiB parts cost %d bytes more", more)
	}
}
