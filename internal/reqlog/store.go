package reqlog

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// The writer. One lock per app for write, rotate and flush (io), a short one per app for its
// buffers (mu), and one per server for the sizes on disk (tmu), which is never held across
// the disk.

// The bounds of the log.
const (
	Dir       = "requests" // below the data directory
	MaxApps   = 40         // logged apps of one server
	MaxDays   = 30         // the longest an app keeps its log
	DefaultMB = 200        // of one server
	bufSize   = 4 << 10
	// SegmentBytes is one of an app's two segments.
	SegmentBytes = 5 << 20
	// MinFree is the free disk below which nothing is written.
	MinFree = 1 << 30
	// The lines a second of one app that are written; the rest are counted.
	ErrorsPerSecond  = 20
	RefusedPerSecond = 10
	closeWait        = 2 * time.Second
)

// Kind says which limit a line falls under.
type Kind uint8

// The kinds.
const (
	OK      Kind = iota // below 400: sampled, no limit
	Error               // 400 and up, and a response cut midway
	Refused             // what the guard refused
)

// Store is the request logs of one server.
type Store struct {
	dir string

	mu   sync.Mutex
	apps map[int64]*app // the apps that have logged since the start
	off  map[int64]bool // the apps that were switched off
	over map[int64]bool // apps over MaxApps

	tmu     sync.Mutex
	disk    map[int64]*onDisk
	total   int64
	scanned bool

	max     atomic.Int64
	closed  atomic.Bool
	reading chan struct{} // one read at a time: a token in it means held
	pruning sync.Mutex
	writers atomic.Int32 // buffers being written
	rewrite sync.RWMutex // a write holds it to read; rewriting or removing a log holds it

	// Seams for tests.
	now     func() time.Time
	free    func(dir string) (uint64, bool)
	write   func(*os.File, []byte) (int, error)
	segment int64
}

// onDisk is the two segments of one app (tmu). Sequence 0: none.
type onDisk struct{ oldSeq, curSeq, oldSize, curSize int64 }

type app struct {
	service int64
	days    atomic.Int64

	mu          sync.Mutex
	buf, spare  []byte // made at the first line
	lines       int    // in buf
	busy        bool   // spare is being written
	second      int64
	errs, refus int
	ok          uint64

	io      sync.Mutex // write, rotate and flush
	limited atomic.Uint64
	dropped atomic.Uint64 // the disk was slow or full
}

// New returns the store of dir. It touches nothing until a line is written or read.
func New(dir string) *Store {
	s := &Store{dir: dir, apps: map[int64]*app{}, off: map[int64]bool{}, over: map[int64]bool{}, disk: map[int64]*onDisk{},
		reading: make(chan struct{}, 1), now: time.Now, free: freeBytes, write: (*os.File).Write, segment: SegmentBytes}
	s.max.Store(DefaultMB << 20)
	return s
}

// Root is the store's directory.
func (s *Store) Root() string { return s.dir }

// SetMax sets the size of the logs of this server, in MiB (0: the default).
func (s *Store) SetMax(mb int) {
	if mb <= 0 {
		mb = DefaultMB
	}
	if v := int64(mb) << 20; s.max.Load() != v {
		s.max.Store(v)
	}
}

// Configure is told of a new or removed policy: on for an app that logs. Off releases its
// buffers, and its lines are dropped from then on, those of requests that started before too.
// The files stay until they are pruned. It does no disk work.
func (s *Store) Configure(service int64, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if on {
		delete(s.off, service)
		return
	}
	delete(s.apps, service)
	delete(s.over, service)
	s.off[service] = true
}

func (s *Store) app(service int64) *app {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.apps[service]
}

// logging is the state of an app whose request ends now, made at its first one; nil: it logs
// no longer, or MaxApps others do.
func (s *Store) logging(service int64) *app {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.apps[service]
	switch {
	case a != nil:
	case s.off[service]:
	case len(s.apps) >= MaxApps:
		s.over[service] = true
	default:
		a = &app{service: service}
		s.apps[service] = a
		delete(s.over, service)
	}
	return a
}

// Admit says whether a line of this kind is to be written: the app logs, the line is not
// sampled out and not over the limit a second. sample keeps 1 in sample of the OK ones; days
// is how long the app keeps its log.
func (s *Store) Admit(service int64, kind Kind, sample, days int) bool {
	if s.closed.Load() {
		return false
	}
	a := s.logging(service)
	if a == nil {
		return false
	}
	a.days.Store(int64(days))
	now := s.now().Unix()
	a.mu.Lock()
	defer a.mu.Unlock()
	if kind == OK {
		a.ok++
		return sample <= 1 || a.ok%uint64(sample) == 1
	}
	// A line that took its time just before the lock is of this second, not a new one.
	if now > a.second || now < a.second-1 {
		a.second, a.errs, a.refus = now, 0, 0
	}
	n, limit := &a.errs, ErrorsPerSecond
	if kind == Refused {
		n, limit = &a.refus, RefusedPerSecond
	}
	if *n >= limit {
		a.limited.Add(1)
		return false
	}
	*n++
	return true
}

