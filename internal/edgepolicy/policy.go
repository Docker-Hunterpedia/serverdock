// Package edgepolicy is the protection of one app as plain data (plan 0040, section A): the
// hub builds it, the agent checks it again and enforces it. Policy 0 holds the rules for all
// apps and the size of the request logs.
package edgepolicy

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/cfranges"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// MaxBytes bounds one policy as JSON; MaxService is the largest service a policy may name.
const (
	MaxBytes   = 48 << 10
	MaxService = 1 << 53
)

// The bounds of one policy.
const (
	MaxRules       = 32
	MaxCIDRs       = 1500 // over all rules of one policy
	MaxProxyRanges = 16
	maxList        = 32 // path prefixes, excluded prefixes and the like
	maxText        = 256
)

// The values of the fields that name a choice.
const (
	RequestIDSeparate = "separate"
	RequestIDReplace  = "replace"

	LogErrors = "errors"
	LogAll    = "all"

	AddressFull  = "full"
	AddressShort = "short"
	AddressNone  = "none"

	ModeWatch = "watch"
	ModeOn    = "on"

	ActionAllow = "allow"
	ActionOnly  = "only"
	ActionBlock = "block"
	ActionLimit = "limit"
	ActionCheck = "check"

	NetworkTor     = "tor"
	NetworkHosting = "hosting"

	HeaderForwardedFor = "X-Forwarded-For"
	HeaderRealIP       = "X-Real-IP"
)

// Policy is the protection of one app, or (service 0) of all apps. The zero value of a field
// is "off". It holds no secret.
type Policy struct {
	Version int64 `json:"version"`

	// The way in.
	CloudflareOnly bool      `json:"cloudflare_only,omitempty"`
	Proxy          *OwnProxy `json:"proxy,omitempty"`

	// Request IDs and the request log (track 40-B).
	RequestID string `json:"request_id,omitempty"` // "", RequestIDSeparate or RequestIDReplace
	Log       *Log   `json:"log,omitempty"`

	// Limits, probe pack, bans and headers (track 40-C).
	VisitorPerMin int        `json:"visitor_per_min,omitempty"`
	VisitorBurst  int        `json:"visitor_burst,omitempty"`
	AppPerMin     int        `json:"app_per_min,omitempty"`
	Probes        *Phase     `json:"probes,omitempty"`
	ProbesSkip    []string   `json:"probes_skip,omitempty"`
	Bans          *Phase     `json:"bans,omitempty"`
	Sensitive     *Sensitive `json:"sensitive,omitempty"`
	SigninDetect  bool       `json:"signin_detect,omitempty"`
	Headers       *Headers   `json:"headers,omitempty"`
	Rules         []Rule     `json:"rules,omitempty"`

	// The browser check (track 40-D). AttackUntil is unix seconds. Excluded is read by the
	// probe pack and bans too.
	BrowserCheck bool     `json:"browser_check,omitempty"`
	AttackUntil  int64    `json:"attack_until,omitempty"`
	Excluded     []string `json:"excluded,omitempty"`

	// LogMB is the size of the request logs of one server; only policy 0 has it.
	LogMB int `json:"log_mb,omitempty"`

	received time.Time // by the agent; not sent
}

// OwnProxy is a proxy of the admin's own in front of the server: a request from one of its
// ranges names the visitor in Header.
type OwnProxy struct {
	Header string   `json:"header"`
	CIDRs  []string `json:"cidrs"`
}

// Log says what the request log of an app holds.
type Log struct {
	Mode      string   `json:"mode"` // LogErrors or LogAll
	Sample    int      `json:"sample"`
	Days      int      `json:"days"`
	Address   string   `json:"address"`
	Country   bool     `json:"country,omitempty"`
	ShowUUIDs bool     `json:"show_uuids,omitempty"`
	Hide      []string `json:"hide,omitempty"` // prefixes on top of the built-in ones
}

// Phase is a detection that is on or watching. It watches until WatchUntil (unix seconds)
// and enforces after.
type Phase struct {
	Mode       string `json:"mode"`
	WatchUntil int64  `json:"watch_until,omitempty"`
}

// Sensitive are the paths where Tor, hosting networks and tools are refused.
type Sensitive struct {
	Paths   []string `json:"paths,omitempty"`
	Tor     bool     `json:"tor,omitempty"`
	Hosting bool     `json:"hosting,omitempty"`
	Tools   bool     `json:"tools,omitempty"`
}

