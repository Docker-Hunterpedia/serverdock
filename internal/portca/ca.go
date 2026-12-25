// Package portca is the certificate authority of database access from outside (plan 0043, D)
// and the TLS that ends in front of a database. The CA is made for this install and signs
// server certificates only. Its private key stays in the data directory (ports-ca/, never in
// a state backup) and in this process: nothing here returns it, logs it or puts it into an
// error.
package portca

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"time"
)

// Dir is the CA's folder in the data directory. State backups take keys/ and pki/ only.
const Dir = "ports-ca"

const (
	file = "ca.pem" // the certificate and the key, together: a crash leaves both or neither

	caLife    = 20 * 365 * 24 * time.Hour
	leafLife  = 90 * 24 * time.Hour
	renewLeft = 30 * 24 * time.Hour // a certificate with less left is made again
	skew      = time.Hour           // a client's clock may be behind

	maxNames = 10
)

// CA is this install's authority.
type CA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte // the certificate alone
	now  func() time.Time
}

// The key is in the value: printing and logging it show the name only.
func (*CA) String() string             { return "portca.CA" }
func (*CA) GoString() string           { return "portca.CA" }
func (*CA) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "portca.CA") }
func (*CA) LogValue() slog.Value       { return slog.StringValue("portca.CA") }

// CertPEM is the certificate clients check the database with. It holds no key.
func (c *CA) CertPEM() []byte { return append([]byte(nil), c.pem...) }

// Open reads the CA of the data directory, and makes it the first time. A file that is there
// and cannot be read or understood is an error: a new CA would cut off every client that
// trusts the old one.
func Open(data string) (*CA, error) { return open(data, time.Now) }

func open(data string, now func() time.Time) (*CA, error) {
	dir := filepath.Join(data, Dir)
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("portca: %w", err)
	}
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
		return nil, errors.New("portca: ports-ca is not a folder")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("portca: %w", err)
	}
	path := filepath.Join(dir, file)
	raw, err := readPrivate(path)
	if errors.Is(err, fs.ErrNotExist) {
		if raw, err = create(dir, now()); err == nil {
			raw, err = readPrivate(path) // what is there, whoever wrote it
		}
	}
	if err != nil {
		return nil, fmt.Errorf("portca: %w", err)
	}
	c := &CA{now: now}
	for block, rest := pem.Decode(raw); block != nil; block, rest = pem.Decode(rest) {
		switch block.Type {
		case "CERTIFICATE":
			c.cert, err = x509.ParseCertificate(block.Bytes)
			c.pem = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: block.Bytes})
		case "EC PRIVATE KEY":
			c.key, err = x509.ParseECPrivateKey(block.Bytes)
		}
		if err != nil {
			// The parser's text is not passed on: it was made from the key's file.
			return nil, errors.New("portca: " + path + " is damaged")
		}
	}
	if c.cert == nil || c.key == nil || !c.key.PublicKey.Equal(c.cert.PublicKey) {
		return nil, errors.New("portca: " + path + " is damaged")
	}
	if !c.now().Before(c.cert.NotAfter) {
		return nil, errors.New("portca: the certificate authority has expired: delete " + path + " and give the clients the new certificate")
	}
	return c, nil
}

// readPrivate reads a file of ours that nobody else may read, without following a link.
func readPrivate(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New(path + " is not a file")
	}
	if st.Mode().Perm()&0o077 != 0 {
		if err := f.Chmod(0o600); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(io.LimitReader(f, 64<<10))
}

// create writes a new CA beside the place and links it there: an existing one is never
// replaced.
func create(dir string, now time.Time) ([]byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := newSerial()
	if err != nil {
		return nil, err
	}
	tpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "ServerDock database CA " + serial.Text(16)[:8], Organization: []string{"ServerDock"}},
		NotBefore:    now.Add(-skew), NotAfter: now.Add(caLife),
		IsCA: true, BasicConstraintsValid: true, MaxPathLen: 0, MaxPathLenZero: true,
		KeyUsage: x509.KeyUsageCertSign,
		// Server certificates only: a client that checks the chain's purposes refuses any
		// other kind under this CA.
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	raw := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder})...)
	tmp, err := os.CreateTemp(dir, ".ca-*") // 0600
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if _, err := tmp.Write(raw); err != nil {
		return nil, err
	}
	if err := tmp.Sync(); err != nil {
		return nil, err
	}
	if err := os.Link(tmp.Name(), filepath.Join(dir, file)); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	d, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	return raw, d.Sync()
}

func newSerial() (*big.Int, error) {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 126))
	if err != nil {
		return nil, err
	}
	return n.Add(n, new(big.Int).Lsh(big.NewInt(1), 126)), nil // always 32 hex digits
}

var nameRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)
})

// leaf is one server certificate, made again in a handshake when it runs out: no timer.
type leaf struct {
	ca    *CA
	dns   []string
	ips   []net.IP
	mu    sync.Mutex
	cert  *tls.Certificate
	until time.Time
	from  time.Time
}

// leaf checks the names a client may connect to: host names or IP addresses.
func (c *CA) leaf(names []string) (*leaf, error) {
	if len(names) == 0 || len(names) > maxNames {
		return nil, fmt.Errorf("portca: a certificate has 1 to %d names", maxNames)
	}
	l := &leaf{ca: c}
	for _, n := range names {
		if ip := net.ParseIP(n); ip != nil {
			l.ips = append(l.ips, ip)
		} else if len(n) <= 253 && nameRe().MatchString(n) {
			l.dns = append(l.dns, n)
		} else {
			return nil, errors.New("portca: a certificate name is a lowercase host name or an IP address")
		}
	}
	return l, nil
}

func (l *leaf) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.ca.now()
	// Again also when the clock went back to before the certificate began.
	if l.cert != nil && now.Before(l.until.Add(-renewLeft)) && !now.Before(l.from) {
		return l.cert, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := newSerial()
	if err != nil {
		return nil, err
	}
	from, until := now.Add(-skew), now.Add(leafLife)
	if until.After(l.ca.cert.NotAfter) {
		until = l.ca.cert.NotAfter
	}
	cn := ""
	if len(l.dns) > 0 && len(l.dns[0]) <= 64 {
		cn = l.dns[0]
	}
	tpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: cn, Organization: []string{"ServerDock"}},
		NotBefore: from, NotAfter: until, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: l.dns, IPAddresses: l.ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, l.ca.cert, &key.PublicKey, l.ca.key)
	if err != nil {
		return nil, err
	}
	l.cert, l.from, l.until = &tls.Certificate{Certificate: [][]byte{der, l.ca.cert.Raw}, PrivateKey: key}, from, until
	return l.cert, nil
}

// Exists reports whether the CA of the data directory was made.
func Exists(data string) bool {
	_, err := os.Lstat(filepath.Join(data, Dir, file))
	return !errors.Is(err, fs.ErrNotExist)
}
