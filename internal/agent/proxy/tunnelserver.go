package proxy

// tunnelServer is the server on the tunnel's unix socket (plan 0041, step 41-E0), or nil while
// there is none, which is always until that step.
func (c Config) tunnelServer(limits func(m) m) m { return nil }
