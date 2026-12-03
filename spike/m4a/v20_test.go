//go:build m4aspike

package m4a

import (
	"fmt"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// V20: ten names issued at once; peak goroutines and heap, and how many Pebble
// validations ran at once. (certmagic's job manager allows 1000 concurrent jobs.)
func TestV20IssuanceConcurrency(t *testing.T) {
	s := startStack(t, pebbleOpts{})
	stopCaddy(t)
	var names []string
	for i := 0; i < 10; i++ {
		names = append(names, fmt.Sprintf("n%d.example.com", i))
	}
	runtime.GC()
	var ms0 runtime.MemStats
	runtime.ReadMemStats(&ms0)
	g0 := runtime.NumGoroutine()
	var stop atomic.Bool
	var peakG atomic.Int64
	var peakHeap atomic.Uint64
	done := make(chan struct{})
	go func() {
		defer close(done)
		var ms runtime.MemStats
		for !stop.Load() {
			if g := int64(runtime.NumGoroutine()); g > peakG.Load() {
				peakG.Store(g)
			}
			runtime.ReadMemStats(&ms)
			if ms.HeapInuse > peakHeap.Load() {
				peakHeap.Store(ms.HeapInuse)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	start := time.Now()
	if _, err := s.load(cfgOpts{Names: names, Storage: filepath.Join(s.dir, "caddy")}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 60*time.Second, "all ten", func() bool {
		for _, n := range names {
			if !hasManagedCert(n) {
				return false
			}
		}
		return true
	})
	took := time.Since(start)
	stop.Store(true)
	<-done
	// concurrency evidence: all ten orders were created before the first finished?
	t.Logf("V20 ten names issued in %v; goroutines before=%d peak=%d; HeapInuse before=%.1f MiB peak=%.1f MiB (peak delta %.1f MiB)",
		took.Round(time.Millisecond), g0, peakG.Load(), float64(ms0.HeapInuse)/1048576, float64(peakHeap.Load())/1048576, (float64(peakHeap.Load())-float64(ms0.HeapInuse))/1048576)
	t.Logf("V20 pebble orders=%d issued=%d", s.orders(0), s.issued(0))
}
