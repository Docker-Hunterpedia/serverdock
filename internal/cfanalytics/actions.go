package cfanalytics

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare"
)

// The actions (plan 0040, section G): administrators with a signed-in session only. None is
// for AI clients, members or tokens.

// ZonesOut is the output of cf_analytics.list.
type ZonesOut struct {
	Zones []Zone `json:"zones"`
	Max   int    `json:"max"`
	Note  string `json:"token_note" doc:"goes beside the token field"`
}

// ZoneSetIn is the input of cf_analytics.zone_set.
type ZoneSetIn struct {
	Label  string `json:"label" doc:"1 to 64 characters"`
	ZoneID string `json:"zone_id" doc:"32 characters, 0-9 and a-f"`
	Token  string `json:"token" sd:"secret" doc:"a read-only token of its own: Zone, Analytics, Read"`
}

func (in ZoneSetIn) zone() ZoneIn {
	return ZoneIn{Label: strings.TrimSpace(in.Label), ZoneID: strings.ToLower(strings.TrimSpace(in.ZoneID)), Token: strings.TrimSpace(in.Token)}
}

// Validate implements actions.Validator.
func (in ZoneSetIn) Validate() error { return in.zone().validate() }

// ZoneRemoveIn is the input of cf_analytics.zone_remove.
type ZoneRemoveIn struct {
	ID int64 `json:"id"`
}

// Validate implements actions.Validator.
func (in ZoneRemoveIn) Validate() error {
	if in.ID < 1 {
		return &InputError{"id", "no zone"}
	}
	return nil
}

// Removed is the output of cf_analytics.zone_remove.
type Removed struct {
	Removed bool `json:"removed"`
}

// LookupIn is the input of cf_analytics.lookup.
type LookupIn struct {
	Zone  int64  `json:"zone" doc:"the id of cf_analytics.list"`
	Kind  string `json:"kind" doc:"ray, address or blocked"`
	Value string `json:"value" doc:"a Ray ID, an IP address, or for blocked a domain"`
	From  string `json:"from,omitempty" doc:"RFC 3339; default 24 hours before to"`
	To    string `json:"to,omitempty" doc:"RFC 3339; default now"`
}

func (in LookupIn) query() (Query, error) {
	q := Query{Kind: in.Kind, Value: in.Value}
	for _, t := range []struct {
		name, text string
		into       *time.Time
	}{{"from", in.From, &q.From}, {"to", in.To, &q.To}} {
		if t.text == "" {
			continue
		}
		v, err := time.Parse(time.RFC3339, t.text)
		if err != nil {
			return q, &InputError{t.name, "a time is RFC 3339"}
		}
		*t.into = v
	}
	return q, nil
}

// Validate implements actions.Validator.
func (in LookupIn) Validate() error {
	if in.Zone < 1 {
		return &InputError{"zone", "no zone"}
	}
	q, err := in.query()
	if err != nil {
		return err
	}
	_, _, err = q.filter()
	return err
}

// LookupOut is the answer with the words that belong beside it.
type LookupOut struct {
	Result
	Sampled string `json:"sampled"`
	Scope   string `json:"scope"`
	Empty   string `json:"empty,omitempty" doc:"what no event means, when there is none"`
}

// actionError words a failure; every message is ServerDock's own.
func actionError(err error) error {
	var input *InputError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &input):
		return actions.InvalidInput("%s", input.Error())
	case errors.Is(err, ErrNoZone):
		return actions.NotFound("%s", err.Error())
	case errors.Is(err, cloudflare.ErrRateLimited):
		return actions.ConflictCode("cf_rate_limited", "%s", err.Error())
	case errors.Is(err, ErrNoRayField):
		return actions.ConflictCode("cf_no_ray_search", "%s", err.Error())
	case errors.Is(err, cloudflare.ErrUnreachable):
		return actions.Unavailable("%s", err.Error())
	}
	for _, known := range []error{ErrNoToken, ErrTooManyZones, ErrNotEnabled, ErrRange, cloudflare.ErrRefused, cloudflare.ErrRejected,
		cloudflare.ErrNotFound, cloudflare.ErrBadAnswer, cloudflare.ErrBadToken} {
		if errors.Is(err, known) {
			return actions.Conflict("%s", err.Error())
		}
	}
	return err
}

func register(r *actions.Registry, s *Service) {
	actions.Register(r, actions.Def[actions.None, ZonesOut]{
		Name: "cf_analytics.list", Summary: "The Cloudflare zones set up for looking up requests, without their tokens.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (ZonesOut, error) {
			zones, err := s.Zones(ctx)
			return ZonesOut{Zones: zones, Max: MaxZones, Note: TokenNote}, err
		},
	})
	actions.Register(r, actions.Def[ZoneSetIn, Zone]{
		Name: "cf_analytics.zone_set", Summary: "Set up a Cloudflare zone for lookups with a read-only token of its own. The token is checked with one query and stored encrypted. Needs a fresh second factor.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true, Sensitive: true,
		Target: func(in ZoneSetIn) string { return in.zone().ZoneID },
		Execute: func(ctx context.Context, _ actions.Call, in ZoneSetIn) (Zone, error) {
			z, err := s.SetZone(ctx, in.zone())
			return z, actionError(err)
		},
	})
	actions.Register(r, actions.Def[ZoneRemoveIn, Removed]{
		Name: "cf_analytics.zone_remove", Summary: "Forget a Cloudflare zone and its token.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in ZoneRemoveIn) string { return strconv.FormatInt(in.ID, 10) },
		Execute: func(ctx context.Context, _ actions.Call, in ZoneRemoveIn) (Removed, error) {
			if err := s.RemoveZone(ctx, in.ID); err != nil {
				return Removed{}, actionError(err)
			}
			return Removed{Removed: true}, nil
		},
	})
	actions.Register(r, actions.Def[LookupIn, LookupOut]{
		Name: "cf_analytics.lookup", Summary: "Ask Cloudflare what its security products did with a request: by Ray ID, by address, or what it blocked for a domain. The read is audited.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true, AuditRead: true,
		Target: func(in LookupIn) string { return strconv.FormatInt(in.Zone, 10) },
		Execute: func(ctx context.Context, _ actions.Call, in LookupIn) (LookupOut, error) {
			q, err := in.query()
			if err != nil {
				return LookupOut{}, actionError(err)
			}
			res, err := s.Lookup(ctx, in.Zone, q)
			if err != nil {
				return LookupOut{}, actionError(err)
			}
			out := LookupOut{Result: res, Sampled: Sampled, Scope: Scope}
			if len(res.Events) == 0 {
				out.Empty = None
				if q.Kind == KindRay {
					out.Empty = NoneForRay
				}
			}
			return out, nil
		},
	})
}
