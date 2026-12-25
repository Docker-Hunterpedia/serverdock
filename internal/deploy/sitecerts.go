package deploy

import "context"

// Plan 0046 D: certificates whose key is made on the server that uses them. Track D fills
// this file.

// siteCertNames are the names of this server's routes whose certificate it holds itself
// (site_certificates, installed). An enrolled server is sent those as uploaded names.
func (r *Routes) siteCertNames(ctx context.Context) (map[string]bool, error) { return nil, nil }
