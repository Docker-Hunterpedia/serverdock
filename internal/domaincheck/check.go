// Package domaincheck is the on-demand DNS and reachability check behind domains.check
// (plan 0006 step 9, D8). It runs only when an admin asks, in the control plane, says
// "unknown" when it cannot decide, and never sends a request to a non-public address.
//
// What it does, in order:
//
//  0. the name is validated (D16) before any lookup;
//  1. A and AAAA are resolved with the host's resolvers, under one deadline for the
//     whole check;
//  2. each address is compared with this host's interface addresses;
//  3. an address that is not on an interface, is not Cloudflare's and is public by
//     internal/netpolicy gets a probe: at most two IPv4 and two IPv6 addresses, one
//     plain HTTP GET to port 80 with the name in Host, no redirect, no proxy, 256 bytes
//     read, with a fresh 32-hex nonce from crypto/rand that only this code makes. The
//     :80 handler answers HMAC(k, nonce|host); only the real proxy of this server can
//     compute it;
//  4. an address in Cloudflare's ranges is "behind Cloudflare's proxy" and not probed;
//  5. CAA records on the name and its parents.
//
// Nothing here runs at package load, starts a goroutine that outlives Check, or keeps a
// cache.
package domaincheck

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/x509"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// Limits of D8.
const (
	// Deadline is the one deadline of a whole check (DNS, probes, CAA and the handshake).
	Deadline = 4 * time.Second
	// MaxProbedPerFamily is how many addresses of each family are probed.
	MaxProbedPerFamily = 2
	// MaxAddrsPerFamily is how many addresses of each family are listed.
	MaxAddrsPerFamily = 8
	// EnvDeadline bounds reading the host's networks (a hung Docker must not use up the
	// check's time): past it the view is incomplete and nothing is probed.
	EnvDeadline = 1 * time.Second
	// probeBody is how much of a probe answer is read.
	probeBody = 256
)

// ProbePath is the path the :80 handler answers (plan 0006 D8). The nonce follows.
const ProbePath = "/.well-known/serverdock/probe/"

// Verdicts of one address.
const (
	VerdictThisServer = "this_server"  // on one of this host's interfaces, and public
	VerdictPrivate    = "private_here" // on one of this host's interfaces, but private or special: no CA can reach it
	VerdictReaches    = "reaches"      // a test request to it arrived here
	VerdictElsewhere  = "elsewhere"    // a different server answered
	VerdictCloudflare = "cloudflare"   // in Cloudflare's published ranges; not probed
	VerdictNotTested  = "not_tested"   // non-public, or beyond the probe limit, or no complete view of the host's networks
	VerdictUnknown    = "unknown"      // a public address that gave no answer
)

// Codes lists every message code Check can emit, sorted. The web panel's DNS_NOT_READY list is the subset whose copy
// heading starts with the warning glyph (TestDNSNotReadyCodesMatchWeb). TestCodesListsEveryEmittedCode keeps this list
// exact: add a code here when check.go starts to emit one.
var Codes = []string{
	"byo_origin_not_proxied",
	"caa_blocks",
	"cf_deep_name",
	"cf_origin_visible",
	"cf_ssl_flexible",
	"cf_ssl_not_strict",
	"dns_aaaa_elsewhere",
	"dns_changed_outside",
	"dns_cloudflare",
	"dns_elsewhere",
	"dns_none",
	"dns_nxdomain",
	"dns_ok",
	"dns_private",
	"dns_reaches",
	"dns_unknown",
	"reach_unknown",
	"served_mismatch",
}

// Env is what the check needs to know about this host, read just before each check.
type Env struct {
	// Policy holds this host's own addresses and the local networks (Docker, app,
	// project).
	Policy netpolicy.Policy
	// Complete is false when part of that could not be read (Docker did not answer): no
	// address is then probed, because a local network could be missing.
	Complete bool
}

// UploadInfo is what the check needs to know about an uploaded certificate.
type UploadInfo struct {
	HasCert          bool
	CloudflareOrigin bool
}

