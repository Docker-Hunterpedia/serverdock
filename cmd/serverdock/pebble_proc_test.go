package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
	"github.com/Docker-Hunterpedia/serverdock/internal/testpebble"
)

// Plan 0006 step 11: the real binary over Pebble. SIGKILL during issuance and while a
// name is paused, the footprint measurements (issuance peaks for 1, 10 and 50 names, idle
// CPU with 10 failing names, goroutine dumps), and the Docker daemon restart.

// procServer starts the real binary on the rig's data directory and ports.
func (r *pebbleRig) procServer(extra ...string) (*testbin.Proc, string) {
	r.t.Helper()
	dbg := filepath.Join(testbin.ShortDir(r.t), "dbg.sock")
	args := []string{"server", "--data", r.data, "--control-socket", filepath.Join(testbin.ShortDir(r.t), "cp.sock"), "--debug-socket", dbg,
		"--listen", ":" + strconv.Itoa(r.listen), "--https-listen", ":" + strconv.Itoa(r.https),
		"--acme-directory", r.p.DirURL, "--acme-ca-root", r.p.Root}
	p := testbin.Start(r.t, testbin.Options{Args: append(args, extra...)})
	r.t.Cleanup(func() {
		if r.t.Failed() {
			r.t.Logf("server log:\n%s", p.Logs())
		}
	})
	return p, dbg
}

func kill9(t *testing.T, p *testbin.Proc) {
	t.Helper()
	if err := p.Cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Wait(10 * time.Second); err != nil {
		t.Fatal(err)
	}
}

func (r *pebbleRig) waitPanel() {
	r.t.Helper()
	r.waitFor("the panel over HTTPS", 60*time.Second, func() bool {
		_, _, ok := r.served("localhost")
		return ok
	})
}

// A server killed (SIGKILL) while its certificates are being ordered comes back, the
// certificates are issued, and the failing name still costs at most 4 failed validations
// over both starts: the restart is committed before the load, so a kill cannot hide it.
func TestKill9DuringIssuanceThenRestart(t *testing.T) {
	r := newPebbleRig(t, testpebble.Opts{})
	good, bad := "k9good.example.com", "k9bad.example.com"
	r.p.Unreachable(bad)
	r.addDomain(good)
	r.addDomain(bad)
	p1, _ := r.procServer()
	r.waitFor("Pebble to start validating", 60*time.Second, func() bool { return strings.Count(r.p.Log(), "Pulled a task") >= 1 })
	kill9(t, p1)
	p2, _ := r.procServer()
	_ = p2
	r.waitCert(good)
	r.waitPanel()
	r.settle(4*time.Second, bad)
	if n := r.p.FailedValidations(bad); n > 4 {
		t.Errorf("the failing name had %d failed validations over a kill and a restart, want at most 4", n)
	}
	if code, _, body := r.httpsGet("127.0.0.1", "/healthz"); code != 200 || !strings.Contains(body, "ok") {
		t.Errorf("the panel: %d %q", code, body)
	}
}

// A paused name stays paused across a SIGKILL: it is not validated at either start, and
// the resume job is still queued (the database holds both).
func TestKill9WhilePausedStaysPaused(t *testing.T) {
	r := newPebbleRig(t, testpebble.Opts{})
	bad := "k9paused.example.com"
	r.p.Unreachable(bad)
	r.addDomain(bad)
	r.restarts(bad, 2) // two restarts in the window: the boot budget pauses it
	p1, _ := r.procServer()
	r.waitPanel()
	kill9(t, p1)
	r.seed(func(st *store.Store) {
		var paused int
		if err := st.R.QueryRow(`SELECT acme_paused FROM domains WHERE name = ?`, bad).Scan(&paused); err != nil || paused != 1 {
			t.Fatalf("not paused after the first start: %d %v", paused, err)
		}
	})
	p2, _ := r.procServer()
	_ = p2
	r.waitPanel()
	r.settle(5*time.Second, bad)
	if n := r.p.FailedValidations(bad); n != 0 {
		t.Errorf("a paused name was validated %d times", n)
	}
	kill9(t, p2)
	r.seed(func(st *store.Store) {
		var paused, jobs int
		_ = st.R.QueryRow(`SELECT acme_paused FROM domains WHERE name = ?`, bad).Scan(&paused)
		_ = st.R.QueryRow(`SELECT count(*) FROM jobs WHERE kind = 'domains_resume' AND state = 'queued'`).Scan(&jobs)
		if paused != 1 || jobs != 1 {
			t.Errorf("after the second kill: paused %d, queued resume jobs %d", paused, jobs)
		}
	})
}

