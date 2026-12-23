package guard

import (
	"sync"
	"time"
)

// The tables have a fixed size, four places per set and 64 locks, so an insert costs the
// same under a flood as at any other time.
const (
	visitorPlaces = 8192
	netPlaces     = 2048
	strikePlaces  = 8192
	ways          = 4
	locks         = 64
	maxBurst      = 1<<16 - 1 // what a bucket can hold
	// late, in seconds, is how far behind another's time a request may be counted; a time
	// further back is a clock that was set back.
	late = 10
)

// within reports whether now, in seconds, is in the window that began at start, a request
// that is a little late included.
func within(now, start, window uint32) bool {
	d := int32(now - start)
	return d < int32(window) && d > -late
}

// bucket is a token bucket, and for a visitor the country looked up for them. 32 bytes.
type bucket struct {
	key    uint64
	at     int64 // unix milliseconds of the last take
	tokens float32
	rate   float32 // a minute
	burst  uint16
	cc     [2]byte // zero: not looked up; "--": unknown
}

// since is the time since the last take: never less than nothing, so that a clock set back
// takes no request away.
func (b *bucket) since(now int64) float32 { return float32(max(now-b.at, 0)) }

// fill is how full the bucket is: the fullest of a set says least and is replaced.
func (b *bucket) fill(now int64) float32 {
	if b.key == 0 || b.burst == 0 {
		return 2
	}
	return min(float32(b.burst), b.tokens+b.since(now)*b.rate/60_000) / float32(b.burst)
}

type bucketTable struct {
	lock [locks]sync.Mutex
	e    []bucket
}

func newBuckets(n int) *bucketTable { return &bucketTable{e: make([]bucket, n)} }

// at runs f on the bucket of key, a new one if there is none.
func (t *bucketTable) at(key uint64, now int64, f func(b *bucket)) {
	key |= 1 // 0 is a free place
	set := int((key >> 8) % uint64(len(t.e)/ways))
	l := &t.lock[set%locks]
	l.Lock()
	defer l.Unlock()
	places := t.e[set*ways:][:ways]
	victim, fullest := 0, float32(-1)
	for i := range places {
		if places[i].key == key {
			f(&places[i])
			return
		}
		if n := places[i].fill(now); n > fullest {
			victim, fullest = i, n
		}
	}
	places[victim] = bucket{key: key, at: now}
	f(&places[victim])
}

// take takes one request from the bucket, or says how long until there is one. keep is what
// must be left after it, for those who come second.
func (b *bucket) take(rate, burst int, keep float32, now int64) (wait time.Duration) {
	burst = min(max(burst, 1), maxBurst)
	// A request that reaches the lock after a later one counts at the later one's time, or
	// that time would be earned again. Further back is a clock set back: go on from there.
	if d := b.at - now; d > 0 && d < late*1000 {
		now = b.at
	}
	level := float32(burst)
	if b.burst != 0 {
		level = min(level, b.tokens+b.since(now)*float32(rate)/60_000)
	}
	b.at, b.rate, b.burst = now, float32(rate), uint16(burst)
	if level >= 1+keep {
		b.tokens = level - 1
		return 0
	}
	b.tokens = level
	return time.Duration(float64(1+keep-level)/float64(rate)*float64(time.Minute)) + time.Second
}

// idle reports whether every bucket is full again, so that the table says nothing.
func (t *bucketTable) idle(now int64) bool {
	for i := range t.lock {
		t.lock[i].Lock()
		defer t.lock[i].Unlock()
	}
	for i := range t.e {
		if t.e[i].key != 0 && t.e[i].fill(now) < 1 {
			return false
		}
	}
	return true
}

// strike is what one address did. 64 bytes. Times are unix seconds.
type strike struct {
	key    uint64
	probeT uint32    // the start of the 10 minutes
	hourT  uint32    // of the hour
	probes uint64    // one bit for each path of the pack
	hour   [2]uint64 // bits of path hashes: counts different paths, slightly too low
	day    [2]uint64
	dayT   uint32
}

func (s *strike) last() uint32 { return max(s.probeT, s.hourT, s.dayT) }

type strikeTable struct {
	lock [locks]sync.Mutex
	e    []strike
}

func newStrikes() *strikeTable { return &strikeTable{e: make([]strike, strikePlaces)} }

func (t *strikeTable) set(key uint64) ([]strike, *sync.Mutex) {
	set := int((key >> 8) % uint64(len(t.e)/ways))
	return t.e[set*ways:][:ways], &t.lock[set%locks]
}

// at runs f on the entry of key; the oldest of its set makes room.
func (t *strikeTable) at(key uint64, f func(s *strike)) {
	key |= 1
	places, l := t.set(key)
	l.Lock()
	defer l.Unlock()
	victim := 0
	for i := range places {
		if places[i].key == key {
			f(&places[i])
			return
		}
		if places[i].last() < places[victim].last() {
			victim = i
		}
	}
	places[victim] = strike{key: key}
	f(&places[victim])
}

func (t *strikeTable) forget(key uint64) {
	key |= 1
	places, l := t.set(key)
	l.Lock()
	defer l.Unlock()
	for i := range places {
		if places[i].key == key {
			places[i] = strike{}
		}
	}
}

func (t *strikeTable) idle(now uint32) bool {
	for i := range t.lock {
		t.lock[i].Lock()
		defer t.lock[i].Unlock()
	}
	for i := range t.e {
		if t.e[i].key != 0 && within(now, t.e[i].last(), 24*3600) {
			return false
		}
	}
	return true
}
