package deploy

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/netdata"
)

// Downloading network data and sending it to the servers (plan 0040, section E; ADR 0022
// point 7). The job netdata_refresh runs netdata.run_refresh. It exists only while a switch
// is on, something was asked for, or a server lacks a file: there is no timer of its own.

// The two sources, compiled in and never a setting.
const (
	torListURL     = "https://check.torproject.org/torbulkexitlist"
	countryListURL = "https://download.db-ip.com/free/dbip-country-lite-%s.csv.gz"
)

const (
	torTimeout     = 30 * time.Second
	countryTimeout = 5 * time.Minute
	// maxCountryGzip caps what is received; the unpacked cap is netdata.MaxCountryCSV.
	maxCountryGzip = 32 << 20
	netdataEvery   = 24 * time.Hour
	netdataRetry   = 15 * time.Minute
	serverSendTime = 5 * time.Minute
	probeTime      = 5 * time.Second
	// askedFor in netdata.tried_at: a person pressed "Download now".
	askedFor = 0
)

var netdataKinds = []netdata.Kind{netdata.Country, netdata.Tor}

// netdataHub is the hub's side; the fields other than g are replaced by tests only.
type netdataHub struct {
	g *GuardDeps
	// client returns a client that reaches public addresses only and follows no redirect.
	client             func(context.Context, time.Duration) *http.Client
	torURL, countryURL string
	minTor, minCountry int
	now                func() time.Time
	// mu allows one download or change of the files at a time.
	mu sync.Mutex
}

func newNetdataHub(g *GuardDeps) *netdataHub {
	h := &netdataHub{g: g, torURL: torListURL, countryURL: countryListURL,
		minTor: netdata.MinTorEntries, minCountry: netdata.MinCountryRows, now: time.Now}
	h.client = func(ctx context.Context, timeout time.Duration) *http.Client {
		c := g.Outbound(ctx).HTTPClient(timeout)
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		return c
	}
	return h
}

// NetdataSource is what a page shows beside results: DB-IP asks for a link.
type NetdataSource struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Licence string `json:"licence,omitempty"`
}

func netdataSource(k netdata.Kind) NetdataSource {
	if k == netdata.Country {
		return NetdataSource{Name: "IP to Country Lite by DB-IP", URL: "https://db-ip.com", Licence: "CC BY 4.0"}
	}
	return NetdataSource{Name: "Tor Project exit list", URL: "https://check.torproject.org/torbulkexitlist"}
}

// NetdataServer says whether one server has the current file. State: "ready", "sending",
// "offline", "agent_old" or "unknown". Have and Size are bytes.
type NetdataServer struct {
	Server string `json:"server"` // "" is this server
	State  string `json:"state"`
	Have   int64  `json:"have,omitempty"`
	Size   int64  `json:"size,omitempty"`
}

// NetdataRefused is a Tor list that was refused for its size and can be accepted.
type NetdataRefused struct {
	Entries   int   `json:"entries"`
	FetchedAt int64 `json:"fetched_at"`
}

// NetdataItem is one kind of downloaded data.
type NetdataItem struct {
	Kind    string `json:"kind"`
	Auto    bool   `json:"auto"`
	Present bool   `json:"present"`
	// Expired: a Tor list older than 7 days is no longer applied.
	Expired   bool            `json:"expired,omitempty"`
	Pending   bool            `json:"pending,omitempty"` // a download was asked for and has not run
	ListDate  string          `json:"list_date,omitempty"`
	Entries   int64           `json:"entries,omitempty"`
	FetchedAt int64           `json:"fetched_at,omitempty"`
	TriedAt   int64           `json:"tried_at,omitempty"`
	Error     string          `json:"error,omitempty"`
	Refused   *NetdataRefused `json:"refused,omitempty"`
	Source    NetdataSource   `json:"source"`
	Servers   []NetdataServer `json:"servers"`
}

// NetdataStatus is what netdata.status returns.
type NetdataStatus struct {
	Items []NetdataItem `json:"items"`
}

// NetdataKindIn names one kind of downloaded data.
type NetdataKindIn struct {
	Kind string `json:"kind" doc:"tor or country"`
}

// Validate implements actions.Validator.
func (in NetdataKindIn) Validate() error {
	if _, ok := netdata.ParseKind(in.Kind); !ok {
		return errors.New("kind is tor or country")
	}
	return nil
}

