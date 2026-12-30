package uptime

import "context"

// Public is what a status page may know of a check. Address is the scheme, host and port only:
// a path or a query may hold a token (plan 0063, D6).
type Public struct {
	Name    string
	Address string
	State   string
	Bars    string
	Days    []Day
	Share   *float64
}

// Public is every check by its id, as a status page shows it. A paused check's state is not
// known.
func (k *Checker) Public(ctx context.Context) (map[int64]Public, error) {
	days, err := k.history(ctx, 0)
	if err != nil {
		return nil, err
	}
	out := map[int64]Public{}
	for _, c := range k.all() {
		p := Public{Name: c.Name, Address: Display(c.Kind, c.Address, ShowHost), State: c.State, Days: days[c.ID]}
		if c.Paused {
			p.State = StateUnknown
		}
		p.Bars, p.Share = bars(p.Days)
		out[c.ID] = p
	}
	return out, nil
}
