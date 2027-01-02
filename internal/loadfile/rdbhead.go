package loadfile

import (
	"bufio"
	"encoding/binary"
	"io"
)

// rdbHolds reads the start of an RDB file, up to its first database or its end mark: whether
// it holds keys at all (D3 step 9). How many is asked of Redis after the start, which counts
// them itself. nil: it cannot be told, by a mark that is not known here.
func rdbHolds(r *bufio.Reader) *bool {
	if _, err := r.Discard(9); err != nil {
		return nil
	}
	// length reads a length; special: the kind of a packed string instead.
	length := func() (n uint64, special, ok bool) {
		b, err := r.ReadByte()
		if err != nil {
			return 0, false, false
		}
		var buf [8]byte
		switch {
		case b>>6 == 0:
			return uint64(b), false, true
		case b>>6 == 1:
			c, err := r.ReadByte()
			return uint64(b&0x3f)<<8 | uint64(c), false, err == nil
		case b>>6 == 3:
			return uint64(b & 0x3f), true, true
		case b == 0x80:
			_, err := io.ReadFull(r, buf[:4])
			return uint64(binary.BigEndian.Uint32(buf[:4])), false, err == nil
		case b == 0x81:
			_, err := io.ReadFull(r, buf[:])
			return binary.BigEndian.Uint64(buf[:]), false, err == nil
		}
		return 0, false, false
	}
	skip := func(n uint64) bool {
		if n > uint64(MaxUnpacked) {
			return false
		}
		_, err := io.CopyN(io.Discard, r, int64(n))
		return err == nil
	}
	str := func() bool {
		n, special, ok := length()
		switch {
		case !ok:
			return false
		case !special:
			return skip(n)
		case n <= 2: // an integer of 1, 2 or 4 bytes
			return skip(1 << n)
		case n == 3: // LZF
			packed, _, ok := length()
			if _, _, plain := length(); !ok || !plain {
				return false
			}
			return skip(packed)
		}
		return false
	}
	yes, no := true, false
	for {
		op, err := r.ReadByte()
		if err != nil {
			return nil
		}
		ok := true
		switch op {
		case 0xfe, 0xfb: // a database begins
			return &yes
		case 0xff:
			return &no
		case 0xfa: // a note about the file
			ok = str() && str()
		case 0xf5: // a function library: no key
			ok = str()
		default:
			return nil
		}
		if !ok {
			return nil
		}
	}
}