// Input is one check. There is deliberately no nonce here: the caller can never choose
// one.
type Input struct {
	Name   string
	Upload *UploadInfo // nil for a name that is not added or has no upload
	// Remote, for an app on another server: DNS is compared with that server's entered
	// address, and nothing is probed or served from here.
	Remote *Remote
	// Cloudflare is what the control plane knows about the name there (nil: nothing).
	Cloudflare *CloudflareFacts
}

// AddrResult is one resolved address.
type AddrResult struct {
	Addr    string `json:"addr"`
	Family  string `json:"family" doc:"ipv4 or ipv6"`
	Verdict string `json:"verdict" doc:"this_server, private_here, reaches, elsewhere, cloudflare, not_tested or unknown"`
	// why says, for a not_tested address, why no request was sent (copy only).
	why string
}

// ServedResult is the certificate this server presents for the name.
type ServedResult struct {
	SANs   []string `json:"sans,omitempty"`
	Covers bool     `json:"covers"`
}

// Result is the outcome of one check. Every text in it is fixed copy, an address, a
// name or a cleaned and cut value.
type Result struct {
	Name      string `json:"name"`
	CheckedAt string `json:"checked_at"`
	// Code is the main finding's row of the copy table; Message is its text. Findings
	// lists every finding, most urgent first (Findings[0] is Message).
	Code     string            `json:"code"`
	Message  domains.Message   `json:"message"`
	Findings []domains.Message `json:"findings"`
	Addrs    []AddrResult      `json:"addrs,omitempty"`
	// ServerAddrs are this server's public interface addresses, for the "point it at"
	// hints.
	ServerAddrs []string      `json:"server_addrs,omitempty"`
	CAA         *CAAResult    `json:"caa,omitempty"`
	Served      *ServedResult `json:"served,omitempty"`
	// CloudflareList is when the embedded list of Cloudflare's ranges was retrieved.
	CloudflareList string `json:"cloudflare_list,omitempty"`
	// Provider is the DNS provider and its help page for adding a record, present only for
	// dns_none, dns_elsewhere and dns_aaaa_elsewhere when the name servers are known.
	Provider *ProviderResult `json:"provider,omitempty"`
}

// Checker runs checks. Its fields are set once; a Checker is safe for concurrent use.
type Checker struct {
	Resolver Resolver
	// Env reads the host's addresses and local networks just before a check. Nil means
	// the registries alone and an incomplete view (nothing is probed). It must honour its
	// context: the check waits for it, up to EnvDeadline.
	Env func(ctx context.Context) (Env, error)
	// ProbeAnswer is what the :80 handler answers for (nonce, host): proxy.ProbeAnswer
	// in the server. Nil means no probing.
	ProbeAnswer func(nonce, host string) string
	// Served returns the leaf certificate this server presents for name on its HTTPS
	// listener, by a local handshake. Nil skips the check.
	Served func(ctx context.Context, name string) (*x509.Certificate, error)
	// Dial replaces the dialer of the probe (tests only). Nil means netpolicy's dialer,
	// which re-checks every address it connects to.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// CAIssuer is the CA's CAA domain (letsencrypt.org); empty skips the CAA check (a
	// custom directory or the internal issuer).
	CAIssuer string
	// Deadline overrides Deadline (tests).
	Deadline time.Duration
	// Rand overrides crypto/rand (tests that need a fixed nonce).
	Rand io.Reader
	Now  func() time.Time

	// noPrecheck skips the check made before a dial, so a test can show that the dialer's
	// own re-check refuses on its own.
	noPrecheck bool
}

