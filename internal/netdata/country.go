package netdata

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// The country file (plan 0040, section E): a header, then fixed rows of "first address of a
// range, two letters", IPv4 before IPv6. A range ends where the next begins. IPv4 keys are 4
// bytes, IPv6 keys the 8 bytes of the /64.
const (
	// MaxCountryBytes caps the compiled file, MaxCountryCSV the unpacked download.
	MaxCountryBytes = 16 << 20
	MaxCountryCSV   = 64 << 20
	// MinCountryRows is the smallest list that is believed (December 2026: 711,243 rows).
	MinCountryRows = 300_000

	countryMagic  = "SDCC\x01"
	headerLen     = 5 + 8 + 4 + 4 // magic, fetched, IPv4 rows, IPv6 rows
	blockRows     = 256
	unknownCC     = "ZZ"
	v4Width       = 4 + 2
	v6Width       = 8 + 2
	maxCSVLineLen = 128
)

var errCountryFile = errors.New("netdata: not a country file")

type countryWriter struct {
	w     *bufio.Writer
	width int
	rows  uint32
	known int // merged rows that name a country
	size  int64
	// prevEnd is the last key a range owns, any says that there is one, cc what was written last.
	prevEnd uint64
	any     bool
	cc      string
}

func (c *countryWriter) emit(key uint64, cc string) error {
	if cc == c.cc && c.rows > 0 {
		return nil // neighbours with the same country are one row
	}
	var b [v6Width]byte
	if c.width == v4Width {
		binary.BigEndian.PutUint32(b[:], uint32(key))
	} else {
		binary.BigEndian.PutUint64(b[:], key)
	}
	copy(b[c.width-2:], cc)
	if cc != unknownCC {
		c.known++
	}
	c.cc, c.rows, c.size = cc, c.rows+1, c.size+int64(c.width)
	if c.size > MaxCountryBytes-headerLen {
		return fmt.Errorf("netdata: the country data is larger than %d MiB", MaxCountryBytes>>20)
	}
	_, err := c.w.Write(b[:c.width])
	return err
}

func (c *countryWriter) add(from, to uint64, cc string) error {
	if c.any && from > c.prevEnd+1 {
		if err := c.emit(c.prevEnd+1, unknownCC); err != nil {
			return err
		}
	}
	c.prevEnd, c.any = to, true
	return c.emit(from, cc)
}

// finish closes the family: what follows its last range is unknown.
func (c *countryWriter) finish() error {
	max := uint64(math.MaxUint64)
	if c.width == v4Width {
		max = math.MaxUint32
	}
	if c.any && c.prevEnd < max {
		return c.emit(c.prevEnd+1, unknownCC)
	}
	return nil
}

// CompileCountry reads the CSV "first,last,CC" as a stream and writes the country file to
// out. The rows must be in order, IPv4 first, without overlaps; one bad line refuses the
// whole file. It returns the number of CSV rows.
func CompileCountry(csv io.Reader, out io.WriteSeeker, fetched time.Time, minRows int) (int, error) {
	bw := bufio.NewWriterSize(out, 64<<10)
	if _, err := bw.Write(make([]byte, headerLen)); err != nil {
		return 0, err
	}
	v4 := &countryWriter{w: bw, width: v4Width}
	v6 := &countryWriter{w: bw, width: v6Width}
	limited := &io.LimitedReader{R: csv, N: MaxCountryCSV + 1}
	sc := bufio.NewScanner(limited)
	sc.Buffer(make([]byte, maxCSVLineLen), maxCSVLineLen)
	var prev netip.Addr
	rows, v4Open := 0, true
	for sc.Scan() {
		rows++
		bad := func(why string) (int, error) {
			return 0, fmt.Errorf("netdata: line %d of the country list %s", rows, why)
		}
		f := strings.Split(sc.Text(), ",")
		if len(f) != 3 || len(f[2]) != 2 || !upper(f[2][0]) || !upper(f[2][1]) {
			return bad("is not \"first,last,country\"")
		}
		first, err1 := netip.ParseAddr(f[0])
		last, err2 := netip.ParseAddr(f[1])
		if err1 != nil || err2 != nil || first.Zone() != "" || last.Zone() != "" || first.Is4In6() || last.Is4In6() ||
			first.Is4() != last.Is4() || last.Less(first) {
			return bad("has no valid range")
		}
		// netip orders every IPv4 address before every IPv6 one.
		if prev.IsValid() && !prev.Less(first) {
			return bad("is out of order")
		}
		prev = last
		if first.Is4() {
			a, b := first.As4(), last.As4()
			if err := v4.add(uint64(binary.BigEndian.Uint32(a[:])), uint64(binary.BigEndian.Uint32(b[:])), f[2]); err != nil {
				return 0, err
			}
			continue
		}
		if v4Open { // every IPv4 row is in: close that family before the first IPv6 row
			v4Open = false
			if err := v4.finish(); err != nil {
				return 0, err
			}
		}
		a, b := first.As16(), last.As16()
		from, to := binary.BigEndian.Uint64(a[:8]), binary.BigEndian.Uint64(b[:8])
		if binary.BigEndian.Uint64(a[8:]) != 0 { // begins inside a /64: counts from the next one
			if from == math.MaxUint64 {
				continue
			}
			from++
		}
		if from > to {
			continue
		}
		if err := v6.add(from, to, f[2]); err != nil {
			return 0, err
		}
	}
	if err := sc.Err(); err != nil {
		return 0, fmt.Errorf("netdata: reading the country list after line %d: %w", rows, err)
	}
	if limited.N <= 0 {
		return 0, fmt.Errorf("netdata: the country list is larger than %d MB", MaxCountryCSV>>20)
	}
	if v4Open {
		if err := v4.finish(); err != nil {
			return 0, err
		}
	}
	if err := v6.finish(); err != nil {
		return 0, err
	}
	// Counted after merging: neighbours of one country say one thing.
	if n := v4.known + v6.known; n < minRows {
		return 0, fmt.Errorf("netdata: the country list has %d ranges, fewer than %d", n, minRows)
	}
	if v4.size+v6.size > MaxCountryBytes-headerLen {
		return 0, fmt.Errorf("netdata: the country data is larger than %d MiB", MaxCountryBytes>>20)
	}
	if err := bw.Flush(); err != nil {
		return 0, err
	}
	h := make([]byte, 0, headerLen)
	h = append(h, countryMagic...)
	h = binary.BigEndian.AppendUint64(h, uint64(fetched.Unix()))
	h = binary.BigEndian.AppendUint32(h, v4.rows)
	h = binary.BigEndian.AppendUint32(h, v6.rows)
	if _, err := out.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	_, err := out.Write(h)
	return rows, err
}

