package reqlog

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// Reading, pruning and what both ends say to each other (requests_read, requests_prune).
// Lines are read newest first through one buffer of 64 KiB. The cursor is a place in a
// segment and counts lines read, not lines found.

// The bounds of a read and a prune.
const (
	MaxPage    = 200
	MaxExamine = 5000
	chunk      = 64 << 10
	// maxAnswer bounds the lines of one answer as JSON (the op's result limit is 256 KiB).
	maxAnswer = 224 << 10
	MaxKeep   = 1500
)

// ReadArgs is requests_read. The agent filters only on time, status, method, address and ID.
type ReadArgs struct {
	Service   int64  `json:"service"`
	Cursor    string `json:"cursor,omitempty"`
	Limit     int    `json:"limit,omitempty"`
	From      int64  `json:"from,omitempty"` // unix milliseconds
	To        int64  `json:"to,omitempty"`
	StatusMin int    `json:"status_min,omitempty"`
	StatusMax int    `json:"status_max,omitempty"`
	Method    string `json:"method,omitempty"`
	Address   string `json:"address,omitempty"` // an address or a range
	ID        string `json:"id,omitempty"`
	Days      int    `json:"days,omitempty"` // older lines are not returned
}

// Page is the answer to requests_read.
type Page struct {
	Lines    []Entry `json:"lines"`
	Next     string  `json:"next,omitempty"` // "" when done or gone
	Done     bool    `json:"done,omitempty"`
	Gone     bool    `json:"gone,omitempty"` // the cursor's part of the log was rotated away
	Examined int     `json:"examined"`
	Reached  int64   `json:"reached,omitempty"` // time of the oldest line read
	Oldest   int64   `json:"oldest,omitempty"`  // the log goes back to
	Limited  uint64  `json:"limited,omitempty"`
	Disk     uint64  `json:"disk,omitempty"`
	Full     bool    `json:"full,omitempty"` // not written: MaxApps other apps log already
}

// Keep is one app whose log stays, for Days.
type Keep struct {
	Service int64 `json:"service"`
	Days    int   `json:"days"`
}

// PruneArgs is requests_prune: the full list of what to keep. Everything else is deleted.
type PruneArgs struct {
	Keep []Keep `json:"keep"`
}

// PruneResult answers requests_prune.
type PruneResult struct {
	Removed int `json:"removed"` // apps whose logs were deleted whole
}

// ErrBusy: another read is running.
var ErrBusy = errors.New("reqlog: another read is running")

const maxService = 1 << 53

// Validate checks the arguments at the agent.
func (a ReadArgs) Validate() error {
	if a.Service < 1 || a.Service > maxService {
		return errors.New("the service number is not valid")
	}
	if a.Limit < 0 || a.Limit > MaxPage || a.From < 0 || a.To < 0 || a.StatusMin < 0 || a.StatusMin > 999 || a.StatusMax < 0 || a.StatusMax > 999 || a.Days < 0 || a.Days > 30 {
		return errors.New("a number is out of range")
	}
	if len(a.Method) > 16 || a.ID != "" && !IsID(a.ID) {
		return errors.New("a filter is not valid")
	}
	if a.Address != "" {
		if _, ok := parseAddress(a.Address); !ok {
			return errors.New("the address is not valid")
		}
	}
	if _, _, _, ok := parseCursor(a.Cursor); !ok {
		return errors.New("the cursor is not valid")
	}
	return nil
}

// Validate checks the arguments at the agent.
func (a PruneArgs) Validate() error {
	if len(a.Keep) > MaxKeep {
		return errors.New("too many apps")
	}
	for _, k := range a.Keep {
		if k.Service < 1 || k.Service > maxService || k.Days < 1 || k.Days > 30 {
			return errors.New("an app or its days are not valid")
		}
	}
	return nil
}

// IsID reports whether s is a request ID: 32 lower-case hex characters.
func IsID(s string) bool {
	return len(s) == 32 && strings.Trim(s, "0123456789abcdef") == ""
}

func parseAddress(s string) (netip.Prefix, bool) {
	if a, err := netip.ParseAddr(s); err == nil {
		a = a.WithZone("").Unmap()
		return netip.PrefixFrom(a, a.BitLen()), true
	}
	p, err := netip.ParsePrefix(s)
	return p.Masked(), err == nil
}

// A cursor is segment.offset.first: first, the time of the segment's first line, tells a
// segment that was rewritten from the one the cursor was made in.
func parseCursor(s string) (seq, off, first int64, ok bool) {
	if s == "" {
		return 0, 0, 0, true
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return 0, 0, 0, false
	}
	var n [3]int64
	for i, p := range parts {
		v, err := strconv.ParseInt(p, 10, 64)
		if err != nil || v < 0 {
			return 0, 0, 0, false
		}
		n[i] = v
	}
	return n[0], n[1], n[2], n[0] > 0
}

