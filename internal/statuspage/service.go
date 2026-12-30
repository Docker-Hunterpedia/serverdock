package statuspage

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/uptime"
)

// writeGap is the least time between two writes of the pages (plan 0063, D7).
const writeGap = 15 * time.Second

// Config is what a Service needs. Domains, Apply and PanelHosts are nil on a server without
// the embedded proxy: pages can then be made and previewed, not published.
type Config struct {
	DB     *store.Store
	Dir    string // DATA/status
	Checks func(context.Context) (map[int64]uptime.Public, error)
	// Domains stores the pages' names; Apply runs a change under the route lock and sends the
	// proxy its new list.
	Domains    *domainstore.Store
	Apply      func(ctx context.Context, mutate func() error) error
	PanelHosts func() []string
	Raise      func(alerts.Alert)
	Resolve    func(key string)
	Log        *slog.Logger
	Now        func() time.Time
}

// Service keeps the pages and writes their files. It has no loop: a change asks for a write,
// and one timer runs until that write is done.
type Service struct {
	cfg Config

	mu      sync.Mutex
	timer   *time.Timer
	last    time.Time
	closed  bool
	windows []window // planned work, kept in memory for Held
	failed  map[int64]bool

	writeMu sync.Mutex // one writer of the files at a time
}

type window struct {
	check      int64
	start, end time.Time
}

// New returns a Service. Call Start before it is used.
func New(cfg Config) *Service {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Service{cfg: cfg, failed: map[int64]bool{}}
}

// Start reads the planned work and writes every published page again, and removes the files
// of all others (after a restore, or a stop between an unpublish and its removal).
func (s *Service) Start(ctx context.Context) {
	s.loadWindows(ctx)
	s.writeAll(ctx)
}

// Close stops the timer.
func (s *Service) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.timer != nil {
		s.timer.Stop()
	}
}

// Poke asks for the pages to be written again. It never blocks: the write runs on the timer's
// goroutine, at once or when 15 s have passed since the last one.
func (s *Service) Poke() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.timer != nil {
		return
	}
	wait := max(s.last.Add(writeGap).Sub(s.cfg.Now()), 0)
	s.timer = time.AfterFunc(wait, func() {
		s.mu.Lock()
		s.timer = nil // a change from here on asks again
		s.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		s.writeAll(ctx)
	})
}

// Held reports whether the check is in planned work: its alerts wait. It reads memory only.
func (s *Service) Held(check int64, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, w := range s.windows {
		if w.check == check && !now.Before(w.start) && now.Before(w.end) {
			return true
		}
	}
	return false
}

func (s *Service) loadWindows(ctx context.Context) {
	rows, err := s.cfg.DB.R.QueryContext(ctx, `SELECT c.check_id, m.start_at, m.end_at FROM status_maintenance m
		JOIN status_maintenance_checks c ON c.maintenance_id = m.id WHERE m.end_at > ?`, s.cfg.Now().Unix())
	if err != nil {
		s.cfg.Log.Warn("status pages: the planned work was not read", "err", err.Error())
		return
	}
	defer rows.Close()
	var out []window
	for rows.Next() {
		var w window
		var start, end int64
		if err := rows.Scan(&w.check, &start, &end); err != nil {
			s.cfg.Log.Warn("status pages: the planned work was not read", "err", err.Error())
			return
		}
		w.start, w.end = time.Unix(start, 0), time.Unix(end, 0)
		out = append(out, w)
	}
	s.mu.Lock()
	s.windows = out
	s.mu.Unlock()
}

const fileName = "index.html"

// writeAll writes every published page and removes every other file.
func (s *Service) writeAll(ctx context.Context) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.Lock()
	s.last = s.cfg.Now()
	s.mu.Unlock()
	pages, err := s.pages(ctx)
	if err != nil {
		s.cfg.Log.Warn("status pages: not written", "err", err.Error())
		return
	}
	published := map[string]bool{}
	var checks map[int64]uptime.Public
	for _, p := range pages {
		if !p.Published {
			continue
		}
		published[filepath.Base(proxy.StatusDir(s.cfg.Dir, p.ID))] = true
		if checks == nil {
			if checks, err = s.cfg.Checks(ctx); err != nil {
				s.cfg.Log.Warn("status pages: not written", "err", err.Error())
				return
			}
		}
		s.report(p, s.writeOne(ctx, p, checks))
	}
	entries, err := os.ReadDir(s.cfg.Dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.cfg.Log.Warn("status pages: old files not looked at", "err", err.Error())
	}
	for _, e := range entries {
		if n := e.Name(); !published[n] && strings.HasPrefix(n, "p") {
			if err := os.RemoveAll(filepath.Join(s.cfg.Dir, n)); err != nil {
				s.cfg.Log.Warn("status pages: an old file was not removed", "err", err.Error())
			}
		}
	}
}

// remove deletes the file of a page that is no longer published: its name answers 404 at once.
func (s *Service) remove(page int64) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return os.RemoveAll(proxy.StatusDir(s.cfg.Dir, page))
}

func (s *Service) writeOne(ctx context.Context, p Page, checks map[int64]uptime.Public) error {
	html, err := s.html(ctx, p, checks)
	if err != nil {
		return err
	}
	dir := proxy.StatusDir(s.cfg.Dir, p.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// Written beside and renamed, so a visitor never gets half a page. The name starts with a
	// dot and the proxy serves index.html only.
	tmp := filepath.Join(dir, ".new-"+fileName)
	if err := os.WriteFile(tmp, html, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, fileName))
}

func (s *Service) html(ctx context.Context, p Page, checks map[int64]uptime.Public) ([]byte, error) {
	incidents, err := s.incidents(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	work, err := s.maintenance(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	return render(data{page: p, checks: checks, incidents: incidents, maintenance: work, now: s.cfg.Now()})
}

// report raises an alert when a page's file cannot be written, and ends it when it can.
func (s *Service) report(p Page, err error) {
	key := alerts.KindStatusPage + ":" + strconv.FormatInt(p.ID, 10)
	s.mu.Lock()
	was := s.failed[p.ID]
	s.failed[p.ID] = err != nil
	s.mu.Unlock()
	switch {
	case err != nil:
		s.cfg.Log.Warn("status pages: a page was not written", "page", p.ID, "err", err.Error())
		if s.cfg.Raise != nil {
			s.cfg.Raise(alerts.Alert{Key: key, Kind: alerts.KindStatusPage, Title: "A status page was not written: " + p.Title,
				Detail: "The file of the status page " + p.Title + " could not be written, so visitors still see the older one with its older time."})
		}
	case was && s.cfg.Resolve != nil:
		s.cfg.Resolve(key)
	}
}

// HostChanged is told that a check now asks another host: its address is shown on no page
// until a person turns it on again (plan 0063, D8).
func (s *Service) HostChanged(ctx context.Context, check int64) (string, error) {
	res, err := s.cfg.DB.W.ExecContext(ctx, `UPDATE status_page_checks SET show_address = 0 WHERE check_id = ? AND show_address = 1`, check)
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return "", nil
	}
	s.Poke()
	return "The host of the address changed, so status pages no longer show the address. Turn it on again on the status page.", nil
}
