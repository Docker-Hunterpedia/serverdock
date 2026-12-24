package api

// Plan 0041, track 41-E: the bodies the REST matrix sends to the tunnel actions.
func init() {
	validInputs["tunnel.status"] = `{}`
	validInputs["domains.set_via"] = `{"name":"app.example.com","via":"tunnel"}`
	validInputs["domains.finish_moves"] = `{}`
	validInputs["tunnel.create"] = `{"account_token":"test-token-aaaaaaaaaaaaaaaaaaaa1234","accept":true}`
	validInputs["tunnel.remove"] = `{}`
	validInputs["tunnel.retry"] = `{}`
}
