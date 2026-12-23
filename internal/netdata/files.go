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

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// A slow disk must not stop the sites (plan 0040, section E).
const (
	maxLookups = 8
	lookupWait = 50 * time.Millisecond
)

// freeReserve stays free beyond twice the file, for the apps and the logs.
const freeReserve = 64 << 20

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
	case Hosting:
		return "hosting" // hosting networks and Bing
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
	case "hosting":
		return Hosting, true
	}
	return 0, false
}

// Path is the file of a kind below dir.
func Path(dir string, k Kind) string { return filepath.Join(dir, k.Name()+".bin") }

func maxFileBytes(k Kind) int64 {
	switch k {
	case Country:
		return MaxCountryBytes
	case Hosting:
		return MaxHostingBytes
	}
	return maxTorBytes
}

// loaded is a checked file in memory (the country file: its index).
type loaded struct {
	country *countryDB
	tor     *torSet
	ranges  *downloadedSet
}

// slot is one kind's state: what is in memory, if anything was read yet.
type slot struct {
	load sync.Mutex // one reader of the file at a time

	// Below: guarded by Files.mu.
	read bool // the file was looked at; data is empty when it was not usable
	gen  int  // rises with every change of the file
	sha  string
	data loaded
}

// Files is the network data of one server: the embedded list and the downloaded files in one
// directory. Nothing is read until the first lookup that needs it.
type Files struct {
	dir string
	now func() time.Time
	// free is the space left on a directory's disk, false when that cannot be asked.
	free func(dir string) (uint64, bool)
	busy chan struct{}

	mu    sync.Mutex
	slots [3]slot // Country, Tor, Hosting

	put sync.Mutex

	hashing sync.Mutex
	hashes  [3]hashed // as slots
}

// hashed is the hash of a file as it was when it was read.
type hashed struct {
	file os.FileInfo
	sha  string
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
	return &Files{dir: dir, now: time.Now, free: freeSpace, busy: make(chan struct{}, maxLookups)}
}

func (k Kind) index() int {
	switch k {
	case Country:
		return 0
	case Tor:
		return 1
	}
	return 2
}

func (f *Files) slot(k Kind) *slot { return &f.slots[k.index()] }

// Lookup implements Source. ErrNotDownloaded: no file for this kind. ErrUnavailable
// otherwise: a Tor list older than 7 days, too many lookups at once or a disk that did not
// answer in time.
//
// Search is Google's ranges from the release, then Bing's from the downloaded file.
func (f *Files) Lookup(kind Kind, addr netip.Addr) (Answer, error) {
	addr = addr.Unmap().WithZone("")
	if !addr.IsValid() {
		return Answer{}, ErrUnavailable
	}
	file := kind
	switch kind {
	case Search:
		if inRanges(searchList, addr) {
			return Answer{Listed: true}, nil
		}
		file = Hosting
	case Country, Tor, Hosting:
	default:
		return Answer{}, ErrUnavailable
	}
	if file != Country { // in memory once read: no wait, no goroutine
		f.mu.Lock()
		s := f.slot(file)
		read, data := s.read, s.data
		f.mu.Unlock()
		if read {
			return f.answer(kind, data, addr)
		}
	}
	return f.bounded(func() (Answer, error) { return f.answer(kind, f.data(file), addr) })
}

