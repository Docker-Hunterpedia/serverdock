package netpolicy

import "net/netip"

// PublicRange reports whether every address from first to last is public: both ends are, and
// no special range begins between them. Judging the two ends alone would let a wide range
// cover private space.
func PublicRange(first, last netip.Addr) bool {
	// An IPv4-mapped range would be judged by neither table as what it is.
	if first.Is4In6() || last.Is4In6() {
		return false
	}
	if !Public(first) || !Public(last) || first.Is4() != last.Is4() || last.Less(first) {
		return false
	}
	special := v6Special()
	if first.Is4() {
		special = v4Special()
	}
	for _, e := range special {
		if a := e.prefix.Addr(); !a.Less(first) && !last.Less(a) {
			return false
		}
	}
	return true
}
