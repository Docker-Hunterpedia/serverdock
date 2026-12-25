package deploy

import (
	"context"
	"fmt"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
)

// BenchmarkAISearch is one search_logs call that reads all it may from one container (plan
// 0047), which is the most it holds at once. peak-MB is
// the highest resident memory of the process during a call, above what it held before the
// call (Linux). The figures are in docs/architecture.md.
//
//	go test ./internal/deploy -run '^$' -bench AISearch -benchtime 5x
func BenchmarkAISearch(b *testing.B) {
	for _, c := range []struct {
		name                string
		line, secrets, size int
	}{
		{"4 KB lines, 30 secrets", 4_000, 30, 24},
		{"4 KB lines, 500 secrets", 4_000, 500, 24},
		{"60 KB lines, 30 secrets", 60_000, 30, 24},
		{"60 KB lines, 70 secrets of 4 KB", 60_000, 70, 4 << 10},
	} {
		b.Run(c.name, func(b *testing.B) {
			r := newAIRig(b)
			values := make([]string, c.secrets)
			for i := range values {
				values[i] = fmt.Sprintf("S%d-", i) + strings.Repeat("q", c.size)
			}
			r.l.ProjectSecrets = func(context.Context, string) (*redact.Redactor, error) {
				rd, _ := redact.ForOutside(values, nil)
				return rd, nil
			}
			line := "GET /orders/1234 from 10.0.0.7 by a.b@example.com took 12ms token=abc123def "
			for len(line) < c.line {
				line += line
			}
			var out strings.Builder
			// The most one container gives: 1000 lines, or what one call reads.
			for i := 0; i < aiReadLines-1 && out.Len() < aiReadBytes-2*c.line; i++ {
				out.WriteString(aiStampText + line[:c.line] + "\n")
			}
			r.src.out[r.web] = out.String()
			peak := 0.0
			b.ReportAllocs()
			for b.Loop() {
				b.StopTimer()
				debug.FreeOSMemory()
				before := procKB("VmRSS")
				reset := os.WriteFile("/proc/self/clear_refs", []byte("5"), 0o200) == nil
				b.StartTimer()
				got, err := r.l.AISearch(context.Background(), AISearch{Project: "p", App: "web"})
				if err != nil || len(got.Lines) == 0 {
					b.Fatal(err, got.Notes)
				}
				if reset && before > 0 {
					peak = max(peak, float64(procKB("VmHWM")-before)/1024)
				}
			}
			b.ReportMetric(peak, "peak-MB")
		})
	}
}

func procKB(field string) int {
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	_, rest, _ := strings.Cut(string(status), field+":")
	f := strings.Fields(rest)
	if len(f) == 0 {
		return 0
	}
	n, _ := strconv.Atoi(f[0])
	return n
}
