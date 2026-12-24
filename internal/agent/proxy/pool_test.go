package proxy

import (
	"context"
	"strconv"
	"sync"
	"testing"
)

// A pool's requests go to its addresses in turn, on a port and on a name, also while many ask
// at once; a change of the pool swaps a table and loads nothing.
func TestAPoolIsServedInTurnWithoutALoad(t *testing.T) {
	ap, loads := countingApplier(t)
	a, b, c := newRecorder(t, "a"), newRecorder(t, "b"), newRecorder(t, "c")
	port := freePort(t)
	route := AppRoute{Port: port, Upstream: a.addr, Pool: []string{a.addr, b.addr, c.addr}}
	if failed, err := ap.Apply(context.Background(), []AppRoute{route}, false); err != nil || len(failed) != 0 {
		t.Fatal(failed, err)
	}
	url := "http://127.0.0.1:" + strconv.Itoa(port) + "/"
	seen := map[string]int{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for range 30 {
		wg.Go(func() {
			_, body := get(t, url)
			mu.Lock()
			seen[body]++
			mu.Unlock()
		})
	}
	wg.Wait()
	if seen["a"] != 10 || seen["b"] != 10 || seen["c"] != 10 {
		t.Fatal(seen)
	}
	n := loads.Load()
	route.Pool = []string{a.addr, b.addr}
	if _, err := ap.Apply(context.Background(), []AppRoute{route}, false); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		if _, body := get(t, url); body == "c" {
			t.Fatal("a member that left the pool was asked")
		}
	}
	if loads.Load() != n {
		t.Fatal("a pool change loaded Caddy")
	}
}

func TestAPoolOfFewerThanTwoIsNoPool(t *testing.T) {
	tb := *newTable([]AppRoute{{Port: 1, Upstream: "10.0.0.2:80", Pool: []string{"10.0.0.2:80"}}})
	if tb[1].pool != nil || tb[1].pool.next(tb[1].upstream) != "10.0.0.2:80" {
		t.Fatal(tb[1])
	}
	h := newHostTable([]Domain{{Host: "a.example.com", Upstream: "10.0.0.2:80", Pool: []string{"10.0.0.2:80", "10.0.0.3:80"}}}, "", false)
	e, _ := h.lookup("a.example.com")
	got := []string{e.pool.next(e.upstream), e.pool.next(e.upstream), e.pool.next(e.upstream)}
	if got[0] != "10.0.0.2:80" || got[1] != "10.0.0.3:80" || got[2] != "10.0.0.2:80" {
		t.Fatal(got)
	}
}