// NetdataSetIn switches the automatic update of one kind.
type NetdataSetIn struct {
	Kind string `json:"kind" doc:"tor or country"`
	Auto bool   `json:"auto" doc:"update by itself: Tor daily, country monthly"`
}

// Validate implements actions.Validator.
func (in NetdataSetIn) Validate() error { return NetdataKindIn{Kind: in.Kind}.Validate() }

// NetdataQueued: the work was queued, not done.
type NetdataQueued struct {
	Queued bool `json:"queued"`
}

// NetdataRan is what the job's action returns.
type NetdataRan struct {
	Ran bool `json:"ran"`
}

// NetdataAccepted is what netdata.tor_accept returns.
type NetdataAccepted struct {
	Entries int `json:"entries"`
}

// RegisterNetdataActions registers the netdata.* actions.
func RegisterNetdataActions(r *actions.Registry, g *GuardDeps) { newNetdataHub(g).register(r) }

func (h *netdataHub) register(r *actions.Registry) {
	actions.Register(r, actions.Def[actions.None, NetdataStatus]{
		Name: "netdata.status", Summary: "The downloaded network data (country file and Tor exit list): age, size, the last error and which servers have it.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (NetdataStatus, error) { return h.status(ctx) },
	})
	actions.Register(r, actions.Def[NetdataSetIn, NetdataQueued]{
		Name: "netdata.set", Summary: "Switch the automatic download of the Tor exit list (daily) or the country file (monthly) on or off. Switching on contacts the source.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in NetdataSetIn) string { return in.Kind },
		Execute: func(ctx context.Context, _ actions.Call, in NetdataSetIn) (NetdataQueued, error) {
			return h.set(ctx, in)
		},
	})
	actions.Register(r, actions.Def[NetdataKindIn, NetdataQueued]{
		Name: "netdata.refresh", Summary: "Queue a download of the Tor exit list or the country file now. The answer says queued, not done.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in NetdataKindIn) string { return in.Kind },
		Execute: func(ctx context.Context, _ actions.Call, in NetdataKindIn) (NetdataQueued, error) {
			if err := h.exec(ctx, `UPDATE netdata SET tried_at = ? WHERE kind = ?`, askedFor, in.Kind); err != nil {
				return NetdataQueued{}, err
			}
			return h.queue(ctx)
		},
	})
	actions.Register(r, actions.Def[NetdataKindIn, NetdataQueued]{
		Name: "netdata.remove", Summary: "Delete the downloaded Tor exit list or country file here and, by a queued job, on the servers, and switch its download off. Rules that need it stop matching.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in NetdataKindIn) string { return in.Kind },
		Execute: func(ctx context.Context, _ actions.Call, in NetdataKindIn) (NetdataQueued, error) {
			return h.remove(ctx, in)
		},
	})
	actions.Register(r, actions.Def[actions.None, NetdataAccepted]{
		Name: "netdata.tor_accept", Summary: "Accept the Tor exit list that was refused because it was much shorter than the one before. Needs a fresh second factor.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true, Sensitive: true,
		Target: func(actions.None) string { return "tor" },
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (NetdataAccepted, error) {
			return h.torAccept(ctx)
		},
	})
	actions.Register(r, actions.Def[actions.None, NetdataRan]{
		Name: "netdata.run_refresh", Summary: "System only (the netdata job): download what is due or was asked for, and send the files to the servers that need them.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true,
		System: "downloads only from the two addresses in the binary, and only what an admin switched on or asked for",
		Target: func(actions.None) string { return "netdata" },
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (NetdataRan, error) {
			return NetdataRan{Ran: true}, h.run(ctx)
		},
	})
}

type netdataRow struct {
	kind                     netdata.Kind
	auto                     bool
	listDate, sha, lastError string
	entries                  int64
	fetchedAt                int64
	tried                    sql.NullInt64
}

func (r netdataRow) requested() bool { return r.tried.Valid && r.tried.Int64 == askedFor }

func (h *netdataHub) row(ctx context.Context, k netdata.Kind) (netdataRow, error) {
	r := netdataRow{kind: k}
	err := h.g.DB.R.QueryRowContext(ctx, `SELECT auto, ifnull(list_date, ''), ifnull(entries, 0), ifnull(sha256, ''), ifnull(fetched_at, 0), tried_at, last_error FROM netdata WHERE kind = ?`, k.Name()).
		Scan(&r.auto, &r.listDate, &r.entries, &r.sha, &r.fetchedAt, &r.tried, &r.lastError)
	return r, err
}

