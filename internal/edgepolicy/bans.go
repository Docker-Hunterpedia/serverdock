package edgepolicy

import (
	"cmp"
	"errors"
	"net/netip"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// What the bans of track 40-C and both ends of guard_read and guard_unban share.

// BanAddress is the one form of a banned address: an IPv4 address (a mapped one too) as /32,
// an IPv6 address as its /64. "" for no address.
func BanAddress(a netip.Addr) string {
	if !a.IsValid() {
		return ""
	}
	a = a.WithZone("").Unmap()
	bits := 32
	if a.Is6() {
		bits = 64
	}
	return netip.PrefixFrom(a, bits).Masked().String()
}

// BanKey names one ban: of one app, on one of its domains ("" for the whole app). Bans are
// listed in the order of their keys.
type BanKey struct {
	Service int64  `json:"service"`
	Domain  string `json:"domain,omitempty"`
	Address string `json:"address"` // as BanAddress writes it
}

// Validate checks the key of a request.
func (k BanKey) Validate() error {
	if k.Service < 1 || k.Service > MaxService || !checkTexts([]string{k.Domain}, 1, 253, true) || strings.Contains(k.Domain, "|") {
		return errors.New("the app or the domain is not valid")
	}
	p, err := netip.ParsePrefix(k.Address)
	if err != nil || BanAddress(p.Addr()) != k.Address {
		return errors.New("the address is not in the form of a ban")
	}
	return nil
}

// Compare orders keys.
func (k BanKey) Compare(o BanKey) int {
	return cmp.Or(cmp.Compare(k.Service, o.Service), strings.Compare(k.Domain, o.Domain), strings.Compare(k.Address, o.Address))
}

// Cursor is ReadArgs.Cursor for the page after this ban. It is a key, not a position: a ban
// that comes or goes between two pages neither repeats nor hides another.
func (k BanKey) Cursor() string {
	return strconv.FormatInt(k.Service, 10) + "|" + k.Domain + "|" + k.Address
}

// ParseCursor reads a cursor; "" is the start.
func ParseCursor(s string) (BanKey, error) {
	if s == "" {
		return BanKey{}, nil
	}
	parts := strings.Split(s, "|")
	if len(parts) != 3 {
		return BanKey{}, errors.New("the cursor is not valid")
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	k := BanKey{Service: id, Domain: parts[1], Address: parts[2]}
	if err != nil || k.Validate() != nil {
		return BanKey{}, errors.New("the cursor is not valid")
	}
	return k, nil
}

// UnbanArgs is guard_unban: the ban of exactly this app, domain and address. Removing a ban
// that is not there succeeds.
type UnbanArgs = BanKey

// VisitorText cleans and cuts text a visitor chose before it is listed.
func VisitorText(s string) string { return agent.CleanText(s, 200) }