func (f *Files) answer(kind Kind, d loaded, addr netip.Addr) (Answer, error) {
	switch kind {
	case Country:
		if d.country == nil {
			return Answer{}, ErrNotDownloaded
		}
		// The file may label special space; a private address has no country.
		if !netpolicy.Public(addr) {
			return Answer{}, nil
		}
		cc, err := d.country.lookup(addr)
		if err != nil {
			return Answer{}, ErrUnavailable
		}
		return Answer{Country: cc}, nil
	case Tor:
		if d.tor == nil {
			return Answer{}, ErrNotDownloaded
		}
		if f.now().Sub(d.tor.fetched) > TorMaxAge {
			return Answer{}, ErrUnavailable
		}
		return Answer{Listed: d.tor.has(addr)}, nil
	}
	if d.ranges == nil {
		return Answer{}, ErrNotDownloaded
	}
	list := d.ranges.hosting
	if kind == Search {
		list = d.ranges.bing
	}
	if emptyList(list) {
		return Answer{}, ErrNotDownloaded
	}
	return Answer{Listed: inRanges(list, addr)}, nil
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
func (f *Files) data(k Kind) loaded {
	s := f.slot(k)
	s.load.Lock()
	defer s.load.Unlock()
	f.mu.Lock()
	read, gen, d := s.read, s.gen, s.data
	f.mu.Unlock()
	if read {
		return d
	}
	d, sha, _ := open(Path(f.dir, k), k)
	f.mu.Lock()
	defer f.mu.Unlock()
	if s.gen == gen {
		s.read, s.sha, s.data = true, sha, d
	}
	return d
}

// open reads and checks a stored file and returns its SHA-256.
func open(path string, k Kind) (loaded, string, error) {
	var none loaded
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return none, "", err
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
		return none, "", err
	}
	if n > maxFileBytes(k) {
		return none, "", errors.New("netdata: the file is too large")
	}
	sha := hex.EncodeToString(h.Sum(nil))
	if k == Country {
		db, err := openCountry(file)
		if err != nil {
			return none, "", err
		}
		keep = true
		return loaded{country: db}, sha, nil
	}
	b := make([]byte, n)
	if _, err := file.ReadAt(b, 0); err != nil {
		return none, "", err
	}
	var d loaded
	if k == Tor {
		d.tor, err = parseTor(b)
	} else {
		d.ranges, err = parseDownloaded(b)
	}
	if err != nil {
		return none, "", err
	}
	return d, sha, nil
}

// Hash is the SHA-256 of the usable file of a kind, "" when there is none. The file is read
// once: a new one comes by rename, so it is another file.
func (f *Files) Hash(k Kind) string {
	if k.Name() == "" {
		return ""
	}
	f.hashing.Lock()
	defer f.hashing.Unlock()
	h := &f.hashes[k.index()]
	st, err := os.Lstat(Path(f.dir, k))
	if err != nil {
		*h = hashed{}
		return ""
	}
	if h.file == nil || !os.SameFile(h.file, st) || h.file.Size() != st.Size() || !h.file.ModTime().Equal(st.ModTime()) {
		_, sha, _ := open(Path(f.dir, k), k)
		*h = hashed{file: st, sha: sha}
	}
	return h.sha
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
	s.read, s.sha, s.data = false, "", loaded{}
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
	if have > a.Size {
		os.Remove(part)
		have = 0
	}
	if have == 0 && a.Offset == 0 && f.inForce(k, a.SHA256) {
		return PutResult{Have: a.Size, Done: true}, nil
	}
	// Every byte is here: this agent stopped between the last piece and the rename.
	if have == a.Size {
		res, err := f.finish(k, part, a.SHA256, have)
		if errors.Is(err, ErrBadPut) { // the part is gone: from the start
			return PutResult{}, nil
		}
		return res, err
	}
	if a.Offset != have || len(a.Data) == 0 {
		return PutResult{Have: have}, nil
	}
	// Before the first piece: a full disk is refused at once, not filled again on every retry.
	if have == 0 {
		if free, ok := f.free(f.dir); ok && free < uint64(2*a.Size)+freeReserve {
			return none, fmt.Errorf("netdata: too little free space: %w", syscall.ENOSPC)
		}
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
	return f.finish(k, part, a.SHA256, have)
}

// finish checks a complete part and puts it in force; one that is not acceptable is deleted.
func (f *Files) finish(k Kind, part, sha string, have int64) (PutResult, error) {
	d, got, err := open(part, k)
	if err != nil || got != sha {
		os.Remove(part)
		return PutResult{}, bad("the file that arrived is damaged")
	}
	if err := os.Rename(part, Path(f.dir, k)); err != nil {
		os.Remove(part)
		return PutResult{}, err
	}
	f.adopt(k, got, d)
	return PutResult{Have: have, Done: true}, nil
}

// inForce reports whether the stored file is the named one, and makes lookups read it when
// memory holds another. The hub writes this server's file into the same directory.
func (f *Files) inForce(k Kind, sha string) bool {
	d, got, err := open(Path(f.dir, k), k)
	if err != nil || got != sha {
		return false
	}
	f.mu.Lock()
	s := f.slot(k)
	stale := s.read && s.sha != sha
	f.mu.Unlock()
	if stale {
		f.adopt(k, got, d)
	}
	return true
}

// adopt puts a checked file in force. A kind nothing has asked for stays unread.
func (f *Files) adopt(k Kind, sha string, d loaded) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.slot(k)
	s.gen++
	if s.read {
		s.sha, s.data = sha, d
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