// Full reports whether an app's lines are dropped because MaxApps others already log.
func (s *Store) Full(service int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.over[service]
}

// job is a full buffer on its way to the disk.
type job struct {
	a     *app
	data  []byte
	lines int
}

// Append takes one line and never waits for the disk: a full buffer is written by a
// goroutine of its own, at most one per app and MaxApps at once, while the second buffer
// fills; when both are full the line is dropped and counted.
func (s *Store) Append(service int64, line []byte) {
	a := s.app(service)
	if a == nil || len(line) > bufSize || s.closed.Load() {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.buf == nil {
		a.buf, a.spare = make([]byte, 0, bufSize), make([]byte, 0, bufSize)
	}
	if len(a.buf)+len(line) <= bufSize {
		a.buf = append(a.buf, line...)
		a.lines++
		return
	}
	// writers outlives a.busy: an app switched off and on again has a new state.
	if a.busy || s.writers.Load() >= MaxApps {
		a.dropped.Add(1)
		return
	}
	s.writers.Add(1)
	go s.write1(a.swap())
	a.buf = append(a.buf, line...)
	a.lines = 1
}

// swap hands out the buffer that is filled; the caller holds a.mu and a is not busy.
func (a *app) swap() job {
	j := job{a: a, data: a.buf, lines: a.lines}
	a.buf, a.spare, a.busy, a.lines = a.spare[:0], nil, true, 0
	return j
}

// write1 writes the buffer and gives it back.
func (s *Store) write1(j job) {
	a := j.a
	a.io.Lock()
	ok := s.writeSegment(a, j.data)
	a.io.Unlock()
	if !ok {
		a.dropped.Add(uint64(j.lines))
	}
	a.mu.Lock()
	a.spare, a.busy = j.data[:0], false
	a.mu.Unlock()
	s.writers.Add(-1)
}

// flush writes what is buffered, after the write that is running, which it waits for until
// ctx ends.
func (s *Store) flush(ctx context.Context, a *app) {
	for {
		a.mu.Lock()
		if !a.busy {
			break
		}
		a.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Millisecond):
		}
	}
	if a.lines == 0 {
		a.mu.Unlock()
		return
	}
	s.writers.Add(1)
	j := a.swap()
	a.mu.Unlock()
	s.write1(j)
}

// flushWait is how long a read or a prune waits for a write that is running.
const flushWait = time.Second

// Flush writes the buffered lines of one service.
func (s *Store) Flush(service int64) {
	if a := s.app(service); a != nil {
		ctx, cancel := context.WithTimeout(context.Background(), flushWait)
		defer cancel()
		s.flush(ctx, a)
	}
}

func (s *Store) all() []*app {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*app, 0, len(s.apps))
	for _, a := range s.apps {
		out = append(out, a)
	}
	return out
}

// Close writes the buffers out and takes no more lines. It waits at most 2 seconds, so a
// hung disk cannot keep the agent from stopping.
func (s *Store) Close() {
	if s.closed.Swap(true) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), closeWait)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup // side by side: a slow disk's time is not shared out among the apps
		for _, a := range s.all() {
			wg.Go(func() { s.flush(ctx, a) })
		}
		wg.Wait()
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// Dropped counts the lines of a service that were not written since the agent started: over
// the limit a second, and because the disk was slow or full.
func (s *Store) Dropped(service int64) (limited, disk uint64) {
	if a := s.app(service); a != nil {
		return a.limited.Load(), a.dropped.Load()
	}
	return 0, 0
}

func (s *Store) appDir(service int64) string {
	return filepath.Join(s.dir, strconv.FormatInt(service, 10))
}

func (s *Store) segmentPath(service, seq int64) string {
	return filepath.Join(s.appDir(service), strconv.FormatInt(seq, 10)+".log")
}

