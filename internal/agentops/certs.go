package agentops

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
)

// The certificate ops (plan 0006 D13, step 5). They touch the proxy's in-memory
// certificate map and read certificate state; none calls Docker. A handler never
// logs its arguments, and a refusal carries fixed wording only: the private key of a
// tls_cert_put is never echoed, logged or returned.

func (h *handlers) needProxy() error {
	if h.Proxy == nil {
		return opErr(agent.CodeConflict, "the proxy is not running on this server")
	}
	return nil
}

func (h *handlers) certPut(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a CertPutArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := h.needProxy(); err != nil {
		return nil, err
	}
	sum, err := proxy.PutCertificate(a.Host, []byte(a.ChainPEM), []byte(a.KeyPEM))
	if err != nil {
		if errors.Is(err, proxy.ErrCertRefused) {
			return nil, opErr(agent.CodeInvalid, "%v", err)
		}
		h.Log.Warn("tls_cert_put failed", "host", a.Host)
		return nil, opErr(agent.CodeConflict, "the certificate could not be stored")
	}
	return CertPutResult{SHA256: sum}, nil
}

func (h *handlers) certDrop(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a CertDropArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := h.needProxy(); err != nil {
		return nil, err
	}
	if err := proxy.ValidName(a.Host); err != nil {
		return nil, opErr(agent.CodeInvalid, "the name is not valid")
	}
	proxy.DropCertificate(a.Host)
	return Empty{}, nil
}

func (h *handlers) certList(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var none Empty
	if err := decode(raw, &none); err != nil {
		return nil, err
	}
	if err := h.needProxy(); err != nil {
		return nil, err
	}
	res := CertListResult{Certs: []CertListed{}}
	for _, c := range proxy.ListCertificates() {
		res.Certs = append(res.Certs, CertListed{Host: c.Host, SHA256: c.SHA256, Stale: c.Stale})
	}
	return res, nil
}

func (h *handlers) certStatus(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a CertStatusArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := h.needProxy(); err != nil {
		return nil, err
	}
	if len(a.Hosts) > proxy.MaxStatusHosts {
		return nil, opErr(agent.CodeInvalid, "at most %d hosts", proxy.MaxStatusHosts)
	}
	for _, host := range a.Hosts {
		if err := proxy.ValidName(host); err != nil {
			return nil, opErr(agent.CodeInvalid, "a host is not a valid name")
		}
	}
	res := CertStatusResult{Hosts: []HostCertStatus{}}
	for _, s := range proxy.CertStatus(a.Hosts) {
		e := HostCertStatus{Host: s.Host, Source: s.Source, Present: s.Present, Trusted: s.Trusted, Issuer: s.Issuer, SHA256: s.SHA256}
		if !s.NotBefore.IsZero() {
			e.NotBefore, e.NotAfter = s.NotBefore.Format(time.RFC3339), s.NotAfter.Format(time.RFC3339)
		}
		res.Hosts = append(res.Hosts, e)
	}
	return res, nil
}
