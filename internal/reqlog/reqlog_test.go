package reqlog

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

func TestHidePath(t *testing.T) {
	const uuid4, uuid7 = "9b2c1f4e-8a3d-4c5b-9f10-1234567890ab", "01890a5d-ac96-774b-bcce-b302099a8057"
	for in, want := range map[string]string{
		"/":                             "/",
		"/shop/item/42":                 "/shop/item/42",
		"/reset/abc":                    "/reset/[hidden]",
		"/reset":                        "/reset",
		"/Reset/abc":                    "/reset/[hidden]",
		"//reset//abc":                  "/reset/[hidden]",
		"/reset;x=1/abc":                "/reset/[hidden]",
		"/x/%2e%2e/reset/abc":           "/reset/[hidden]",
		"/reset/../x/abc":               "/reset/[hidden]",
		`/reset%5Cabc`:                  "/reset/[hidden]",
		"/%72eset/abc":                  "/reset/[hidden]",
		"/reset%2Fabc":                  "/reset/[hidden]",
		"/resetting/abc":                "/resetting/abc",
		"/hooks/a/b":                    "/hooks/[hidden]",
		"/f/abcdefghij1234567890/x":     "/f/[hidden]/x",
		"/f/abcdefghij123456789/x":      "/f/abcdefghij123456789/x",
		"/f/abcdefghijklmnopqrstuvwxyz": "/f/abcdefghijklmnopqrstuvwxyz",
		"/f/abcdefghij%2F1234567890":    "/f/[hidden]",
		"/u/" + uuid4:                   "/u/[hidden]",
		"/u/" + uuid7:                   "/u/[hidden]",
		"/a%3Ftoken=1":                  "/a?[hidden]",
		"/a%23frag":                     "/a#[hidden]",
		"/a%0Ab%E2%80%AEc%00":           "/abc",
		"/private-area/x":               "/private-area/[hidden]",
	} {
		if got := HidePath(in, []string{"/Private-Area"}, false); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if got := HidePath("/u/"+uuid4+"/"+uuid7, nil, true); got != "/u/"+uuid4+"/"+uuid7 {
		t.Errorf("shown UUIDs: %q", got)
	}
	// A long path is cut between segments, never inside a secret.
	long := HidePath("/"+strings.Repeat("ab/", 1360)+"SECRETabc1234567890123456789/x", nil, false)
	if len(long) > maxPathOut || strings.Contains(long, "SECRET") {
		t.Errorf("%d", len(long))
	}
}

func FuzzHidePath(f *testing.F) {
	f.Add("/reset/abc", "/x")
	f.Add("/a/%2e%2e/%72eset/q;1", "/a")
	f.Add("/%ff%00%e2%80%ae/abcdefghij1234567890", "/")
	f.Fuzz(func(t *testing.T, path, extra string) {
		got := HidePath(path, []string{extra}, false)
		if len(got) > maxPathOut || !utf8.ValidString(got) || strings.IndexFunc(got, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0 {
			t.Fatalf("%q -> %q", path, got)
		}
		line := (&Entry{Time: 1, Path: got, Agent: path, Domain: extra}).AppendLine(nil)
		if len(line) > MaxLine || !json.Valid(line) || strings.ContainsAny(string(line), "<>&") {
			t.Fatalf("%d %q", len(line), line)
		}
	})
}

func TestLineIsBounded(t *testing.T) {
	big := strings.Repeat(`<"é`, 2000)
	e := Entry{Time: 1 << 50, ID: big, Method: big, Domain: big, Status: 200, Millis: 1 << 60, Bytes: 1 << 60, Address: big, Via: big, Country: big,
		CFCountry: big, Ray: big, Decision: big, Rule: 1 << 60, Agent: big, Path: big, Port: 65535, Aborted: true}
	line := e.AppendLine(nil)
	var back Entry
	if len(line) > MaxLine || json.Unmarshal(line, &back) != nil || back.Path == "" {
		t.Fatalf("%d %s", len(line), line)
	}
}

// rig is a store with a clock and a disk of its own.
type rig struct {
	*Store
	at   time.Time
	room uint64
}

func newRig(t testing.TB) *rig {
	r := &rig{Store: New(filepath.Join(t.TempDir(), Dir)), at: time.Now(), room: MinFree}
	r.now = func() time.Time { return r.at }
	r.free = func(string) (uint64, bool) { return r.room, true }
	return r
}

// put admits and appends one line as the recorder does.
func (r *rig) put(service int64, e Entry) {
	kind := OK
	if e.Status >= 400 {
		kind = Error
	}
	if !r.Admit(service, kind, 1, 7) {
		return
	}
	if e.Time == 0 {
		e.Time = r.at.UnixMilli()
	}
	if j := r.Append(service, e.AppendLine(nil)); j != nil {
		j.Write()
	}
}

func (r *rig) read(t testing.TB, a ReadArgs) Page {
	t.Helper()
	p, err := r.Read(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// everything reads a whole log page by page.
func (r *rig) everything(t testing.TB, a ReadArgs) []Entry {
	t.Helper()
	var out []Entry
	for range 10_000 {
		p := r.read(t, a)
		if p.Gone {
			t.Fatal("gone")
		}
		out = append(out, p.Lines...)
		if p.Done {
			return out
		}
		a.Cursor = p.Next
	}
	t.Fatal("no end")
	return nil
}

func TestReadPagesNewestFirstWithFilters(t *testing.T) {
	r := newRig(t)
	r.segment = 40 << 10 // two segments, so the pages cross them
	for i := range 500 {
		r.at = r.at.Add(time.Second)
		r.put(1, Entry{ID: fmt.Sprintf("%032d", i), Method: "GET", Status: 200, Path: "/" + strconv.Itoa(i), Address: "203.0.113." + strconv.Itoa(i%3)})
	}
	all := r.everything(t, ReadArgs{Service: 1, Limit: 7})
	if len(all) == 0 || all[0].Path != "/499" || len(r.segments(1)) != 2 {
		t.Fatalf("%d %v", len(all), r.segments(1))
	}
	for i := 1; i < len(all); i++ {
		if all[i].Time >= all[i-1].Time {
			t.Fatalf("order at %d", i)
		}
	}
	p := r.read(t, ReadArgs{Service: 1, ID: fmt.Sprintf("%032d", 450)})
	if len(p.Lines) != 1 || p.Lines[0].Path != "/450" || p.Oldest != all[len(all)-1].Time {
		t.Fatalf("%+v", p)
	}
	for _, e := range r.everything(t, ReadArgs{Service: 1, Address: "203.0.113.1", From: all[20].Time, To: all[5].Time}) {
		if e.Address != "203.0.113.1" || e.Time < all[20].Time || e.Time > all[5].Time {
			t.Fatalf("%+v", e)
		}
	}
	if len(r.everything(t, ReadArgs{Service: 1, StatusMin: 400})) != 0 || len(r.everything(t, ReadArgs{Service: 1, Method: "post"})) != 0 {
		t.Error("filters")
	}
	// A /24 as written for "short" matches an address inside it.
	r.put(2, Entry{Status: 200, Address: "198.51.100.0/24"})
	if len(r.read(t, ReadArgs{Service: 2, Address: "198.51.100.9"}).Lines) != 1 {
		t.Error("short address")
	}
}

func TestCursorOfARotatedSegmentIsGone(t *testing.T) {
	r := newRig(t)
	r.segment = 8 << 10
	fill := func(n int) {
		for range n {
			r.put(1, Entry{Status: 200, Path: strings.Repeat("x", 300)})
		}
		r.Flush(1)
	}
	fill(20)
	p := r.read(t, ReadArgs{Service: 1, Limit: 2})
	if p.Next == "" {
		t.Fatal("one page")
	}
	fill(100)
	if got := r.read(t, ReadArgs{Service: 1, Cursor: p.Next}); !got.Gone || got.Next != "" {
		t.Errorf("%+v", got)
	}
	for _, bad := range []string{"x", "1.2", "0.0.0", "1.-1.0", "1.2.3.4"} {
		if _, err := r.Read(context.Background(), ReadArgs{Service: 1, Cursor: bad}); err == nil {
			t.Errorf("cursor %q", bad)
		}
	}
}

func TestDamagedLinesAreSkipped(t *testing.T) {
	r := newRig(t)
	r.put(1, Entry{Status: 200, Path: "/a"})
	r.Flush(1)
	path := r.segmentPath(1, 1)
	f, _ := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	_, _ = f.WriteString("{half\n\n[1]\n{}\n" + strings.Repeat("z", 3*chunk) + "\n\x00\x00\n")
	_, _ = f.WriteString(string((&Entry{Time: r.at.UnixMilli(), Status: 200, Path: "/b"}).AppendLine(nil)))
	_, _ = f.WriteString(`{"t":1800000000000,"p":"/being written`)
	f.Close()
	got := r.everything(t, ReadArgs{Service: 1})
	if len(got) != 2 || got[0].Path != "/b" || got[1].Path != "/a" {
		t.Fatalf("%+v", got)
	}
}

func FuzzRead(f *testing.F) {
	good := string((&Entry{Time: time.Now().UnixMilli(), Status: 200, Path: "/a"}).AppendLine(nil))
	f.Add([]byte(good+good+"{x\n"), "")
	f.Add([]byte("\n\n"+strings.Repeat("a", 70_000)+good), "1.5.0")
	f.Fuzz(func(t *testing.T, data []byte, cursor string) {
		r := newRig(t)
		if err := os.MkdirAll(r.appDir(1), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(r.segmentPath(1, 1), data, 0o600); err != nil {
			t.Fatal(err)
		}
		a := ReadArgs{Service: 1, Cursor: cursor, Limit: 3}
		for i := 0; ; i++ {
			p, err := r.Read(context.Background(), a)
			if err != nil || p.Done || p.Gone {
				break
			}
			if p.Next == a.Cursor || i > len(data)+2 {
				t.Fatalf("no progress at %q", p.Next)
			}
			a.Cursor = p.Next
		}
		if _, err := r.Prune([]Keep{{Service: 1, Days: 1}}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestLimitsASecondAndSampling(t *testing.T) {
	r := newRig(t)
	count := func(kind Kind, sample, n int) (got int) {
		for range n {
			if r.Admit(1, kind, sample, 7) {
				got++
			}
		}
		return got
	}
	if e, f, ok := count(Error, 1, 100), count(Refused, 1, 100), count(OK, 10, 100); e != 20 || f != 10 || ok != 10 {
		t.Errorf("%d %d %d", e, f, ok)
	}
	if limited, _ := r.Dropped(1); limited != 170 {
		t.Errorf("limited %d", limited)
	}
	r.at = r.at.Add(time.Second)
	if count(Error, 1, 1) != 1 {
		t.Error("the next second")
	}
}

// A disk that hangs blocks one request; every other one goes on, and what did not fit is
// counted. 1,000 requests are a second's worth.
func TestAStalledDisk(t *testing.T) {
	r := newRig(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r.write = func(f *os.File, b []byte) (int, error) {
		once.Do(func() { close(entered); <-release })
		return f.Write(b)
	}
	e := Entry{Status: 200, ID: strings.Repeat("a", 32), Method: "GET", Domain: "shop.example.com", Path: "/products/1", Via: "direct", Address: "203.0.113.7", Agent: strings.Repeat("u", 100)}
	stuck := make(chan struct{})
	go func() {
		defer close(stuck)
		for range 40 {
			r.put(1, e)
			select {
			case <-entered:
				return
			default:
			}
		}
	}()
	<-entered
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 1000 {
			r.put(1, e)
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a request waited for the disk")
	}
	_, lost := r.Dropped(1) // of the 1000, and the one that took the stuck buffer's place
	a := r.app(1)
	a.mu.Lock()
	held, buffers := a.lines, cap(a.buf)+cap(a.spare)
	a.mu.Unlock()
	if lost == 0 || int(lost)+held != 1001 || buffers > 2*bufSize {
		t.Errorf("lost %d, held %d, %d bytes", lost, held, buffers)
	}
	start := time.Now()
	r.Close()
	if d := time.Since(start); d > closeWait+time.Second {
		t.Errorf("close took %v", d)
	}
	close(release)
	<-stuck
}

func TestAFullDiskWritesNothingAndCounts(t *testing.T) {
	r := newRig(t)
	r.put(1, Entry{Status: 200, Path: "/kept"})
	r.Flush(1)
	r.write = func(f *os.File, b []byte) (int, error) {
		n, _ := f.Write(b[:len(b)/2])
		return n, syscall.ENOSPC
	}
	r.put(1, Entry{Status: 200, Path: "/half"})
	r.Flush(1)
	r.write = (*os.File).Write
	r.room = MinFree - 1
	r.put(1, Entry{Status: 200, Path: "/nospace"})
	r.Flush(1)
	r.room = MinFree
	r.put(1, Entry{Status: 200, Path: "/after"})
	got := r.everything(t, ReadArgs{Service: 1})
	if _, lost := r.Dropped(1); lost != 2 || len(got) != 2 || got[0].Path != "/after" || got[1].Path != "/kept" {
		t.Errorf("lost %d, %+v", lost, got)
	}
}

func (r *rig) size(t *testing.T) (total int64) {
	for _, id := range r.services() {
		for _, seq := range r.segments(id) {
			st, err := os.Stat(r.segmentPath(id, seq))
			if err != nil {
				t.Fatal(err)
			}
			total += st.Size()
		}
	}
	return total
}

// The total of a server holds: the oldest segment of the largest app goes, also while apps
// rotate at the same time, and after a restart.
func TestTheTotalOfAServer(t *testing.T) {
	r := newRig(t)
	r.segment = 64 << 10
	r.max.Store(256 << 10)
	var wg sync.WaitGroup
	for id := range int64(5) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 600 {
				r.put(id+1, Entry{Status: 200, Path: strings.Repeat("p", 500)})
			}
			r.Flush(id + 1)
		}()
	}
	wg.Wait()
	if got := r.size(t); got > 256<<10+5*bufSize || got == 0 {
		t.Errorf("%d bytes", got)
	}
	again := New(r.dir)
	again.max.Store(64 << 10)
	again.free = r.free
	again.Admit(9, OK, 1, 7)
	again.Append(9, []byte("{}\n"))
	again.Flush(9)
	r.Store = again
	if got := r.size(t); got > 64<<10+bufSize {
		t.Errorf("after a restart: %d bytes", got)
	}
}

func TestOffReleasesAndMaxApps(t *testing.T) {
	r := newRig(t)
	for id := range int64(MaxApps) {
		r.put(id+1, Entry{Status: 200})
	}
	r.put(100, Entry{Status: 200})
	if !r.Full(100) || len(r.apps) != MaxApps || !r.read(t, ReadArgs{Service: 100}).Full {
		t.Fatal("a 41st app logs")
	}
	r.Configure(1, false)
	if r.app(1) != nil || r.Admit(1, OK, 1, 7) {
		t.Error("switched off")
	}
	r.put(100, Entry{Status: 200})
	if r.app(100) == nil || r.Full(100) {
		t.Error("a free place is not taken")
	}
	r.Configure(1, true)
	r.Configure(2, false)
	if !r.Admit(1, OK, 1, 7) {
		t.Error("switched on again")
	}
}

func TestPrune(t *testing.T) {
	r := newRig(t)
	r.at = time.Now()
	old := r.at.AddDate(0, 0, -3).UnixMilli()
	for _, id := range []int64{1, 2, 3} {
		r.put(id, Entry{Status: 200, Path: "/old", Time: old})
		r.put(id, Entry{Status: 200, Path: "/new"})
		r.Flush(id)
	}
	if err := os.WriteFile(filepath.Join(r.dir, "notes"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	first := r.read(t, ReadArgs{Service: 1, Limit: 1})
	res, err := r.Prune([]Keep{{Service: 1, Days: 2}, {Service: 2, Days: 7}})
	if err != nil || res.Removed != 1 {
		t.Fatal(res, err)
	}
	if got := r.everything(t, ReadArgs{Service: 1}); len(got) != 1 || got[0].Path != "/new" {
		t.Errorf("1: %+v", got)
	}
	if got := r.everything(t, ReadArgs{Service: 2}); len(got) != 2 {
		t.Errorf("2: %+v", got)
	}
	if !r.read(t, ReadArgs{Service: 1, Cursor: first.Next}).Gone {
		t.Error("a cursor into a rewritten segment")
	}
	// Readers never show a line past its days.
	if got := r.everything(t, ReadArgs{Service: 2, Days: 1}); len(got) != 1 {
		t.Errorf("days: %+v", got)
	}
	// A segment whose newest line is past its days goes whole.
	past := time.Now().AddDate(0, 0, -8)
	_ = os.Chtimes(r.segmentPath(2, 1), past, past)
	if _, err := r.Prune([]Keep{{Service: 2, Days: 7}}); err != nil {
		t.Fatal(err)
	}
	if len(r.segments(2)) != 0 || len(r.segments(1)) != 0 {
		t.Error(r.segments(1), r.segments(2))
	}
	if _, err := os.Stat(filepath.Join(r.dir, "notes")); err != nil {
		t.Error("a file that is not ours was deleted")
	}
	if (PruneArgs{Keep: []Keep{{Service: 0, Days: 1}}}).Validate() == nil || (PruneArgs{Keep: []Keep{{Service: 1, Days: 31}}}).Validate() == nil {
		t.Error("arguments")
	}
}

func TestOneReadAtATime(t *testing.T) {
	r := newRig(t)
	r.reading.Lock()
	defer r.reading.Unlock()
	if _, err := r.Read(context.Background(), ReadArgs{Service: 1}); err != ErrBusy {
		t.Error(err)
	}
}

// A link in the place of an app's directory or a segment is not followed.
func TestNoLinkIsFollowed(t *testing.T) {
	r := newRig(t)
	target := t.TempDir()
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, r.appDir(1)); err != nil {
		t.Fatal(err)
	}
	r.put(1, Entry{Status: 200})
	r.Flush(1)
	if names, _ := os.ReadDir(target); len(names) != 0 {
		t.Error("written through a link")
	}
}