// Headers are the security headers of the responses.
type Headers struct {
	NoSniff     bool   `json:"nosniff,omitempty"`
	Referrer    string `json:"referrer,omitempty"`
	Frame       string `json:"frame,omitempty"`
	Permissions string `json:"permissions,omitempty"`
	HSTSDays    int    `json:"hsts_days,omitempty"`
}

// Rule is one rule. All conditions of Match must hold; values inside one are alternatives.
type Rule struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Action string `json:"action"`
	State  string `json:"state,omitempty"` // "" (on) or ModeWatch; a rule that is off is not sent
	Match  Match  `json:"match"`
	PerMin int    `json:"per_min,omitempty"` // ActionLimit
	Until  int64  `json:"until,omitempty"`   // unix seconds; 0: no end
}

// Match are the conditions of a rule. It is also the stored form (guard_rules.match_json).
type Match struct {
	CIDRs        []string `json:"cidrs,omitempty"`
	Countries    []string `json:"countries,omitempty"`
	CountriesNot bool     `json:"countries_not,omitempty"` // every country but these
	Networks     []string `json:"networks,omitempty"`      // NetworkTor, NetworkHosting
	Paths        []string `json:"paths,omitempty"`         // prefixes
	Methods      []string `json:"methods,omitempty"`
	UserAgent    []string `json:"user_agent,omitempty"` // texts in the user agent
}

// Restricts reports whether the policy limits who may visit ("Only these", "Only through
// Cloudflare"), so that an app without it has to stay closed.
func (p *Policy) Restricts() bool {
	if p == nil {
		return false
	}
	if p.CloudflareOnly {
		return true
	}
	for _, r := range p.Rules {
		if r.Action == ActionOnly && r.State != ModeWatch {
			return true
		}
	}
	return false
}

// MarkReceived notes when the agent got the policy, before anyone else reads it.
func (p *Policy) MarkReceived(now time.Time) { p.received = now }

// Attacked reports whether "Under attack" is on: until its end, and never longer than 25
// hours from the receipt, on the monotonic clock (24 is the most that can be set). So a
// server whose clock is behind still enforces it, and a clock set back does not keep it.
func (p *Policy) Attacked(now time.Time) bool {
	return p != nil && now.Unix() < p.AttackUntil && (p.received.IsZero() || now.Sub(p.received) < 25*time.Hour)
}

// Empty reports whether the policy asks for nothing.
func (p *Policy) Empty() bool {
	return p == nil || !p.CloudflareOnly && p.Proxy == nil && p.RequestID == "" && p.Log == nil && p.VisitorPerMin == 0 &&
		p.AppPerMin == 0 && p.Probes == nil && p.Bans == nil && p.Sensitive == nil && !p.SigninDetect && p.Headers == nil &&
		len(p.Rules) == 0 && !p.BrowserCheck && p.AttackUntil == 0 && p.LogMB == 0
}

// ValidateFor checks the policy of a service; 0 is the policy of all apps, which holds only
// rules and the log size.
func (p *Policy) ValidateFor(service int64) error {
	if service < 0 || service > MaxService {
		return errors.New("the service number is not valid")
	}
	if err := p.Validate(); err != nil {
		return err
	}
	if service != 0 {
		if p.LogMB != 0 {
			return errors.New("only the policy of all apps sets the log size")
		}
		return nil
	}
	only := Policy{Version: p.Version, LogMB: p.LogMB, Rules: p.Rules}
	a, _ := json.Marshal(p)
	b, _ := json.Marshal(only)
	if string(a) != string(b) {
		return errors.New("the policy of all apps holds only rules and the log size")
	}
	for _, r := range p.Rules {
		if r.Action == ActionOnly {
			return errors.New("\"only these\" is a rule of one app")
		}
	}
	return nil
}

