package deploy

import (
	"context"
	"database/sql"
	"net/netip"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// The hold after a restore (plan 0041, section A). A restored copy passes every ownership check
// and could change the live install's records, so until an administrator confirms that this
// machine replaces the old one there is no DNS write, no sweep, no DNS-01 answer and no tunnel
// start or stop. Every Cloudflare client of DNS refuses its writes; work that does not go
// through one asks Held first.

// HoldMessage is the refusal of every write under the hold.
const HoldMessage = "this panel was restored from a backup, so ServerDock changes nothing at Cloudflare until an administrator confirms that this machine replaces the old one (Settings > DNS)"

// Held reports the hold. A nil DNS holds nothing.
func (s *DNS) Held(ctx context.Context) (bool, error) {
	if s == nil || s.DB == nil {
		return false, nil
	}
	_, held, err := domainstore.Hold(ctx, s.DB.R)
	return held, err
}

// RefuseUnderHold is nil when ServerDock may change things at Cloudflare. A hold that cannot
// be read refuses too.
func (s *DNS) RefuseUnderHold(ctx context.Context) error {
	held, err := s.Held(ctx)
	if err != nil {
		return err
	}
	if held {
		return actions.Conflict(HoldMessage)
	}
	return nil
}

// usesCloudflare reports whether the database holds a zone or a tunnel.
const usesCloudflare = `SELECT EXISTS (SELECT 1 FROM dns_zones) OR EXISTS (SELECT 1 FROM tunnels)`

// AtStart ends a hold that has nothing to protect (no zone and no tunnel), and otherwise says
// that it is there. The server calls it once at start.
func (s *DNS) AtStart(ctx context.Context) error {
	held, err := s.Held(ctx)
	if err != nil || !held {
		return err
	}
	ended := false
	if err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var used bool
		if err := tx.QueryRowContext(ctx, usesCloudflare).Scan(&used); err != nil || used {
			return err
		}
		ended = true
		return domainstore.EndHoldTx(ctx, tx)
	}); err != nil {
		return err
	}
	if ended {
		s.resolve(alerts.DNSRestoreHoldKey)
		return nil
	}
	s.notice(alerts.DNSRestoreHold())
	return nil
}

// HoldOut is the hold as dns.zones_list shows it.
type HoldOut struct {
	Since            string      `json:"since" doc:"when the restore was"`
	PendingDeletions []RecordOut `json:"pending_deletions" doc:"records that the daily run deletes once the hold has ended"`
}

// RecordOut is one of ServerDock's records in short.
type RecordOut struct {
	Zone    string `json:"zone"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Content string `json:"content"`
	Server  string `json:"server,omitempty" doc:"the server the record points at; absent: this one"`
}

func recordOuts(rs []domainstore.ZoneRecord) []RecordOut {
	out := []RecordOut{}
	for _, r := range rs {
		out = append(out, RecordOut{Zone: r.Zone, Name: r.Name, Type: r.Type, Content: r.Content, Server: r.Server})
	}
	return out
}

// ParseServerAddresses checks the public addresses a person entered for a server and returns
// them in their usual form. Either may be empty. Private and special addresses are refused.
func ParseServerAddresses(ipv4, ipv6 string) (string, string, error) {
	one := func(s, label string, v4 bool) (string, error) {
		if s = strings.TrimSpace(s); s == "" {
			return "", nil
		}
		a, err := netip.ParseAddr(s)
		if err != nil || a.Zone() != "" || a.Is4() != v4 || a.Is4In6() {
			return "", actions.InvalidInput("that is not an %s address", label)
		}
		if !netpolicy.Public(a) {
			return "", actions.InvalidInput("%s is not a public address: enter the address the internet reaches this server at", a)
		}
		return a.String(), nil
	}
	a4, err := one(ipv4, "IPv4", true)
	if err != nil {
		return "", "", err
	}
	a6, err := one(ipv6, "IPv6", false)
	return a4, a6, err
}

// ConfirmMachineIn is the input of dns.confirm_machine.
type ConfirmMachineIn struct {
	IPv4 string `json:"ipv4,omitempty" doc:"this server's public IPv4 address; empty with ipv6 empty: it has none"`
	IPv6 string `json:"ipv6,omitempty" doc:"this server's public IPv6 address"`
}

// Validate implements actions.Validator.
func (in ConfirmMachineIn) Validate() error {
	_, _, err := ParseServerAddresses(in.IPv4, in.IPv6)
	return err
}

// ConfirmMachineOut is its answer.
type ConfirmMachineOut struct {
	IPv4             string      `json:"ipv4,omitempty"`
	IPv6             string      `json:"ipv6,omitempty"`
	PendingDeletions []RecordOut `json:"pending_deletions" doc:"records that the daily run now deletes"`
}

func registerHoldActions(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[ConfirmMachineIn, ConfirmMachineOut]{
		Name: "dns.confirm_machine", Summary: "End the hold after a restore: this machine replaces the old one, with this public address. ServerDock then changes DNS records again, and deletes the ones waiting to be deleted. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(ConfirmMachineIn) string { return "this machine" },
		Execute: func(ctx context.Context, _ actions.Call, in ConfirmMachineIn) (ConfirmMachineOut, error) {
			s, err := d.dnsSide()
			if err != nil {
				return ConfirmMachineOut{}, err
			}
			v4, v6, err := ParseServerAddresses(in.IPv4, in.IPv6)
			if err != nil {
				return ConfirmMachineOut{}, err
			}
			out := ConfirmMachineOut{IPv4: v4, IPv6: v6}
			err = s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
				_, held, err := domainstore.Hold(ctx, tx)
				if err != nil {
					return err
				}
				if !held {
					return actions.Conflict("there is no hold to end: this panel was not restored from a backup, or it was confirmed already")
				}
				pending, err := domainstore.ZoneRecords(ctx, tx, `r.state = 'delete_pending'`)
				if err != nil {
					return err
				}
				out.PendingDeletions = recordOuts(pending)
				if err := domainstore.SetServerAddressTx(ctx, tx, "", v4, v6, s.now()); err != nil {
					return err
				}
				return domainstore.EndHoldTx(ctx, tx)
			})
			if err != nil {
				return ConfirmMachineOut{}, err
			}
			s.resolve(alerts.DNSRestoreHoldKey)
			return out, nil
		},
	})
}