// ---- measurements ----

func procStatus(pid int, key string) int { // kB
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, key+":"); ok {
			n, _ := strconv.Atoi(strings.Fields(v)[0])
			return n
		}
	}
	return 0
}

func procCPU(pid int) float64 { // seconds of user + system time
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0
	}
	s := string(b)
	f := strings.Fields(s[strings.LastIndexByte(s, ')')+2:])
	ut, _ := strconv.Atoi(f[11])
	st, _ := strconv.Atoi(f[12])
	return float64(ut+st) / 100 // USER_HZ is 100 on Linux
}

func (r *pebbleRig) goroutines(dbg string) string {
	r.t.Helper()
	cl := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", dbg)
	}}, Timeout: 10 * time.Second}
	resp, err := cl.Get("http://debug/debug/goroutines")
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	b := make([]byte, 0, 1<<20)
	buf := make([]byte, 64<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		b = append(b, buf[:n]...)
		if rerr != nil {
			break
		}
	}
	return string(b)
}

// goroutineSummary counts goroutines by their first non-runtime frame.
func goroutineSummary(dump string) (total int, top []string) {
	counts := map[string]int{}
	for _, g := range strings.Split(dump, "\n\n") {
		lines := strings.Split(strings.TrimSpace(g), "\n")
		if len(lines) < 2 || !strings.HasPrefix(lines[0], "goroutine ") {
			continue
		}
		total++
		fn := "?"
		for _, l := range lines[1:] {
			if strings.HasPrefix(l, "\t") || strings.HasPrefix(l, "created by") {
				continue
			}
			if i := strings.LastIndexByte(l, '('); i > 0 {
				fn = l[:i]
			}
			if !strings.HasPrefix(fn, "runtime.") && !strings.HasPrefix(fn, "internal/poll.") && !strings.HasPrefix(fn, "sync.") && !strings.HasPrefix(fn, "time.") {
				break
			}
		}
		counts[fn]++
	}
	for fn, n := range counts {
		top = append(top, fmt.Sprintf("%4d %s", n, fn))
	}
	sort.Sort(sort.Reverse(sort.StringSlice(top)))
	if len(top) > 14 {
		top = top[:14]
	}
	return
}

// issuePeak starts the real binary with n new names and samples its resident set until
// every certificate is served; it returns the peak (VmHWM) and the time it took.
func issuePeak(t *testing.T, n int) (hwmKB, idleKB int, took time.Duration, r *pebbleRig, dbg string) {
	r = newPebbleRig(t, testpebble.Opts{})
	r.moreServices((n + 9) / 10)
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("peak%03d.example.com", i)
		r.addDomainOn(int64(i/10+1), names[i])
	}
	start := time.Now()
	p, dbg := r.procServer()
	pid := p.Cmd.Process.Pid
	var peak int
	var mu sync.Mutex
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(25 * time.Millisecond):
				if v := procStatus(pid, "VmRSS"); v > 0 {
					mu.Lock()
					if v > peak {
						peak = v
					}
					mu.Unlock()
				}
			}
		}
	}()
	r.waitFor(fmt.Sprintf("%d certificates", n), 8*time.Minute, func() bool {
		for _, nm := range names {
			if !r.hasCert(nm) {
				return false
			}
		}
		return true
	})
	took = time.Since(start)
	close(stop)
	<-done
	hwm := procStatus(pid, "VmHWM")
	time.Sleep(5 * time.Second)
	return max(hwm, peak), procStatus(pid, "VmRSS"), took, r, dbg
}

// TestIssuancePeaks measures the resident set of the real binary while 1, 10 and 50 new
// names are issued at once (the first setup, or a restore without DATA/caddy). The 50-name
// peak must stay under the S2 tripwire of 80 MB; above it, `footprint` decides on batched
// first issuance before step 12 (plan 0006 budget table). The numbers are logged.
func TestIssuancePeaks(t *testing.T) {
	testpebble.Need(t)
	if os.Getenv("SD_PEBBLE_MEASURE") == "" {
		t.Skip("SD_PEBBLE_MEASURE is not set: this measurement takes several minutes (the pebble CI job sets it)")
	}
	for _, n := range []int{1, 10, 50} {
		t.Run(fmt.Sprintf("%d names", n), func(t *testing.T) {
			hwm, idle, took, r, dbg := issuePeak(t, n)
			total, top := goroutineSummary(r.goroutines(dbg))
			t.Logf("PEAK names=%d vmhwm_kb=%d (%.1f MB) idle_vmrss_kb=%d (%.1f MB) issued_in=%s goroutines_after=%d",
				n, hwm, float64(hwm)/1024, idle, float64(idle)/1024, took.Round(100*time.Millisecond), total)
			for _, l := range top {
				t.Logf("GOROUTINES(%d names) %s", n, l)
			}
			if n == 50 && hwm > 80*1024 {
				t.Errorf("the 50-name peak %.1f MB is above the S2 tripwire of 80 MB: footprint decides on batched first issuance before step 12", float64(hwm)/1024)
			}
		})
	}
}