func upper(c byte) bool { return c >= 'A' && c <= 'Z' }

type family struct {
	width int
	off   int64
	rows  int
	index []uint64 // the key of every 256th row
}

// countryDB is an open country file. Only the index is in memory; the file is closed by the
// garbage collector once nothing reads it any more.
type countryDB struct {
	f      *os.File
	v4, v6 family
}

var blockPool = sync.Pool{New: func() any { b := make([]byte, blockRows*v6Width); return &b }}

// openCountry parses the whole file as a stream and keeps the index.
func openCountry(f *os.File) (*countryDB, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	var h [headerLen]byte
	if _, err := f.ReadAt(h[:], 0); err != nil || string(h[:5]) != countryMagic || st.Size() > MaxCountryBytes {
		return nil, errCountryFile
	}
	n4, n6 := int64(binary.BigEndian.Uint32(h[13:])), int64(binary.BigEndian.Uint32(h[17:]))
	if st.Size() != headerLen+n4*v4Width+n6*v6Width {
		return nil, errCountryFile
	}
	db := &countryDB{f: f, v4: family{width: v4Width, off: headerLen, rows: int(n4)}, v6: family{width: v6Width, off: headerLen + n4*v4Width, rows: int(n6)}}
	r := bufio.NewReaderSize(io.NewSectionReader(f, headerLen, st.Size()-headerLen), 32<<10)
	row := make([]byte, v6Width)
	for _, fam := range []*family{&db.v4, &db.v6} {
		fam.index = make([]uint64, 0, (fam.rows+blockRows-1)/blockRows)
		var prev uint64
		for i := range fam.rows {
			if _, err := io.ReadFull(r, row[:fam.width]); err != nil {
				return nil, errCountryFile
			}
			k := key(row, fam.width)
			if (i > 0 && k <= prev) || !upper(row[fam.width-2]) || !upper(row[fam.width-1]) {
				return nil, errCountryFile
			}
			if i%blockRows == 0 {
				fam.index = append(fam.index, k)
			}
			prev = k
		}
	}
	return db, nil
}

func key(row []byte, width int) uint64 {
	if width == v4Width {
		return uint64(binary.BigEndian.Uint32(row))
	}
	return binary.BigEndian.Uint64(row)
}

// lookup reads one block. "" is an unknown country.
func (db *countryDB) lookup(a netip.Addr) (string, error) {
	var fam *family
	var k uint64
	if a.Is4() {
		b := a.As4()
		fam, k = &db.v4, uint64(binary.BigEndian.Uint32(b[:]))
	} else {
		b := a.As16()
		fam, k = &db.v6, binary.BigEndian.Uint64(b[:8])
	}
	blk, found := slices.BinarySearch(fam.index, k)
	if !found {
		blk--
	}
	if blk < 0 {
		return "", nil
	}
	n := min(blockRows, fam.rows-blk*blockRows)
	bp := blockPool.Get().(*[]byte)
	defer blockPool.Put(bp)
	buf := (*bp)[:n*fam.width]
	if _, err := db.f.ReadAt(buf, fam.off+int64(blk*blockRows*fam.width)); err != nil {
		return "", err
	}
	// The last row that does not begin after k; the first row of the block never does.
	lo, hi := 0, n
	for lo < hi {
		m := (lo + hi) / 2
		if key(buf[m*fam.width:], fam.width) > k {
			hi = m
		} else {
			lo = m + 1
		}
	}
	if lo == 0 {
		return "", errCountryFile
	}
	cc := buf[lo*fam.width-2 : lo*fam.width]
	if bytes.Equal(cc, []byte(unknownCC)) {
		return "", nil
	}
	return string(cc), nil
}
