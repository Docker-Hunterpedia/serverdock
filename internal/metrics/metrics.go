// Package metrics is the per-service CPU and memory collector (plan 0011, M8). It
// reads the containers' cgroups every 15 seconds, keeps 15 s samples for 24 hours
// in memory and writes 10-minute averages for 30 days to SQLite. One ticker, no
// Docker API call per tick, no goroutine besides Run.
package metrics

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Collector rules (plan 0011 D2, D3).
const (
	Interval     = 15 * time.Second
	FinePoints   = 24 * 60 * 60 / 15 // 24 h of 15 s samples
	RollupEvery  = 40                // ticks: 10 minutes
	MaxSeries    = 64
	CoarseKeep   = 30 * 24 * time.Hour
	coarseBucket = 10 * time.Minute
)

// Target is a running container of a service.
type Target struct {
	ID      string
	Service int64
	// Process is set for a container of an extra process, which is no part of the peak (plan 0067 D6).
	Process bool
}

// Point is one sample. CPU is the percentage of one core; Mem is bytes without
// the page cache. A field the collector could not read is NaN (CPU) or -1 (Mem).
type Point struct {
	T   int64 // unix seconds
	CPU float32
	Mem int64
}

// sample is a Point in 12 bytes (plan 0011 D3): memory in KiB, unknown as MaxUint32.
type sample struct {
	t      uint32
	cpu    float32
	memKiB uint32
}

const unknownMem = math.MaxUint32

func pack(p Point) sample {
	s := sample{t: uint32(p.T), cpu: p.CPU, memKiB: unknownMem}
	if p.Mem >= 0 {
		s.memKiB = uint32(min(p.Mem/1024, unknownMem-1))
	}
	return s
}

func (s sample) point() Point {
	p := Point{T: int64(s.t), CPU: s.cpu, Mem: -1}
	if s.memKiB != unknownMem {
		p.Mem = int64(s.memKiB) * 1024
	}
	return p
}

type ring struct {
	pts  []sample
	next int
	full bool
}

func (r *ring) add(p Point) {
	if r.pts == nil {
		r.pts = make([]sample, FinePoints)
	}
	r.pts[r.next] = pack(p)
	r.next = (r.next + 1) % len(r.pts)
	if r.next == 0 {
		r.full = true
	}
}

// last returns the newest point.
func (r *ring) last() (Point, bool) {
	if r.pts == nil || (r.next == 0 && !r.full) {
		return Point{}, false
	}
	return r.pts[(r.next+len(r.pts)-1)%len(r.pts)].point(), true
}

// since returns the points newer than t, oldest first.
func (r *ring) since(t int64) []Point {
	if r.pts == nil {
		return nil
	}
	var out []Point
	n := r.next
	if r.full {
		n = len(r.pts)
	}
	start := 0
	if r.full {
		start = r.next
	}
	for i := 0; i < n; i++ {
		p := r.pts[(start+i)%len(r.pts)].point()
		if p.T > t {
			out = append(out, p)
		}
	}
	return out
}

type cpuMark struct {
	usec int64
	at   time.Time
}

type series struct {
	fine    ring
	sumCPU  float64
	nCPU    int
	sumMem  float64
	nMem    int
	samples int
	// peak is the highest sample of one container of the app without what the kernel can take
	// back, since the last rollup (plan 0067 D6).
	peak sql.NullInt64
}

// Config is what New needs.
type Config struct {
	// Root is the cgroup file system root; "" means /sys/fs/cgroup.
	Root string
	// Targets lists the running managed containers (the reconciler's state map).
	Targets func() []Target
	// DB holds the 10-minute rollups (nil: none are written).
	DB   *sql.DB
	Exec func(ctx context.Context, fn func(*sql.Tx) error) error // the store's single writer
	Log  *slog.Logger
	Now  func() time.Time
	// OnRollup, if set, is called after each rollup with the 10-minute averages it wrote
	// (the alert checks and the daily housekeeping trigger, plan 0011 D6). It runs on
	// the collector's goroutine and must not block.
	OnRollup func(ctx context.Context, avg []Average)
	// ProcStat is the file the host CPU figure is read from; "" means /proc/stat.
	ProcStat string
}