// TestIdleCPUWithTenFailingNames measures CPU of the real binary over a 30 s window while
// 10 names keep failing (each holds certmagic's 5 s lock-file refresher and a retry
// timer), against 10 healthy names and no names. The written exception to plan 0002 rule 3
// asks for the in-process Locker only if the cost is measurable at this resolution.
func TestIdleCPUWithTenFailingNames(t *testing.T) {
	testpebble.Need(t)
	if os.Getenv("SD_PEBBLE_MEASURE") == "" {
		t.Skip("SD_PEBBLE_MEASURE is not set (the pebble CI job sets it)")
	}
	measure := func(label string, failing, healthy int) (pct float64, rss int) {
		r := newPebbleRig(t, testpebble.Opts{})
		var good []string
		for i := 0; i < failing; i++ {
			n := fmt.Sprintf("fail%02d.example.com", i)
			r.p.Unreachable(n)
			r.addDomain(n)
		}
		for i := 0; i < healthy; i++ {
			n := fmt.Sprintf("good%02d.example.com", i)
			good = append(good, n)
			r.addDomain(n)
		}
		p, dbg := r.procServer()
		defer p.Stop() // one server at a time: the earlier ones must not run on during the next measurement
		pid := p.Cmd.Process.Pid
		r.waitPanel()
		for _, n := range good {
			r.waitCert(n)
		}
		if failing > 0 {
			r.waitFor("every failing name to be tried", 3*time.Minute, func() bool {
				for i := 0; i < failing; i++ {
					if r.p.FailedValidations(fmt.Sprintf("fail%02d.example.com", i)) < 2 {
						return false
					}
				}
				return true
			})
		}
		time.Sleep(10 * time.Second) // let the burst end
		c0, t0 := procCPU(pid), time.Now()
		// 30 s by default and never more than 45 s: certmagic's first retry of a failing name
		// comes a minute after its first failure, and the pause that follows is a load. Both
		// are real costs but not the idle cost of the lock refresher this test is about.
		window := 30 * time.Second
		if v, err := strconv.Atoi(os.Getenv("SD_PEBBLE_CPU_WINDOW_S")); err == nil && v > 0 {
			window = min(time.Duration(v)*time.Second, 45*time.Second)
		}
		time.Sleep(window)
		c1, t1 := procCPU(pid), time.Now()
		pct = (c1 - c0) / t1.Sub(t0).Seconds() * 100
		total, top := goroutineSummary(r.goroutines(dbg))
		t.Logf("IDLECPU %s cpu_seconds=%.2f over %.0fs => %.2f%% (resolution 0.01 s / 30 s = 0.03%%) goroutines=%d vmrss_kb=%d", label, c1-c0, t1.Sub(t0).Seconds(), pct, total, procStatus(pid, "VmRSS"))
		for _, l := range top {
			t.Logf("GOROUTINES(%s) %s", label, l)
		}
		return pct, procStatus(pid, "VmRSS")
	}
	none, _ := measure("no names", 0, 0)
	healthy, _ := measure("10 healthy names", 0, 10)
	failing, _ := measure("10 failing names", 10, 0)
	t.Logf("IDLECPU summary: none %.2f%%, healthy %.2f%%, failing %.2f%%", none, healthy, failing)
	if failing > 0.5 {
		t.Errorf("idle CPU with 10 failing names is %.2f%%, above the 0.5%% budget: the in-process Locker is needed", failing)
	}
}