func (h *netdataHub) exec(ctx context.Context, q string, args ...any) error {
	return h.g.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, q, args...)
		return err
	})
}

func (h *netdataHub) dir() string { return netdata.Dir(h.g.Data) }

// master is the current file of a row: its size, 0 when it is missing or another one.
func (h *netdataHub) master(r netdataRow) int64 {
	if r.sha == "" {
		return 0
	}
	st, err := os.Stat(netdata.Path(h.dir(), r.kind))
	if err != nil {
		return 0
	}
	return st.Size()
}

func (h *netdataHub) queue(ctx context.Context) (NetdataQueued, error) {
	if h.g.Jobs == nil {
		return NetdataQueued{}, actions.Unavailable("the job queue is not available")
	}
	if _, _, err := h.g.Jobs.EnqueueSystem(ctx, jobs.KindNetdataRefresh, h.now()); err != nil {
		return NetdataQueued{}, err
	}
	return NetdataQueued{Queued: true}, nil
}

func (h *netdataHub) set(ctx context.Context, in NetdataSetIn) (NetdataQueued, error) {
	if err := h.exec(ctx, `UPDATE netdata SET auto = ? WHERE kind = ?`, in.Auto, in.Kind); err != nil {
		return NetdataQueued{}, err
	}
	if !in.Auto {
		return NetdataQueued{}, nil
	}
	return h.queue(ctx)
}

func (h *netdataHub) remove(ctx context.Context, in NetdataKindIn) (NetdataQueued, error) {
	k, _ := netdata.ParseKind(in.Kind)
	if !h.mu.TryLock() {
		return NetdataQueued{}, actions.Conflict("a download is running; try again when it ended")
	}
	defer h.mu.Unlock()
	if err := h.exec(ctx, `UPDATE netdata SET auto = 0, list_date = NULL, entries = NULL, sha256 = NULL, fetched_at = NULL, tried_at = NULL, last_error = '' WHERE kind = ?`, in.Kind); err != nil {
		return NetdataQueued{}, err
	}
	paths := []string{netdata.Path(h.dir(), k)}
	if k == netdata.Tor {
		paths = append(paths, h.refusedPath())
	}
	for _, p := range paths {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return NetdataQueued{}, fmt.Errorf("removing the data: %w", err)
		}
	}
	return h.queue(ctx)
}

func (h *netdataHub) refusedPath() string { return filepath.Join(h.dir(), "tor.refused") }

func (h *netdataHub) refused() (*NetdataRefused, []byte) {
	b, err := os.ReadFile(h.refusedPath())
	if err != nil {
		return nil, nil
	}
	n, at, err := netdata.TorInfo(b)
	if err != nil || h.now().Sub(at) > netdata.TorMaxAge {
		return nil, nil
	}
	return &NetdataRefused{Entries: n, FetchedAt: at.Unix()}, b
}

func (h *netdataHub) torAccept(ctx context.Context) (NetdataAccepted, error) {
	if !h.mu.TryLock() {
		return NetdataAccepted{}, actions.Conflict("a download is running; try again when it ended")
	}
	defer h.mu.Unlock()
	ref, b := h.refused()
	if ref == nil {
		return NetdataAccepted{}, actions.Conflict("there is no refused Tor list to accept")
	}
	if err := h.install(ctx, netdata.Tor, h.refusedPath(), time.Unix(ref.FetchedAt, 0).UTC().Format(time.DateOnly), int64(ref.Entries), ref.FetchedAt); err != nil {
		return NetdataAccepted{}, err
	}
	h.g.Alerts.ShieldEpisode(fmt.Sprintf("netdata:tor_accepted:%d", h.now().Unix()), "A shorter Tor exit list was accepted",
		fmt.Sprintf("An admin accepted a Tor exit list of %d addresses (%d bytes) that had been refused.", ref.Entries, len(b)))
	if _, err := h.queue(ctx); err != nil {
		return NetdataAccepted{}, err
	}
	return NetdataAccepted{Entries: ref.Entries}, nil
}

