package proxy

import (
	"strings"
	"sync"

	"github.com/caddyserver/certmagic"

	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// The data types and checks of the desired state live in internal/proxyspec (no Caddy);
// these are the names this package and its callers use.

const (
	MaxDomains      = proxyspec.MaxDomains
	IssuerInternal  = proxyspec.IssuerInternal
	MaxStatusHosts  = proxyspec.MaxStatusHosts
	BodyNotRunning  = proxyspec.BodyNotRunning
	BodyMaintenance = proxyspec.BodyMaintenance
	SourceUpload    = proxyspec.SourceUpload
	SourceManaged   = proxyspec.SourceManaged
	SourceNone      = proxyspec.SourceNone
)

type (
	Domain       = proxyspec.Domain
	ACME         = proxyspec.ACME
	TLSPart      = proxyspec.TLSPart
	AppRoute     = proxyspec.AppRoute
	Static       = proxyspec.Static
	Desired      = proxyspec.Desired
	Result       = proxyspec.Result
	HostStatus   = proxyspec.HostStatus
	HostRedirect = proxyspec.HostRedirect
	UploadedCert = proxyspec.UploadedCert
)

var (
	ErrNotStarted  = proxyspec.ErrNotStarted
	ErrBadDesired  = proxyspec.ErrBadDesired
	ErrCertRefused = proxyspec.ErrCertRefused
)

// RegisterCertCheck gives proxyspec.ValidName certmagic's rule for a name that can get a public
// certificate. It is wiring, called by the program's main, runServer and NewApplier (no init(): the agent
// links this package and nothing may run at load). Until it is called ValidName fails closed.
// Only the first call writes: a later one (NewApplier's) never races a reader of the check.
func RegisterCertCheck() {
	registerCertCheck.Do(func() { proxyspec.SetPublicCertCheck(certmagic.SubjectQualifiesForPublicCert) })
}

var registerCertCheck sync.Once

// ValidName is the check every domain name sent to the proxy passes (proxyspec.ValidName).
func ValidName(s string) error { return proxyspec.ValidName(s) }

// ValidateACME checks the ACME settings the agent accepts (proxyspec.ValidateACME).
func ValidateACME(a ACME) error { return proxyspec.ValidateACME(a) }

// NotRunning is the page for an app with no running container.
func NotRunning() *Static { return proxyspec.NotRunning() }

// Maintenance is the page served during a stop-first gap.
func Maintenance() *Static { return proxyspec.Maintenance() }

func noBraces(s string) bool { return !strings.ContainsAny(s, "{}") }

// The certificate half of the ops' proxy interface (agentops.CertAdmin): the Applier is
// the handle the ops hold, and the certificate state is the process's own.

// CertPut stores an uploaded certificate (PutCertificate).
func (*Applier) CertPut(host string, chainPEM, keyPEM []byte) (string, error) {
	return PutCertificate(host, chainPEM, keyPEM)
}

// CertDrop forgets an uploaded certificate.
func (*Applier) CertDrop(host string) { DropCertificate(host) }

// CertList lists the uploaded certificates.
func (*Applier) CertList() []UploadedCert { return ListCertificates() }

// CertStatus reads the certificate state of the named hosts.
func (*Applier) CertStatus(hosts []string) []HostStatus { return CertStatus(hosts) }
