package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"strings"
	"sync"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/domaincheck"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/limits"
)

// domains.check (plan 0006 step 9, D8). The lookups and probes are in internal/domaincheck;
// this file is the action: who may run it, how often, and what it stores.

// DomainChecker runs one DNS and reachability check (*domaincheck.Checker).
type DomainChecker interface {
	Check(ctx context.Context, in domaincheck.Input) (domaincheck.Result, error)
}

// Limits of the action: 6 a minute per credential, 20 a minute per install, and a few
// checks at a time (each is bounded by its own 4-second deadline).
const (
	checkPerCredentialPerMinute = 6
	checkPerInstallPerMinute    = 20
	checkMaxInFlight            = 4
	checkInstallKey             = "install"
)

// checkGate holds the limiters. They allocate on first use and prune on use: no timer.
type checkGate struct {
	mu   sync.Mutex // makes "look, then take" one step, so concurrent callers cannot overspend
	once sync.Once
	cred *limits.Keyed
	all  *limits.Keyed
	sem  chan struct{}
}

func (g *checkGate) init(d *svcDeps) {
	g.once.Do(func() {
		g.cred = limits.NewKeyed(checkPerCredentialPerMinute, checkPerCredentialPerMinute, 0, d.Now)
		g.all = limits.NewKeyed(checkPerInstallPerMinute, checkPerInstallPerMinute, 1, d.Now)
		g.sem = make(chan struct{}, checkMaxInFlight)
	})
}

// admit takes a token from the credential's bucket and the install's, and a slot. A
// refusal takes nothing (the install bucket is looked at before the credential's is
// spent). The returned function gives the slot back.
func (g *checkGate) admit(credential string) (release func(), err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if blocked, _ := g.all.Blocked(checkInstallKey); blocked {
		return nil, actions.RateLimited("domain checks are limited to %d a minute on this server; try again in a moment", checkPerInstallPerMinute)
	}
	if blocked, _ := g.cred.Blocked(credential); blocked {
		return nil, actions.RateLimited("domain checks are limited per sign-in or token to a burst of %d, then one every 10 seconds; try again in a moment", checkPerCredentialPerMinute)
	}
	select {
	case g.sem <- struct{}{}:
	default:
		return nil, actions.RateLimited("other domain checks are still running; try again in a moment")
	}
	g.cred.Take(credential)
	g.all.Take(checkInstallKey)
	return func() { <-g.sem }, nil
}

// DomainCheckIn is the input of domains.check. The name is all there is: a caller can
// never choose a probe's nonce, address or port.
type DomainCheckIn struct {
	Name string `json:"name" doc:"the domain name to check; Unicode names are converted. It need not be added yet."`
}

// Validate implements actions.Validator: D16, before any lookup and before the rate
// limit is spent.
func (in DomainCheckIn) Validate() error {
	if _, err := domains.ParseDomainName(in.Name); err != nil {
		return errors.New("the domain name isn't valid")
	}
	return nil
}

// DomainCheckOut is the output of domains.check.
type DomainCheckOut struct {
	domaincheck.Result
	// Stored says the result was saved on the domain (it exists), so domains.list shows
	// it until the next check.
	Stored bool `json:"stored" doc:"the result was saved on the domain and domains.list shows it"`
}

func registerDomainCheck(r *actions.Registry, d *svcDeps) {
	gate := &checkGate{}
	actions.Register(r, actions.Def[DomainCheckIn, DomainCheckOut]{
		Name: "domains.check", Summary: "Check a domain's DNS records and whether they reach this server: A and AAAA lookups, a test request to at most two IPv4 and two IPv6 public addresses, CAA records, Cloudflare, and the certificate this server serves for an uploaded one. Admin only, 6 in a burst per sign-in or token, then one every 10 seconds (20 a minute for the whole server). It never sends a request to a private or special address.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, AuditRead: true, Target: func(in DomainCheckIn) string { return in.Name },
		Execute: func(ctx context.Context, c actions.Call, in DomainCheckIn) (DomainCheckOut, error) {
			if d.Check == nil || d.DomainStore == nil {
				return DomainCheckOut{}, actions.Unavailable("domain checks are not available on this server")
			}
			gate.init(d)
			release, err := gate.admit(string(c.Actor.Kind()) + ":" + c.Actor.ID())
			if err != nil {
				return DomainCheckOut{}, err
			}
			defer release()
			key, err := domains.ParseDomainName(in.Name)
			if err != nil {
				return DomainCheckOut{}, actions.InvalidInput("the domain name isn't valid")
			}
			// A domain of a service on another server would be compared with THIS server's addresses
			// and probed here, which says nothing true about it (plan 0031 D9 asks for the DNS part
			// against the server's own address; that comes with the probe, in a later plan).
			if server, serr := d.serverOfDomain(ctx, key.ASCII); serr != nil {
				return DomainCheckOut{}, serr
			} else if server != "" {
				return DomainCheckOut{}, actions.Conflict("checking a domain of a service on %s is not available yet: the check compares DNS with this server and probes it", agent.CleanText(server, 64))
			}
			ci := domaincheck.Input{Name: key.ASCII}
			if ups, uerr := d.DomainStore.Uploads(ctx); uerr == nil {
				if u, ok := ups[key.ASCII]; ok {
					ci.Upload = &domaincheck.UploadInfo{HasCert: true, CloudflareOrigin: u.Origin}
				}
			}
			res, err := d.Check.Check(ctx, ci)
			if err != nil {
				var ne *domains.NameError
				if errors.As(err, &ne) {
					return DomainCheckOut{}, actions.InvalidInput("%s", ne.Msg)
				}
				return DomainCheckOut{}, err
			}
			out := DomainCheckOut{Result: res}
			if b, merr := json.Marshal(res); merr == nil {
				if ok, serr := d.DomainStore.SetDNSCheck(ctx, res.Name, string(b)); serr != nil {
					d.Log.Warn("the domain check result could not be stored", "err", serr.Error())
				} else {
					out.Stored = ok
				}
			}
			return out, nil
		},
	})
}

// decodeStoredCheck reads a stored result; a damaged one is treated as none.
func decodeStoredCheck(s string) *domaincheck.Result {
	if s == "" || !strings.HasPrefix(s, "{") {
		return nil
	}
	var r domaincheck.Result
	if err := json.Unmarshal([]byte(s), &r); err != nil {
		return nil
	}
	return &r
}
