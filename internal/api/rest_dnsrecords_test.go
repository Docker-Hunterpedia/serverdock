package api

// Plan 0041, track 41-B: the bodies the REST matrix sends to the record actions.
func init() {
	validInputs["domains.dns_fix"] = `{"name":"app.example.com"}`
	validInputs["domains.dns_set"] = `{"name":"app.example.com","proxied":true}`
	validInputs["panel.dns_set"] = `{}`
	validInputs["dns.address_set"] = `{"ipv4":"93.184.216.34"}`
	validInputs["dns.sweep_records"] = `{}`
}