func (c *Checker) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Checker) nonce() (string, error) {
	r := c.Rand
	if r == nil {
		r = rand.Reader
	}
	var b [16]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

type lookup struct {
	addrs  []netip.Addr
	status Status
	err    error
}

// Check runs one check. A name that D16 refuses returns its *domains.NameError before
// anything is looked up.
func (c *Checker) Check(ctx context.Context, in Input) (Result, error) {
	n, err := domains.ParseDomainName(in.Name)
	if err != nil {
		return Result{}, err
	}
	if domains.Private(n.ASCII) { // nothing outside the private network resolves it (plan 0046 G)
		return Result{}, &domains.NameError{Msg: "private name: not checked from here"}
	}
	name := n.ASCII
	ask := domains.LookupName(name) // what is looked up and probed; results name the domain
	dl := c.Deadline
	if dl <= 0 {
		dl = Deadline
	}
	ctx, cancel := context.WithTimeout(ctx, dl)
	defer cancel()
	res := Result{Name: name, CheckedAt: c.now().UTC().Format(time.RFC3339), CloudflareList: CloudflareListDate()}

	env := Env{}
	var envDone chan struct{}
	if c.Env != nil && in.Remote == nil {
		envDone = make(chan struct{})
		go func() { // read concurrently with the lookups, under its own short deadline
			defer close(envDone)
			ectx, ecancel := context.WithTimeout(ctx, EnvDeadline)
			defer ecancel()
			if e, err := c.Env(ectx); err == nil || len(e.Policy.Own) > 0 {
				env = e
				if err != nil || ectx.Err() != nil {
					env.Complete = false
				}
			}
		}()
	}
	// 1. A and AAAA, together.
	var l4, l6 lookup
	var wg sync.WaitGroup
	if c.Resolver == nil {
		l4.err, l6.err = ErrNoResolver, ErrNoResolver
	} else {
		wg.Add(2)
		go func() { defer wg.Done(); l4.addrs, l4.status, l4.err = c.Resolver.LookupAddrs(ctx, ask, false) }()
		go func() { defer wg.Done(); l6.addrs, l6.status, l6.err = c.Resolver.LookupAddrs(ctx, ask, true) }()
		wg.Wait()
	}
	if envDone != nil {
		<-envDone
	}
	pol := env.Policy
	own := map[netip.Addr]bool{}
	for _, a := range pol.Own {
		own[netpolicy.Normalise(a)] = true
	}
	res.ServerAddrs = serverAddrs(pol.Own)
	if in.Remote != nil {
		res.ServerAddrs = in.Remote.addrs()
	}

	args := domains.Args{"name": name, "ipv4": hint(res.ServerAddrs, false), "ipv6": hint(res.ServerAddrs, true)}
	var findings []finding
	add := func(rank int, code string, a domains.Args) {
		full := domains.Args{}
		for k, v := range args {
			full[k] = v
		}
		for k, v := range a {
			full[k] = v
		}
		if in.Remote != nil {
			full["server"] = in.Remote.Server
		}
		if m, ok := copyFor(code, full, in.Remote != nil); ok {
			findings = append(findings, finding{rank: rank, msg: m})
		}
	}

	// A family that failed gives no answer; the other may still decide.
	all := append(uniq(l4.addrs, MaxAddrsPerFamily), uniq(l6.addrs, MaxAddrsPerFamily)...)
	switch {
	case l4.err != nil && l6.err != nil:
		add(rankUnknown, "dns_unknown", domains.Args{"cause": cause(l4.err)})
	case len(all) == 0 && (l4.err == nil && l6.err == nil):
		code := "dns_none"
		if l4.status == StatusNXDomain && l6.status == StatusNXDomain {
			code = "dns_nxdomain"
		}
		add(rankProblem, code, nil)
	case l4.err != nil || l6.err != nil:
		e := l4.err
		if e == nil {
			e = l6.err
		}
		add(rankUnknown, "dns_unknown", domains.Args{"cause": cause(e)})
	}

	// 2-4. A verdict for each address, then probes for the candidates.
	results := make([]AddrResult, len(all))
	var candidates []int
	probed := map[bool]int{}
	for i, a := range all {
		ar := AddrResult{Addr: a.String(), Family: "ipv4"}
		if a.Is6() {
			ar.Family = "ipv6"
		}
		switch {
		case in.Remote != nil && slices.Contains(res.ServerAddrs, a.String()):
			ar.Verdict = VerdictThisServer
		case in.Remote != nil && IsCloudflare(a):
			ar.Verdict = VerdictCloudflare
		case in.Remote != nil:
			ar.Verdict, ar.why = VerdictNotTested, "a server's sites are not tested from here"
		case own[a] && netpolicy.Public(a):
			ar.Verdict = VerdictThisServer
		case own[a]:
			ar.Verdict = VerdictPrivate
		case IsCloudflare(a):
			ar.Verdict = VerdictCloudflare
		case !c.noPrecheck && pol.Check(a) != nil:
			ar.Verdict, ar.why = VerdictNotTested, whyPrivate
		case !env.Complete:
			ar.Verdict, ar.why = VerdictNotTested, "it couldn't read all of this server's networks in time"
		case c.ProbeAnswer == nil:
			ar.Verdict, ar.why = VerdictNotTested, "testing isn't set up on this server"
		case probed[a.Is6()] >= MaxProbedPerFamily:
			ar.Verdict, ar.why = VerdictNotTested, "it tests at most two addresses of each kind"
		default:
			probed[a.Is6()]++
			candidates = append(candidates, i)
		}
		results[i] = ar
	}
	var served *ServedResult
	var caaRes *CAAResult
	wg.Add(1 + len(candidates))
	for _, i := range candidates {
		i := i
		go func() {
			defer wg.Done()
			results[i].Verdict = c.probe(ctx, pol, all[i], ask)
			if results[i].Verdict == VerdictNotTested {
				results[i].why = "it couldn't make a test code"
			}
		}()
	}
	go func() {
		defer wg.Done()
		if c.CAIssuer != "" && c.Resolver != nil && len(all) > 0 {
			caaRes = c.caa(ctx, ask)
		}
	}()
	if in.Upload != nil && in.Upload.HasCert && c.Served != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if cert, err := c.Served(ctx, ask); err == nil && cert != nil {
				s := ServedResult{Covers: cert.VerifyHostname(ask) == nil}
				for _, d := range cert.DNSNames {
					if len(s.SANs) == 5 {
						break
					}
					s.SANs = append(s.SANs, agent.CleanText(d, 80))
				}
				served = &s
			}
		}()
	}
	wg.Wait()
	res.Addrs, res.CAA, res.Served = results, caaRes, served

	if in.Remote != nil {
		decideRemote(in.Remote, results, add)
	} else {
		c.decide(&res, pol, results, add, in)
	}
	cloudflareFindings(in.Cloudflare, results, add)
	if caaRes != nil && caaRes.Blocked {
		cas := strings.Join(caaRes.CAs, ", ")
		if cas == "" {
			cas = "no certificate authority"
		}
		add(rankProblem+1, "caa_blocks", domains.Args{"zone": caaRes.Zone, "cas": cas})
	}
	if served != nil && !served.Covers {
		sans := strings.Join(served.SANs, ", ")
		if sans == "" {
			sans = "no names"
		}
		add(rankProblem+2, "served_mismatch", domains.Args{"sans": sans})
	}
	sort.SliceStable(findings, func(i, j int) bool { return findings[i].rank < findings[j].rank })
	for _, f := range findings {
		res.Findings = append(res.Findings, f.msg)
	}
	if len(res.Findings) == 0 { // unreachable: decide always adds one
		m, _ := domains.CopyFor("dns_unknown", domains.Args{"name": name, "cause": "resolver error"})
		res.Findings = []domains.Message{m}
	}
	res.Message, res.Code = res.Findings[0], res.Findings[0].Code
	if wantsProvider(res.Code) {
		res.Provider = c.provider(ctx, ask)
	}
	return res, nil
}

