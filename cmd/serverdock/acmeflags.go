package main

import (
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// The certificate-authority flags of plan 0006 step 8 (D9). Let's Encrypt production
// is the default and there is no other built-in CA (no ZeroSSL). A different ACME
// directory is a console flag, never a setting a token can change.

const (
	acmeDirectoryHelp = "ACME directory URL to use instead of Let's Encrypt production (https only; http is accepted for a loopback host, for tests). " +
		"Changing this after the panel domain has a certificate replaces the panel's certificate, and browsers that saw HSTS refuse an untrusted one. " +
		"With a directory other than Let's Encrypt production, every retry (after 1, 2, 2, 5, 10 ... minutes) reaches that CA; ServerDock pauses a failing name when it sees the failures"
	acmeCARootHelp = "PEM file of CA roots to trust for --acme-directory only (an absolute path to a readable file; needs --acme-directory)"
)

// hiddenFlag reports flags that exist for tests and the bench and are left out of the
// usage text.
func hiddenFlag(name string) bool { return name == "tls-issuer" }

// acmeFlags is what the three flags carry, fixed for the life of the process.
type acmeFlags struct {
	Directory  string
	CARootFile string
	Issuer     string // "" (Let's Encrypt production or the directory) or "internal"
}

// spec is the flag part of the ACME settings the control plane sends with every
// proxy_apply (the contact e-mail comes from the database).
func (a acmeFlags) spec(email string) agentops.ACMESpec {
	return agentops.ACMESpec{Directory: a.Directory, CARootFile: a.CARootFile, Issuer: a.Issuer, Email: email}
}

func hasBrace(s string) bool { return strings.ContainsAny(s, "{}") }

// validateTLSFlags checks the certificate flags and refuses braces where Caddy would
// expand them (E2): --panel-host, the data directory path, --acme-directory and
// --acme-ca-root. It runs before anything is started.
func (c serverConfig) validateTLSFlags() error {
	for _, h := range c.PanelHosts {
		if hasBrace(h) {
			return fmt.Errorf("--panel-host %q: a name cannot contain { or }", clipFlag(h))
		}
	}
	data := c.Data
	if abs, err := filepath.Abs(c.Data); err == nil {
		data = abs
	}
	if hasBrace(c.Data) || hasBrace(data) {
		return fmt.Errorf("--data %q: the data directory path cannot contain { or } (the proxy expands them in its settings)", clipFlag(c.Data))
	}
	a := c.ACME
	if hasBrace(a.Directory) {
		return fmt.Errorf("--acme-directory %q: it cannot contain { or }", clipFlag(a.Directory))
	}
	if hasBrace(a.CARootFile) {
		return fmt.Errorf("--acme-ca-root %q: it cannot contain { or }", clipFlag(a.CARootFile))
	}
	switch a.Issuer {
	case "", "internal":
	default:
		return fmt.Errorf("--tls-issuer %q: the only value is internal", clipFlag(a.Issuer))
	}
	if a.Directory != "" {
		if err := proxy.ValidateACME(proxy.ACME{Directory: a.Directory}); err != nil {
			return fmt.Errorf("--acme-directory %q: it must be an https URL (http is accepted only for a loopback host)", clipFlag(a.Directory))
		}
	}
	if a.CARootFile != "" {
		if a.Directory == "" {
			return fmt.Errorf("--acme-ca-root needs --acme-directory: the roots are trusted for that directory only")
		}
		if !filepath.IsAbs(a.CARootFile) {
			return fmt.Errorf("--acme-ca-root %q must be an absolute path", clipFlag(a.CARootFile))
		}
	}
	if a.Issuer == "internal" && (a.Directory != "" || a.CARootFile != "") {
		return fmt.Errorf("--tls-issuer internal cannot be combined with --acme-directory or --acme-ca-root")
	}
	return nil
}

// clipFlag keeps an error line short when a flag value is huge.
func clipFlag(s string) string {
	if len(s) > 80 {
		return s[:80] + "..."
	}
	return s
}

// printUsage prints the flags like flag.PrintDefaults, without the hidden ones.
func printUsage(fs *flag.FlagSet, w io.Writer) {
	fmt.Fprintf(w, "Usage of %s:\n", fs.Name())
	fs.VisitAll(func(f *flag.Flag) {
		if hiddenFlag(f.Name) {
			return
		}
		name, usage := flag.UnquoteUsage(f)
		fmt.Fprintf(w, "  -%s", f.Name)
		if name != "" {
			fmt.Fprintf(w, " %s", name)
		}
		fmt.Fprintf(w, "\n    \t%s", strings.ReplaceAll(usage, "\n", "\n    \t"))
		if f.DefValue != "" && f.DefValue != "0" && f.DefValue != "false" {
			fmt.Fprintf(w, " (default %q)", f.DefValue)
		}
		fmt.Fprintln(w)
	})
}
