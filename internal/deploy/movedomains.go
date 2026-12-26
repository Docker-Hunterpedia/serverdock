package deploy

import "context"

// Plan 0046 A, "Domains": the arriving and the leaving names of a move. Track A fills this file.

// moveNames adds to a server's domain part the names it serves only because of a move.
func (r *Routes) moveNames(ctx context.Context, p *domainPart) error { return nil }

// arrivingDNS01 are the arriving names of an open move whose certificate the server orders
// over DNS. The check of each of its requests (dns01Handle) has to know them too.
func (ss *ServerSync) arrivingDNS01(ctx context.Context, server string) ([]string, error) {
	return nil, nil
}
