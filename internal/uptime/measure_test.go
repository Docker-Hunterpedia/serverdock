package uptime

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/probe"
)

// The measuring gate of plan 0063 (S2): 50 checks of one minute on a small server may cost
// 1 % of one processor on average and 3 MB of memory. It runs only when asked, in real
// time, and the addresses are served by another process, so their cost is not counted:
//
//	SD_MEASURE_UPTIME=60m SD_MEASURE_NAME=bench.test go test -run TestMeasureUptime -timeout 3h ./internal/uptime
//
// SD_MEASURE_NAME is a name that resolves to a private address of this machine.
func TestMeasureUptime(t *testing.T) {
	if dir := os.Getenv("SD_MEASURE_SERVE"); dir != "" {
		serveMeasure(t, dir)
		return
	}
	span, err := time.ParseDuration(os.Getenv("SD_MEASURE_UPTIME"))
	if err != nil {
		t.Skip("set SD_MEASURE_UPTIME to how long to measure")
	}
	host := os.Getenv("SD_MEASURE_NAME")
	dir := t.TempDir()
	// An RSA certificate, as most sites have, under a test authority.
	caKey, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "measure ca"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(48 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), DNSNames: []string{host}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(40 * 24 * time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalPKCS8PrivateKey(key)
	chain := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})...)
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(dir, "cert.pem"), chain, 0o600))
	must(os.WriteFile(filepath.Join(dir, "key.pem"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600))
	child := exec.Command(os.Args[0], "-test.run=^TestMeasureUptime$", "-test.timeout=0")
	child.Env = append(os.Environ(), "SD_MEASURE_SERVE="+dir, "SD_MEASURE_NAME="+host)
	child.Stderr = os.Stderr
	must(child.Start())
	defer func() { _ = child.Process.Kill(); _ = child.Wait() }()
	time.Sleep(time.Second)

	e := newEnv(t)
	e.k.Close(context.Background())
	prober := probe.Prober{Rule: func(context.Context) (netpolicy.ProbeRule, bool) {
		// What probe_run reads for each call, but the Docker network list.
		_, err1 := policy.HostInterfaceAddrs()
		link, err2 := policy.HostInterfacePrefixes()
		// The test server is this machine: without Own, the private tick decides.
		return netpolicy.ProbeRule{OnLink: link}, err1 == nil && err2 == nil
	}}
	k := New(Config{DB: e.st, Box: e.box, Alerts: e.al, Probe: func(ctx context.Context, _ string, reqs []probe.Request) ([]probe.Result, string) {
		if prober.Roots == nil {
			pool, err := x509.SystemCertPool() // its cost is part of the figure
			must(err)
			pool.AppendCertsFromPEM(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}))
			prober.Roots = pool
		}
		return prober.Run(ctx, reqs), ""
	}})
	must(k.Load(context.Background()))
	defer k.Close(context.Background())

	sample := func(label string, d time.Duration) (cpuPct, rssMB float64) {
		t0, c0 := time.Now(), cpuTime()
		tick := time.NewTicker(Tick)
		defer tick.Stop()
		roll := time.NewTicker(10 * time.Minute)
		defer roll.Stop()
		sum, n := 0.0, 0
		for time.Since(t0) < d {
			select {
			case now := <-tick.C:
				k.Tick(now)
				time.Sleep(Tick / 2)
				sum, n = sum+rss(), n+1
			case <-roll.C:
				k.Rollup(context.Background())
			}
		}
		k.Wait()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		t.Logf("%s: anonymous %.2f MB, from the program's file %.2f MB, heap in use %.2f MB, held by Go %.2f MB, stacks %.2f MB, collections %d, goroutines %d", label,
			status("RssAnon:"), status("RssFile:"), float64(m.HeapInuse)/(1<<20), float64(m.Sys-m.HeapReleased)/(1<<20), float64(m.StackInuse)/(1<<20), m.NumGC, runtime.NumGoroutine())
		cpuPct, rssMB = 100*(cpuTime()-c0).Seconds()/time.Since(t0).Seconds(), sum/float64(n)
		t.Logf("%s: %s, processor %.3f %% of one, memory %.2f MB (average of %d)", label, d, cpuPct, rssMB, n)
		return cpuPct, rssMB
	}
	idleCPU, idleMem := sample("without checks", min(span, 3*time.Minute))
	port := "8443"
	for i := range 50 {
		_, err := k.save(context.Background(), 0, Settings{Name: "c" + strconv.Itoa(i), Kind: probe.KindHTTP, Address: "https://" + host + ":" + port + "/p" + strconv.Itoa(i),
			Word: []string{"", "needle"}[i%2], StatusMin: 200, StatusMax: 399, IntervalS: 60, FailAfter: 3, AllowPrivate: true}, "")
		must(err)
	}
	cpu, mem := sample("50 checks a minute", span)
	up := 0
	for _, c := range k.all() {
		if c.State == StateUp {
			up++
		}
	}
	t.Logf("RESULT: %d of 50 up; processor +%.3f %% of one CPU (limit 1); memory +%.2f MB (limit 3)", up, cpu-idleCPU, mem-idleMem)
	if up != 50 || cpu-idleCPU > 1 || mem-idleMem > 3 {
		t.Error("the gate of plan 0063 is missed")
	}
}

func serveMeasure(t *testing.T, dir string) {
	cert, err := tls.LoadX509KeyPair(filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("a line of a page\n", 2000) + "needle\n" // about 32 KiB
	l, err := net.Listen("tcp", net.JoinHostPort(os.Getenv("SD_MEASURE_NAME"), "8443"))
	if err != nil {
		t.Fatal(err)
	}
	s := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }),
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}}}
	_ = s.ServeTLS(l, "", "")
}

func cpuTime() time.Duration {
	var u syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &u)
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

// rss is this process's resident memory in MB.
func rss() float64 { return status("VmRSS:") }

// status is one size of /proc/self/status, in MB.
func status(field string) float64 {
	b, _ := os.ReadFile("/proc/self/status")
	for line := range strings.Lines(string(b)) {
		if f := strings.Fields(line); len(f) > 1 && f[0] == field {
			kb, _ := strconv.Atoi(f[1])
			return float64(kb) / 1024
		}
	}
	return 0
}
