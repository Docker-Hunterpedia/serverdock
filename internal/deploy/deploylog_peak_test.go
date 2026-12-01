package deploy

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
)

// The cost of a deploys.log read (plan 0005, footprint): the allocation of one
// ReadRedacted of a 1 MiB log with 100 secrets, measured with the collector off so
// the figure is what the call asks of the heap at most (the peak is below it). The
// cases: ordinary text; PEM-heavy secrets (many secrets that share a long prefix and
// span many lines, which make the scan cost about forms x prefix x bytes); and a log
// full of invalid UTF-8, which the clean grows from 1 byte to 3. The numbers are
// logged (go test -v -run TestDeployLogReadPeak); the assertions are loose bounds that
// catch a regression to something quadratic or unbounded, not a budget.
func TestDeployLogReadPeak(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	word := func(n int) string {
		const cs = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+/"
		b := make([]byte, n)
		for i := range b {
			b[i] = cs[rng.Intn(len(cs))]
		}
		return string(b)
	}
	// 100 plain secrets of 40 bytes.
	plain := make([]string, 100)
	for i := range plain {
		plain[i] = "SEC" + strconv.Itoa(i) + "-" + word(36)
	}
	// 100 PEM-like secrets: the same 1.5 KiB prefix (header and 24 shared lines of 64
	// characters), a different last line.
	prefix := "-----BEGIN RSA PRIVATE KEY-----\n"
	for i := 0; i < 24; i++ {
		prefix += strings.Repeat("MIIEowIBAAKCAQEA", 4) + "\n"
	}
	pem := make([]string, 100)
	for i := range pem {
		pem[i] = prefix + word(64) + "\n-----END RSA PRIVATE KEY-----"
	}
	body := func(secrets []string, n int) string {
		var sb strings.Builder
		for sb.Len() < n {
			sb.WriteString("2026-12-02T10:00:00Z app: handling request " + word(20) + "\n")
			if rng.Intn(50) == 0 {
				sb.WriteString("config dump: " + secrets[rng.Intn(len(secrets))] + "\n")
			}
		}
		return sb.String()[:n]
	}
	cases := []struct {
		name    string
		secrets []string
		text    string
		maxMiB  float64
		maxTime time.Duration
	}{
		{"ordinary text, 100 secrets x 5 forms", plain, body(plain, 1<<20), 16, 10 * time.Second},
		{"PEM-heavy: 100 secrets sharing a 1.6 KiB prefix", pem, strings.Repeat(prefix+word(64)+"\n", 700)[:1<<20], 40, 60 * time.Second},
		{"invalid UTF-8: 1 MiB of lone bad bytes", plain, strings.Repeat("\xffa", 1<<19), 24, 10 * time.Second},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := newLogRig(t)
			g.dl.Secrets = func(context.Context, int64) (*redact.Redactor, error) { return redact.ForSecrets(c.secrets...), nil }
			d := addDeploy(t, g.st, g.svc, 1, "failed", "10.250.0.2")
			dir := filepath.Join(g.root, strconv.FormatInt(g.svc, 10))
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			var gz bytes.Buffer
			w := gzip.NewWriter(&gz)
			w.Write([]byte(c.text))
			w.Close()
			if err := os.WriteFile(filepath.Join(dir, strconv.FormatInt(d, 10)+".log.gz"), gz.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
			rd, err := g.dl.Secrets(context.Background(), d)
			if err != nil {
				t.Fatal(err)
			}
			runtime.GC()
			old := debug.SetGCPercent(-1)
			defer debug.SetGCPercent(old)
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			t0 := time.Now()
			text, truncated, err := g.dl.ReadRedacted(context.Background(), g.svc, d)
			took := time.Since(t0)
			runtime.ReadMemStats(&after)
			if err != nil {
				t.Fatal(err)
			}
			alloc := float64(after.TotalAlloc-before.TotalAlloc) / (1 << 20)
			// The live peak: the same read with the collector on (the default), the
			// heap sampled every 100 µs while it runs. A lower bound (a sample can miss
			// the top), next to the allocation above, which is the upper bound.
			debug.SetGCPercent(100)
			runtime.GC()
			var base runtime.MemStats
			runtime.ReadMemStats(&base)
			var peak uint64
			stop, done := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(done)
				var ms runtime.MemStats
				for {
					select {
					case <-stop:
						return
					case <-time.After(100 * time.Microsecond):
						runtime.ReadMemStats(&ms)
						peak = max(peak, ms.HeapAlloc)
					}
				}
			}()
			if _, _, err := g.dl.ReadRedacted(context.Background(), g.svc, d); err != nil {
				t.Fatal(err)
			}
			close(stop)
			<-done
			t.Logf("%s: allocation of one read %.1f MiB (upper bound), sampled live peak +%.1f MiB; log %.2f MiB, forms up to %d bytes, %v, text %d bytes, truncated=%v",
				c.name, alloc, float64(peak-min(peak, base.HeapAlloc))/(1<<20), float64(len(c.text))/(1<<20), rd.MaxLen(), took.Round(time.Millisecond), len(text), truncated)
			if alloc > c.maxMiB {
				t.Errorf("one read allocated %.1f MiB, more than the %.0f MiB bound", alloc, c.maxMiB)
			}
			if took > c.maxTime {
				t.Errorf("one read took %v, more than %v", took, c.maxTime)
			}
			for _, s := range c.secrets {
				if strings.Contains(text, s[:min(len(s), 40)]) {
					t.Fatalf("a secret is in the text")
				}
			}
			fmt.Fprint(os.Stderr, "")
		})
	}
}
