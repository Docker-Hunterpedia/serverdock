package metrics

import (
	"bytes"
	"time"
)

// Host CPU (plan 0017 D2): the collector reads the aggregate "cpu" line of /proc/stat once
// at start and once on each Tick, on its existing 15 s ticker. No goroutine, no timer.

// hostMaxAge is how old the newer reading may be: three intervals. A stalled collector
// shows unknown rather than an old figure.
const hostMaxAge = 3 * Interval

type hostReading struct {
	busy, total uint64
	at          time.Time
}

// ParseProcStatCPU reads the first, aggregate "cpu" line of /proc/stat. Busy time is user,
// nice, system, irq, softirq and steal; idle time is idle and iowait. Guest time is
// already counted inside user, so it is not added again. Kernels with 4, 7, 8 or 10
// columns all work. Anything else is ok=false. Only the first line is looked at, so a long
// "intr" line further down does not matter.
func ParseProcStatCPU(b []byte) (busy, total uint64, ok bool) {
	if i := bytes.IndexByte(b, '\n'); i >= 0 {
		b = b[:i]
	}
	f := bytes.Fields(b)
	if len(f) < 5 || string(f[0]) != "cpu" {
		return 0, 0, false
	}
	var v [8]uint64 // user nice system idle iowait irq softirq steal
	for i := 1; i < len(f) && i <= 8; i++ {
		n, ok := parseUint(f[i])
		if !ok {
			return 0, 0, false
		}
		v[i-1] = n
	}
	const limit = 1 << 60 // eight of them cannot wrap a uint64
	for _, n := range v {
		if n > limit {
			return 0, 0, false
		}
	}
	busy = v[0] + v[1] + v[2] + v[5] + v[6] + v[7]
	idle := v[3] + v[4]
	return busy, busy + idle, true
}

func parseUint(b []byte) (uint64, bool) {
	n, ok := parseInt(b)
	return uint64(n), ok
}

// readHost takes one reading and keeps the last two. An unreadable file keeps the old ones.
func (c *Collector) readHost(now time.Time) {
	b, ok := readFile(c.cfg.ProcStat, c.buf[:])
	if !ok {
		return
	}
	busy, total, ok := ParseProcStatCPU(b)
	if !ok {
		return
	}
	c.mu.Lock()
	c.hostPrev, c.hostCur = c.hostCur, hostReading{busy: busy, total: total, at: now}
	c.hostN++
	c.mu.Unlock()
}

// HostCPU returns the share of all CPUs in use (0 to 100, one decimal) between the last two
// readings, and the gap between them. ok is false unless both readings exist, the newer is
// at most 45 s old, neither counter went backwards and the total grew.
func (c *Collector) HostCPU() (pct float64, window time.Duration, ok bool) {
	c.mu.Lock()
	prev, cur, n := c.hostPrev, c.hostCur, c.hostN
	c.mu.Unlock()
	if n < 2 {
		return 0, 0, false
	}
	now := c.cfg.Now()
	if age := now.Sub(cur.at); age > hostMaxAge || cur.at.After(now.Add(time.Second)) {
		return 0, 0, false
	}
	if cur.total <= prev.total || cur.busy < prev.busy || !cur.at.After(prev.at) {
		return 0, 0, false
	}
	dt, db := float64(cur.total-prev.total), float64(cur.busy-prev.busy)
	if db > dt {
		return 0, 0, false
	}
	p := float64(int(db/dt*1000+0.5)) / 10
	return p, cur.at.Sub(prev.at), true
}