// Validate checks a policy at both ends: every list is bounded, every text is bounded and
// without control characters, every choice is one of its values.
func (p *Policy) Validate() error {
	if p == nil {
		return errors.New("no policy")
	}
	if p.Version < 1 {
		return errors.New("the version is not valid")
	}
	if p.Proxy != nil {
		if _, err := p.Proxy.Prefixes(); err != nil {
			return err
		}
	}
	if !oneOf(p.RequestID, "", RequestIDSeparate, RequestIDReplace) {
		return errors.New("unknown request ID setting")
	}
	if l := p.Log; l != nil {
		if !oneOf(l.Mode, LogErrors, LogAll) || !oneOf(l.Address, AddressFull, AddressShort, AddressNone) ||
			l.Sample < 1 || l.Sample > 1000 || l.Days < 1 || l.Days > 30 {
			return errors.New("the log setting is not valid")
		}
		if err := checkPaths(l.Hide, 16); err != nil {
			return fmt.Errorf("hidden prefixes: %w", err)
		}
	}
	if p.VisitorPerMin < 0 || p.VisitorPerMin > 100_000 || p.VisitorBurst < 0 || p.VisitorBurst > 100_000 ||
		(p.VisitorPerMin == 0) != (p.VisitorBurst == 0) || p.AppPerMin < 0 || p.AppPerMin > 10_000_000 {
		return errors.New("a limit is out of range")
	}
	for _, f := range []*Phase{p.Probes, p.Bans} {
		if f != nil && (!oneOf(f.Mode, ModeWatch, ModeOn) || f.WatchUntil < 0) {
			return errors.New("unknown mode of the probe pack or the bans")
		}
	}
	if err := checkPaths(p.ProbesSkip, 2*maxList); err != nil {
		return fmt.Errorf("probe paths: %w", err)
	}
	if s := p.Sensitive; s != nil {
		if err := checkPaths(s.Paths, 16); err != nil {
			return fmt.Errorf("sensitive paths: %w", err)
		}
	}
	if h := p.Headers; h != nil {
		if !oneOf(h.Referrer, "", "no-referrer", "same-origin", "strict-origin", "strict-origin-when-cross-origin") ||
			!oneOf(h.Frame, "", "deny", "sameorigin") || !checkTexts([]string{h.Permissions}, 1, maxText, true) ||
			h.HSTSDays < 0 || h.HSTSDays > 730 {
			return errors.New("the security headers are not valid")
		}
	}
	if err := checkPaths(p.Excluded, maxList); err != nil {
		return fmt.Errorf("excluded prefixes: %w", err)
	}
	if p.AttackUntil < 0 {
		return errors.New("the end of \"under attack\" is not valid")
	}
	if p.LogMB != 0 && (p.LogMB < 50 || p.LogMB > 2000) {
		return errors.New("the log size is out of range")
	}
	if len(p.Rules) > MaxRules {
		return fmt.Errorf("at most %d rules", MaxRules)
	}
	cidrs := 0
	for i := range p.Rules {
		if err := p.Rules[i].validate(); err != nil {
			return fmt.Errorf("rule %d: %w", i+1, err)
		}
		cidrs += len(p.Rules[i].Match.CIDRs)
	}
	if cidrs > MaxCIDRs {
		return fmt.Errorf("at most %d addresses and ranges", MaxCIDRs)
	}
	if b, err := json.Marshal(p); err != nil || len(b) > MaxBytes {
		return errors.New("the policy is too large")
	}
	return nil
}

func (r *Rule) validate() error {
	m := r.Match
	if r.ID < 1 || r.ID > MaxService || r.Until < 0 || !oneOf(r.State, "", ModeWatch) {
		return errors.New("a number or the state is not valid")
	}
	if !checkTexts([]string{r.Name}, 1, maxText, false) || utf8.RuneCountInString(r.Name) > 64 {
		return errors.New("the name is not valid")
	}
	if (r.Action == ActionLimit) != (r.PerMin != 0) || r.PerMin < 0 || r.PerMin > 100_000 {
		return errors.New("the rate is not valid")
	}
	for _, c := range m.CIDRs {
		if _, err := parseRange(c); err != nil {
			return err
		}
	}
	for _, c := range m.Countries {
		if len(c) != 2 || c[0] < 'A' || c[0] > 'Z' || c[1] < 'A' || c[1] > 'Z' {
			return errors.New("a country is two capital letters")
		}
	}
	for _, n := range m.Networks {
		if !oneOf(n, NetworkTor, NetworkHosting) {
			return errors.New("unknown kind of network")
		}
	}
	for _, v := range m.Methods {
		if v == "" || len(v) > 16 || strings.Trim(v, "ABCDEFGHIJKLMNOPQRSTUVWXYZ-") != "" {
			return errors.New("a method is not valid")
		}
	}
	if len(m.Countries) > 300 || len(m.Networks) > 2 || len(m.Methods) > 8 || (m.CountriesNot && len(m.Countries) == 0) {
		return errors.New("too many values in a condition")
	}
	if !checkTexts(m.UserAgent, 8, maxText, false) {
		return errors.New("a user agent text is not valid")
	}
	if err := checkPaths(m.Paths, maxList); err != nil {
		return err
	}
	where := len(m.CIDRs) > 0 || len(m.Paths) > 0
	switch r.Action {
	case ActionAllow:
		if !where {
			return errors.New("\"always allow\" needs an address or a path")
		}
	case ActionOnly:
		if len(m.CIDRs) == 0 || len(m.Countries)+len(m.Networks)+len(m.Paths)+len(m.Methods)+len(m.UserAgent) > 0 {
			return errors.New("\"only these\" takes addresses only")
		}
	case ActionBlock, ActionLimit:
		if r.Action == ActionBlock && !where && len(m.Countries)+len(m.Networks)+len(m.Methods)+len(m.UserAgent) == 0 {
			return errors.New("a block needs a condition")
		}
	case ActionCheck:
		if len(m.Paths)+len(m.Countries)+len(m.Networks) == 0 {
			return errors.New("a browser check needs a path, a country or a kind of network")
		}
	default:
		return errors.New("unknown action")
	}
	return nil
}