// The Docker daemon restarts (CI only: it needs a daemon the test may restart): the
// domains and the panel keep serving their certificates through it, and nothing is
// re-ordered.
func TestDockerRestartKeepsDomainsServing(t *testing.T) {
	if os.Getenv("SD_TEST_DOCKER_RESTART") != "1" {
		t.Skip("SD_TEST_DOCKER_RESTART=1 is not set: this test restarts the Docker daemon (CI only)")
	}
	restart := os.Getenv("SD_TEST_DOCKER_RESTART_CMD")
	if restart == "" {
		restart = "sudo systemctl restart docker"
	}
	if img, _ := testpebble.Images(); img != "" {
		t.Skip("Pebble runs in a container here and the restart would stop it: the CI step runs this test with the extracted binaries")
	}
	r := newPebbleRig(t, testpebble.Opts{})
	name := "dockerrestart.example.com"
	r.addDomain(name)
	cfg := r.config()
	cfg.DockerSocket = "/var/run/docker.sock"
	cfg.AppSubnet = "10.233.77.0/24"
	cfg.ProjectPool = "10.234.77.0/24"
	r.startWith(cfg)
	r.waitCert(name)
	issued := r.p.Issued()
	var bad, total int
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			total++
			if !r.hasCert(name) {
				bad++
			}
			if _, _, ok := r.served("localhost"); !ok {
				bad++
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	out, err := exec.Command("sh", "-c", restart).CombinedOutput()
	if err != nil {
		t.Fatalf("restarting Docker: %v\n%s", err, out)
	}
	time.Sleep(15 * time.Second)
	close(stop)
	wg.Wait()
	if bad != 0 {
		t.Errorf("%d of %d checks found the domain or the panel without its certificate during the restart", bad, total)
	}
	if r.p.Issued() != issued {
		t.Errorf("the daemon restart ordered %d certificates", r.p.Issued()-issued)
	}
}

// TestLagAtFiftyFailingNames measures the lag that decides W (D10a): 50 failing names are
// restarted by one load, and the time from that load to each name's LAST validation is
// recorded. certmagic's ACME limiter (10 events per 10 s) paces them, so the lag grows
// with the count; the figure for the 200-name cap is the linear extrapolation, labelled as
// such. W = 70 min holds while the lag is at most 10 min.
func TestLagAtFiftyFailingNames(t *testing.T) {
	testpebble.Need(t)
	if os.Getenv("SD_PEBBLE_MEASURE") == "" {
		t.Skip("SD_PEBBLE_MEASURE is not set (the pebble CI job sets it)")
	}
	// SD_PEBBLE_LAG_NAMES (test only, default 50, at most 200) runs the same measurement with
	// another count. Plan 0006 step 14 ran it once with 200, the cap, and it DID NOT
	// COMPLETE: at that size the pause load cancels names still queued behind certmagic's
	// limiter and the restart budget can pause them untried, so some names never get two
	// validations and the wait below times out. It cannot pass at high counts until it
	// tolerates names paused untried. Ten names fit one service, so the services follow the count.
	n := 50
	if v := os.Getenv("SD_PEBBLE_LAG_NAMES"); v != "" {
		c, err := strconv.Atoi(v)
		if err != nil || c < 1 || c > 200 {
			t.Fatalf("SD_PEBBLE_LAG_NAMES must be a number from 1 to 200, got %q", v)
		}
		n = c
	}
	r := newPebbleRig(t, testpebble.Opts{})
	r.moreServices(max(5, (n+9)/10))
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("lag%03d.example.com", i)
		r.p.Unreachable(names[i])
		r.addDomainOn(int64(i/10+1), names[i])
	}
	t0 := time.Now()
	r.start()
	r.waitFor("every name to be validated", 8*time.Minute+time.Duration(n)*5*time.Second, func() bool {
		for _, nm := range names {
			if r.p.FailedValidations(nm) < 2 {
				return false
			}
		}
		return true
	})
	var worst time.Duration
	for _, nm := range names {
		// The first two validations are the first restart's (TLS-ALPN-01, then HTTP-01); a
		// later one is certmagic's own retry a minute on, which is not this load's.
		vs := r.p.ValidationTimes(nm)
		if d := vs[1].Sub(t0); d > worst {
			worst = d
		}
	}
	// Linear scaling from 50 to 200 names is about 12 % low (a fixed start-up share), so the
	// figure for the cap is the linear one plus 12 %, and it is an extrapolation, not a run.
	at200 := worst * 200 / time.Duration(n) * 112 / 100
	if n == 200 {
		t.Logf("LAG names=%d worst_last_validation_after_load=%s measured_at_200=yes (W - 60 min = 10m0s)", n, worst.Round(time.Second))
		at200 = worst
	} else {
		t.Logf("LAG names=%d worst_last_validation_after_load=%s extrapolated_to_200=%s (linear plus 12 %%, NOT measured; W - 60 min = 10m0s)", n, worst.Round(time.Second), at200.Round(time.Second))
	}
	if at200 > 10*time.Minute {
		t.Errorf("the lag (extrapolated to 200 names unless 200 were run) exceeds W - 60 min: W must grow to 60 + lag + 5 min")
	}
}
