package checks

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"
)

// `serverdock bench` (plan 0009 D17) measures the running service: after a warm-up it
// samples /proc/<pid>/status and /proc/<pid>/stat every second and reports medians.
// It runs in the foreground, in the caller's process, and starts nothing that outlives
// it. A job during the window marks the result "not idle".

// BenchFormat is the "format" of `bench --json`.
const BenchFormat = 1

// BenchParams are the times of a run. Warmup 2 min, Window 5 min, Interval 1 s (D17).
type BenchParams struct {
	Warmup, Window, Interval time.Duration
}

// DefaultBench is what the command uses.
var DefaultBench = BenchParams{Warmup: 2 * time.Minute, Window: 5 * time.Minute, Interval: time.Second}

// clockTicks is USER_HZ, the unit of utime and stime in /proc/<pid>/stat: 100 on every
// Linux platform ServerDock supports (amd64 and arm64).
const clockTicks = 100

// BenchResult is `bench --json`.
type BenchResult struct {
	Format   int    `json:"format"`
	Complete bool   `json:"complete"` // false: the run ended early and has no medians
	Idle     string `json:"idle"`     // "yes", "no" or "unknown"
	IdleWhy  string `json:"idle_why,omitempty"`
	Why      string `json:"why,omitempty"` // why an incomplete run ended

	Version     string `json:"version"`
	Kernel      string `json:"kernel"`
	Docker      string `json:"docker"`
	MemTotalKiB int64  `json:"mem_total_kib"`
	Services    *int   `json:"services"` // nil: not known
	Domains     *int   `json:"domains"`  // nil: not known

	Samples       int     `json:"samples"`
	WarmupSeconds float64 `json:"warmup_seconds"`
	WindowSeconds float64 `json:"window_seconds"`
	RSSKiB        int64   `json:"median_rss_kib"`
	RSSAnonKiB    int64   `json:"median_rss_anon_kib"`
	RSSFileKiB    int64   `json:"median_rss_file_kib"`
	HWMKiB        int64   `json:"peak_rss_kib"` // VmHWM at the end
	Threads       int64   `json:"median_threads"`
	CPUMedianPct  float64 `json:"median_cpu_percent"` // of one core, per sample; quantised to 1 % by the kernel's tick
	CPUMeanPct    float64 `json:"mean_cpu_percent"`   // of one core, over the whole window
}

type procStatus struct {
	rss, anon, file, hwm, threads int64
	hasRSS                        bool
}

// parseProcStatus reads /proc/<pid>/status (sizes in kB).
func parseProcStatus(b []byte) procStatus {
	var p procStatus
	if len(b) > 64<<10 {
		b = b[:64<<10]
	}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		f := strings.Fields(v)
		if len(f) == 0 {
			continue
		}
		n, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil || n < 0 || n > 1<<40 {
			continue
		}
		switch k {
		case "VmRSS":
			p.rss, p.hasRSS = n, true
		case "RssAnon":
			p.anon = n
		case "RssFile":
			p.file = n
		case "VmHWM":
			p.hwm = n
		case "Threads":
			p.threads = n
		}
	}
	return p
}

// parseProcStat reads utime, stime and starttime from /proc/<pid>/stat. The command name
// is in parentheses and may hold spaces and parentheses, so the fields are counted from
// the last ")".
func parseProcStat(b []byte) (ticks, start uint64, ok bool) {
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0, 0, false
	}
	f := strings.Fields(s[i+1:])
	// f[0] is field 3 (state); utime is field 14, stime 15, starttime 22.
	if len(f) < 20 {
		return 0, 0, false
	}
	ut, e1 := strconv.ParseUint(f[11], 10, 64)
	st, e2 := strconv.ParseUint(f[12], 10, 64)
	sv, e3 := strconv.ParseUint(f[19], 10, 64)
	if e1 != nil || e2 != nil || e3 != nil {
		return 0, 0, false
	}
	return ut + st, sv, true
}

func medianInt(v []int64) int64 {
	if len(v) == 0 {
		return 0
	}
	c := append([]int64(nil), v...)
	sort.Slice(c, func(i, j int) bool { return c[i] < c[j] })
	if len(c)%2 == 1 {
		return c[len(c)/2]
	}
	return (c[len(c)/2-1] + c[len(c)/2]) / 2
}