// segments lists the segment numbers of an app's directory, oldest first.
func (s *Store) segments(service int64) []int64 {
	names, err := os.ReadDir(s.appDir(service))
	if err != nil {
		return nil
	}
	var out []int64
	for _, e := range names {
		base, ok := strings.CutSuffix(e.Name(), ".log")
		n, err := strconv.ParseInt(base, 10, 64)
		if ok && err == nil && n > 0 && strconv.FormatInt(n, 10) == base && e.Type().IsRegular() {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

// services lists the apps that have a directory.
func (s *Store) services() []int64 {
	names, err := os.ReadDir(s.dir)
	if err != nil {
		return nil
	}
	var out []int64
	for _, e := range names {
		n, err := strconv.ParseInt(e.Name(), 10, 64)
		if err == nil && n > 0 && strconv.FormatInt(n, 10) == e.Name() && e.IsDir() {
			out = append(out, n)
		}
	}
	return out
}

// scan learns once what is on disk. The caller holds tmu.
func (s *Store) scan() {
	if s.scanned {
		return
	}
	s.scanned = true
	for _, id := range s.services() {
		// What a crash left of a rewrite. Prune scans before it rewrites anything.
		if left, err := filepath.Glob(filepath.Join(s.appDir(id), "*.log.tmp")); err == nil {
			for _, p := range left {
				_ = os.Remove(p)
			}
		}
		segs := s.segments(id)
		for ; len(segs) > 2; segs = segs[1:] {
			_ = os.Remove(s.segmentPath(id, segs[0]))
		}
		d := &onDisk{}
		for i, seq := range segs {
			st, err := os.Lstat(s.segmentPath(id, seq))
			if err != nil {
				continue
			}
			if i == len(segs)-1 {
				d.curSeq, d.curSize = seq, st.Size()
			} else {
				d.oldSeq, d.oldSize = seq, st.Size()
			}
			s.total += st.Size()
		}
		s.disk[id] = d
	}
}

// writeSegment appends data to the app's current segment, rotating and making room first.
// The caller holds a.io. False: the lines are lost.
func (s *Store) writeSegment(a *app, data []byte) bool {
	s.rewrite.RLock()
	defer s.rewrite.RUnlock()
	if free, ok := s.free(s.dir); ok && free < MinFree {
		return false
	}
	for _, d := range []string{s.dir, s.appDir(a.service)} {
		if err := os.Mkdir(d, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return false
		}
		if st, err := os.Lstat(d); err != nil || !st.IsDir() {
			return false
		}
	}
	var drop []string
	s.tmu.Lock()
	s.scan()
	d := s.disk[a.service]
	if d == nil {
		d = &onDisk{}
		s.disk[a.service] = d
	}
	if d.curSeq == 0 {
		d.curSeq = d.oldSeq + 1
	}
	if d.curSize > 0 && d.curSize+int64(len(data)) > s.segment {
		drop = s.dropOld(a.service, d, drop)
		d.oldSeq, d.oldSize, d.curSeq, d.curSize = d.curSeq, d.curSize, d.curSeq+1, 0
		// Age is enforced at each rotation.
		if st, err := os.Lstat(s.segmentPath(a.service, d.oldSeq)); err == nil && s.expired(st.ModTime(), int(a.days.Load())) {
			drop = s.dropOld(a.service, d, drop)
		}
	}
	// Room for the total: the oldest segment of the largest app goes.
	for s.total+int64(len(data)) > s.max.Load() {
		var big int64
		var most *onDisk
		for id, v := range s.disk {
			if most == nil || v.oldSize+v.curSize > most.oldSize+most.curSize {
				big, most = id, v
			}
		}
		if most == nil || most.oldSize+most.curSize == 0 {
			break
		}
		if most.oldSeq != 0 {
			drop = s.dropOld(big, most, drop)
		} else {
			drop = append(drop, s.segmentPath(big, most.curSeq))
			s.total -= most.curSize
			most.curSeq, most.curSize = most.curSeq+1, 0
		}
	}
	seq := d.curSeq
	s.tmu.Unlock()
	for _, p := range drop {
		_ = os.Remove(p)
	}
	f, err := os.OpenFile(s.segmentPath(a.service, seq), os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return false
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		_ = f.Close()
		return false
	}
	_, werr := s.write(f, data)
	if werr != nil {
		_ = f.Truncate(st.Size()) // no half line for the next one to be glued to
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return false
	}
	s.tmu.Lock()
	if d := s.disk[a.service]; d != nil && d.curSeq == seq {
		d.curSize += int64(len(data))
		s.total += int64(len(data))
	}
	s.tmu.Unlock()
	return true
}

// dropOld forgets the older segment and adds its path to drop. The caller holds tmu.
func (s *Store) dropOld(service int64, d *onDisk, drop []string) []string {
	if d.oldSeq == 0 {
		return drop
	}
	drop = append(drop, s.segmentPath(service, d.oldSeq))
	s.total -= d.oldSize
	d.oldSeq, d.oldSize = 0, 0
	return drop
}

func (s *Store) expired(at time.Time, days int) bool {
	return days > 0 && at.Before(s.now().AddDate(0, 0, -days))
}

// freeBytes is the free space of dir's file system, or of its parent's before dir exists.
func freeBytes(dir string) (uint64, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		if err := syscall.Statfs(filepath.Dir(dir), &st); err != nil {
			return 0, false
		}
	}
	return uint64(st.Bavail) * uint64(st.Bsize), true //nolint:unconvert // the types differ by system
}