// parseLine reads one line, without its newline; false for a damaged one.
func parseLine(b []byte) (Entry, bool) {
	var e Entry
	if len(b) < 2 || len(b) >= MaxLine || b[0] != '{' || json.Unmarshal(b, &e) != nil || e.Time <= 0 {
		return Entry{}, false
	}
	return e, true
}

func openSegment(path string) (*os.File, int64, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, err
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, 0, errors.New("reqlog: not a regular file")
	}
	return f, st.Size(), nil
}

// firstTime is the time of the first whole line of a segment, 0 when none is near its start.
func firstTime(f *os.File) int64 {
	head := make([]byte, 4*MaxLine)
	n, _ := f.ReadAt(head, 0)
	for line := range bytes.Lines(head[:n]) {
		if e, ok := parseLine(bytes.TrimSuffix(line, []byte("\n"))); ok && line[len(line)-1] == '\n' {
			return e.Time
		}
	}
	return 0
}

type query struct {
	ReadArgs
	addr     netip.Prefix
	cutoff   int64 // older lines are past their days
	size     int
	examined int
	page     *Page
}

// margin: lines are written in the order requests end, give or take.
const margin = 60_000

func (q *query) match(e *Entry) bool {
	switch {
	case q.From != 0 && e.Time < q.From, q.To != 0 && e.Time > q.To,
		q.StatusMin != 0 && e.Status < q.StatusMin, q.StatusMax != 0 && e.Status > q.StatusMax,
		q.Method != "" && !strings.EqualFold(q.Method, e.Method), q.ID != "" && q.ID != e.ID:
		return false
	}
	if q.addr.IsValid() {
		a, ok := parseAddress(e.Address)
		return ok && a.Overlaps(q.addr)
	}
	return true
}

// Read returns a page of a service's log, newest first. Buffered lines are written first.
func (s *Store) Read(ctx context.Context, args ReadArgs) (Page, error) {
	if err := args.Validate(); err != nil {
		return Page{}, err
	}
	select { // one read at a time: the next waits its turn
	case s.reading <- struct{}{}:
	case <-ctx.Done():
		return Page{}, ErrBusy
	}
	defer func() { <-s.reading }()
	s.Flush(args.Service)
	page := Page{Lines: []Entry{}}
	page.Limited, page.Disk = s.Dropped(args.Service)
	q := &query{ReadArgs: args, page: &page}
	if q.Limit == 0 {
		q.Limit = MaxPage
	}
	if args.Address != "" {
		q.addr, _ = parseAddress(args.Address)
	}
	page.Full = s.Full(args.Service)
	if args.Days > 0 {
		q.cutoff = s.now().AddDate(0, 0, -args.Days).UnixMilli()
	}
	segs := s.segments(args.Service)
	if len(segs) > 0 {
		if f, _, err := openSegment(s.segmentPath(args.Service, segs[0])); err == nil {
			page.Oldest = max(firstTime(f), q.cutoff)
			_ = f.Close()
		}
	}
	seq, off, first, _ := parseCursor(args.Cursor)
	i := len(segs) - 1
	if seq != 0 {
		for ; i >= 0 && segs[i] != seq; i-- {
		}
		if i < 0 {
			page.Gone = true
			return page, nil
		}
	}
	buf := make([]byte, chunk)
	for ; i >= 0; i-- {
		f, size, err := openSegment(s.segmentPath(args.Service, segs[i]))
		if errors.Is(err, os.ErrNotExist) {
			page.Gone = true // rotated while we read
			return page, nil
		}
		if err != nil {
			return Page{}, errors.New("reqlog: a part of the log cannot be read")
		}
		began := firstTime(f)
		end := size
		if seq == segs[i] {
			if began != first || off > size {
				_ = f.Close()
				page.Gone = true
				return page, nil
			}
			end = off
		}
		stop, done, err := q.segment(ctx, f, end, buf)
		_ = f.Close()
		if err != nil {
			return Page{}, errors.New("reqlog: a part of the log cannot be read")
		}
		if done {
			page.Done = true
			return page, nil
		}
		if stop >= 0 {
			page.Next = strconv.FormatInt(segs[i], 10) + "." + strconv.FormatInt(stop, 10) + "." + strconv.FormatInt(began, 10)
			return page, nil
		}
	}
	page.Done = true
	return page, nil
}