// Ranks order the findings: problems first, then what could not be decided, then notes,
// then good news.
const whyPrivate = "private"

const (
	rankProblem = 10
	rankUnknown = 40
	rankNote    = 50
	rankOK      = 60
)

type finding struct {
	rank int
	msg  domains.Message
}

// decide turns the address verdicts into findings.
func (c *Checker) decide(res *Result, pol netpolicy.Policy, results []AddrResult, add func(int, string, domains.Args), in Input) {
	if len(results) == 0 {
		return
	}
	var cf, ok []AddrResult
	var v4Elsewhere, v6Elsewhere, v4Good, other, priv *AddrResult
	for i := range results {
		r := &results[i]
		switch r.Verdict {
		case VerdictCloudflare:
			cf = append(cf, *r)
		case VerdictThisServer, VerdictReaches:
			ok = append(ok, *r)
			if r.Family == "ipv4" && v4Good == nil {
				v4Good = r
			}
		case VerdictPrivate:
			if priv == nil {
				priv = r
			}
		case VerdictElsewhere:
			if r.Family == "ipv4" && v4Elsewhere == nil {
				v4Elsewhere = r
			}
			if r.Family == "ipv6" && v6Elsewhere == nil {
				v6Elsewhere = r
			}
		default:
			if other == nil {
				other = r
			}
		}
	}
	if len(cf) > 0 {
		add(rankNote, "dns_cloudflare", nil)
	}
	if len(cf) == len(results) {
		return // every address is Cloudflare's: nothing else to say about reaching this server
	}
	switch {
	case priv != nil:
		add(rankProblem, "dns_private", domains.Args{"addr": priv.Addr})
	case v4Elsewhere != nil:
		add(rankProblem, "dns_elsewhere", domains.Args{"addr": v4Elsewhere.Addr})
	case v6Elsewhere != nil && v4Good != nil:
		add(rankProblem, "dns_aaaa_elsewhere", domains.Args{"addr6": v6Elsewhere.Addr})
	case v6Elsewhere != nil:
		add(rankProblem, "dns_elsewhere", domains.Args{"addr": v6Elsewhere.Addr})
	case other != nil:
		a := domains.Args{"addr": other.Addr}
		switch {
		case other.why == whyPrivate:
			a["private"] = "1"
		case other.Verdict == VerdictNotTested:
			a["notsent"] = other.why
		}
		add(rankUnknown, "reach_unknown", a)
	case len(ok) > 0:
		code := "dns_ok"
		for _, r := range ok {
			if r.Verdict == VerdictReaches {
				code = "dns_reaches"
				break
			}
		}
		pick := ok[0]
		if code == "dns_reaches" {
			for _, r := range ok {
				if r.Verdict == VerdictReaches {
					pick = r
					break
				}
			}
		}
		add(rankOK, code, domains.Args{"addr": pick.Addr})
	}
	// An Origin certificate only Cloudflare trusts, on a name that does not go through
	// Cloudflare's proxy.
	if in.Upload != nil && in.Upload.HasCert && in.Upload.CloudflareOrigin && len(cf) == 0 {
		add(rankProblem+3, "byo_origin_not_proxied", nil)
	}
}

