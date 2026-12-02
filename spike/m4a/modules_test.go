//go:build m4aspike

package m4a

import (
	"context"
	"crypto/tls"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyevents"
	"github.com/caddyserver/caddy/v2/modules/caddytls"
	"github.com/caddyserver/certmagic"
)

// ---- events.handlers.serverdock_certs: the D7 callback ----

type recordedEvent struct {
	Name string
	Data map[string]any
	At   time.Time
	Ctx  error // ctx.Err() at the time of the call
}

var (
	evMu   sync.Mutex
	evLog  []recordedEvent
	evHook func(ctx context.Context, e caddy.Event)
)

func resetEvents() { evMu.Lock(); evLog = nil; evHook = nil; evMu.Unlock() }
func events() []recordedEvent {
	evMu.Lock()
	defer evMu.Unlock()
	return append([]recordedEvent(nil), evLog...)
}

type CertsHandler struct{}

func (CertsHandler) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "events.handlers.serverdock_certs", New: func() caddy.Module { return new(CertsHandler) }}
}

func (CertsHandler) Handle(ctx context.Context, e caddy.Event) error {
	evMu.Lock()
	evLog = append(evLog, recordedEvent{Name: e.Name(), Data: e.Data, At: time.Now(), Ctx: ctx.Err()})
	h := evHook
	evMu.Unlock()
	if h != nil {
		h(ctx, e)
	}
	return nil
}

var _ caddyevents.Handler = CertsHandler{}

// ---- tls.permission.serverdock_deny: the global deny (D1, D12) ----

var denyCalls atomic.Int64

type Deny struct{}

func (Deny) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "tls.permission.serverdock_deny", New: func() caddy.Module { return new(Deny) }}
}

// subscribeInProvision makes the deny module subscribe the event handler during
// provisioning (before any app starts) instead of through apps.events.subscriptions,
// which Caddy applies in the events app's Start (racy against certmagic's Emit).
var subscribeInProvision atomic.Bool

func (d *Deny) Provision(ctx caddy.Context) error {
	if !subscribeInProvision.Load() {
		return nil
	}
	a, err := ctx.App("events")
	if err != nil {
		return err
	}
	app := a.(*caddyevents.App)
	for _, ev := range []string{"cert_obtained", "cert_failed"} {
		if err := app.On(ev, CertsHandler{}); err != nil {
			return err
		}
	}
	return nil
}

func (Deny) CertificateAllowed(ctx context.Context, name string) error {
	denyCalls.Add(1)
	return errors.New("serverdock: on-demand issuance is never allowed")
}

var _ caddytls.OnDemandPermission = Deny{}

// ---- tls.get_certificate.serverdock: the manager over an in-memory map (D12) ----

var (
	certMap   atomic.Pointer[map[string]*tls.Certificate]
	panelLeaf atomic.Pointer[tls.Certificate]
	mgrCalls  atomic.Int64
	mgrNil    atomic.Bool // test switch: answer (nil, nil) for names with no entry
)

type Manager struct{}

func (Manager) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "tls.get_certificate.serverdock", New: func() caddy.Module { return new(Manager) }}
}

// GetCertificate returns the uploaded certificate for an exact name, the panel
// leaf for a listed name with none, never nil.
func (Manager) GetCertificate(ctx context.Context, hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	mgrCalls.Add(1)
	if mp := certMap.Load(); mp != nil {
		if c, ok := (*mp)[hello.ServerName]; ok {
			return c, nil
		}
	}
	if mgrNil.Load() {
		return nil, nil
	}
	return panelLeaf.Load(), nil
}

var _ certmagic.Manager = (*Manager)(nil)

func init() {
	caddy.RegisterModule(CertsHandler{})
	caddy.RegisterModule(Deny{})
	caddy.RegisterModule(Manager{})
}
