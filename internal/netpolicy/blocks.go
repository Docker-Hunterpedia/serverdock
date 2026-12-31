package netpolicy

import (
	"encoding/binary"
	"net/netip"
	"slices"
)

// FreeBlocks calls keep with every /bits of pool that overlaps none of avoid, in order, until
// keep returns false.
func FreeBlocks(pool netip.Prefix, bits int, avoid []netip.Prefix, keep func(netip.Prefix) bool) {
	if !pool.Addr().Is4() || bits < pool.Bits() || bits > 32 {
		return
	}
	b := pool.Masked().Addr().As4()
	base := binary.BigEndian.Uint32(b[:])
	for i := uint32(0); i < 1<<(bits-pool.Bits()); i++ {
		var a [4]byte
		binary.BigEndian.PutUint32(a[:], base+i<<(32-bits))
		p := netip.PrefixFrom(netip.AddrFrom4(a), bits)
		if !slices.ContainsFunc(avoid, p.Overlaps) && !keep(p) {
			return
		}
	}
}

// SameHost is the address of to that has the host number addr has in from; ok is false when
// addr is not in from or the two differ in size.
func SameHost(addr netip.Addr, from, to netip.Prefix) (netip.Addr, bool) {
	if !from.Contains(addr) || from.Bits() != to.Bits() || !to.Addr().Is4() {
		return netip.Addr{}, false
	}
	a, f, t := addr.As4(), from.Masked().Addr().As4(), to.Masked().Addr().As4()
	n := binary.BigEndian.Uint32(a[:]) - binary.BigEndian.Uint32(f[:]) + binary.BigEndian.Uint32(t[:])
	var out [4]byte
	binary.BigEndian.PutUint32(out[:], n)
	return netip.AddrFrom4(out), true
}
