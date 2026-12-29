package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/domaincheck"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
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
	// MoveProblem is why a move into or out of a tunnel still waits.
	MoveProblem string `json:"move_problem,omitempty" doc:"why a move between the tunnel and a direct record still waits, or that the record names an old tunnel"`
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
			out, err := d.runCheck(ctx, in.Name)
			if err != nil {
				return DomainCheckOut{}, err
			}
			// A user's check is one of the times a move of this name is looked at. A token's check
			// reads only.
			if c.Actor.Kind() == actions.KindUser {
				mctx, stop := context.WithTimeout(context.WithoutCancel(ctx), moveTimeout)
				defer stop()
				d.lookAtMove(mctx, out.Result.Name)
			}
			if d.DNS != nil && d.DNS.DB != nil {
				out.MoveProblem = d.DNS.moveProblem(ctx, out.Result.Name)
			}
			return *out, nil
		},
	})
}

// guest says that this server runs beside another panel (plan 0056).
func (d *svcDeps) guest() bool {
	return d.Routes != nil && d.Routes.dom != nil && d.Routes.dom.cfg.Guest
}

// runCheck runs one check of a name and stores it on the domain. For a domain of a service on
// another server it is the DNS half only, against that server's entered address.
func (d *svcDeps) runCheck(ctx context.Context, raw string) (*DomainCheckOut, error) {
	key, err := domains.ParseDomainName(raw)
	if err != nil {
		return nil, actions.InvalidInput("the domain name isn't valid")
	}
	// A private name is not in public DNS and no public authority asks for it (plan 0046 G).
	if domains.Private(key.ASCII) {
		m := domains.Message{Code: "private_name", Heading: "private name: not checked from here",
			Happened: "Only your own network resolves this name.", ToDo: "Check it on a device where you installed the root of the internal CA."}
		return &DomainCheckOut{Result: domaincheck.Result{Name: key.ASCII, CheckedAt: d.Now().UTC().Format(time.RFC3339), Code: m.Code, Message: m, Findings: []domains.Message{m}}}, nil
	}
	server, err := d.serverOfDomain(ctx, key.ASCII)
	if err != nil {
		return nil, err
	}
	// On a guest the other panel answers ports 80 and 443, so a check from here would say
	// "another server answered" and be wrong. Nothing is looked up and nothing is stored.
	if server == "" && d.guest() {
		m := domains.Message{Code: domains.CodeWaitsForPorts, Heading: "◌ Not checked yet",
			Happened: "Another panel on this server holds ports 80 and 443, so ServerDock cannot test whether " + key.ASCII + " reaches it.",
			ToDo:     "Nothing. It can be checked after ServerDock takes over those ports, at the end of the move."}
		return &DomainCheckOut{Result: domaincheck.Result{Name: key.ASCII, CheckedAt: d.Now().UTC().Format(time.RFC3339), Code: m.Code, Message: m, Findings: []domains.Message{m}}}, nil
	}
	ci := domaincheck.Input{Name: key.ASCII}
	if server != "" {
		v4, v6, err := domainstore.ServerAddress(ctx, d.DB.R, server)
		if err != nil {
			return nil, err
		}
		ci.Remote = &domaincheck.Remote{Server: agent.CleanText(server, 64), IPv4: v4, IPv6: v6}
	} else if ups, uerr := d.DomainStore.ShownUploads(ctx); uerr == nil {
		if u, ok := ups[key.ASCII]; ok {
			ci.Upload = &domaincheck.UploadInfo{HasCert: true, CloudflareOrigin: u.Origin}
		}
	}
	if ci.Cloudflare, err = d.cloudflareFacts(ctx, key.ASCII, server); err != nil {
		return nil, err
	}
	res, err := d.Check.Check(ctx, ci)
	if err != nil {
		var ne *domains.NameError
		if errors.As(err, &ne) {
			return nil, actions.InvalidInput("%s", ne.Msg)
		}
		return nil, err
	}
	out := &DomainCheckOut{Result: res}
	if b, merr := json.Marshal(res); merr == nil {
		if ok, serr := d.DomainStore.SetDNSCheck(ctx, res.Name, string(b)); serr != nil {
			d.Log.Warn("the domain check result could not be stored", "err", serr.Error())
		} else {
			out.Stored = ok
		}
	}
	return out, nil
}

// cfReadDeadline bounds what a check reads at Cloudflare: past it, what was read before stands.
const cfReadDeadline = 3 * time.Second

// cloudflareFacts is what ServerDock knows about a name at Cloudflare, read again where it can
// be: the zone's encryption mode and the state of its own records.
func (d *svcDeps) cloudflareFacts(ctx context.Context, name, server string) (*domaincheck.CloudflareFacts, error) {
	way, stored, err := domainstore.Way(ctx, d.DB.R, name)
	if err != nil {
		return nil, err
	}
	f := &domaincheck.CloudflareFacts{Proxied: way.Proxied}
	if s := d.DNS; s != nil && s.DB != nil {
		z, ok, err := s.ZoneFor(ctx, name)
		if err != nil {
			return nil, err
		}
		if ok {
			cctx, cancel := context.WithTimeout(ctx, cfReadDeadline)
			defer cancel()
			f.DeepName = deepName(name, z.Name)
			if f.SSLMode, err = s.RefreshSSLMode(cctx, z); err != nil {
				f.SSLMode = z.SSLMode
			}
			// A read that fails leaves the states as they were last seen.
			rows, _ := s.refreshName(cctx, name)
			for _, r := range rows {
				if r.State == domainstore.RecordChangedOutside {
					f.ChangedOutside = true
				}
			}
		}
	}
	if stored && way.Proxied {
		if f.OriginVisibleBy, err = d.originVisibleBy(ctx, name, server); err != nil {
			return nil, err
		}
	}
	return f, nil
}

// originVisibleBy is a DNS-only domain of the same server: its record gives away the address a
// proxied name hides.
func (d *svcDeps) originVisibleBy(ctx context.Context, name, server string) (string, error) {
	var other string
	err := d.DB.R.QueryRowContext(ctx, `SELECT d.name FROM domains d LEFT JOIN services s ON s.id = d.service_id LEFT JOIN projects p ON p.id = s.project_id
		WHERE d.proxied = 0 AND d.via = 'direct' AND d.name <> ? AND ifnull(p.server_name, '') = ? COLLATE NOCASE ORDER BY d.name LIMIT 1`, name, server).Scan(&other)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return other, err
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
