package alerts

// Networks raises or resolves the alert of a server whose networks could not be repaired, or
// whose Docker no longer keeps them apart (plan 0053). why "" resolves it.
func (e *Engine) Networks(server, why string) {
	if e == nil {
		return
	}
	name := server
	if name == "" {
		name = "local"
	}
	key := KindNetworks + ":" + name
	if why == "" {
		e.Resolve(key)
		return
	}
	e.Raise(Alert{Key: key, Kind: KindNetworks, Title: "Networks not applied on " + name, Detail: why})
}
