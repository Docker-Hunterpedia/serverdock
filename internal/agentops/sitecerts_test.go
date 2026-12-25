package agentops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

type fakeSiteCerts struct {
	err error
	has string
}

func (f fakeSiteCerts) Has(host string) bool           { return host == f.has }
func (f fakeSiteCerts) Request(string) (string, error) { return "csr", f.err }
func (f fakeSiteCerts) Install(string, string) error   { return f.err }

func TestSiteCertOpsAndCapability(t *testing.T) {
	for _, c := range []struct {
		name   string
		certs  SiteCerts
		on     bool
		served bool
		listed bool
	}{
		{"worker agent", nil, false, false, false},
		{"proxy off", fakeSiteCerts{}, false, true, false},
		{"edge", fakeSiteCerts{}, true, true, true},
	} {
		h := &handlers{Deps: Deps{SiteCerts: c.certs, ProxyFacts: ProxyFacts{On: c.on}}}
		if got := len(h.siteCertOps()) == 2; got != c.served {
			t.Errorf("%s: served %v", c.name, got)
		}
		if got := slices.Contains(h.siteCertCaps(), agent.CapSiteCerts); got != c.listed {
			t.Errorf("%s: listed %v", c.name, got)
		}
	}

	raw := json.RawMessage(`{"host":"app.example.com","chain":"x"}`)
	for want, err := range map[string]error{
		"bad chain":            fmt.Errorf("%w: bad chain", proxyspec.ErrCertRefused),
		"could not be written": errors.New("open /secret/path: denied"),
	} {
		h := &handlers{Deps: Deps{SiteCerts: fakeSiteCerts{err: err}, Log: slog.New(slog.DiscardHandler)}}
		_, got := h.siteCertInstall(context.Background(), raw, nil)
		if got == nil || !strings.Contains(got.Error(), want) || strings.Contains(got.Error(), "/secret/path") {
			t.Errorf("%s: %v", want, got)
		}
	}
}

// An enrolled agent takes an uploaded name only when it holds that certificate itself.
func TestRemoteApplyUploadedNames(t *testing.T) {
	h := &handlers{Deps: Deps{Remote: true, SiteCerts: fakeSiteCerts{has: "mine.example.com"}, Log: slog.New(slog.DiscardHandler)}}
	refused := func(body string) bool {
		_, err := h.proxyApply(context.Background(), json.RawMessage(body), nil)
		return IsCode(err, agent.CodePolicy)
	}
	if refused(`{"uploaded":["mine.example.com"]}`) {
		t.Error("its own certificate's name was refused")
	}
	// One it holds none for does not stop the list: it becomes a block row and is reported.
	a := ApplyArgs{Uploaded: []string{"mine.example.com", "lost.example.com"},
		Domains: []DomainSpec{{Host: "mine.example.com"}, {Host: "lost.example.com", Upstream: "10.200.0.2:80"}}}
	gone := h.withoutCert(&a)
	if !slices.Equal(gone, []string{"lost.example.com"}) || !slices.Equal(a.Uploaded, []string{"mine.example.com"}) ||
		a.Domains[1] != (DomainSpec{Host: "lost.example.com", Block: true}) || a.Domains[0].Block {
		t.Errorf("%v %+v", gone, a)
	}
	// A server that can hold none takes no uploaded name at all.
	h.SiteCerts = nil
	if !refused(`{"uploaded":["mine.example.com"]}`) {
		t.Error("a server with no certificates of its own took an uploaded name")
	}
}
