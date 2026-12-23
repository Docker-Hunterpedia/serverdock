package netdata

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// The Tor exit list (ADR 0022, point 7).
const (
	// MaxTorText caps the download, MaxTorEntries the set.
	MaxTorText    = 512 << 10
	MaxTorEntries = 8192
	// MinTorEntries is the smallest list that is believed.
	MinTorEntries = 400
	// TorMaxAge: an older list is no longer applied.
	TorMaxAge = 7 * 24 * time.Hour

	torMagic     = "SDTX\x01"
	torHeaderLen = 5 + 8 + 4
	maxTorBytes  = torHeaderLen + MaxTorEntries*16
)

var errTorFile = errors.New("netdata: not a Tor list file")

// ParseTorList reads one public address per line; lines that start with # are comments. One
// bad line refuses the list. The result is sorted and has no address twice.
func ParseTorList(r io.Reader) ([]netip.Addr, error) {
	limited := &io.LimitedReader{R: r, N: MaxTorText + 1}
	sc := bufio.NewScanner(limited)
	sc.Buffer(make([]byte, maxCSVLineLen), maxCSVLineLen)
	var out []netip.Addr
	line := 0
	for sc.Scan() {
		line++
		if t := sc.Text(); t == "" || t[0] == '#' {
			continue
		}
		a, err := netip.ParseAddr(sc.Text())
		if err != nil || a.Zone() != "" || a.Is4In6() || !netpolicy.Public(a) {
			return nil, fmt.Errorf("netdata: line %d of the Tor list is not a public address", line)
		}
		if len(out) == MaxTorEntries {
			return nil, fmt.Errorf("netdata: the Tor list has more than %d entries", MaxTorEntries)
		}
		out = append(out, a)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("netdata: reading the Tor list after line %d: %w", line, err)
	}
	if limited.N <= 0 {
		return nil, fmt.Errorf("netdata: the Tor list is larger than %d KiB", MaxTorText>>10)
	}
	slices.SortFunc(out, netip.Addr.Compare)
	return slices.Compact(out), nil
}

// EncodeTor writes the sorted addresses as the file a server keeps.
func EncodeTor(addrs []netip.Addr, fetched time.Time) []byte {
	keys := make([][16]byte, len(addrs))
	for i, a := range addrs {
		keys[i] = a.As16()
	}
	slices.SortFunc(keys, func(a, b [16]byte) int { return bytes.Compare(a[:], b[:]) })
	keys = slices.Compact(keys)
	out := make([]byte, 0, torHeaderLen+len(keys)*16)
	out = append(out, torMagic...)
	out = binary.BigEndian.AppendUint64(out, uint64(fetched.Unix()))
	out = binary.BigEndian.AppendUint32(out, uint32(len(keys)))
	for _, k := range keys {
		out = append(out, k[:]...)
	}
	return out
}

type torSet struct {
	fetched time.Time
	keys    [][16]byte
}

// parseTor checks a stored list again with the download's rules.
func parseTor(b []byte) (*torSet, error) {
	if len(b) < torHeaderLen || len(b) > maxTorBytes || string(b[:5]) != torMagic {
		return nil, errTorFile
	}
	n := int(binary.BigEndian.Uint32(b[13:]))
	if len(b) != torHeaderLen+n*16 {
		return nil, errTorFile
	}
	s := &torSet{fetched: time.Unix(int64(binary.BigEndian.Uint64(b[5:])), 0), keys: make([][16]byte, n)}
	for i := range s.keys {
		copy(s.keys[i][:], b[torHeaderLen+i*16:])
		if (i > 0 && bytes.Compare(s.keys[i-1][:], s.keys[i][:]) >= 0) || !netpolicy.Public(netip.AddrFrom16(s.keys[i]).Unmap()) {
			return nil, errTorFile
		}
	}
	return s, nil
}

func (s *torSet) has(a netip.Addr) bool {
	k := a.As16()
	_, ok := slices.BinarySearchFunc(s.keys, k, func(x, y [16]byte) int { return bytes.Compare(x[:], y[:]) })
	return ok
}

// TorInfo checks a stored Tor list and says how many addresses it holds and when it was read.
func TorInfo(b []byte) (int, time.Time, error) {
	s, err := parseTor(b)
	if err != nil {
		return 0, time.Time{}, err
	}
	return len(s.keys), s.fetched, nil
}
