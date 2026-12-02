package proxy

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/datadir"
)

// Plan 0006 step 8: the certificate authority settings in the generated config, and
// what the real proxy does with a certificate the system does not trust.

// walkStrings calls f with every string in a decoded JSON value and the key path to it.
func walkStrings(v any, path string, f func(path, s string)) {
	switch x := v.(type) {
	case string:
		f(path, x)
	case []any:
		for _, e := range x {
			walkStrings(e, path+"[]", f)
		}
	case map[string]any:
		for k, e := range x {
			walkStrings(e, path+"."+k, f)
		}
	}
}

func decode(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// Let's Encrypt is the only built-in CA (D9). Every automation policy names its issuers
// explicitly, so Caddy's default (Let's Encrypt and ZeroSSL) never applies; a production
// name has no "ca" (certmagic's default is Let's Encrypt production) and a test name has
// the staging directory; nothing in the config mentions ZeroSSL; no internal issuer or
// pki app appears unless the hidden flag asks for it.
func TestDefaultIssuerIsLetsEncryptOnly(t *testing.T) {
	part := TLSPart{
		Domains:  []Domain{{Host: "a.example.com", Upstream: "10.0.0.2:80"}, {Host: "t.example.com", Upstream: "10.0.0.3:80", Test: true}, {Host: "u.example.com", Upstream: "10.0.0.4:80"}},
		Uploaded: []string{"u.example.com"}, PanelDomain: "panel.example.com",
	}
	b, err := BuildConfig(serverCfg(part))
	if err != nil {
		t.Fatal(err)
	}
	if low := strings.ToLower(string(b)); strings.Contains(low, "zerossl") || strings.Contains(low, "buypass") || strings.Contains(low, `"internal"`) || strings.Contains(low, `"pki"`) {
		t.Fatalf("another CA in the config: %s", b)
	}
	cfg := decode(t, b)
	pols := cfg["apps"].(map[string]any)["tls"].(map[string]any)["automation"].(map[string]any)["policies"].([]any)
	if len(pols) < 3 {
		t.Fatalf("%d policies", len(pols))
	}
	var prod, staging int
	for i, p := range pols {
		iss, _ := p.(map[string]any)["issuers"].([]any)
		if len(iss) != 1 {
			t.Fatalf("policy %d has %d explicit issuers (Caddy's default would apply): %v", i, len(iss), p)
		}
		is := iss[0].(map[string]any)
		if is["module"] != "acme" {
			t.Errorf("policy %d issuer module %v", i, is["module"])
		}
		switch ca, _ := is["ca"].(string); ca {
		case "":
			prod++
		case stagingDirectory:
			staging++
		default:
			t.Errorf("policy %d: unexpected directory %q", i, ca)
		}
	}
	if staging != 1 || prod < 2 {
		t.Errorf("%d production and %d staging issuers", prod, staging)
	}
	// With no names at all there is no automation (and so no default issuers either).
	b, _ = BuildConfig(serverCfg(TLSPart{}))
	if strings.Contains(strings.ToLower(string(b)), "zerossl") || strings.Contains(string(b), `"automation"`) {
		t.Errorf("a no-domain config has automation: %s", b)
	}
}

// A CA root file is trusted for the ACME directory only: its path appears in the config
// exactly once for every ACME issuer, under trusted_roots_pem_files, and nowhere else
// (not in a reverse_proxy transport, a TLS pool, a certificate loader or a placeholder).
func TestCARootTrustedOnlyForTheDirectory(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(root, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	part := TLSPart{
		Domains:  []Domain{{Host: "a.example.com", Upstream: "10.0.0.2:80"}, {Host: "t.example.com", Upstream: "10.0.0.3:80", Test: true}, {Host: "u.example.com", Upstream: "10.0.0.4:80"}},
		Uploaded: []string{"u.example.com"}, PanelDomain: "panel.example.com",
		ACME: ACME{Directory: "https://acme.internal-ca.example/dir", CARootFile: root},
	}
	cfg := serverCfg(part)
	b, err := BuildConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	v := decode(t, b)
	found, issuers := 0, 0
	walkStrings(v, "", func(path, s string) {
		if strings.Contains(s, root) {
			found++
			if !strings.HasSuffix(path, ".trusted_roots_pem_files[]") || !strings.Contains(path, ".issuers[]") {
				t.Errorf("the CA root is used at %s", path)
			}
		}
	})
	for _, p := range v["apps"].(map[string]any)["tls"].(map[string]any)["automation"].(map[string]any)["policies"].([]any) {
		for _, iss := range p.(map[string]any)["issuers"].([]any) {
			issuers++
			is := iss.(map[string]any)
			if is["ca"] != "https://acme.internal-ca.example/dir" {
				t.Errorf("an issuer does not use the directory: %v", is)
			}
		}
	}
	if found == 0 || found != issuers {
		t.Errorf("the root is listed %d times for %d issuers", found, issuers)
	}
	// Without a directory the root file is still only ever an issuer input.
	cfg.TLS.ACME.Directory = ""
	b, err = BuildConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	walkStrings(decode(t, b), "", func(path, s string) {
		if strings.Contains(s, root) && !strings.HasSuffix(path, ".trusted_roots_pem_files[]") {
			t.Errorf("the CA root is used at %s", path)
		}
	})
}

// A certificate the system does not trust (a private directory's, here the internal
// issuer's real one) never turns the IP panel into a redirect: the redirect and the
// sign-in refusal wait for a trusted certificate (D14).
func TestNoRedirectForUntrustedPanelCert(t *testing.T) {
	s := newSite(t, TLSPart{PanelDomain: "panel.example.com", ACME: ACME{Issuer: IssuerInternal}}, nil)
	deadline := time.Now().Add(20 * time.Second)
	issued := false
	for time.Now().Before(deadline) && !issued {
		resp, _ := s.tlsDo(t, "panel.example.com", "panel.example.com", "/", nil)
		if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
			issued = strings.Contains(resp.TLS.PeerCertificates[0].Issuer.CommonName, "Caddy Local Authority") ||
				strings.Contains(resp.TLS.PeerCertificates[0].Issuer.String(), "Caddy")
		}
		if !issued {
			time.Sleep(200 * time.Millisecond)
		}
	}
	if !issued {
		t.Fatal("the internal issuer never produced the panel domain's certificate")
	}
	port := portOfAddr(s.tlsAddr)
	for _, host := range []string{"203.0.113.9", "panel.lan.example", "[2001:db8::1]"} {
		if resp, body := s.tlsDo(t, "localhost", host, "/a?x=1", nil); resp.StatusCode != 200 || body != "control plane" {
			t.Errorf("https %s: %d %q (an untrusted certificate redirected the IP panel)", host, resp.StatusCode, body)
		}
		resp, _ := s.plainDo(t, "GET", host, "/a?x=1")
		if loc := resp.Header.Get("Location"); resp.StatusCode != 308 || !strings.HasPrefix(loc, "https://"+host+":"+port+"/") {
			t.Errorf("http %s: %d %q (it must stay on the same host)", host, resp.StatusCode, loc)
		}
	}
}

// DATA/caddy holds the ACME account key, certificates with their keys unsealed and
// certmagic's locks. It is in the secret paths, every directory is 0700 and every file
// outside locks/ is 0600; certmagic writes locks/*.lock as 0644 inside a 0700 directory
// and they hold no secret (the same exemption doctor makes, V13).
func TestCaddyStorageIsASecretPathWithPrivateModes(t *testing.T) {
	s := newSite(t, TLSPart{PanelDomain: "panel.example.com", ACME: ACME{Issuer: IssuerInternal}}, nil)
	s.apply(t, Desired{TLS: TLSPart{PanelDomain: "panel.example.com", ACME: ACME{Issuer: IssuerInternal},
		Domains: []Domain{{Host: "app.example.com", Upstream: hostPort(s.app)}}}})
	// The storage the proxy uses is the directory the secret-path list names.
	root := filepath.Join(s.cfg.DataDir, "caddy")
	if !slices.Contains(datadir.SecretPaths(), "caddy/") {
		t.Errorf("DATA/caddy/ is not a secret path: %v", datadir.SecretPaths())
	}
	deadline := time.Now().Add(20 * time.Second)
	var keys int
	for time.Now().Before(deadline) {
		keys = 0
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(p, ".key") {
				keys++
			}
			return nil
		})
		if keys >= 2 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if keys < 2 {
		t.Fatalf("%d private keys in the proxy's storage after issuance", keys)
	}
	// Stop first: a file certmagic is writing at this moment has a temporary name.
	if err := s.ap.Stop(); err != nil {
		t.Fatal(err)
	}
	var dirs, files, locks int
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil // certmagic's own write-check file, removed as we walked
		}
		if err != nil {
			return err
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		switch {
		case d.IsDir():
			dirs++
			if info.Mode().Perm() != 0o700 {
				t.Errorf("directory %s is %04o", rel, info.Mode().Perm())
			}
		case strings.HasPrefix(rel, "locks"+string(filepath.Separator)) && strings.HasSuffix(rel, ".lock"):
			locks++ // exempt: 0644 inside a 0700 directory, no secret
		default:
			files++
			if info.Mode().Perm() != 0o600 {
				t.Errorf("file %s is %04o", rel, info.Mode().Perm())
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if dirs == 0 || files < 4 {
		t.Errorf("%d directories and %d files walked: the test saw too little", dirs, files)
	}
}

// ValidateACME applies the strict e-mail of D9 as well, so the agent's decode is no
// looser than acme.set (security review L3).
func TestValidateACMERefusesALooseEmail(t *testing.T) {
	for _, bad := range []string{"a@example.org,b@example.org", "Ops <a@example.org>", "a b@example.org", "ü@example.org", "a@example.org?x=1", "a@localhost"} {
		if err := ValidateACME(ACME{Email: bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if err := ValidateACME(ACME{Email: "ops@example.org"}); err != nil {
		t.Error(err)
	}
	if err := ValidateACME(ACME{}); err != nil {
		t.Error(err)
	}
}
