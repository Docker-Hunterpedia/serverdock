package agentops

import (
	"sync"
	"testing"
	"time"
)

// The containers of a copy are started at most five at a time.
func TestEachHeldKeepsItsLimit(t *testing.T) {
	var mu sync.Mutex
	now, most, ran := 0, 0, 0
	eachHeld(maxHeld, startsAtOnce, func(int) {
		mu.Lock()
		now, ran = now+1, ran+1
		most = max(most, now)
		mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		mu.Lock()
		now--
		mu.Unlock()
	})
	if most != startsAtOnce || ran != maxHeld {
		t.Fatal(most, ran)
	}
}