// decideRemote is the DNS half for an app on another server: no probe, so an address is right
// only when it is the entered one.
func decideRemote(r *Remote, results []AddrResult, add func(int, string, domains.Args)) {
	var cf, good, v4Good, v4Other, v6Other int
	var addr, other4, other6 string
	for _, a := range results {
		switch a.Verdict {
		case VerdictCloudflare:
			cf++
		case VerdictThisServer:
			good++
			addr = a.Addr
			if a.Family == "ipv4" {
				v4Good++
			}
		default:
			if a.Family == "ipv4" {
				v4Other, other4 = v4Other+1, a.Addr
			} else {
				v6Other, other6 = v6Other+1, a.Addr
			}
		}
	}
	if cf > 0 {
		add(rankNote, "dns_cloudflare", nil)
	}
	switch {
	case len(results) == 0 || cf == len(results):
	case r.IPv4 == "" && r.IPv6 == "":
		add(rankUnknown, "reach_unknown", domains.Args{"addr": results[0].Addr, "notsent": "no address is entered for that server"})
	case v4Other > 0:
		add(rankProblem, "dns_elsewhere", domains.Args{"addr": other4})
	case v6Other > 0 && v4Good > 0:
		add(rankProblem, "dns_aaaa_elsewhere", domains.Args{"addr6": other6})
	case v6Other > 0:
		add(rankProblem, "dns_elsewhere", domains.Args{"addr": other6})
	case good > 0:
		add(rankOK, "dns_ok", domains.Args{"addr": addr})
	}
}