// Collector holds the series.
type Collector struct {
	cfg  Config
	mu   sync.Mutex
	by   map[int64]*series
	last map[string]cpuMark // container id -> last CPU reading
	path map[string]string  // container id -> its cgroup directory ("" = not found)
	box  map[string]Box     // container id -> its newest sample (only containers that run now)
	tick int
	buf  [8 << 10]byte // the read buffer, reused by every Tick (Run is the only caller)
	// dropped counts services not collected because MaxSeries was reached.
	dropped map[int64]bool
	// pruned is when metrics_10m was last pruned (at most once a day).
	pruned time.Time
	// hostPrev and hostCur are the last two /proc/stat readings; hostN counts them (plan 0017 D2).
	hostPrev, hostCur hostReading
	hostN             int
}

// New returns a Collector; call Run to start it.
func New(cfg Config) *Collector {
	if cfg.Root == "" {
		cfg.Root = "/sys/fs/cgroup"
	}
	if cfg.ProcStat == "" {
		cfg.ProcStat = "/proc/stat"
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Collector{cfg: cfg, by: map[int64]*series{}, last: map[string]cpuMark{}, path: map[string]string{}, box: map[string]Box{}, dropped: map[int64]bool{}}
}

// Run collects every Interval until ctx ends.
func (c *Collector) Run(ctx context.Context) {
	c.readHost(c.cfg.Now()) // the first host CPU reading, so the first Tick gives a figure
	t := time.NewTicker(Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.Tick(ctx)
		}
	}
}

