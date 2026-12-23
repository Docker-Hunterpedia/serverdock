package proxyspec_test

import (
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	. "github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// Plan 0041: an app domain may be a wildcard; the panel domain and a redirect target may not.
// A block row is never sent to a certificate authority.
func TestWildcardAsAnAppDomainOnly(t *testing.T) {
	proxy.RegisterCertCheck()
	ok := TLSPart{Domains: []Domain{{Host: "*.example.com"}, {Host: "a.example.com", Block: true}}, Uploaded: []string{"*.example.com"}}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := ok.UploadedNames(nil); len(got) != 1 {
		t.Errorf("uploaded %v", got)
	}
	if prod, test, left := ok.Automated(nil); len(prod)+len(test)+len(left) != 0 {
		t.Errorf("%v %v %v", prod, test, left)
	}
	for _, bad := range []TLSPart{
		{PanelDomain: "*.example.com"},
		{Domains: []Domain{{Host: "a.example.com", Redirect: &HostRedirect{Host: "*.example.com"}}}},
		{Domains: []Domain{{Host: "*.com"}}},
		{Domains: []Domain{{Host: "a.*.example.com"}}},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("%+v was taken", bad)
		}
	}
}
