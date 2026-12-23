package netdata

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A small made-up country list: two gaps, neighbours of the same country, and IPv6 ranges
// that begin inside a /64.
const madeUp = `1.0.0.0,1.0.0.255,AU
1.0.1.0,1.0.1.255,AU
1.0.4.0,1.0.7.255,CN
1.0.8.0,1.0.8.255,ZZ
2.0.0.0,2.255.255.255,DE
2001:4860::,2001:4860:0:1:ffff:ffff:ffff:ffff,US
2001:4860:0:2::5,2001:4860:0:2:ffff:ffff:ffff:ffff,FR
2001:4860:0:3::,2001:4860:0:3::ffff,SY
2001:4860:0:3::1:0,2001:4860:0:3:ffff:ffff:ffff:ffff,IT
2a00::,2a00:ffff:ffff:ffff:ffff:ffff:ffff:ffff,DE
`

func compile(t *testing.T, csv string) []byte {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.bin")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := CompileCountry(strings.NewReader(csv), f, time.Unix(1000, 0), 1); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func sha(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func send(t *testing.T, f *Files, kind string, b []byte) PutResult {
	t.Helper()
	a := PutArgs{Kind: kind, SHA256: sha(b), Size: int64(len(b))}
	res, err := f.Put(a)
	for i := 0; err == nil && !res.Done; i++ {
		if i > len(b)/PieceBytes+3 {
			t.Fatal("the transfer does not end")
		}
		a.Offset = res.Have
		a.Data = b[a.Offset:min(a.Offset+PieceBytes, a.Size)]
		res, err = f.Put(a)
	}
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func lookup(t *testing.T, f *Files, k Kind, addr string) (Answer, error) {
	t.Helper()
	return f.Lookup(k, netip.MustParseAddr(addr))
}

func TestCountryLookup(t *testing.T) {
	f := newFiles(t.TempDir())
	if _, err := lookup(t, f, Country, "2.0.0.1"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no file: %v", err)
	}
	send(t, f, "country", compile(t, madeUp))
	for addr, want := range map[string]string{
		"0.0.0.1": "", "1.0.0.0": "AU", "1.0.1.255": "AU", "1.0.2.0": "", "1.0.4.1": "CN", "1.0.8.1": "", "2.3.4.5": "DE",
		"::ffff:2.3.4.5": "DE", "3.0.0.0": "", "255.255.255.255": "",
		"2001:4860::1": "US", "2001:4860:0:1::9": "US",
		// The range begins inside the /64: that /64 keeps the country of its first address.
		"2001:4860:0:2::9": "", "2001:4860:0:3::1": "SY", "2001:4860:0:3::1:5": "SY", "2001:4860:0:4::": "",
		"2a00::1": "DE", "2a01::1": "", "::1": "",
	} {
		got, err := lookup(t, f, Country, addr)
		if err != nil || got.Country != want {
			t.Errorf("%s: %q %v, want %q", addr, got.Country, err, want)
		}
	}
}

func TestHostileCountryLists(t *testing.T) {
	for name, csv := range map[string]string{
		"empty":        "",
		"two fields":   "1.0.0.0,AU\n",
		"four fields":  "1.0.0.0,1.0.0.1,AU,x\n",
		"lower case":   "1.0.0.0,1.0.0.1,au\n",
		"backwards":    "1.0.0.9,1.0.0.1,AU\n",
		"overlap":      "1.0.0.0,1.0.0.9,AU\n1.0.0.9,1.0.1.0,DE\n",
		"out of order": "2.0.0.0,2.0.0.9,AU\n1.0.0.0,1.0.0.9,DE\n",
		"v4 after v6":  "2a00::,2a00::1,AU\n1.0.0.0,1.0.0.9,DE\n",
		"mixed":        "1.0.0.0,2a00::,AU\n",
		"mapped":       "::ffff:1.0.0.0,::ffff:1.0.0.9,AU\n",
		"zone":         "fe80::1%eth0,fe80::2,AU\n",
		"long line":    strings.Repeat("1", 4096) + "\n",
		"html":         "<html>\n",
		"blank line":   "1.0.0.0,1.0.0.1,AU\n\n",
		"quoted":       `"1.0.0.0","1.0.0.1","AU"` + "\n",
	} {
		f, _ := os.Create(filepath.Join(t.TempDir(), "c"))
		if _, err := CompileCountry(strings.NewReader(csv), f, time.Now(), 1); err == nil {
			t.Errorf("%s: accepted", name)
		}
		f.Close()
	}
	f, _ := os.Create(filepath.Join(t.TempDir(), "c"))
	defer f.Close()
	if _, err := CompileCountry(strings.NewReader(madeUp), f, time.Now(), 11); err == nil {
		t.Error("fewer rows than the minimum were accepted")
	}
}

// madeRange is one range of a generated list.
type madeRange struct {
	from, to netip.Addr
	cc       string
}

func v6(hi, lo uint64) netip.Addr {
	var b [16]byte
	for i := range 8 {
		b[i], b[8+i] = byte(hi>>(56-8*i)), byte(lo>>(56-8*i))
	}
	return netip.AddrFrom16(b)
}

// The disk lookup against the plain list, over many blocks, with ranges inside /64s.
func TestCountryAgainstAPlainList(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	ccs := []string{"DE", "US", "SY", "ZZ"}
	var list []madeRange
	for i, at := 0, uint32(100); i < 3000; i++ {
		at += uint32(r.IntN(3)) * uint32(r.IntN(500))
		end := at + uint32(r.IntN(500))
		a, b := [4]byte{byte(at >> 24), byte(at >> 16), byte(at >> 8), byte(at)}, [4]byte{byte(end >> 24), byte(end >> 16), byte(end >> 8), byte(end)}
		list = append(list, madeRange{netip.AddrFrom4(a), netip.AddrFrom4(b), ccs[r.IntN(len(ccs))]})
		at = end + 1
	}
	hi, lo := uint64(0x2a00)<<48, uint64(0)
	for range 3000 {
		from := v6(hi, lo)
		endHi := hi + uint64(r.IntN(3))
		endLo := uint64(r.IntN(4)) * (1 << 62)
		if endHi == hi && endLo < lo {
			endLo = lo
		}
		list = append(list, madeRange{from, v6(endHi, endLo), ccs[r.IntN(len(ccs))]})
		hi, lo = endHi, endLo+1
		if r.IntN(3) == 0 {
			hi, lo = hi+uint64(r.IntN(3)+1), uint64(r.IntN(2))
		}
	}
	var csv strings.Builder
	for _, m := range list {
		fmt.Fprintf(&csv, "%s,%s,%s\n", m.from, m.to, m.cc)
	}
	f := newFiles(t.TempDir())
	send(t, f, "country", compile(t, csv.String()))
	plain := func(a netip.Addr) string {
		if a.Is6() { // the country of the /64's first address
			p, _ := a.Prefix(64)
			a = p.Addr()
		}
		i, found := slices.BinarySearchFunc(list, a, func(m madeRange, a netip.Addr) int { return m.from.Compare(a) })
		if !found {
			i--
		}
		if i < 0 || list[i].to.Less(a) || list[i].cc == "ZZ" {
			return ""
		}
		return list[i].cc
	}
	db := f.data(Country).country
	for i := range 20_000 {
		m := list[r.IntN(len(list))]
		a := []netip.Addr{m.from, m.to, m.from.Prev(), m.to.Next()}[i%4]
		got, err := db.lookup(a)
		if err != nil || got != plain(a) {
			t.Fatalf("%s: %q %v, want %q", a, got, err, plain(a))
		}
	}
}

// The plan's worst case: 711,243 rows with a gap after each, all of them IPv6.
func TestCountryWorstCaseStaysUnderTheCap(t *testing.T) {
	if testing.Short() {
		t.Skip("large")
	}
	const n = 711_243
	var csv bytes.Buffer
	for i := range n {
		hi := uint64(0x2a00)<<48 + uint64(i)*2
		fmt.Fprintf(&csv, "%s,%s,DE\n", v6(hi, 0), v6(hi, ^uint64(0)))
	}
	p := filepath.Join(t.TempDir(), "c.bin")
	out, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	rows, err := CompileCountry(&csv, out, time.Now(), MinCountryRows)
	if err != nil || rows != n {
		t.Fatal(rows, err)
	}
	st, _ := os.Stat(p)
	d, _, err := open(p, Country)
	if err != nil {
		t.Fatal(err)
	}
	db := d.country
	if st.Size() > MaxCountryBytes || st.Size() != headerLen+2*n*v6Width || len(db.v6.index) != 5557 {
		t.Errorf("%d bytes, %d keys", st.Size(), len(db.v6.index))
	}
}

// DBIP_CSV=/path/dbip.csv.gz converts a real country file and reports the numbers.
func TestRealCountryFile(t *testing.T) {
	path := os.Getenv("DBIP_CSV")
	if path == "" {
		t.Skip("DBIP_CSV is not set")
	}
	gz := openGzip(t, path)
	p := filepath.Join(t.TempDir(), "c.bin")
	out, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	start := time.Now()
	rows, err := CompileCountry(gz, out, time.Now(), MinCountryRows)
	if err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	start = time.Now()
	d, _, err := open(p, Country)
	if err != nil {
		t.Fatal(err)
	}
	db := d.country
	took2 := time.Since(start)
	start = time.Now()
	const n = 10_000
	r := rand.New(rand.NewPCG(3, 4))
	for range n {
		u := r.Uint32()
		if _, err := db.lookup(netip.AddrFrom4([4]byte{byte(u >> 24), byte(u >> 16), byte(u >> 8), byte(u)})); err != nil {
			t.Fatal(err)
		}
	}
	each := time.Since(start) / n
	st, _ := os.Stat(p)
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	var ru syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	t.Logf("%d CSV rows, %d IPv4 and %d IPv6 rows, %d bytes, converted in %v, loaded in %v, %v a lookup, index %d keys, heap %d KiB, peak RSS %d KiB",
		rows, db.v4.rows, db.v6.rows, st.Size(), took, took2, each, len(db.v4.index)+len(db.v6.index), ms.HeapAlloc>>10, ru.Maxrss)
	for _, a := range []string{"8.8.8.8", "2001:4860:4860::8888"} {
		cc, err := db.lookup(netip.MustParseAddr(a))
		t.Log(a, cc, err)
	}
}

func TestPutResumesAndKeepsTheOldFile(t *testing.T) {
	dir := t.TempDir()
	f := newFiles(dir)
	old := compile(t, madeUp)
	send(t, f, "country", old)

	var csv strings.Builder
	for i := range 20_000 {
		fmt.Fprintf(&csv, "2.%d.%d.0,2.%d.%d.9,SY\n", i>>8, i&255, i>>8, i&255)
	}
	b := compile(t, csv.String())
	a := PutArgs{Kind: "country", SHA256: sha(b), Size: int64(len(b)), Data: b[:PieceBytes]}
	if res, err := f.Put(a); err != nil || res.Done || res.Have != PieceBytes {
		t.Fatal(res, err)
	}
	// Cut off here: the old file answers, and another process goes on where it was.
	if got, err := lookup(t, f, Country, "2.0.0.1"); err != nil || got.Country != "DE" {
		t.Fatal(got, err)
	}
	f2 := newFiles(dir)
	if res, err := f2.Put(PutArgs{Kind: "country", SHA256: a.SHA256, Size: a.Size}); err != nil || res.Have != PieceBytes || res.Done {
		t.Fatal("probe", res, err)
	}
	// A piece at the wrong place is not written.
	if res, err := f2.Put(a); err != nil || res.Have != PieceBytes {
		t.Fatal(res, err)
	}
	send(t, f, "country", b)
	if got, err := lookup(t, f, Country, "2.0.0.1"); err != nil || got.Country != "SY" {
		t.Fatal(got, err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.part")); len(left) != 0 {
		t.Error(left)
	}
	if st, _ := os.Stat(Path(dir, Country)); st.Mode().Perm() != 0o600 {
		t.Error(st.Mode())
	}
	if f.Hash(Country) != a.SHA256 {
		t.Error("hash")
	}
	if res, err := f.Put(PutArgs{Kind: "country", Remove: true}); err != nil || !res.Done {
		t.Fatal(res, err)
	}
	if _, err := lookup(t, f, Country, "2.0.0.1"); !errors.Is(err, ErrUnavailable) || f.Hash(Country) != "" {
		t.Error("after remove", err)
	}
}

func TestPutRefuses(t *testing.T) {
	dir := t.TempDir()
	f := newFiles(dir)
	good := compile(t, madeUp)
	send(t, f, "country", good)
	junk := []byte("not a country file")
	h := sha(junk)
	for name, a := range map[string]PutArgs{
		"kind":      {Kind: "../x", SHA256: h, Size: 1},
		"hash":      {Kind: "country", SHA256: "../../etc", Size: 1},
		"upper":     {Kind: "country", SHA256: strings.ToUpper(h), Size: 1},
		"too large": {Kind: "country", SHA256: h, Size: MaxCountryBytes + 1},
		"no size":   {Kind: "country", SHA256: h},
		"negative":  {Kind: "country", SHA256: h, Size: 5, Offset: -1},
		"past":      {Kind: "country", SHA256: h, Size: 5, Offset: 3, Data: []byte("abc")},
		"big piece": {Kind: "country", SHA256: h, Size: MaxCountryBytes, Data: make([]byte, PieceBytes+1)},
		"damaged":   {Kind: "country", SHA256: h, Size: int64(len(junk)), Data: junk},
		"wrong sum": {Kind: "country", SHA256: h, Size: int64(len(good)), Data: good},
		"not tor":   {Kind: "tor", SHA256: sha(good), Size: int64(len(good)), Data: good},
	} {
		if res, err := f.Put(a); !errors.Is(err, ErrBadPut) {
			t.Errorf("%s: %+v %v", name, res, err)
		}
	}
	if got, err := lookup(t, f, Country, "2.0.0.1"); err != nil || got.Country != "DE" {
		t.Error("the old file is gone", got, err)
	}
}

// A file that changed under the server (the hub writes this server's own) is read again.
func TestProbeTakesUpAFileWrittenBeside(t *testing.T) {
	dir := t.TempDir()
	f := newFiles(dir)
	send(t, f, "country", compile(t, madeUp))
	if got, _ := lookup(t, f, Country, "2.0.0.1"); got.Country != "DE" {
		t.Fatal(got)
	}
	next := compile(t, "2.0.0.0,2.0.0.255,SY\n")
	tmp := filepath.Join(dir, "x")
	_ = os.WriteFile(tmp, next, 0o600)
	_ = os.Rename(tmp, Path(dir, Country))
	if res, err := f.Put(PutArgs{Kind: "country", SHA256: sha(next), Size: int64(len(next))}); err != nil || !res.Done {
		t.Fatal(res, err)
	}
	if got, _ := lookup(t, f, Country, "2.0.0.1"); got.Country != "SY" {
		t.Error(got)
	}
}

// A hung disk: 8 lookups hold their places, everyone is answered within the wait.
func TestHungDisk(t *testing.T) {
	f := newFiles(t.TempDir())
	release := make(chan struct{})
	work := func() (Answer, error) { <-release; return Answer{}, nil }
	start := time.Now()
	errs := make(chan error, 40)
	for range 40 {
		go func() { _, err := f.bounded(work); errs <- err }()
	}
	for range 40 {
		if err := <-errs; !errors.Is(err, ErrUnavailable) {
			t.Fatal(err)
		}
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Error("waited", d)
	}
	if len(f.busy) != maxLookups {
		t.Error("busy", len(f.busy))
	}
	close(release)
	for deadline := time.Now().Add(time.Second); len(f.busy) != 0; {
		if time.Now().After(deadline) {
			t.Fatal("places are not given back")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestParseTorList(t *testing.T) {
	got, err := ParseTorList(strings.NewReader("# exits\n185.220.101.1\n\n2a0b:f4c0::1\n185.220.101.1\n"))
	if err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	for name, s := range map[string]string{
		"private": "10.0.0.1\n", "loopback": "127.0.0.1\n", "name": "example.com\n", "range": "185.220.101.0/24\n",
		"space": " 185.220.101.1\n", "two": "185.220.101.1 185.220.101.2\n", "mapped": "::ffff:185.220.101.1\n",
		"html": "<!doctype html>\n", "large": strings.Repeat("#aaaaaaaaaaaaaaa\n", 40_000),
		"many": manyTor(MaxTorEntries + 1),
	} {
		if _, err := ParseTorList(strings.NewReader("185.220.101.1\n" + s)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func manyTor(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "45.%d.%d.%d\n", i>>16, i>>8&255, i&255)
	}
	return b.String()
}

func TestTorLookupAndAge(t *testing.T) {
	f := newFiles(t.TempDir())
	addrs, err := ParseTorList(strings.NewReader("185.220.101.1\n2a0b:f4c0::1\n"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	f.now = func() time.Time { return now }
	send(t, f, "tor", EncodeTor(addrs, now))
	for a, want := range map[string]bool{"185.220.101.1": true, "::ffff:185.220.101.1": true, "2a0b:f4c0::1": true, "185.220.101.2": false} {
		if got, err := lookup(t, f, Tor, a); err != nil || got.Listed != want {
			t.Errorf("%s: %+v %v", a, got, err)
		}
	}
	now = now.Add(TorMaxAge + time.Second)
	if _, err := lookup(t, f, Tor, "185.220.101.1"); !errors.Is(err, ErrUnavailable) {
		t.Error("an old list is applied", err)
	}
	f.Release(Tor)
	b := EncodeTor(addrs, now)
	b[len(b)-1]++ // still a list
	b[torHeaderLen] = 0xff
	if _, err := parseTor(b); err == nil {
		t.Error("an unsorted or non-public list was accepted")
	}
}

func TestRanges(t *testing.T) {
	p := func(s ...string) (out []netip.Prefix) {
		for _, x := range s {
			out = append(out, netip.MustParsePrefix(x))
		}
		return out
	}
	b, err := EncodeRanges(p("3.0.0.0/24", "3.0.1.0/24", "3.0.0.128/25", "5.0.0.1/32", "255.255.255.0/24", "2600:1f00::/40", "2600:1f00:100::/64", "2a00::5/128", "ffff::/16"))
	if err != nil {
		t.Fatal(err)
	}
	list := string(b)
	if n4, n6, err := rangeCounts(list); n4 != 3 || n6 != 3 || err != nil {
		t.Fatal(n4, n6, err)
	}
	for a, want := range map[string]bool{
		"2.255.255.255": false, "3.0.0.0": true, "3.0.1.255": true, "3.0.2.0": false, "5.0.0.1": true, "5.0.0.2": false, "255.255.255.255": true,
		"2600:1f00::1": true, "2600:1f00:ff:ffff::": true, "2600:1f00:100::9": true, "2600:1f00:100:1::": false, "2a00::9": true, "ffff::1": true, "::1": false,
	} {
		if got := inRanges(list, netip.MustParseAddr(a)); got != want {
			t.Errorf("%s: %v", a, got)
		}
	}
	for _, bad := range []string{"", "SDR1", list[:len(list)-1], "XXXX" + list[4:]} {
		if inRanges(bad, netip.MustParseAddr("3.0.0.1")) {
			t.Error("a broken list matched")
		}
	}
}

// The release carries Google's ranges only; everything else says "not downloaded" until it is.
func TestSearchAndHosting(t *testing.T) {
	if _, _, err := decodeSpans(searchList); err != nil || emptyList(searchList) {
		t.Fatal("the embedded list", err)
	}
	f := newFiles(t.TempDir())
	google, bingbot, aws, other := "66.249.66.1", "157.55.39.1", "3.5.140.1", "9.9.9.9"
	if got, err := lookup(t, f, Search, google); err != nil || !got.Listed {
		t.Error("Google", got, err)
	}
	for _, c := range []struct {
		k Kind
		a string
	}{{Search, bingbot}, {Hosting, aws}, {Hosting, other}, {Country, other}, {Tor, other}} {
		got, err := lookup(t, f, c.k, c.a)
		if !errors.Is(err, ErrNotDownloaded) || !errors.Is(err, ErrUnavailable) || got != (Answer{}) {
			t.Error("without a file", c.k, c.a, got, err)
		}
	}
	list := func(p ...string) []byte {
		var x []netip.Prefix
		for _, s := range p {
			x = append(x, netip.MustParsePrefix(s))
		}
		b, err := EncodeRanges(x)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	// Bing's address is a hosting one too (it is at Azure and others): Search answers first.
	b, err := EncodeDownloaded(list("3.5.140.0/22", "157.55.0.0/16"), list("157.55.39.0/24"))
	if err != nil {
		t.Fatal(err)
	}
	send(t, f, "hosting", b)
	for _, c := range []struct {
		k    Kind
		a    string
		want bool
	}{{Search, bingbot, true}, {Search, google, true}, {Search, aws, false}, {Hosting, bingbot, true}, {Hosting, aws, true}, {Hosting, other, false}} {
		if got, err := lookup(t, f, c.k, c.a); err != nil || got.Listed != c.want {
			t.Error(c.k, c.a, got, err)
		}
	}
	// A source that was never downloaded stays "not downloaded".
	only, err := EncodeDownloaded(list("3.5.140.0/22"), list())
	if err != nil {
		t.Fatal(err)
	}
	send(t, f, "hosting", only)
	if _, err := lookup(t, f, Search, bingbot); !errors.Is(err, ErrNotDownloaded) {
		t.Error(err)
	}
	for name, bad := range map[string][]byte{
		"short":   only[:len(only)-1],
		"magic":   append([]byte("XXXXX"), only[5:]...),
		"length":  append(append([]byte(downloadedMagic), 0xff, 0xff, 0xff, 0xff), only[9:]...),
		"private": append(append([]byte(downloadedMagic), 0, 0, 0, 20), append(list("10.0.0.0/8"), list()...)...),
	} {
		if _, err := parseDownloaded(bad); err == nil {
			t.Error(name, "accepted")
		}
	}
	var many []netip.Prefix
	for i := range 20_000 {
		many = append(many, netip.PrefixFrom(netip.AddrFrom4([4]byte{45, byte(i >> 7), byte(i << 1), 0}), 32))
	}
	large, _ := EncodeRanges(many)
	if _, err := EncodeDownloaded(large, list()); err == nil {
		t.Error("more than 150 KiB was accepted")
	}
	if Shared("x") != Shared("x") {
		t.Error("two Files for one directory")
	}
}

func TestSourceParsers(t *testing.T) {
	type parser = func(io.Reader, int64) ([]netip.Prefix, error)
	for name, c := range map[string]struct {
		p    parser
		in   string
		want int
	}{
		"list":            {ParsePrefixList, `{"syncToken":"1","prefixes":[{"ipv4Prefix":"8.8.4.0/24"},{"ipv6Prefix":"2600::/32"}]}`, 2},
		"list private":    {ParsePrefixList, `{"prefixes":[{"ipv4Prefix":"10.0.0.0/8"}]}`, 0},
		"list everything": {ParsePrefixList, `{"prefixes":[{"ipv4Prefix":"0.0.0.0/0"}]}`, 0},
		"list host bits":  {ParsePrefixList, `{"prefixes":[{"ipv4Prefix":"8.8.4.1/24"}]}`, 0},
		"list wrong kind": {ParsePrefixList, `{"prefixes":[{"ipv4Prefix":"2600::/32"}]}`, 0},
		"list one bad":    {ParsePrefixList, `{"prefixes":[{"ipv4Prefix":"8.8.4.0/24"},{}]}`, 0},
		"list trailing":   {ParsePrefixList, `{"prefixes":[{"ipv4Prefix":"8.8.4.0/24"}]}x`, 0},
		"list cut":        {ParsePrefixList, `{"prefixes":[{"ipv4Prefix":"8.8.4.0/24"}`, 0},
		"list not array":  {ParsePrefixList, `{"prefixes":{}}`, 0},
		"list array":      {ParsePrefixList, `[]`, 0},
		"list html":       {ParsePrefixList, `<html>`, 0},
		"aws":             {ParseAWS, `{"prefixes":[{"ip_prefix":"3.0.0.0/15","service":"EC2"},{"ip_prefix":"10.0.0.0/8","service":"S3"}],"ipv6_prefixes":[{"ipv6_prefix":"2600:1f00::/40","service":"EC2"}]}`, 2},
		"oracle":          {ParseOracle, `{"regions":[{"region":"x","cidrs":[{"cidr":"40.233.0.0/19"}]}]}`, 1},
	} {
		got, err := c.p(strings.NewReader(c.in), 1<<20)
		if len(got) != c.want || (err == nil) != (c.want > 0) {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	in := `{"prefixes":[{"ipv4Prefix":"8.8.4.0/24"}]}`
	if _, err := ParsePrefixList(strings.NewReader(in), int64(len(in))-1); err == nil || !strings.Contains(err.Error(), "larger") {
		t.Error("cap", err)
	}

}

// NETDATA_SRC=/dir with the saved files converts the real lists and reports the numbers.
func TestRealLists(t *testing.T) {
	dir := os.Getenv("NETDATA_SRC")
	if dir == "" {
		t.Skip("NETDATA_SRC is not set")
	}
	var lists [][]byte
	var bing []byte
	for _, c := range []struct {
		file string
		p    func(io.Reader, int64) ([]netip.Prefix, error)
		lim  Limits
	}{{"aws.json", ParseAWS, LimitsAWS}, {"gcloud.json", ParsePrefixList, LimitsGoogleCloud}, {"oracle.json", ParseOracle, LimitsOracle}, {"bingbot.json", ParsePrefixList, LimitsBing}} {
		f, err := os.Open(filepath.Join(dir, c.file))
		if err != nil {
			t.Fatal(err)
		}
		p, err := c.p(f, c.lim.Download)
		f.Close()
		if err != nil {
			t.Fatal(c.file, err)
		}
		l, n, err := c.lim.Encode(p)
		if err != nil {
			t.Fatal(c.file, err)
		}
		if c.file == "bingbot.json" {
			bing = l
		} else {
			lists = append(lists, l)
		}
		t.Logf("%s: %d prefixes, %d ranges, %d bytes", c.file, len(p), n, len(l))
	}
	h, err := MergeRanges(lists...)
	if err != nil {
		t.Fatal(err)
	}
	b, err := EncodeDownloaded(h, bing)
	if err != nil {
		t.Fatal(err)
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	var ru syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	t.Logf("the file: %d bytes; allocated in all %d KiB, heap from the system %d KiB, peak RSS %d KiB", len(b), ms.TotalAlloc>>10, ms.HeapSys>>10, ru.Maxrss)
}

func FuzzCompileCountry(f *testing.F) {
	f.Add(madeUp)
	f.Add("::,ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff,AA\n")
	f.Add("0.0.0.0,255.255.255.255,AA\n::,::,BB\n")
	f.Fuzz(func(t *testing.T, csv string) {
		p := filepath.Join(t.TempDir(), "c")
		out, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		defer out.Close()
		if _, err := CompileCountry(strings.NewReader(csv), out, time.Unix(1, 0), 1); err != nil {
			return
		}
		d, _, err := open(p, Country)
		if err != nil {
			t.Fatalf("what was written is refused: %v", err)
		}
		db := d.country
		for _, a := range []string{"0.0.0.0", "255.255.255.255", "::", "ffff:ffff:ffff:ffff::"} {
			if _, err := db.lookup(netip.MustParseAddr(a)); err != nil {
				t.Fatal(a, err)
			}
		}
	})
}

func FuzzStoredAndListParsers(f *testing.F) {
	f.Add([]byte("185.220.101.1\n"))
	f.Add(EncodeTor([]netip.Addr{netip.MustParseAddr("185.220.101.1")}, time.Unix(1, 0)))
	f.Add([]byte(`{"prefixes":[{"ipv4Prefix":"8.8.4.0/24"}]}`))
	f.Add([]byte("SDR1\x00\x00\x00\x01\x00\x00\x00\x00abcdefgh"))
	f.Fuzz(func(t *testing.T, b []byte) {
		if a, err := ParseTorList(bytes.NewReader(b)); err == nil && len(a) > 0 {
			if _, err := parseTor(EncodeTor(a, time.Unix(1, 0))); err != nil {
				t.Fatal(err)
			}
		}
		_, _ = parseTor(b)
		inRanges(string(b), netip.MustParseAddr("8.8.8.8"))
		inRanges(string(b), netip.MustParseAddr("2600::1"))
		_, _ = parseDownloaded(b)
		_, _ = ParseAWS(bytes.NewReader(b), 1<<20)
		_, _ = ParseOracle(bytes.NewReader(b), 1<<20)
		if p, err := ParsePrefixList(bytes.NewReader(b), 1<<20); err == nil {
			if _, err := EncodeRanges(p); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// A published list may not reach into special space, cover the internet or pass on copies.
func TestAListCannotCoverTheInternet(t *testing.T) {
	// Each end of these is public; what lies between is not.
	for _, p := range []string{"100.0.0.0/8", "172.0.0.0/8", "192.0.0.0/8", "2000::/3"} {
		in := `{"prefixes":[{"ipv4Prefix":"` + p + `"}]}`
		if strings.Contains(p, ":") {
			in = `{"prefixes":[{"ipv6Prefix":"` + p + `"}]}`
		}
		if _, err := ParsePrefixList(strings.NewReader(in), 1<<20); err == nil {
			t.Error(p, "accepted")
		}
	}
	// A stored list is held to the same.
	wide := encodeSpans([]span{{0x64000000, 0x64ffffff}}, nil) // 100.0.0.0/8
	if _, err := MergeRanges(wide); err == nil {
		t.Error("a stored list over private space was accepted")
	}
	enc := func(l Limits, p ...string) error {
		var x []netip.Prefix
		for _, s := range p {
			x = append(x, netip.MustParsePrefix(s))
		}
		_, _, err := l.Encode(x)
		return err
	}
	one := Limits{Min: 1, List: 4 << 10, V4: 512, V6: 2}
	for name, err := range map[string]error{
		"addresses":  enc(one, "8.0.0.0/22"),
		"sum":        enc(one, "8.0.0.0/24", "8.0.2.0/24", "8.0.4.0/24"),
		"networks":   enc(one, "2600::/62"),
		"bing":       enc(Limits{Min: 1, V4: LimitsBing.V4}, "8.0.0.0/8"),
		"size":       enc(Limits{Min: 1, List: 20, V4: 512}, "8.0.0.0/32", "8.0.0.2/32"),
		"duplicates": enc(Limits{Min: 2, V4: 512}, "8.0.0.0/24", "8.0.0.0/24", "8.0.0.0/25"),
	} {
		if err == nil {
			t.Error(name, "accepted")
		}
	}
	if err := enc(one, "8.0.0.0/24", "8.0.2.0/24", "2600::/63"); err != nil {
		t.Error(err)
	}
	// The server's file: Bing's block is tight there too.
	bing := encodeSpans([]span{{0x08000000, 0x08ffffff}}, nil)
	b, err := EncodeDownloaded(encodeSpans(nil, nil), bing)
	if err == nil {
		_, err = parseDownloaded(b)
	}
	if err == nil {
		t.Error("a server took a Bing list of a /8")
	}
}

// Country data: a private address has no country, and the minimum counts merged ranges.
func TestCountrySpecialSpaceAndMerging(t *testing.T) {
	f := newFiles(t.TempDir())
	send(t, f, "country", compile(t, "8.0.0.0,11.255.255.255,DE\n"))
	if got, err := lookup(t, f, Country, "10.1.2.3"); err != nil || got.Country != "" {
		t.Error(got, err)
	}
	if got, err := lookup(t, f, Country, "9.1.2.3"); err != nil || got.Country != "DE" {
		t.Error(got, err)
	}
	out, _ := os.Create(filepath.Join(t.TempDir(), "c"))
	defer out.Close()
	csv := "1.0.0.0,1.0.0.0,DE\n1.0.0.1,1.0.0.1,DE\n1.0.0.2,1.0.0.2,DE\n"
	if _, err := CompileCountry(strings.NewReader(csv), out, time.Now(), 2); err == nil {
		t.Error("three rows that are one range passed a minimum of two")
	}
}

// An agent stopped between the last piece and the rename goes on by itself.
func TestPutRecoversACompletePart(t *testing.T) {
	good := compile(t, madeUp)
	for name, part := range map[string][]byte{
		"complete": good,
		"damaged":  append([]byte("x"), good[1:]...),
		"longer":   append(append([]byte{}, good...), 'x'),
	} {
		dir := t.TempDir()
		p := filepath.Join(dir, "country."+sha(good)+".part")
		if err := os.WriteFile(p, part, 0o600); err != nil {
			t.Fatal(err)
		}
		f := newFiles(dir)
		res, err := f.Put(PutArgs{Kind: "country", SHA256: sha(good), Size: int64(len(good))})
		if err != nil || res.Done != (name == "complete") || (!res.Done && res.Have != 0) {
			t.Fatal(name, res, err)
		}
		send(t, f, "country", good)
		if f.Hash(Country) != sha(good) {
			t.Error(name, "not in force")
		}
	}
}

func TestPutRefusesAFullDisk(t *testing.T) {
	dir := t.TempDir()
	f := newFiles(dir)
	b := compile(t, madeUp)
	free := uint64(2*len(b)) + freeReserve - 1
	f.free = func(string) (uint64, bool) { return free, true }
	a := PutArgs{Kind: "country", SHA256: sha(b), Size: int64(len(b)), Data: b}
	if _, err := f.Put(a); !errors.Is(err, syscall.ENOSPC) {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*")); len(left) != 0 {
		t.Error("written:", left)
	}
	free++
	if res, err := f.Put(a); err != nil || !res.Done {
		t.Fatal(res, err)
	}
	if n, ok := freeSpace(dir); !ok || n == 0 {
		t.Error("the real disk cannot be asked", n, ok)
	}
}

// guard_read asks for the hash often: the file is read once, and a new file is noticed.
func TestHashIsCached(t *testing.T) {
	dir := t.TempDir()
	f := newFiles(dir)
	b := compile(t, madeUp)
	send(t, f, "country", b)
	if f.Hash(Country) != sha(b) {
		t.Fatal("hash")
	}
	// Changed in place with the old size and time, which no writer of ours does: not read again.
	p := Path(dir, Country)
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, make([]byte, len(b)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	if f.Hash(Country) != sha(b) {
		t.Error("the file was read again")
	}
	next := compile(t, "2.0.0.0,2.0.0.255,SY\n")
	send(t, f, "country", next)
	if f.Hash(Country) != sha(next) {
		t.Error("the new file was not noticed")
	}
}

// The server holds its file to the hosting caps, and AWS's cap is the one written down.
func TestHostingCaps(t *testing.T) {
	eights := func(n int) []netip.Prefix {
		var out []netip.Prefix
		for _, b := range []byte{3, 4, 8, 9, 11, 12, 13, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 28, 29, 30, 32, 33, 34}[:n] {
			out = append(out, netip.PrefixFrom(netip.AddrFrom4([4]byte{b, 0, 0, 0}), 8))
		}
		return out
	}
	if _, _, err := LimitsAWS.Encode(append(eights(16), netip.MustParsePrefix("44.0.0.0/24"))); err == nil {
		t.Error("AWS took more than 2^28 addresses")
	}
	l := LimitsAWS
	l.Min = 1
	if _, _, err := l.Encode(eights(16)); err != nil {
		t.Error("2^28 is within the cap", err)
	}
	// 25 /8 are more than the three hosting caps together.
	wide, err := EncodeRanges(eights(25))
	if err != nil {
		t.Fatal(err)
	}
	none, _ := EncodeRanges(nil)
	b, err := EncodeDownloaded(wide, none)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseDownloaded(b); err == nil {
		t.Error("a server took more hosting addresses than the caps allow")
	}
}
