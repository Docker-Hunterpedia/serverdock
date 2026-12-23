package proxy

import (
	"net/http"
	"os"
	"path/filepath"

	"github.com/Docker-Hunterpedia/serverdock/internal/datadir"
)

// The server on the tunnel's unix socket (plan 0041, section E). Only the tunnel's container has
// the directory mounted, so a request on it came through this server's own tunnel: its handler,
// and no other, is marked Tunnel. A TCP port on a Docker bridge would be reachable by every app.

// tunnelServer is that server, or nil while there is no tunnel. It uses the handler and lookup
// of :443, so every app's protection applies; a name not marked for the tunnel gets 421. It
// speaks HTTP: the connection from cloudflared to Cloudflare is encrypted, and visitors see
// Cloudflare's certificate.
func (c Config) tunnelServer(limits func(m) m) m {
	// A path too long for a unix socket would fail the whole load, and every site with it;
	// the tunnel's Ensure refuses such a data directory and says why.
	if !c.TLS.Tunnel || len(datadir.TunnelSocket(c.DataDir)) > datadir.MaxSocketPath {
		return nil
	}
	registerDomainModules()
	registerAppHandler()
	app := reverseProxy(upstreamDial, m{
		"transport": m{"protocol": "http", "network_proxy": m{"from": "none"}},
		// There is no TLS on the socket; the visitor's connection was HTTPS (toHTTPS).
		"headers": m{"request": m{"set": m{"X-Forwarded-Proto": []string{"https"}}}},
	})
	return limits(m{
		"listen":    []string{"unix/" + datadir.TunnelSocket(c.DataDir)},
		"routes":    []m{{"handle": []m{{"handler": appHandlerName, "mode": modeHost, "tunnel": true}, app}}},
		"protocols": []string{"h1"},
	})
}

// prepareTunnel makes the socket's directory before a load. It is never removed: the running
// container has it mounted.
func (c Config) prepareTunnel() error {
	if !c.TLS.Tunnel {
		return nil
	}
	return os.MkdirAll(filepath.Dir(datadir.TunnelSocket(c.DataDir)), 0o700)
}

// toHTTPS sends a visitor who used plain http back over https. Cloudflare sets the header
// itself and overwrites a visitor's own, and nothing else reaches the socket.
func toHTTPS(w http.ResponseWriter, r *http.Request, host string) bool {
	if r.Header.Get("X-Forwarded-Proto") != "http" {
		return false
	}
	redirectTo(w, r, host, "", http.StatusPermanentRedirect)
	return true
}
