package netdata

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// A slow disk must not stop the sites (plan 0040, section E).
const (
	maxLookups = 8
	lookupWait = 50 * time.Millisecond
)

// PieceBytes is the size of one piece of a netdata_put.
const PieceBytes = 32 << 10

// Dir is where a data directory keeps the downloaded data.
func Dir(data string) string { return filepath.Join(data, "netdata") }

// Name is the word a kind of downloaded data has on the wire and on disk, "" for the others.
func (k Kind) Name() string {
	switch k {
	case Country:
		return "country"
	case Tor:
		return "tor"
	}
	return ""
}

// ParseKind is the reverse of Name.
func ParseKind(name string) (Kind, bool) {
	switch name {
	case "country":
		return Country, true
	case "tor":
		return Tor, true
	}
	return 0, false
}

// Path is the file of a kind below dir.
func Path(dir string, k Kind) string { return filepath.Join(dir, k.Name()+".bin") }

func maxFileBytes(k Kind) int64 {
	if k == Country {
		return MaxCountryBytes
	}
	return maxTorBytes
}

// slot is one kind's state: what is in memory, if anything was read yet.
type slot struct {
	load sync.Mutex // one reader of the file at a time

	// Below: guarded by Files.mu.
	read    bool // the file was looked at; country or tor is nil when it was not usable
	gen     int  // rises with every change of the file
	sha     string
	country *countryDB
	tor     *torSet
}

// Files is the network data of one server: the embedded lists and the downloaded files in one
// directory. Nothing is read until the first lookup that needs it.
type Files struct {
	dir  string
	now  func() time.Time
	busy chan struct{}

	mu    sync.Mutex
	slots [2]slot // Country, Tor

	put sync.Mutex
}

var _ Source = (*Files)(nil)

// shared holds one Files per directory, so that what a transfer brings is what lookups see.
var shared sync.Map // string -> *Files

// Shared returns the Files of dir, the same one for every caller in this process.
func Shared(dir string) *Files {
	if f, ok := shared.Load(dir); ok {
		return f.(*Files)
	}
	f, _ := shared.LoadOrStore(dir, newFiles(dir))
	return f.(*Files)
}

func newFiles(dir string) *Files {
	return &Files{dir: dir, now: time.Now, busy: make(chan struct{}, maxLookups)}
}

func (f *Files) slot(k Kind) *slot {
	if k == Country {
		return &f.slots[0]
	}
	return &f.slots[1]
}

// Lookup implements Source. ErrUnavailable: no data, a Tor list older than 7 days, too many
// lookups at once or a disk that did not answer in time.
func (f *Files) Lookup(kind Kind, addr netip.Addr) (Answer, error) {
	addr = addr.Unmap().WithZone("")
	switch kind {
	case Hosting:
		return Answer{Listed: inRanges(hostingList, addr)}, nil
	case Search:
		return Answer{Listed: inRanges(searchList, addr)}, nil
	case Country, Tor:
	default:
		return Answer{}, ErrUnavailable
	}
	if !addr.IsValid() {
		return Answer{}, ErrUnavailable
	}
	if kind == Tor { // in memory once read: no wait, no goroutine
		f.mu.Lock()
		s := f.slot(Tor)
		read, set := s.read, s.tor
		f.mu.Unlock()
		if read {
			return f.torAnswer(set, addr)
		}
	}
	return f.bounded(func() (Answer, error) {
		country, tor := f.data(kind)
		if kind == Tor {
			return f.torAnswer(tor, addr)
		}
		if country == nil {
			return Answer{}, ErrUnavailable
		}
		cc, err := country.lookup(addr)
		if err != nil {
			return Answer{}, ErrUnavailable
		}
		return Answer{Country: cc}, nil
	})
}

func (f *Files) torAnswer(set *torSet, addr netip.Addr) (Answer, error) {
	if set == nil || f.now().Sub(set.fetched) > TorMaxAge {
		return Answer{}, ErrUnavailable
	}
	return Answer{Listed: set.has(addr)}, nil
}

// bounded runs work that may touch the disk: at most 8 at a time, each waited for at most
// 50 ms. Work that hangs keeps its place until the disk answers.
func (f *Files) bounded(work func() (Answer, error)) (Answer, error) {
	t := time.NewTimer(lookupWait)
	defer t.Stop()
	select {
	case f.busy <- struct{}{}:
	case <-t.C:
		return Answer{}, ErrUnavailable
	}
	type result struct {
		a   Answer
		err error
	}
	done := make(chan result, 1)
	go func() {
		defer func() { <-f.busy }()
		a, err := work()
		done <- result{a, err}
	}()
	select {
	case r := <-done:
		return r.a, r.err
	case <-t.C:
		return Answer{}, ErrUnavailable
	}
}

// data returns what is loaded of a kind, reading the file the first time. A file that is
// missing or refused is remembered and not read again until it changes.
func (f *Files) data(k Kind) (*countryDB, *torSet) {
	s := f.slot(k)
	s.load.Lock()
	defer s.load.Unlock()
	f.mu.Lock()
	read, gen, c, t := s.read, s.gen, s.country, s.tor
	f.mu.Unlock()
	if read {
		return c, t
	}
	c, t, sha, _ := open(Path(f.dir, k), k)
	f.mu.Lock()
	defer f.mu.Unlock()
	if s.gen == gen {
		s.read, s.sha, s.country, s.tor = true, sha, c, t
	}
	return c, t
}

