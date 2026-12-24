package proxy

import (
	"context"
	"errors"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddytls"
)

// Deny is tls.permission.serverdock_deny, the global on-demand permission (plan
// 0006 D1, D12). ServerDock lists every name it serves in the config, so no
// handshake may ever start an order: this module refuses every name. It is
// present in every server-mode config that has automate names or the manager
// policy (TestDenyModulePresentWheneverAutomateIsNonEmpty).
//
// Step 5 adds the certificate-event subscription to its Provision (D7).
type Deny struct {
	// Events asks Provision to subscribe the certificate-event handler (server
	// and edge mode).
	Events bool `json:"events,omitempty"`
	// DNSNames are the names proved by DNS-01: an order of one that fails without an answer
	// from Let's Encrypt is explained by what the DNS check did.
	DNSNames []string `json:"dns_names,omitempty"`

	subscribed bool
}

const denyModuleName = "serverdock_deny"

// ErrOnDemandDenied is what the permission answers for every name.
var ErrOnDemandDenied = errors.New("serverdock: on-demand issuance is never allowed")

// CaddyModule implements caddy.Module.
func (Deny) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "tls.permission." + denyModuleName, New: func() caddy.Module { return new(Deny) }}
}

// Provision subscribes to certificate events when asked (events.go).
func (d *Deny) Provision(ctx caddy.Context) error {
	if !d.Events {
		return nil
	}
	// Exactly once per load comes from Caddy, which provisions a module instance once
	// per load; this flag only refuses a second call on the same instance.
	if d.subscribed {
		return errSecondSubscription
	}
	d.subscribed = true
	return subscribeEvents(ctx, d.DNSNames)
}

// CertificateAllowed refuses every name.
func (Deny) CertificateAllowed(context.Context, string) error { return ErrOnDemandDenied }

var (
	_ caddytls.OnDemandPermission = Deny{}
	_ caddy.Provisioner           = (*Deny)(nil)
)