// install puts a checked file in force here and records it.
func (h *netdataHub) install(ctx context.Context, k netdata.Kind, from, listDate string, entries, fetched int64) error {
	sha, err := fileSHA256(from)
	if err != nil {
		return err
	}
	if err := os.Rename(from, netdata.Path(h.dir(), k)); err != nil {
		return err
	}
	return h.exec(ctx, `UPDATE netdata SET list_date = ?, entries = ?, sha256 = ?, fetched_at = ?, last_error = '' WHERE kind = ?`,
		listDate, entries, sha, fetched, k.Name())
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// ---- downloads ----

// netdataError is a failure in ServerDock's own words, safe to store and show.
type netdataError string

func (e netdataError) Error() string { return string(e) }

// errNotPublished: the source has no list of that name (yet).
const errNotPublished = netdataError("the source has no list of this name")

// fetch gets one address: status 200 only, no redirect, at most max bytes are handed out.
func (h *netdataHub) fetch(ctx context.Context, url string, timeout time.Duration, max int64, use func(io.Reader) error) error {
	c := h.client(ctx, timeout)
	defer c.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return netdataError("the request could not be built")
	}
	req.Header.Set("User-Agent", "ServerDock")
	req.Header.Set("Accept-Encoding", "identity") // the cap counts what is read
	resp, err := c.Do(req)
	if err != nil {
		return netdataError("the source could not be reached")
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return errNotPublished
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return netdataError("refused: the source answered with a redirect")
	case resp.StatusCode != http.StatusOK:
		return netdataError(fmt.Sprintf("the source answered %d", resp.StatusCode))
	}
	body := &brokenReader{r: io.LimitReader(resp.Body, max)}
	err = use(body)
	if body.broke {
		return netdataError("the download broke off")
	}
	return err
}

// brokenReader notes a transport error, whose text names addresses and is never stored.
type brokenReader struct {
	r     io.Reader
	broke bool
}

func (b *brokenReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err != nil && err != io.EOF {
		b.broke = true
	}
	return n, err
}

// temp is a new file beside the data, 0600.
func (h *netdataHub) temp() (*os.File, error) {
	if err := os.MkdirAll(h.dir(), 0o700); err != nil {
		return nil, err
	}
	return os.CreateTemp(h.dir(), "download-*.tmp")
}

func (h *netdataHub) refreshTor(ctx context.Context, prev netdataRow) error {
	var data []byte
	var n int
	now := h.now()
	err := h.fetch(ctx, h.torURL, torTimeout, netdata.MaxTorText+1, func(r io.Reader) error {
		addrs, err := netdata.ParseTorList(r)
		if err != nil {
			return netdataError("refused: " + strings.TrimPrefix(err.Error(), "netdata: "))
		}
		data, n = netdata.EncodeTor(addrs, now), len(addrs)
		return nil
	})
	if err != nil {
		return err
	}
	f, err := h.temp()
	if err != nil {
		return netdataError("the list could not be stored")
	}
	defer os.Remove(f.Name())
	_, werr := f.Write(data)
	if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
		return netdataError("the list could not be stored")
	}
	var why netdataError
	switch {
	case n < h.minTor:
		why = netdataError(fmt.Sprintf("refused: %d addresses, fewer than %d", n, h.minTor))
	case prev.sha != "" && int64(n)*2 < prev.entries:
		why = "refused: shrank by more than 50 %"
	}
	if why != "" {
		if err := os.Rename(f.Name(), h.refusedPath()); err != nil {
			return netdataError("the list could not be stored")
		}
		return why
	}
	if err := h.install(ctx, netdata.Tor, f.Name(), now.UTC().Format(time.DateOnly), int64(n), now.Unix()); err != nil {
		return netdataError("the list could not be stored")
	}
	_ = os.Remove(h.refusedPath())
	return nil
}

