package loads

import (
	"context"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/loadfile"
)

// The proof of plan 0057 L1, run by hand under the unit's memory limit:
//
//	CGO_ENABLED=0 go test -c -o loads.test ./internal/loads
//	docker run --rm -m 384m --memory-swap 384m -e SD_BIG_GB=5 -v "$PWD:/t" -e TMPDIR=/t/tmp <any linux image> /t/loads.test -test.run BigFile -test.v
func TestBigFileUnderTheMemoryLimit(t *testing.T) {
	gb, _ := strconv.Atoi(os.Getenv("SD_BIG_GB"))
	if gb <= 0 {
		t.Skip("SD_BIG_GB is not set")
	}
	r := newRig(t, 0)
	r.Store = New(Config{DB: r.st, Dir: r.dir, Wait: time.Hour, Free: func(string) (uint64, error) { return 100 << 30, nil },
		Analyze: func(ctx context.Context, _ Load, path string) (string, any, error) {
			return loadfile.Database(ctx, path, loadfile.Target{Engine: "postgres"})
		}})
	head := "--\n-- PostgreSQL database dump\n--\n\n\\restrict abc\n\nCREATE TABLE public.u (n text);\nCOPY public.u (n) FROM stdin;\n"
	tail := "\\.\n\n\\unrestrict abc\n\n--\n-- PostgreSQL database dump complete\n--\n"
	line := strings.Repeat("abcdefghij", 10) + "\n"
	lines := (gb << 30) / len(line)
	size := int64(len(head) + lines*len(line) + len(tail))
	id := r.begin(t, size)
	body := io.MultiReader(strings.NewReader(head), &repeat{line: line, left: lines}, strings.NewReader(tail))
	start := time.Now()
	if _, err := r.Receive(context.Background(), ann, id, body); err != nil {
		t.Fatal(err)
	}
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	peak, _ := os.ReadFile("/sys/fs/cgroup/memory.peak")
	if peak == nil {
		peak, _ = os.ReadFile("/sys/fs/cgroup/memory/memory.max_usage_in_bytes")
	}
	t.Logf("%d bytes received and read in %s; memory from the system %d MB; the cgroup's peak %s", size, time.Since(start).Round(time.Second), m.Sys>>20, peak)
	if l := r.state(t, id); l.State != Ready {
		t.Fatal(l.State, l.Error)
	}
	if m.Sys > 200<<20 {
		t.Errorf("the program took %d MB", m.Sys>>20)
	}
}

type repeat struct {
	line string
	left int
	off  int
}

func (r *repeat) Read(p []byte) (n int, err error) {
	for n < len(p) && r.left > 0 {
		c := copy(p[n:], r.line[r.off:])
		n, r.off = n+c, r.off+c
		if r.off == len(r.line) {
			r.off, r.left = 0, r.left-1
		}
	}
	if n == 0 {
		return 0, io.EOF
	}
	return n, nil
}