// Tick takes one sample of every target (exported for tests and the bench).
func (c *Collector) Tick(ctx context.Context) {
	now := c.cfg.Now()
	c.readHost(now)
	var targets []Target
	if c.cfg.Targets != nil {
		targets = c.cfg.Targets()
	}
	type agg struct {
		cpu   float64
		cpuOK bool
		mem   int64
		memOK bool
		peak  sql.NullInt64 // the largest single container of the app, never a sum
	}
	per := map[int64]*agg{}
	var order []int64 // services in the order of the targets: the cap keeps the first ones
	seen := map[string]bool{}
	for _, tg := range targets {
		seen[tg.ID] = true
		a := per[tg.Service]
		if a == nil {
			a = &agg{}
			per[tg.Service] = a
			order = append(order, tg.Service)
		}
		dir := c.dir(tg.ID)
		if dir == "" {
			continue
		}
		b := Box{Service: tg.Service, Process: tg.Process, Point: Point{T: now.Unix(), CPU: float32(math.NaN()), Mem: -1}}
		if usec, ok := readCPU(dir, c.buf[:]); ok {
			c.mu.Lock()
			prev, had := c.last[tg.ID]
			c.last[tg.ID] = cpuMark{usec: usec, at: now}
			c.mu.Unlock()
			if had && now.After(prev.at) && usec >= prev.usec {
				pct := float64(usec-prev.usec) / float64(now.Sub(prev.at).Microseconds()) * 100
				a.cpu += pct
				a.cpuOK = true
				b.CPU = float32(pct)
			}
		}
		if m, ok := readMem(dir, c.buf[:]); ok {
			a.mem += m.use
			a.memOK = true
			b.Mem = m.use
			if m.bare.Valid && !tg.Process && (!a.peak.Valid || m.bare.Int64 > a.peak.Int64) {
				a.peak = m.bare
			}
		}
		c.mu.Lock()
		c.box[tg.ID] = b
		c.mu.Unlock()
	}
	c.mu.Lock()
	for id := range c.last {
		if !seen[id] {
			delete(c.last, id)
			delete(c.path, id)
		}
	}
	for id := range c.box {
		if !seen[id] {
			delete(c.box, id)
		}
	}
	for _, svc := range order {
		a := per[svc]
		s := c.by[svc]
		if s == nil {
			if len(c.by) >= MaxSeries {
				c.dropped[svc] = true
				continue
			}
			s = &series{}
			c.by[svc] = s
			delete(c.dropped, svc)
		}
		p := Point{T: now.Unix(), CPU: float32(math.NaN()), Mem: -1}
		if a.cpuOK {
			p.CPU = float32(a.cpu)
			s.sumCPU += a.cpu
			s.nCPU++
		}
		if a.memOK {
			p.Mem = a.mem
			s.sumMem += float64(a.mem)
			s.nMem++
		}
		if a.peak.Valid && (!s.peak.Valid || a.peak.Int64 > s.peak.Int64) {
			s.peak = a.peak
		}
		s.samples++
		s.fine.add(p)
	}
	c.tick++
	roll := c.tick%RollupEvery == 0
	var rows []rollupRow
	if roll {
		bucket := now.Truncate(coarseBucket).Unix()
		for svc, s := range c.by {
			if s.samples == 0 {
				continue
			}
			r := rollupRow{service: svc, ts: bucket, samples: s.samples, cpu: sql.NullFloat64{}, mem: sql.NullInt64{}, peak: s.peak}
			if s.nCPU > 0 {
				r.cpu = sql.NullFloat64{Float64: s.sumCPU / float64(s.nCPU), Valid: true}
			}
			if s.nMem > 0 {
				r.mem = sql.NullInt64{Int64: int64(s.sumMem / float64(s.nMem)), Valid: true}
			}
			rows = append(rows, r)
			s.sumCPU, s.nCPU, s.sumMem, s.nMem, s.samples, s.peak = 0, 0, 0, 0, 0, sql.NullInt64{}
		}
		// A dropped service with no target now (deleted or stopped) is forgotten.
		for svc := range c.dropped {
			if per[svc] == nil {
				delete(c.dropped, svc)
			}
		}
		// A service with no target in the last 24 hours drops its series.
		cut := now.Add(-24 * time.Hour).Unix()
		for svc, s := range c.by {
			if len(s.fine.since(cut)) == 0 {
				delete(c.by, svc)
			}
		}
	}
	c.mu.Unlock()
	if roll {
		c.writeRollup(ctx, now, rows)
		if c.cfg.OnRollup != nil {
			avg := make([]Average, 0, len(rows))
			for _, r := range rows {
				a := Average{Service: r.service, CPU: math.NaN(), Mem: -1}
				if r.cpu.Valid {
					a.CPU = r.cpu.Float64
				}
				if r.mem.Valid {
					a.Mem = r.mem.Int64
				}
				avg = append(avg, a)
			}
			c.cfg.OnRollup(ctx, avg)
		}
	}
}

// Average is one service's 10-minute average. CPU is NaN and Mem -1 when unknown.
type Average struct {
	Service int64
	CPU     float64
	Mem     int64
}

type rollupRow struct {
	service int64
	ts      int64
	samples int
	cpu     sql.NullFloat64
	mem     sql.NullInt64
	peak    sql.NullInt64
}

