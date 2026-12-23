package api

// Plan 0039, track B: the bodies the REST matrix sends to the environments actions.
func init() {
	validInputs["environments.create"] = `{"project":"p","name":"staging","secrets":"names"}`
	validInputs["environments.set"] = `{"project":"p","of":"","name":""}`
}

func init() {
	validInputs["environments.get"] = `{"project":"p"}`
	validInputs["environments.diff"] = `{"from":"p","to":"p"}`
	validInputs["environments.delete"] = `{"project":"p","services":["x"]}`
}