// cloudflareFindings adds what Cloudflare's side says about the name. The SSL findings are for
// a name that is proxied: marked so, or answering with Cloudflare's addresses.
func cloudflareFindings(f *CloudflareFacts, results []AddrResult, add func(int, string, domains.Args)) {
	if f == nil {
		return
	}
	proxied := f.Proxied || slices.ContainsFunc(results, func(a AddrResult) bool { return a.Verdict == VerdictCloudflare })
	if f.ChangedOutside {
		add(rankProblem+4, "dns_changed_outside", nil)
	}
	if !proxied {
		return
	}
	switch f.SSLMode {
	case "flexible", "off":
		add(rankProblem-1, "cf_ssl_flexible", domains.Args{"check": f.SSLMode})
	case "full":
		add(rankNote+1, "cf_ssl_not_strict", nil)
	}
	if f.DeepName {
		add(rankNote+2, "cf_deep_name", nil)
	}
	if f.OriginVisibleBy != "" {
		add(rankNote+3, "cf_origin_visible", domains.Args{"zone": f.OriginVisibleBy})
	}
}

// probe sends one probe to one public address and says what came back. It never
// returns a verdict that depends on what lives behind a non-public address: those are
// refused before this point, and again by the dialer.
func (c *Checker) probe(ctx context.Context, pol netpolicy.Policy, addr netip.Addr, name string) string {
	if !c.noPrecheck && pol.Check(addr) != nil {
		return VerdictNotTested
	}
	nonce, err := c.nonce()
	if err != nil {
		return VerdictNotTested // no request was sent
	}
	dial := c.Dial
	if dial == nil {
		dial = pol.Dialer(3 * time.Second).DialContext
	}
	tr := &http.Transport{
		Proxy:                  nil, // never a proxy, whatever the environment says
		DialContext:            dial,
		DisableKeepAlives:      true,
		DisableCompression:     true,
		MaxResponseHeaderBytes: 8 << 10,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(addr.String(), "80")+ProbePath+nonce, nil)
	if err != nil {
		return VerdictUnknown
	}
	req.Host = name
	req.Header.Set("User-Agent", "ServerDock-domain-check")
	resp, err := client.Do(req)
	if err != nil {
		return VerdictUnknown // nothing answered: a firewall, a router that cannot loop back, or a host that is down
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, probeBody))
	want := c.ProbeAnswer(nonce, name)
	if resp.StatusCode == http.StatusOK && subtle.ConstantTimeCompare([]byte(strings.TrimSpace(string(body))), []byte(want)) == 1 {
		return VerdictReaches
	}
	return VerdictElsewhere // another server answered, and it is not this one
}

// caa climbs the name's parents for the first CAA record set and judges it. An error or
// a timeout gives no verdict (nil): the CA's own error will say.
func (c *Checker) caa(ctx context.Context, name string) *CAAResult {
	for _, zone := range caaParents(name) {
		recs, err := c.Resolver.LookupCAA(ctx, zone)
		if err != nil {
			return nil
		}
		if len(recs) == 0 {
			continue
		}
		r, ok := evalCAA(zone, recs, c.CAIssuer)
		if !ok {
			return nil
		}
		return &r
	}
	return &CAAResult{}
}

func uniq(in []netip.Addr, max int) []netip.Addr {
	seen := map[netip.Addr]bool{}
	var out []netip.Addr
	for _, a := range in {
		a = netpolicy.Normalise(a)
		if !a.IsValid() || seen[a] {
			continue
		}
		seen[a] = true
		out = append(out, a)
		if len(out) == max {
			break
		}
	}
	return out
}

// serverAddrs lists this host's public interface addresses, IPv4 first.
func serverAddrs(own []netip.Addr) []string {
	var v4, v6 []string
	for _, a := range own {
		a = netpolicy.Normalise(a)
		if !netpolicy.Public(a) {
			continue
		}
		if a.Is4() {
			v4 = append(v4, a.String())
		} else {
			v6 = append(v6, a.String())
		}
	}
	sort.Strings(v4)
	sort.Strings(v6)
	out := append(v4, v6...)
	if len(out) > 4 {
		out = out[:4]
	}
	return out
}

// hint is the address to tell a person to point a record at: this server's own public
// address of that family, or words when the server has none it can see (behind NAT).
func hint(server []string, v6 bool) string {
	for _, s := range server {
		if a, err := netip.ParseAddr(s); err == nil && a.Is6() == v6 {
			return s
		}
	}
	if v6 {
		return "this server's IPv6 address"
	}
	return "this server's public IP address"
}
