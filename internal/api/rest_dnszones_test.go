package api

// Plan 0041, track 41-A: the bodies the REST matrix sends to the zone actions.
func init() {
	validInputs["dns.zones_list"] = `{}`
	validInputs["dns.zone_set"] = `{"zone":"example.com","token":"test-token-aaaaaaaaaaaaaaaaaaaa1234"}`
	validInputs["dns.zone_remove"] = `{"zone":"example.com"}`
	validInputs["dns.confirm_machine"] = `{}`
}