func (c *Collector) writeRollup(ctx context.Context, now time.Time, rows []rollupRow) {
	if c.cfg.Exec == nil {
		return
	}
	// Idle (no service running) writes nothing; the prune runs at most once a day.
	prune := now.Sub(c.pruned) >= 24*time.Hour
	if len(rows) == 0 && !prune {
		return
	}
	err := c.cfg.Exec(ctx, func(tx *sql.Tx) error {
		for _, r := range rows {
			// Two writes can meet in one row after a restart: the larger peak stays. SQLite's max
			// gives NULL when one side is NULL, hence the COALESCE (plan 0067 D6).
			if _, err := tx.ExecContext(ctx, `INSERT INTO metrics_10m (service_id, ts, cpu_pct, mem_bytes, samples, mem_peak_bytes) VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT(service_id, ts) DO UPDATE SET cpu_pct = excluded.cpu_pct, mem_bytes = excluded.mem_bytes, samples = excluded.samples,
					mem_peak_bytes = COALESCE(max(mem_peak_bytes, excluded.mem_peak_bytes), mem_peak_bytes, excluded.mem_peak_bytes)`,
				r.service, r.ts, r.cpu, r.mem, r.samples, r.peak); err != nil {
				return err
			}
		}
		if !prune {
			return nil
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM metrics_10m WHERE ts < ?`, now.Add(-CoarseKeep).Unix())
		return err
	})
	if err == nil && prune {
		c.pruned = now
	}
	if err != nil && ctx.Err() == nil {
		c.cfg.Log.Warn("metrics: the 10-minute rollup was not written", "err", err.Error())
	}
}

// Fine returns the service's 15 s samples newer than since, oldest first, and
// whether the service is collected at all (false: over MaxSeries).
func (c *Collector) Fine(service int64, since time.Time) ([]Point, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dropped[service] {
		return nil, false
	}
	s := c.by[service]
	if s == nil {
		return nil, true
	}
	return s.fine.since(since.Unix()), true
}

// Latest returns the newest sample of each series that is newer than since, under one lock
// (at most MaxSeries series). A series with no sample that new is left out.
func (c *Collector) Latest(since time.Time) map[int64]Point {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[int64]Point, len(c.by))
	for id, s := range c.by {
		if p, ok := s.fine.last(); ok && p.T > since.Unix() {
			out[id] = p
		}
	}
	return out
}

// Box is the newest sample of one container.
type Box struct {
	Service int64
	// Process is set for a container of an extra process, which can have a memory limit of its own.
	Process bool
	Point
}

// Boxes returns the newest sample of each container that is newer than since. Only containers that
// ran at the last Tick are kept, so this holds no history.
func (c *Collector) Boxes(since time.Time) map[string]Box {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]Box, len(c.box))
	for id, b := range c.box {
		if b.T > since.Unix() {
			out[id] = b
		}
	}
	return out
}

// Coarse returns the service's 10-minute averages newer than since.
func (c *Collector) Coarse(ctx context.Context, service int64, since time.Time) ([]Point, error) {
	if c.cfg.DB == nil {
		return nil, nil
	}
	rows, err := c.cfg.DB.QueryContext(ctx, `SELECT ts, cpu_pct, mem_bytes FROM metrics_10m WHERE service_id = ? AND ts > ? ORDER BY ts`, service, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Point
	for rows.Next() {
		var p Point
		var cpu sql.NullFloat64
		var mem sql.NullInt64
		if err := rows.Scan(&p.T, &cpu, &mem); err != nil {
			return nil, err
		}
		p.CPU, p.Mem = float32(math.NaN()), -1
		if cpu.Valid {
			p.CPU = float32(cpu.Float64)
		}
		if mem.Valid {
			p.Mem = mem.Int64
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SeriesCount is how many services are collected (the bench reads it).
func (c *Collector) SeriesCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.by)
}

// dir finds (once per container) the container's cgroup directory.
func (c *Collector) dir(id string) string {
	if !validID(id) {
		return ""
	}
	c.mu.Lock()
	d, ok := c.path[id]
	c.mu.Unlock()
	if ok {
		return d
	}
	d = findCgroup(c.cfg.Root, id)
	c.mu.Lock()
	c.path[id] = d
	c.mu.Unlock()
	return d
}

func validID(id string) bool {
	if len(id) != 64 {
		return false
	}
	for _, ch := range id {
		if !(ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'f') {
			return false
		}
	}
	return true
}

// findCgroup tries the known layouts: cgroup v2 with the systemd or the cgroupfs
// driver, then v1 (the memory hierarchy; CPU is read from the cpuacct sibling).
func findCgroup(root, id string) string {
	for _, p := range []string{
		filepath.Join(root, "system.slice", "docker-"+id+".scope"),
		filepath.Join(root, "docker", id),
		filepath.Join(root, "memory", "system.slice", "docker-"+id+".scope"),
		filepath.Join(root, "memory", "docker", id),
	} {
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			return p
		}
	}
	return ""
}

// readFile reads a small cgroup file into buf (reused: one Tick at a time).
func readFile(p string, buf []byte) ([]byte, bool) {
	f, err := os.Open(p)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	n, _ := f.Read(buf)
	if n == 0 {
		return nil, false
	}
	return buf[:n], true
}

// readCPU returns the cumulative CPU time in microseconds.
func readCPU(dir string, buf []byte) (int64, bool) {
	if b, ok := readFile(filepath.Join(dir, "cpu.stat"), buf); ok { // v2
		if v, ok := statField(b, "usage_usec"); ok {
			return v, true
		}
	}
	// v1: <root>/memory/<rest> -> <root>/cpuacct/<rest> (often cpu,cpuacct linked as cpuacct)
	if i := strings.Index(dir, string(filepath.Separator)+"memory"+string(filepath.Separator)); i >= 0 {
		alt := dir[:i] + string(filepath.Separator) + "cpuacct" + dir[i+len("/memory"):]
		if b, ok := readFile(filepath.Join(alt, "cpuacct.usage"), buf); ok {
			if ns, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); err == nil {
				return ns / 1000, true
			}
		}
	}
	return 0, false
}

// memory is one container's memory as one tick read it.
type memory struct {
	// use is without the inactive page cache (what docker stats shows).
	use int64
	// bare is without all the page cache and without the kernel's memory it can take back:
	// what a limit cannot be met by dropping (plan 0067 D6). Unknown when a field is missing.
	bare sql.NullInt64
}

func readMem(dir string, buf []byte) (memory, bool) {
	if b, ok := readFile(filepath.Join(dir, "memory.current"), buf); ok { // v2
		return readStat(dir, b, buf, "inactive_file", "active_file", "slab_reclaimable")
	}
	if b, ok := readFile(filepath.Join(dir, "memory.usage_in_bytes"), buf); ok { // v1, which lists no reclaimable slab
		return readStat(dir, b, buf, "total_inactive_file", "total_active_file", "")
	}
	return memory{}, false
}

// readStat takes the current usage and subtracts what memory.stat lists. current may share
// buf, so it is parsed first.
func readStat(dir string, current, buf []byte, inactive, active, slab string) (memory, bool) {
	cur, err := strconv.ParseInt(strings.TrimSpace(string(current)), 10, 64)
	if err != nil {
		return memory{}, false
	}
	m := memory{use: cur}
	st, ok := readFile(filepath.Join(dir, "memory.stat"), buf)
	if !ok {
		return m, true
	}
	inact, ok := statField(st, inactive)
	if ok && inact <= cur {
		m.use -= inact
	}
	act, okAct := statField(st, active)
	var kernel int64
	okSlab := true
	if slab != "" {
		kernel, okSlab = statField(st, slab)
	}
	if ok && okAct && okSlab {
		// Each step alone, so that no sum can overflow; a result below 0 is no value.
		if v := cur - inact; v >= 0 {
			if v -= act; v >= 0 {
				if v -= kernel; v >= 0 {
					m.bare = sql.NullInt64{Int64: v, Valid: true}
				}
			}
		}
	}
	return m, true
}

// statField finds "key value" in a stat file without allocating.
func statField(b []byte, key string) (int64, bool) {
	for len(b) > 0 {
		line := b
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			line, b = b[:i], b[i+1:]
		} else {
			b = nil
		}
		if len(line) > len(key) && string(line[:len(key)]) == key && line[len(key)] == ' ' {
			return parseInt(line[len(key)+1:])
		}
	}
	return 0, false
}

func parseInt(b []byte) (int64, bool) {
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return 0, false
	}
	var n int64
	for _, ch := range b {
		if ch < '0' || ch > '9' || n > (math.MaxInt64-9)/10 {
			return 0, false
		}
		n = n*10 + int64(ch-'0')
	}
	return n, true
}
