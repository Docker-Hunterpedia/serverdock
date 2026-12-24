package agentcmd

import "errors"

// AppIPv6Help is the help of --app-ipv6, the same for `server` and `agent`.
const AppIPv6Help = "off or on: give the app network outgoing IPv6 when it is made, if this server can (plan 0043)"

// ParseAppIPv6 reads --app-ipv6.
func ParseAppIPv6(v string) (bool, error) {
	switch v {
	case "off":
		return false, nil
	case "on":
		return true, nil
	}
	return false, errors.New("--app-ipv6 must be off or on")
}
