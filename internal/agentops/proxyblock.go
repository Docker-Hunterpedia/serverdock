package agentops

import (
	"context"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// A name a proxy_apply wanted and did not get served must not reach a wildcard's app (plan 0041):
// it is blocked in the running tables, and in the saved state so a restart without the hub does
// not reopen it.

// wantedBlocker is *proxy.Applier.
type wantedBlocker interface{ BlockWanted(names []string) }

// blockRefused is called for a request that was decoded and then refused, or whose
// configuration did not load.
func (h *handlers) blockRefused(ctx context.Context, a ApplyArgs) {
	names := make([]string, 0, len(a.Domains)+1)
	for _, d := range a.Domains {
		names = append(names, d.Host)
	}
	if a.Panel != nil {
		names = append(names, a.Panel.Domain)
	}
	if b, ok := h.Proxy.(wantedBlocker); ok {
		b.BlockWanted(names)
	}
	if h.ProxyStore != nil && !isStartup(ctx) {
		h.applyMu.Lock()
		defer h.applyMu.Unlock()
		h.ProxyStore.block(names)
	}
}

// block adds block rows for names to the saved state, if it holds a wildcard. When there is no
// room for them the wildcards leave the file instead: without one nothing falls through.
func (s *ProxyStateStore) block(names []string) {
	a, found, err := s.load()
	if !found || err != nil {
		return
	}
	wildcard := func(d DomainSpec) bool { return strings.HasPrefix(d.Host, "*.") }
	if !slices.ContainsFunc(a.Domains, wildcard) {
		return
	}
	have := make(map[string]bool, len(a.Domains))
	for _, d := range a.Domains {
		have[d.Host] = true
	}
	n := len(a.Domains)
	for _, name := range names {
		// A name the proxy would refuse would make the restore refuse the whole file.
		if !have[name] && proxyspec.ValidDomainName(name) == nil {
			have[name] = true
			a.Domains = append(a.Domains, DomainSpec{Host: name, Block: true})
		}
	}
	if len(a.Domains) == n {
		return
	}
	if len(a.Domains) > MaxDomains {
		a.Domains = slices.DeleteFunc(a.Domains, wildcard)
		a.Domains = a.Domains[:min(len(a.Domains), MaxDomains)]
	}
	if err := s.write(a); err != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.saved, s.reason = false, "the saved routes could not be written: "+errText(err)
	}
}