// open reads and checks a stored file and returns its SHA-256.
func open(path string, k Kind) (*countryDB, *torSet, string, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, nil, "", err
	}
	keep := false
	defer func() {
		if !keep {
			file.Close()
		}
	}()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(file, maxFileBytes(k)+1))
	if err != nil {
		return nil, nil, "", err
	}
	if n > maxFileBytes(k) {
		return nil, nil, "", errors.New("netdata: the file is too large")
	}
	sha := hex.EncodeToString(h.Sum(nil))
	if k == Country {
		db, err := openCountry(file)
		if err != nil {
			return nil, nil, "", err
		}
		keep = true
		return db, nil, sha, nil
	}
	b := make([]byte, n)
	if _, err := file.ReadAt(b, 0); err != nil {
		return nil, nil, "", err
	}
	set, err := parseTor(b)
	if err != nil {
		return nil, nil, "", err
	}
	return nil, set, sha, nil
}

// Hash is the SHA-256 of the usable file of a kind, "" when there is none. It reads the file.
func (f *Files) Hash(k Kind) string {
	if k.Name() == "" {
		return ""
	}
	_, _, sha, _ := open(Path(f.dir, k), k)
	return sha
}

// Release drops what is in memory of a kind; the file stays.
func (f *Files) Release(k Kind) {
	if k.Name() == "" {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.slot(k)
	s.gen++
	s.read, s.sha, s.country, s.tor = false, "", nil, nil
}

// PutArgs is one netdata_put: a piece of the file whose SHA-256 and size are named. A call
// without data asks how far the transfer is. Remove deletes the data of the kind.
type PutArgs struct {
	Kind   string `json:"kind"`
	SHA256 string `json:"sha256,omitempty"`
	Size   int64  `json:"size,omitempty"`
	Offset int64  `json:"offset,omitempty"`
	Data   []byte `json:"data,omitempty"`
	Remove bool   `json:"remove,omitempty"`
}

// PutResult says how many bytes the server has, and whether the named file is in force.
type PutResult struct {
	Have int64 `json:"have"`
	Done bool  `json:"done"`
}

// ErrBadPut: the arguments or the finished file are not acceptable.
var ErrBadPut = errors.New("netdata: not acceptable")

func bad(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrBadPut}, a...)...)
}

// Put takes one piece. The file in force stays until the new one is complete and checked. A
// piece at another offset than the server has is not written: the answer says where to go on.
func (f *Files) Put(a PutArgs) (PutResult, error) {
	var none PutResult
	k, ok := ParseKind(a.Kind)
	if !ok {
		return none, bad("unknown kind of data")
	}
	f.put.Lock()
	defer f.put.Unlock()
	if a.Remove {
		f.parts(k, "")
		if err := os.Remove(Path(f.dir, k)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return none, err
		}
		f.Release(k)
		return PutResult{Done: true}, nil
	}
	sum, err := hex.DecodeString(a.SHA256)
	if err != nil || len(sum) != sha256.Size || hex.EncodeToString(sum) != a.SHA256 {
		return none, bad("sha256 is not 64 hex digits")
	}
	if a.Size <= 0 || a.Size > maxFileBytes(k) || a.Offset < 0 || len(a.Data) > PieceBytes || a.Offset > a.Size-int64(len(a.Data)) {
		return none, bad("size, offset or piece is out of range")
	}
	if err := os.MkdirAll(f.dir, 0o700); err != nil {
		return none, err
	}
	part := filepath.Join(f.dir, k.Name()+"."+a.SHA256+".part")
	f.parts(k, part)
	var have int64
	if st, err := os.Lstat(part); err == nil {
		have = st.Size()
	}
	if have == 0 && a.Offset == 0 && f.inForce(k, a.SHA256) {
		return PutResult{Have: a.Size, Done: true}, nil
	}
	if a.Offset != have || len(a.Data) == 0 {
		return PutResult{Have: have}, nil
	}
	file, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_APPEND|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return none, err
	}
	_, werr := file.Write(a.Data)
	have += int64(len(a.Data))
	if werr == nil && have == a.Size {
		werr = file.Sync()
	}
	if err := errors.Join(werr, file.Close()); err != nil {
		os.Remove(part) // a torn piece: start again
		return none, err
	}
	if have < a.Size {
		return PutResult{Have: have}, nil
	}
	country, tor, got, err := open(part, k)
	if err != nil || got != a.SHA256 {
		os.Remove(part)
		return none, bad("the file that arrived is damaged")
	}
	if err := os.Rename(part, Path(f.dir, k)); err != nil {
		os.Remove(part)
		return none, err
	}
	f.adopt(k, got, country, tor)
	return PutResult{Have: have, Done: true}, nil
}

// inForce reports whether the stored file is the named one, and makes lookups read it when
// memory holds another. The hub writes this server's file into the same directory.
func (f *Files) inForce(k Kind, sha string) bool {
	country, tor, got, err := open(Path(f.dir, k), k)
	if err != nil || got != sha {
		return false
	}
	f.mu.Lock()
	s := f.slot(k)
	stale := s.read && s.sha != sha
	f.mu.Unlock()
	if stale {
		f.adopt(k, got, country, tor)
	}
	return true
}

// adopt puts a checked file in force. A kind nothing has asked for stays unread.
func (f *Files) adopt(k Kind, sha string, country *countryDB, tor *torSet) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.slot(k)
	s.gen++
	if s.read {
		s.sha, s.country, s.tor = sha, country, tor
	}
}

// parts removes the unfinished transfers of a kind other than keep.
func (f *Files) parts(k Kind, keep string) {
	old, _ := filepath.Glob(filepath.Join(globEscape(f.dir), k.Name()+".*.part"))
	for _, p := range old {
		if p != keep {
			os.Remove(p)
		}
	}
}

func globEscape(p string) string {
	var b bytes.Buffer
	for _, r := range p {
		if r == '*' || r == '?' || r == '[' || r == '\\' {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}
