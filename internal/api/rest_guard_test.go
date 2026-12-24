package api

// Plan 0040, track 40-G: the bodies the REST matrix sends to the protection actions.
func init() {
	validInputs["guard.get"] = `{"service":"p/s"}`
	validInputs["guard.set"] = `{"service":"p/s","version":0,"settings":{"log":{"mode":"off"}}}`
	validInputs["guard.rules_set"] = `{"service":"p/s","version":0,"rules":[]}`
	validInputs["guard.attack_set"] = `{"service":"p/s","hours":1}`
	validInputs["guard.settings_set"] = `{"version":1,"log_mb":200,"member_addresses":false}`
	validInputs["guard.overview"] = `{}`
	validInputs["guard.bans"] = `{}`
	validInputs["guard.unban"] = `{"service":"p/s","address":"203.0.113.7/32"}`
	validInputs["cf_analytics.list"] = `{}`
	validInputs["cf_analytics.zone_set"] = `{"label":"a","zone_id":"0123456789abcdef0123456789abcdef","token":"test-token-aaaaaaaaaaaaaaaaaaaa1234"}`
	validInputs["cf_analytics.zone_remove"] = `{"id":1}`
	validInputs["cf_analytics.lookup"] = `{"zone":1,"kind":"ray","value":"230b030023ae2822"}`
}