// Prefixes are the ranges of the proxy. A range is refused when anyone in it could forge the
// visitor's address: wider than /16 (IPv6 /32), shared with Cloudflare, whose addresses anyone
// can use, or in the pool of ServerDock's container networks.
func (o *OwnProxy) Prefixes() ([]netip.Prefix, error) {
	if !oneOf(o.Header, HeaderForwardedFor, HeaderRealIP) {
		return nil, errors.New("the proxy's header is X-Forwarded-For or X-Real-IP")
	}
	if len(o.CIDRs) == 0 || len(o.CIDRs) > MaxProxyRanges {
		return nil, fmt.Errorf("a proxy has 1 to %d ranges", MaxProxyRanges)
	}
	out := make([]netip.Prefix, 0, len(o.CIDRs))
	for _, c := range o.CIDRs {
		p, err := parseRange(c)
		if err != nil {
			return nil, err
		}
		if wide := 32; p.Addr().Is4() && p.Bits() < 16 || p.Addr().Is6() && p.Bits() < wide {
			return nil, errors.New("a proxy range is too wide")
		}
		if cfranges.Overlaps(p) || p.Overlaps(netip.MustParsePrefix(netpolicy.DefaultPool)) {
			return nil, errors.New("a proxy range overlaps Cloudflare's addresses or ServerDock's container networks")
		}
		out = append(out, p)
	}
	return out, nil
}

// CheckProxyNetworks refuses a proxy range that overlaps one of ServerDock's container
// networks: any app in it could forge the visitor's address. The hub knows the networks.
func (o *OwnProxy) CheckProxyNetworks(containers []netip.Prefix) error {
	ranges, err := o.Prefixes()
	if err != nil {
		return err
	}
	for _, p := range ranges {
		for _, c := range containers {
			if p.Overlaps(c) {
				return errors.New("a proxy range overlaps ServerDock's container networks")
			}
		}
	}
	return nil
}

// parseRange reads a range in its one canonical form, address/bits.
func parseRange(s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(s)
	if err != nil || p.Masked() != p || p.Addr().Is4In6() || p.String() != s {
		return netip.Prefix{}, errors.New("a range is not an address and a length in its plain form")
	}
	return p, nil
}

// checkTexts bounds a list of texts: valid UTF-8 and no control or format characters.
func checkTexts(l []string, max, size int, emptyOK bool) bool {
	if len(l) > max {
		return false
	}
	for _, s := range l {
		if s == "" && !emptyOK || len(s) > size || !utf8.ValidString(s) ||
			strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0 {
			return false
		}
	}
	return true
}

func checkPaths(l []string, max int) error {
	if !checkTexts(l, max, maxText, false) {
		return fmt.Errorf("at most %d paths of %d bytes", max, maxText)
	}
	for _, s := range l {
		if s[0] != '/' || strings.ContainsAny(s, "?#") {
			return errors.New("a path starts with / and has no query")
		}
	}
	return nil
}

func oneOf(s string, of ...string) bool {
	for _, v := range of {
		if s == v {
			return true
		}
	}
	return false
}
