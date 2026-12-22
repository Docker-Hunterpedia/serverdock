//go:build testhooks

package agentops

import (
	"log/slog"
	"net/url"
	"os"
)

// acmeHookEnv names the variable that adds one ACME directory to a remote agent's allowlist, so
// an integration test can issue a certificate from Pebble on a remote server (plan 0036 D2).
const acmeHookEnv = "SERVERDOCK_TESTHOOK_ACME_DIRECTORY"

// extraACMEDirectory reads the hook once, when the agent's handlers are built. It accepts only an
// https URL whose host is a loopback name and which has no user, query or fragment; anything else
// is ignored with one warning line. When it is active it logs one WARN line.
func extraACMEDirectory(log *slog.Logger) string {
	v := os.Getenv(acmeHookEnv)
	if v == "" {
		return ""
	}
	if !loopbackHTTPSURL(v) {
		log.Warn("test hook: the extra ACME directory was ignored (it must be https on a loopback host, with no user, query or fragment)")
		return ""
	}
	log.Warn("test hook: an extra ACME directory is allowed")
	return v
}

func loopbackHTTPSURL(v string) bool {
	u, err := url.Parse(v)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return false
	}
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}
