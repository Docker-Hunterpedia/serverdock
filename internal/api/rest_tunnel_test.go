package api

// Plan 0041, track 41-E: the bodies the REST matrix sends to the tunnel actions.
func init() {
	validInputs["tunnel.status"] = `{}`
	validInputs["tunnel.create"] = `{"account_token":"test-token-aaaaaaaaaaaaaaaaaaaa1234","accept":true}`
	validInputs["tunnel.remove"] = `{}`
	validInputs["tunnel.retry"] = `{}`
}