func medianFloat(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	c := append([]float64(nil), v...)
	sort.Float64s(c)
	if len(c)%2 == 1 {
		return c[len(c)/2]
	}
	return (c[len(c)/2-1] + c[len(c)/2]) / 2
}

// BenchRefusal is returned in Why of a result that has no medians.
const (
	benchNotRunning = "ServerDock is not running as a service, or systemd reports no main process, so there is nothing to measure. Start it with: sudo serverdock start"
)

// Bench measures the service. progress gets one line at the start of each phase. A run
// that ends early (not running, restarted, interrupted) returns Complete=false with the
// reason and no medians.
func Bench(ctx context.Context, env Env, p BenchParams, progress io.Writer) *BenchResult {
	res := &BenchResult{Format: BenchFormat, Idle: "unknown"}
	fail := func(why string) *BenchResult { res.Why = why; return res }
	if p.Interval <= 0 {
		p.Interval = time.Second
	}

	show, err := showService(ctx, env, "ActiveState", "MainPID", "LoadState")
	if err != nil {
		return fail("Could not ask systemd about the service (systemctl show failed), so there is nothing to measure.")
	}
	pid := atoi(show["MainPID"])
	if show["ActiveState"] != "active" || pid <= 0 {
		return fail(benchNotRunning)
	}
	fsys := env.fs()
	r := &runner{ctx: ctx, env: env}

	// Facts first, before the window: none of this runs while samples are taken.
	res.Version = clean(env.Version, 40)
	if r.checkBinaryHash(); r.installedVersion != "" {
		res.Version = r.installedVersion // the version of the signed manifest the program matches
	}
	if b, err := fsys.ReadFile("/proc/sys/kernel/osrelease", 256); err == nil {
		res.Kernel = clean(strings.TrimSpace(string(b)), 60)
	}
	if b, err := fsys.ReadFile("/proc/meminfo", maxMeminfo); err == nil {
		if m := ParseMeminfo(b); m.HasMemTotal {
			res.MemTotalKiB = int64(m.MemTotal >> 10)
		}
	}
	res.Docker = "unknown"
	if env.Docker != nil {
		dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		if f, derr := env.Docker.Facts(dctx); derr == nil {
			res.Docker = clean(f.Version, 40)
		}
		cancel()
	}
	data := r.dataDir()
	idleWhy := "the jobs table could not be read, so it is not known whether a job ran"
	if env.Status != nil {
		if db, derr := env.Status(data, time.Time{}); derr == nil && db.Refused == "" {
			res.Services, res.Domains = &db.Services, &db.Domains
		}
	}

	fmt.Fprintf(progress, "Warming up for %s. Leave the server alone while this runs.\n", p.Warmup)
	if err := env.sleep(ctx, p.Warmup); err != nil {
		return fail("Interrupted during the warm-up; there is no result.")
	}
	res.WarmupSeconds = p.Warmup.Seconds()

	// The service must be the same process after the warm-up.
	if show, err = showService(ctx, env, "ActiveState", "MainPID"); err != nil || show["ActiveState"] != "active" || atoi(show["MainPID"]) != pid {
		return fail("The service stopped or restarted during the warm-up, so the numbers would not describe one run. Run the bench again.")
	}

	idle, why := "yes", ""
	windowStart := env.now()
	if env.Status != nil {
		if db, derr := env.Status(data, time.Time{}); derr == nil && db.Refused == "" {
			if db.Running+db.Queued > 0 {
				idle, why = "no", fmt.Sprintf("%d job(s) were running or queued when the window began", db.Running+db.Queued)
			}
		} else {
			idle, why = "unknown", idleWhy
		}
	} else {
		idle, why = "unknown", idleWhy
	}

	fmt.Fprintf(progress, "Sampling every %s for %s.\n", p.Interval, p.Window)
	statusPath := "/proc/" + strconv.Itoa(pid) + "/status"
	statPath := "/proc/" + strconv.Itoa(pid) + "/stat"
	var rss, anon, file, thr []int64
	var cpu []float64
	var firstTicks, lastTicks, startTime uint64
	var prevTicks uint64
	var prevAt, firstAt time.Time
	var last procStatus
	n := int(p.Window / p.Interval)
	if n < 1 {
		n = 1
	}
	for i := 0; i < n; i++ {
		sb, e1 := fsys.ReadFile(statusPath, 64<<10)
		tb, e2 := fsys.ReadFile(statPath, 8<<10)
		ps := parseProcStatus(sb)
		ticks, st, ok := parseProcStat(tb)
		if e1 != nil || e2 != nil || !ps.hasRSS || !ok {
			return fail("Process " + strconv.Itoa(pid) + " could not be read (it may have exited), so the window has no result. Run the bench again.")
		}
		now := env.now()
		if i == 0 {
			startTime, firstTicks, firstAt = st, ticks, now
		} else {
			if st != startTime {
				return fail("The process was replaced during the window (the service restarted), so there is no result. Run the bench again.")
			}
			if dt := now.Sub(prevAt).Seconds(); dt > 0 {
				cpu = append(cpu, float64(ticks-prevTicks)/clockTicks/dt*100)
			}
		}
		prevTicks, prevAt, lastTicks, last = ticks, now, ticks, ps
		rss, anon, file, thr = append(rss, ps.rss), append(anon, ps.anon), append(file, ps.file), append(thr, ps.threads)
		if i < n-1 {
			if err := env.sleep(ctx, p.Interval); err != nil {
				return fail("Interrupted during the window; there is no result.")
			}
		}
	}

	// Jobs queued, started or finished during the window, whatever their duration.
	if idle != "unknown" && env.Status != nil {
		if db, derr := env.Status(data, windowStart); derr != nil || db.Refused != "" {
			idle, why = "unknown", idleWhy
		} else if db.JobsSince > 0 && idle == "yes" {
			idle, why = "no", fmt.Sprintf("%d job(s) were queued, started or finished during the window", db.JobsSince)
		}
	}

	res.Complete, res.Idle, res.IdleWhy = true, idle, why
	res.Samples = n
	res.WindowSeconds = prevAt.Sub(firstAt).Seconds()
	res.RSSKiB, res.RSSAnonKiB, res.RSSFileKiB, res.Threads = medianInt(rss), medianInt(anon), medianInt(file), medianInt(thr)
	res.HWMKiB = last.hwm
	res.CPUMedianPct = medianFloat(cpu)
	if res.WindowSeconds > 0 {
		res.CPUMeanPct = float64(lastTicks-firstTicks) / clockTicks / res.WindowSeconds * 100
	}
	return res
}