// segment reads f backwards from end. stop >= 0: the page is full and the next one continues
// below that offset. done: nothing older is wanted.
func (q *query) segment(ctx context.Context, f *os.File, end int64, buf []byte) (stop int64, done bool, err error) {
	for end > 0 {
		start := max(end-chunk, 0)
		data := buf[:end-start]
		if _, err := f.ReadAt(data, start); err != nil && !errors.Is(err, io.EOF) {
			return -1, false, err
		}
		// What stands before the first newline belongs to the chunk below.
		from := 0
		if start > 0 {
			from = bytes.IndexByte(data, '\n') + 1
			if from == 0 || start+int64(from) >= end { // no line is this long: damaged
				end = start
				continue
			}
		}
		rest := data[from:]
		// A line that is still being written has no newline yet.
		rest = rest[:bytes.LastIndexByte(rest, '\n')+1]
		for len(rest) > 0 {
			i := bytes.LastIndexByte(rest[:len(rest)-1], '\n') + 1
			line, at := rest[i:len(rest)-1], start+int64(from+i)
			rest = rest[:i]
			q.examined++
			q.page.Examined = q.examined
			if e, ok := parseLine(line); ok {
				q.page.Reached = e.Time
				if e.Time < q.cutoff || q.From != 0 && e.Time < q.From-margin {
					return -1, true, nil
				}
				if q.match(&e) {
					q.size += len(line) + 1 // our lines do not grow when encoded again
					q.page.Lines = append(q.page.Lines, e)
				}
			}
			if len(q.page.Lines) >= q.Limit || q.size >= maxAnswer || q.examined >= MaxExamine || ctx.Err() != nil {
				return at, false, nil
			}
		}
		end = start + int64(from)
	}
	return -1, false, nil
}

// Prune keeps the logs of the listed apps for their days and deletes everything else.
func (s *Store) Prune(keep []Keep) (PruneResult, error) {
	days := map[int64]int{}
	for _, k := range keep {
		days[k.Service] = k.Days
	}
	s.pruning.Lock()
	defer s.pruning.Unlock()
	s.rescan()
	ctx, cancel := context.WithTimeout(context.Background(), flushWait)
	defer cancel()
	for _, a := range s.all() {
		s.flush(ctx, a)
	}
	var out PruneResult
	var failed error
	for _, id := range s.services() {
		if d, ok := days[id]; ok {
			if err := s.expire(id, d); err != nil {
				failed = err
			}
			continue
		}
		s.rewrite.Lock()
		err := os.RemoveAll(s.appDir(id))
		s.rewrite.Unlock()
		if err != nil {
			failed = err
		} else {
			out.Removed++
		}
	}
	s.rescan()
	if failed != nil {
		return out, errors.New("reqlog: a part of the log could not be deleted")
	}
	return out, nil
}

// Expire drops what is past its days, at a start: days says how long a service keeps its
// log.
func (s *Store) Expire(days func(service int64) int) {
	s.pruning.Lock()
	defer s.pruning.Unlock()
	s.rescan() // which also sweeps what a crash left
	for _, id := range s.services() {
		_ = s.expire(id, days(id))
	}
	s.rescan()
}

// expire drops the lines of one app that are older than days. The caller holds pruning.
func (s *Store) expire(service int64, days int) (failed error) {
	s.rewrite.Lock() // no line is written while a segment is rewritten
	defer s.rewrite.Unlock()
	cutoff := s.now().AddDate(0, 0, -days)
	for _, seq := range s.segments(service) {
		path := s.segmentPath(service, seq)
		st, err := os.Lstat(path)
		if err != nil {
			continue
		}
		if st.ModTime().Before(cutoff) {
			err = os.Remove(path)
		} else {
			err = compact(path, cutoff.UnixMilli())
		}
		if err != nil {
			failed = err
		}
	}
	return failed
}

// rescan learns again what is on disk.
func (s *Store) rescan() {
	s.tmu.Lock()
	defer s.tmu.Unlock()
	s.disk, s.total, s.scanned = map[int64]*onDisk{}, 0, false
	s.scan()
}

// compact rewrites a segment without the lines older than cutoff, when its first line is one.
func compact(path string, cutoff int64) error {
	f, _, err := openSegment(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	_ = os.Remove(tmp) // of a rewrite that a crash ended
	if t := firstTime(f); t == 0 || t >= cutoff {
		return nil
	}
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return os.Remove(path) // no room to rewrite: age wins
	}
	w := bufio.NewWriterSize(out, chunk)
	r := bufio.NewReaderSize(f, chunk)
	for {
		line, err := r.ReadSlice('\n')
		if err != nil {
			if errors.Is(err, bufio.ErrBufferFull) {
				continue // damaged: longer than any line
			}
			break
		}
		if e, ok := parseLine(line[:len(line)-1]); ok && e.Time >= cutoff {
			_, _ = w.Write(line)
		}
	}
	err = w.Flush()
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chtimes(tmp, st.ModTime(), st.ModTime())
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return os.Remove(path)
	}
	return nil
}
