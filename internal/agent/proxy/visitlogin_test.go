package proxy

import (
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/netip"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// Plan 0041, section D, rule 4: how site logins count wrong passwords for each way in.

// cheapHash is a valid hash with the fewest rounds, so that hundreds of checks stay quick.
func cheapHash(t *testing.T, pw string) string {
	t.Helper()
	salt := []byte(fmt.Sprintf("%016.16s", pw))
	key, err := pbkdf2.Key(sha256.New, pw, salt, 100_000, 32)
	if err != nil {
		t.Fatal(err)
	}
	b := base64.RawStdEncoding
	return "pbkdf2-sha256$100000$" + b.EncodeToString(salt) + "$" + b.EncodeToString(key)
}

const (
	right      = "sams password"
	otherRight = "lees password"
)

// loginSites is two apps with a login: a. and b. are marked proxied, c. is not; d. is the
// second domain of the first app.
func loginSites(t *testing.T) *time.Time {
	t.Helper()
	sam := &proxyspec.SiteRules{Logins: []proxyspec.Login{{User: "sam", Hash: cheapHash(t, right)}}}
	lee := &proxyspec.SiteRules{Logins: []proxyspec.Login{{User: "sam", Hash: cheapHash(t, otherRight)}}}
	useSites(t,
		Domain{Host: "a.example.com", Upstream: "10.0.0.2:80", Rules: sam, Proxied: true},
		Domain{Host: "d.example.com", Upstream: "10.0.0.2:80", Rules: sam, Proxied: true},
		Domain{Host: "b.example.com", Upstream: "10.0.0.3:80", Rules: lee, Proxied: true},
		Domain{Host: "c.example.com", Upstream: "10.0.0.2:80", Rules: sam})
	now := time.Now()
	loginGateNow().now = func() time.Time { return now }
	return &now
}

// signInAs asks host from peer, with claimed in CF-Connecting-IP ("" = no header).
func signInAs(t *testing.T, host, peer, claimed, pass string) int {
	t.Helper()
	w, seen := ask(t, "https://"+host+"/", func(r *http.Request) {
		r.RemoteAddr = peer
		if claimed != "" {
			r.Header.Set("CF-Connecting-IP", claimed)
		}
		r.SetBasicAuth("sam", pass)
	})
	if (seen != nil) != (w.Code == 200) {
		t.Fatalf("%d, but the app was reached: %v", w.Code, seen != nil)
	}
	return w.Code
}

func claimedAt(i int) string { return fmt.Sprintf("8.%d.%d.%d", i>>16&255, i>>8&255, i&255) }

func onDomain(name string, i int) signer {
	return signer{name: name, addr: netip.PrefixFrom(netip.MustParseAddr(claimedAt(i)), 32)}
}

func TestLoginUndeclaredCountsAsBefore(t *testing.T) {
	loginSites(t)
	g := loginGateNow()
	if c := signInAs(t, "c.example.com", cfPeer, visitor, right); c != 200 || len(g.good) != 1 || len(g.claimGood) != 0 {
		t.Fatalf("the owner: %d, %d and %d remembered", c, len(g.good), len(g.claimGood))
	}
	for range maxWrong {
		signInAs(t, "c.example.com", cfPeer, claimedAt(1), "wrong") // the header changes nothing
	}
	if c := signInAs(t, "c.example.com", cfPeer, claimedAt(2), "another guess"); c != 429 {
		t.Errorf("the shared address does not wait: %d", c)
	}
	if c := signInAs(t, "c.example.com", cfPeer, "", right); c != 200 {
		t.Errorf("the remembered password: %d", c)
	}
	if len(g.claimWrong)+len(g.sites) != 0 {
		t.Errorf("counted as a claim: %v %v", g.claimWrong, g.sites)
	}
}

func TestLoginUnknownIsNeverRemembered(t *testing.T) {
	now := loginSites(t)
	g := loginGateNow()
	if c := signInAs(t, "a.example.com", cfPeer, "", right); c != 200 || len(g.good)+len(g.claimGood) != 0 {
		t.Fatalf("%d, remembered: %d %d", c, len(g.good), len(g.claimGood))
	}
	for i := range maxNoAddr {
		if c := signInAs(t, "a.example.com", cfPeer, "", "wrong"); c != 401 {
			t.Fatalf("try %d: %d", i, c)
		}
	}
	// One count for the app, on all its domains.
	for _, host := range []string{"a.example.com", "d.example.com"} {
		if c := signInAs(t, host, cfPeer, "", right); c != 429 {
			t.Errorf("%s after %d wrong tries: %d", host, maxNoAddr, c)
		}
	}
	if c := signInAs(t, "b.example.com", cfPeer, "", otherRight); c != 200 {
		t.Errorf("another app is locked out: %d", c)
	}
	if c := signInAs(t, "a.example.com", cfPeer, visitor, right); c != 200 {
		t.Errorf("a visitor with an address: %d", c)
	}
	if c := signInAs(t, "a.example.com", pubPeer, "", right); c != 200 {
		t.Errorf("a direct visitor: %d", c)
	}
	*now = now.Add(wrongWindow)
	if c := signInAs(t, "a.example.com", cfPeer, "", right); c != 200 {
		t.Errorf("after the wait: %d", c)
	}
}

// A claim never skips a login, and never opens or closes anything for a direct visitor.
func TestLoginClaimsAreKeptApart(t *testing.T) {
	loginSites(t)
	g := loginGateNow()
	if c := signInAs(t, "a.example.com", pubPeer, "", right); c != 200 {
		t.Fatal(c)
	}
	// Claiming the signed-in direct address gives nothing that is remembered for it.
	for range maxWrong {
		signInAs(t, "a.example.com", cfPeer, "9.9.9.9", "wrong")
	}
	if c := signInAs(t, "a.example.com", cfPeer, "9.9.9.9", right); c != 429 {
		t.Errorf("a claim used what a direct address had: %d", c)
	}
	if g.blocked(netip.MustParsePrefix("9.9.9.9/32")) != 0 || len(g.wrong) != 0 {
		t.Error("claims counted against the direct address")
	}
	// Remembered for that domain and address only.
	if c := signInAs(t, "a.example.com", cfPeer, visitor, right); c != 200 || len(g.claimGood) != 1 {
		t.Fatalf("%d %d", c, len(g.claimGood))
	}
	if c := signInAs(t, "a.example.com", cfPeer, visitor, right); c != 200 || len(g.claimGood) != 1 || g.claimHeld[claim{"a.example.com", netip.MustParsePrefix(visitor + "/32")}] != 1 {
		t.Errorf("twice: %d %v", c, g.claimHeld)
	}
}

func TestLoginDomainCount(t *testing.T) {
	now := loginSites(t)
	g := loginGateNow()
	if c := signInAs(t, "a.example.com", cfPeer, visitor, right); c != 200 {
		t.Fatal(c)
	}
	// A new claimed address on every try.
	for i := range maxName {
		if c := signInAs(t, "a.example.com", cfPeer, claimedAt(i+1), "wrong"); c != 401 {
			t.Fatalf("try %d: %d", i, c)
		}
	}
	if c := signInAs(t, "a.example.com", cfPeer, claimedAt(1000), "wrong"); c != 429 {
		t.Fatalf("after %d addresses: %d", maxName, c)
	}
	if c := signInAs(t, "a.example.com", cfPeer, claimedAt(1001), right); c != 429 {
		t.Errorf("a new sign-in on the full domain: %d", c)
	}
	if c := signInAs(t, "a.example.com", cfPeer, visitor, right); c != 200 {
		t.Errorf("a remembered password on the full domain: %d", c)
	}
	for host, pass := range map[string]string{"d.example.com": right, "b.example.com": otherRight} {
		if c := signInAs(t, host, cfPeer, claimedAt(1002), pass); c != 200 {
			t.Errorf("%s is held up too: %d", host, c)
		}
	}
	if c := signInAs(t, "a.example.com", pubPeer, "", right); c != 200 {
		t.Errorf("a direct visitor: %d", c)
	}

	// A direct address that waits, then 5,000 claimed ones: neither count is lifted, and the
	// full domain adds no address.
	for range maxWrong {
		signInAs(t, "a.example.com", pubPeer, "", "wrong")
	}
	entries := len(g.claimWrong)
	for i := range 5000 {
		g.refused(onDomain("a.example.com", 2000+i))
		g.wrongTry(onDomain("a.example.com", 9000+i))
	}
	if len(g.claimWrong) != entries {
		t.Errorf("the full domain added addresses: %d, was %d", len(g.claimWrong), entries)
	}
	if c := signInAs(t, "a.example.com", cfPeer, claimedAt(30000), right); c != 429 {
		t.Errorf("the domain's count was lifted: %d", c)
	}
	if c := signInAs(t, "a.example.com", pubPeer, "", "another guess"); c != 429 {
		t.Errorf("the direct visitor's wait was lifted: %d", c)
	}

	// Guesses from the remembered address stop at maxShut, although the domain is full.
	tries := 0
	for ; tries <= maxShut && signInAs(t, "a.example.com", cfPeer, visitor, right) == 200; tries++ {
		signInAs(t, "a.example.com", cfPeer, visitor, "wrong")
	}
	if tries != maxShut {
		t.Errorf("guesses from a remembered address stopped after %d, want %d", tries, maxShut)
	}
	*now = now.Add(wrongWindow)
	if c := signInAs(t, "a.example.com", cfPeer, claimedAt(1), right); c != 200 {
		t.Errorf("after the wait: %d", c)
	}
}

// The maps stay bounded, and a count with a remembered password is never dropped to make room.
func TestLoginClaimsAreBounded(t *testing.T) {
	g := newLoginGate()
	now := time.Now()
	g.now = func() time.Time { return now }
	held := onDomain("a.example.com", 1)
	g.remember(held, [32]byte{1})
	g.wrongTry(held) // the oldest entry
	for i := range maxWrongAddrs + 500 {
		now = now.Add(time.Microsecond)
		g.wrongTry(onDomain(fmt.Sprintf("n%d.example.com", i/maxName), 10+i))
	}
	if len(g.claimWrong) != maxWrongAddrs || g.claimWrong[claim{held.name, held.addr}].n != 1 {
		t.Errorf("%d entries, the held one: %+v", len(g.claimWrong), g.claimWrong[claim{held.name, held.addr}])
	}
	for i := range maxGood + 100 {
		g.remember(onDomain("a.example.com", 100+i), [32]byte{2, byte(i >> 8), byte(i)})
	}
	n := 0
	for _, c := range g.claimHeld {
		n += c
	}
	if len(g.claimGood) != maxGood || n != maxGood || len(g.good) != 0 {
		t.Errorf("remembered %d, held %d", len(g.claimGood), n)
	}
	// Counts of names that are over go when a new one comes.
	now = now.Add(wrongWindow)
	g.wrongTry(onDomain("z.example.com", 1))
	if len(g.sites) != 1 {
		t.Errorf("%d domain counts", len(g.sites))
	}
}

// The names one wildcard serves share one count.
func TestSiteName(t *testing.T) {
	useSites(t, Domain{Host: "a.example.com", Upstream: "10.0.0.2:80"})
	for host, want := range map[string]string{
		"a.example.com": "a.example.com", "A.Example.com:8443": "a.example.com",
		"x.shop.example.com": "*.shop.example.com", "y.shop.example.com": "*.shop.example.com",
	} {
		if got := siteName(host); got != want {
			t.Errorf("%s: %s", host, got)
		}
	}
}
