package databases

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"
)

// myServerCert is a certificate as MySQL makes its own: from an authority of its own, and
// with no name in it.
func myServerCert(t *testing.T) (authority string, cert tls.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "authority"}, IsCA: true, BasicConstraintsValid: true, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour)}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "server"}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &leafKey.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})), tls.Certificate{Certificate: [][]byte{der}, PrivateKey: leafKey}
}

// fakeMySQL answers one sign-in with answers, one for each packet of the client after its
// request for TLS. got receives those packets and is closed with the connection.
func fakeMySQL(t *testing.T, cert tls.Certificate, answers ...string) (client net.Conn, got chan string) {
	t.Helper()
	all := [][]string{}
	for _, a := range answers {
		all = append(all, []string{a})
	}
	return fakeMySQLPackets(t, cert, all...)
}

// fakeMySQLPackets is fakeMySQL where an answer is several packets.
func fakeMySQLPackets(t *testing.T, cert tls.Certificate, answers ...[]string) (client net.Conn, got chan string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	got = make(chan string, 8)
	go func() {
		defer close(got)
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		if mySend(c, 0, []byte("\x0a9.7.4\x00")) != nil {
			return
		}
		if _, err := io.ReadFull(c, make([]byte, 36)); err != nil {
			return
		}
		s := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}})
		for _, packets := range answers {
			p, seq, err := myPacket(s)
			if err != nil {
				return
			}
			got <- string(p)
			for i, answer := range packets {
				if mySend(s, seq+1+byte(i), []byte(answer)) != nil {
					return
				}
			}
		}
	}()
	client, err = (&net.Dialer{}).DialContext(context.Background(), "tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	_ = client.SetDeadline(time.Now().Add(10 * time.Second))
	return client, got
}

// The three answers MySQL has to a sign-in, and a server without the database's authority.
func TestMySQLSignInAnswers(t *testing.T) {
	const denied = "\xff\x15\x04#28000Access denied"
	const notLoaded = "\xff\xf4\x05#HY000Plugin 'mysql_native_password' is not loaded"
	authority, cert := myServerCert(t)
	for name, c := range map[string]struct {
		answers []string
		want    error
		second  string // the client's second packet
	}{
		"refused":          {[]string{denied}, nil, ""},
		"sha256, refused":  {[]string{"\xfesha256_password\x00012345678901234567890", denied}, nil, "secret-word\x00"},
		"sha256, let in":   {[]string{"\xfesha256_password\x00012345678901234567890", "\x00\x00\x00"}, ErrNotRefused, "secret-word\x00"},
		"full sign-in":     {[]string{"\x01\x04", denied}, nil, "secret-word\x00"},
		"plugin not there": {[]string{notLoaded}, errUnclear, ""},
	} {
		client, got := fakeMySQL(t, cert, c.answers...)
		err := myMustRefuse(client, authority, "app", "secret-word")
		if c.want == nil && err != nil || c.want != nil && !errors.Is(err, c.want) {
			t.Error(name, err)
		}
		client.Close()
		var sent []string
		for p := range got {
			sent = append(sent, p)
		}
		if c.second != "" && (len(sent) != 2 || sent[1] != c.second) {
			t.Errorf("%s: sent %q", name, sent)
		}
	}
	// Another container at the address: it holds no key of this authority, and gets nothing.
	_, other := myServerCert(t)
	client, got := fakeMySQL(t, other, denied)
	if _, _, err := mySignIn(client, authority, "root", "secret-word"); !errors.Is(err, errUnclear) {
		t.Error("another certificate:", err)
	}
	if p, ok := <-got; ok {
		t.Errorf("it was sent %q", p)
	}
}

// The list of accounts: none without a password opens, one does not, and a list that
// cannot be read keeps it closed.
func TestMySQLAccountList(t *testing.T) {
	const ok, denied = "\x00\x00\x00", "\xff\x15\x04#28000Access denied"
	authority, cert := myServerCert(t)
	row := func(n string) []string {
		return []string{"\x01", "a column", "\xfe\x00\x00", "\x01" + n, "\xfe\x00\x00"}
	}
	for name, c := range map[string]struct {
		root, answer []string
		want         error
	}{
		"none":          {[]string{ok}, row("0"), nil},
		"one":           {[]string{ok}, row("1"), ErrNotRefused},
		"an error":      {[]string{ok}, []string{"\xff\x7a\x04#42000denied"}, errNoList},
		"root kept out": {[]string{denied}, nil, errNoList},
	} {
		app, _ := fakeMySQL(t, cert, ok)
		root, got := fakeMySQLPackets(t, cert, c.root, c.answer)
		err := mysqlAccounts(app, Access{User: "app", Password: "secret-word", RootPassword: "root-word", Authority: authority}, "",
			func() (net.Conn, error) { return root, nil })
		if c.want == nil && err != nil || c.want != nil && !errors.Is(err, c.want) {
			t.Error(name, err)
		}
		root.Close()
		var sent []string
		for p := range got {
			sent = append(sent, p)
		}
		if c.answer != nil && (len(sent) != 2 || sent[1] != "\x03"+myOpenAccounts) {
			t.Errorf("%s: sent %q", name, sent)
		}
	}
	// Accounts nobody outside can use do not count.
	for _, filter := range []string{"COALESCE(authentication_string, '') = ''", "account_locked <> 'Y'", "host NOT IN ('localhost', '127.0.0.1', '::1')"} {
		if !strings.Contains(myOpenAccounts, filter) {
			t.Error("the list is not narrowed by", filter)
		}
	}
}