// refreshCountry tries this month's file, then last month's. The CSV is read as a stream.
func (h *netdataHub) refreshCountry(ctx context.Context, prev netdataRow) error {
	now := h.now()
	month := time.Date(now.UTC().Year(), now.UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	var err error
	for _, m := range []time.Time{month, month.AddDate(0, -1, 0)} {
		name := m.Format("2006-01")
		if err = h.countryMonth(ctx, prev, name, now); !errors.Is(err, errNotPublished) {
			break
		}
	}
	return err
}

func (h *netdataHub) countryMonth(ctx context.Context, prev netdataRow, month string, now time.Time) error {
	f, err := h.temp()
	if err != nil {
		return netdataError("the data could not be stored")
	}
	defer func() {
		f.Close()
		os.Remove(f.Name())
	}()
	var rows int
	err = h.fetch(ctx, fmt.Sprintf(h.countryURL, month), countryTimeout, maxCountryGzip, func(r io.Reader) error {
		gz, err := gzip.NewReader(r)
		if err != nil {
			return netdataError("refused: not a gzip file")
		}
		rows, err = netdata.CompileCountry(gz, f, now, h.minCountry)
		if err != nil {
			why, ours := strings.CutPrefix(err.Error(), "netdata: ")
			if !ours { // a write error names a path
				return netdataError("the data could not be stored")
			}
			return netdataError("refused: " + why)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if prev.sha != "" && int64(rows)*2 < prev.entries {
		return netdataError("refused: shrank by more than 50 %")
	}
	if err := f.Sync(); err != nil {
		return netdataError("the data could not be stored")
	}
	if err := h.install(ctx, netdata.Country, f.Name(), month, int64(rows), now.Unix()); err != nil {
		return netdataError("the data could not be stored")
	}
	return nil
}

// ---- the job ----

// dueAt is when an automatic kind is to be downloaded next; zero: now.
func (h *netdataHub) dueAt(r netdataRow) time.Time {
	if !r.tried.Valid || r.requested() || (r.sha != "" && r.lastError == "" && h.master(r) == 0) {
		return time.Time{}
	}
	at := time.Unix(r.tried.Int64, 0).Add(netdataEvery)
	if r.kind == netdata.Country && r.sha != "" {
		// This month's file is here: nothing to do before the next one.
		n := h.now().UTC()
		if r.listDate == n.Format("2006-01") {
			at = time.Date(n.Year(), n.Month()+1, 1, 6, 0, 0, 0, time.UTC)
		}
	}
	return at
}

func (h *netdataHub) run(ctx context.Context) error {
	// Queue tomorrow's run first, so that a stopped process does not end an automatic update.
	var auto int
	if err := h.g.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM netdata WHERE auto = 1`).Scan(&auto); err != nil {
		return err
	}
	if auto > 0 && h.g.Jobs != nil {
		if _, _, err := h.g.Jobs.EnqueueSystem(ctx, jobs.KindNetdataRefresh, h.now().Add(netdataEvery)); err != nil {
			return err
		}
	}
	if err := h.download(ctx); err != nil {
		return err
	}
	retry, err := h.sendAll(ctx)
	if err != nil {
		return err
	}
	return h.requeue(ctx, retry)
}

// download fetches what is due or was asked for. A failure is recorded and is not the job's.
func (h *netdataHub) download(ctx context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	// What a stopped download left behind.
	left, _ := filepath.Glob(filepath.Join(h.dir(), "download-*.tmp"))
	for _, p := range left {
		_ = os.Remove(p)
	}
	for _, k := range netdataKinds {
		r, err := h.row(ctx, k)
		if err != nil {
			return err
		}
		if !r.requested() && !(r.auto && !h.dueAt(r).After(h.now())) {
			continue
		}
		if err := h.exec(ctx, `UPDATE netdata SET tried_at = ? WHERE kind = ?`, h.now().Unix(), k.Name()); err != nil {
			return err
		}
		if k == netdata.Tor {
			err = h.refreshTor(ctx, r)
		} else {
			err = h.refreshCountry(ctx, r)
		}
		if err != nil {
			var own netdataError
			if !errors.As(err, &own) {
				own = "the download failed"
				h.g.Log.Warn("a network data download failed", "kind", k.Name(), "err", err.Error())
			}
			if err := h.exec(ctx, `UPDATE netdata SET last_error = ? WHERE kind = ?`, string(own), k.Name()); err != nil {
				return err
			}
			// One alert per episode: the key names the last good file.
			h.g.Alerts.ShieldEpisode(fmt.Sprintf("netdata:%s:%d", k.Name(), r.fetchedAt), "The "+netdataTitle(k)+" could not be updated",
				"The list before it stays in use. Cause: "+string(own))
		}
	}
	return nil
}

func netdataTitle(k netdata.Kind) string {
	if k == netdata.Country {
		return "country data"
	}
	return "Tor exit list"
}

// requeue queues the next run, if anything is left to do.
func (h *netdataHub) requeue(ctx context.Context, retry bool) error {
	var next time.Time
	want := func(at time.Time) {
		if next.IsZero() || at.Before(next) {
			next = at
		}
	}
	if retry {
		want(h.now().Add(netdataRetry))
	}
	for _, k := range netdataKinds {
		r, err := h.row(ctx, k)
		if err != nil {
			return err
		}
		if r.requested() {
			want(h.now())
		} else if r.auto {
			if at := h.dueAt(r); at.After(h.now()) {
				want(at)
			} else {
				want(h.now().Add(netdataRetry))
			}
		}
		if k == netdata.Tor && r.sha != "" && h.now().Sub(time.Unix(r.fetchedAt, 0)) > netdata.TorMaxAge {
			h.g.Alerts.ShieldEpisode(fmt.Sprintf("netdata:tor_old:%d", r.fetchedAt), "The Tor exit list is too old",
				"It is more than 7 days old, so Tor exits are not matched any more.")
		}
	}
	if next.IsZero() || h.g.Jobs == nil {
		return nil
	}
	_, _, err := h.g.Jobs.EnqueueSystem(ctx, jobs.KindNetdataRefresh, next)
	return err
}

// ---- the servers ----

// needs lists the servers on which a kind is used ("" is this server): this one always,
// and an enrolled one with an app that has a rule or the setting that reads the data, or all
// of them once there is a rule for all apps.
func (h *netdataHub) needs(ctx context.Context, k netdata.Kind) ([]string, error) {
	setting := "g.log_country"
	if k == netdata.Tor {
		setting = "g.sensitive_tor"
	}
	rows, err := h.g.DB.R.QueryContext(ctx, `SELECT name FROM servers WHERE state = 'enrolled' AND (
		EXISTS (SELECT 1 FROM guard_rules WHERE service_id IS NULL AND state <> 'off')
		OR name IN (SELECT p.server_name FROM services s JOIN projects p ON p.id = s.project_id
			WHERE EXISTS (SELECT 1 FROM app_guard g WHERE g.service_id = s.id AND `+setting+` = 1)
			OR EXISTS (SELECT 1 FROM guard_rules r WHERE r.service_id = s.id AND r.state <> 'off'))) ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{""}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

var errNoGuard = errors.New("the server cannot take network data")

// lease gives the ops of a server whose agent has guard/1.
func (h *netdataHub) lease(ctx context.Context, server string) (*Lease, error) {
	if server == "" {
		if h.g.Ops == nil {
			return nil, errNoGuard
		}
		info, _, err := h.g.Ops.ServerInfo(ctx)
		if err != nil {
			return nil, err
		}
		if !info.HasCap(agent.CapGuard) {
			return nil, errNoGuard
		}
		return &Lease{Ops: h.g.Ops, release: func() {}}, nil
	}
	if h.g.Servers == nil {
		return nil, errNoGuard
	}
	return h.g.Servers.cfg.Resolver.For(ctx, RemoteServer(server), agent.CapGuard)
}

func putPiece(ctx context.Context, ops *agentops.Client, a netdata.PutArgs) (netdata.PutResult, error) {
	var res netdata.PutResult
	err := ops.GuardCall(ctx, agent.OpNetdataPut, a, &res)
	return res, err
}

// send brings one server up to the row's file, from where it stopped last time.
func (h *netdataHub) send(ctx context.Context, ops *agentops.Client, r netdataRow) error {
	a := netdata.PutArgs{Kind: r.kind.Name()}
	if r.sha == "" {
		a.Remove = true
		_, err := putPiece(ctx, ops, a)
		return err
	}
	f, err := os.Open(netdata.Path(h.dir(), r.kind))
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	a.SHA256, a.Size = r.sha, st.Size()
	res, err := putPiece(ctx, ops, a) // how far is it?
	buf := make([]byte, netdata.PieceBytes)
	for i := int64(0); err == nil && !res.Done; i++ {
		if i > a.Size/netdata.PieceBytes+4 || res.Have < 0 || res.Have >= a.Size {
			return errors.New("the transfer does not end")
		}
		n, rerr := f.ReadAt(buf, res.Have)
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return rerr
		}
		a.Offset, a.Data = res.Have, buf[:n]
		res, err = putPiece(ctx, ops, a)
	}
	return err
}

// sendAll sends both kinds where they are needed. retry: a connected server did not get
// its file. A server that is offline or too old gets it after its next sync.
func (h *netdataHub) sendAll(ctx context.Context) (retry bool, err error) {
	for _, k := range netdataKinds {
		r, err := h.row(ctx, k)
		if err != nil {
			return false, err
		}
		if r.sha != "" && h.master(r) == 0 {
			continue // the file is gone here; the next download brings it
		}
		servers, err := h.needs(ctx, k)
		if err != nil {
			return false, err
		}
		for _, s := range servers {
			sctx, cancel := context.WithTimeout(ctx, serverSendTime)
			lease, err := h.lease(sctx, s)
			if err == nil {
				if err = h.send(WithLease(sctx, lease), lease.Ops, r); err != nil {
					retry = true
					h.g.Log.Warn("network data could not be sent to a server", "server", s, "kind", k.Name(), "err", agent.CleanText(err.Error(), 200))
				}
				lease.Release()
			}
			cancel()
		}
	}
	return retry, nil
}

// onServer asks one server how far it is with the row's file.
func (h *netdataHub) onServer(ctx context.Context, server string, r netdataRow) NetdataServer {
	out := NetdataServer{Server: server, State: "unknown", Size: h.master(r)}
	ctx, cancel := context.WithTimeout(ctx, probeTime)
	defer cancel()
	lease, err := h.lease(ctx, server)
	switch {
	case errors.Is(err, errNoGuard) || errors.Is(err, ErrAgentTooOld):
		out.State = "agent_old"
		return out
	case errors.Is(err, ErrServerOffline) || errors.Is(err, ErrServerPending):
		out.State = "offline"
		return out
	case err != nil:
		return out
	}
	defer lease.Release()
	res, err := putPiece(WithLease(ctx, lease), lease.Ops, netdata.PutArgs{Kind: r.kind.Name(), SHA256: r.sha, Size: out.Size})
	if err != nil {
		return out
	}
	out.Have, out.State = res.Have, "sending"
	if res.Done {
		out.State = "ready"
	}
	return out
}

func (h *netdataHub) status(ctx context.Context) (NetdataStatus, error) {
	out := NetdataStatus{Items: []NetdataItem{}}
	for _, k := range netdataKinds {
		r, err := h.row(ctx, k)
		if err != nil {
			return out, err
		}
		it := NetdataItem{Kind: k.Name(), Auto: r.auto, Present: h.master(r) > 0, Pending: r.requested(), ListDate: r.listDate,
			Entries: r.entries, FetchedAt: r.fetchedAt, TriedAt: r.tried.Int64, Error: r.lastError, Source: netdataSource(k), Servers: []NetdataServer{}}
		if k == netdata.Tor {
			it.Expired = it.Present && h.now().Sub(time.Unix(r.fetchedAt, 0)) > netdata.TorMaxAge
			it.Refused, _ = h.refused()
		}
		if it.Present {
			servers, err := h.needs(ctx, k)
			if err != nil {
				return out, err
			}
			for _, s := range servers {
				it.Servers = append(it.Servers, h.onServer(ctx, s, r))
			}
		}
		out.Items = append(out.Items, it)
	}
	return out, nil
}

// QueueNetdata queues the job when there is a file to send: call it after a server's sync,
// and when an app or a rule that needs the data reaches a server.
func (g *GuardDeps) QueueNetdata(ctx context.Context) error {
	var n int
	if err := g.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM netdata WHERE sha256 IS NOT NULL`).Scan(&n); err != nil || n == 0 || g.Jobs == nil {
		return err
	}
	_, _, err := g.Jobs.EnqueueSystem(ctx, jobs.KindNetdataRefresh, time.Now())
	return err
}

// NetdataOnServer says whether a server has the current data of a kind ("tor" or
// "country"); "" is this server. ok is false when nothing was downloaded.
func (g *GuardDeps) NetdataOnServer(ctx context.Context, server, kind string) (state NetdataServer, ok bool, err error) {
	k, known := netdata.ParseKind(kind)
	if !known {
		return state, false, errors.New("deploy: unknown network data")
	}
	h := newNetdataHub(g)
	r, err := h.row(ctx, k)
	if err != nil || h.master(r) == 0 {
		return state, false, err
	}
	return h.onServer(ctx, server, r), true, nil
}