// WriteJSON writes the result as one indented JSON document.
func (b *BenchResult) WriteJSON(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(b)
}

func count(n *int) string {
	if n == nil {
		return "not known"
	}
	return strconv.Itoa(*n)
}

// WriteText writes the result as plain text.
func (b *BenchResult) WriteText(w io.Writer) {
	fmt.Fprintln(w, "ServerDock bench")
	fmt.Fprintln(w)
	if !b.Complete {
		fmt.Fprintln(w, "No result: "+b.Why)
		return
	}
	switch b.Idle {
	case "yes":
		fmt.Fprintln(w, "Idle:      no job ran during the window; HTTP traffic was not measured")
	case "no":
		fmt.Fprintln(w, "Idle:      NOT IDLE: "+b.IdleWhy+". Do not use this as an idle figure.")
	default:
		fmt.Fprintln(w, "Idle:      not known: "+b.IdleWhy+".")
	}
	fmt.Fprintf(w, "Window:    %d samples over %.0f s, after a %.0f s warm-up. Medians:\n", b.Samples, b.WindowSeconds, b.WarmupSeconds)
	fmt.Fprintf(w, "Memory:    resident %.1f MiB (anonymous %.1f MiB, file-backed %.1f MiB); peak so far %.1f MiB\n",
		float64(b.RSSKiB)/1024, float64(b.RSSAnonKiB)/1024, float64(b.RSSFileKiB)/1024, float64(b.HWMKiB)/1024)
	fmt.Fprintf(w, "Threads:   %d\n", b.Threads)
	fmt.Fprintf(w, "CPU:       median %.2f %% of one core per sample, mean %.3f %% over the window\n", b.CPUMedianPct, b.CPUMeanPct)
	fmt.Fprintf(w, "Host:      ServerDock %s, kernel %s, Docker %s, %.0f MiB memory\n", orWord(b.Version), orWord(b.Kernel), b.Docker, float64(b.MemTotalKiB)/1024)
	fmt.Fprintf(w, "Load:      %s services, %s domains\n", count(b.Services), count(b.Domains))
}
