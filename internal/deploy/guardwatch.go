package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/reqlog"
	"github.com/Docker-Hunterpedia/serverdock/internal/shield"
)

// The 10-minute look at the servers (plan 0040, section G): no timer of its own, one short
// goroutine on the metrics collector's hook.

// watchBound is the whole of one round.
const watchBound = 10 * time.Second

// ReadGuards asks each connected server with a guarded app for its state and raises or
// closes the alerts, and carries out console requests. It returns at once.
func (g *GuardDeps) ReadGuards(ctx context.Context) {
	if !g.reading.TryLock() {
		return
	}
	go func() {
		defer g.reading.Unlock()
		ctx := context.WithoutCancel(ctx)
		g.ApplyConsoleRequests(ctx)
		g.WriteRestricted(ctx)
		ctx, cancel := context.WithTimeout(ctx, watchBound)
		defer cancel()
		g.watch(ctx)
	}()
}

// watch is one round. Alert titles name apps and servers, never an address.
func (g *GuardDeps) watch(ctx context.Context) {
	if g.Episodes == nil {
		return
	}
	apps, err := g.guardedApps(ctx)
	if err != nil {
		return
	}
	reads := map[string]*edgepolicy.ReadResult{} // nil: the server did not answer
	seen := map[string]bool{}
	observe := func(source string, t guardTarget, title string, bad, quiet bool) {
		key := fmt.Sprintf("app:%d", t.id)
		seen[source+" "+key] = true
		if quiet {
			g.Episodes.ObserveQuiet(ctx, source, key, title, bad)
			return
		}
		g.Episodes.Observe(ctx, source, key, title, bad)
	}
	now := g.now().Unix()
	for _, t := range apps {
		st, err := loadStoredGuard(ctx, g.DB.R, t.id)
		if err != nil || !st.protective() && st.s.Log.Mode == "off" {
			continue
		}
		res, asked := reads[t.server]
		if !asked {
			if r, err := g.guardRead(ctx, t.server, edgepolicy.ReadArgs{}); err == nil {
				res = &r
			}
			reads[t.server] = res
		}
		if res == nil {
			// Nothing is known: what is open stays open.
			for _, s := range []string{shield.SourceAppSignin, shield.SourceAppBansFull, shield.SourceAppCountry, shield.SourceAppLogDropping} {
				seen[s+" "+fmt.Sprintf("app:%d", t.id)] = true
			}
		}
		var a edgepolicy.AppGuard
		if res != nil {
			for _, x := range res.Apps {
				if x.Service == t.id {
					a = x
				}
			}
			observe(shield.SourceAppSignin, t, "Many failed sign-ins from many networks on "+t.ref, a.SigninUntil > now, false)
			observe(shield.SourceAppBansFull, t, "The ban table is full on the server of "+t.ref, a.BansFull, false)
			observe(shield.SourceAppCountry, t, "Country data is missing for a rule of "+t.ref, len(a.Missing) > 0, true)
			if st.s.Log.Mode != "off" {
				g.watchLog(ctx, t, st, observe)
			}
		}
		status := g.status(t.server, t.id, st, nil)
		observe(shield.SourceAppNotEnforced, t, "The protection of "+t.ref+" is not enforced", status.State == GuardNotEnforced, false)
	}
	// An app that is gone, or asks for nothing now: its alerts close after the quiet hour.
	for _, e := range g.Episodes.Open() {
		if strings.HasPrefix(e.Source, "app_") && !seen[e.Source+" "+e.Key] {
			g.Episodes.Observe(ctx, e.Source, e.Key, e.Title, false)
		}
	}
}

// watchLog alerts when the server dropped lines of an app's log since the last look.
func (g *GuardDeps) watchLog(ctx context.Context, t guardTarget, st storedGuard, observe func(string, guardTarget, string, bool, bool)) {
	c, release, err := g.guardOn(ctx, t.server)
	if err != nil {
		return
	}
	defer release()
	page, err := readPage(ctx, c, reqlog.ReadArgs{Service: t.id, Limit: 1, Days: st.s.Log.Days})
	if err != nil {
		return
	}
	if g.dropped == nil {
		g.dropped = map[int64]uint64{}
	}
	was, known := g.dropped[t.id]
	g.dropped[t.id] = page.Limited + page.Disk
	observe(shield.SourceAppLogDropping, t, "The request log of "+t.ref+" is dropping lines", known && page.Limited+page.Disk > was, true)
}

// ConsoleDir is where, under DATA, the console leaves its requests for a running server.
const ConsoleDir = "run/shield"

// MaxConsoleRequests bounds what one look reads.
const MaxConsoleRequests = 16

// ApplyConsoleRequests carries out and removes what `serverdock shield off` and `shield
// unban` left. A file is used only when it is a regular one of this user.
func (g *GuardDeps) ApplyConsoleRequests(ctx context.Context) {
	if g.Run == nil || g.Data == "" {
		return
	}
	dir := filepath.Join(g.Data, ConsoleDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) && g.Log != nil {
			g.Log.Warn("shield: the console requests cannot be read", "err", err.Error())
		}
		return
	}
	for i, e := range entries {
		if i >= MaxConsoleRequests {
			return
		}
		p := filepath.Join(dir, e.Name())
		raw, ok := ownFile(p)
		// Removed first: a request that cannot be removed is not carried out again and again.
		if err := os.Remove(p); err != nil || !ok {
			continue
		}
		if _, err := g.Run.Invoke(ctx, "shield.console_apply", json.RawMessage(raw), actions.Options{}); err != nil && g.Log != nil {
			g.Log.Error("shield: a console request failed", "err", agent.CleanText(err.Error(), 200))
		}
	}
}

func ownFile(path string) ([]byte, bool) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 {
		return nil, false
	}
	if sys, ok := info.Sys().(*syscall.Stat_t); !ok || int(sys.Uid) != os.Geteuid() {
		return nil, false
	}
	b, err := io.ReadAll(io.LimitReader(f, 512))
	return b, err == nil
}

// banAddressOf is the form bans are kept in, for an address a person typed.
func banAddressOf(s string) (string, error) {
	a, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil {
		p, perr := netip.ParsePrefix(strings.TrimSpace(s))
		if perr != nil {
			return "", errors.New("not an IP address")
		}
		a = p.Addr()
	}
	return edgepolicy.BanAddress(a), nil
}
