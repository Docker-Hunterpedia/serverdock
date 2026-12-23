package deploy

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/netip"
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
// point 7). The job netdata_refresh runs netdata.run_refresh. It is queued only while a
// switch is on, something was asked for, or a server lacks a file: there is no timer of its
// own. The weekly refresh of the hosting networks and Bing is queued by the daily run.

// The sources, compiled in and never a setting (hostingSources has the others).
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
	// The job holds the slot of builds and backups, so one run sends for at most this long.
	sendBudget  = 10 * time.Minute
	maxRetryGap = 24 * time.Hour
	probeTime   = 5 * time.Second
	// askedFor in netdata.tried_at: a person pressed "Download now".
	askedFor = 0
)

var netdataKinds = []netdata.Kind{netdata.Country, netdata.Tor, netdata.Hosting}

// hostingSource is one publisher of the "Hosting networks and Bing" data.
type hostingSource struct {
	key, name, url string
	bing           bool // Bing's crawlers, not hosting networks
	lim            netdata.Limits
	parse          func(io.Reader, int64) ([]netip.Prefix, error)
}

// hostingSources gives the final addresses: no redirect is followed. Microsoft Azure is not
// among them, because its file's name changes every week.
func hostingSources() []hostingSource {
	return []hostingSource{
		{key: "aws", name: "AWS", url: "https://ip-ranges.amazonaws.com/ip-ranges.json", lim: netdata.LimitsAWS, parse: netdata.ParseAWS},
		{key: "gcloud", name: "Google Cloud", url: "https://www.gstatic.com/ipranges/cloud.json", lim: netdata.LimitsGoogleCloud, parse: netdata.ParsePrefixList},
		{key: "oracle", name: "Oracle Cloud", url: "https://docs.oracle.com/en-us/iaas/tools/public_ip_ranges.json", lim: netdata.LimitsOracle, parse: netdata.ParseOracle},
		{key: "bing", name: "Bing", url: "https://www.bing.com/toolbox/bingbot.json", bing: true, lim: netdata.LimitsBing, parse: netdata.ParsePrefixList},
	}
}

var hostingNotIncluded = []string{"Microsoft Azure"}

const (
	hostingTimeout = time.Minute
	// A week, and a day after a failure; a little less, so that the daily run that is due finds it.
	hostingEvery = 7*24*time.Hour - 2*time.Hour
	hostingRetry = 22 * time.Hour
	// metaHosting holds the state: the netdata table has rows for Tor and country only.
	metaHosting = "netdata_hosting"
)

// netdataHub is the hub's side; the fields other than g are replaced by tests only.
type netdataHub struct {
	g *GuardDeps
	// client returns a client that reaches public addresses only and follows no redirect.
	client             func(context.Context, time.Duration) *http.Client
	torURL, countryURL string
	minTor, minCountry int
	hosting            []hostingSource
	now                func() time.Time
	sendFor            time.Duration
	// retries counts the runs in a row that left a server without its file; in memory only.
	retries int
	// turn says which server the next run begins with.
	turn int
	// mu allows one download or change of the files at a time.
	mu sync.Mutex
}

func newNetdataHub(g *GuardDeps) *netdataHub {
	h := &netdataHub{g: g, torURL: torListURL, countryURL: countryListURL,
		minTor: netdata.MinTorEntries, minCountry: netdata.MinCountryRows, hosting: hostingSources(), now: time.Now, sendFor: sendBudget}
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
	if k == netdata.Hosting {
		return NetdataSource{Name: "AWS, Google Cloud, Oracle Cloud and Bing, from their own addresses"}
	}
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
	// SHA256 names the list; netdata.tor_accept is given it back.
	SHA256 string `json:"sha256"`
}

// NetdataAcceptIn names the refused list the admin was shown.
type NetdataAcceptIn struct {
	SHA256 string `json:"sha256" doc:"refused.sha256 of netdata.status"`
}

// Validate implements actions.Validator.
func (in NetdataAcceptIn) Validate() error {
	if b, err := hex.DecodeString(in.SHA256); err != nil || len(b) != sha256.Size {
		return errors.New("sha256 is 64 hex digits")
	}
	return nil
}

// NetdataPart is one source of "Hosting networks and Bing". An error leaves the list it gave
// before in force.
type NetdataPart struct {
	Name      string `json:"name"`
	URL       string `json:"url"`
	Entries   int64  `json:"entries,omitempty"`
	FetchedAt int64  `json:"fetched_at,omitempty"`
	Error     string `json:"error,omitempty"`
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
	// Parts and NotIncluded: hosting networks and Bing only.
	Parts       []NetdataPart   `json:"parts,omitempty"`
	NotIncluded []string        `json:"not_included,omitempty"`
	Servers     []NetdataServer `json:"servers"`
}

// NetdataStatus is what netdata.status returns.
type NetdataStatus struct {
	Items []NetdataItem `json:"items"`
}

// NetdataKindIn names one kind of downloaded data.
type NetdataKindIn struct {
	Kind string `json:"kind" doc:"tor, country or hosting (hosting networks and Bing)"`
}

// Validate implements actions.Validator.
func (in NetdataKindIn) Validate() error {
	if _, ok := netdata.ParseKind(in.Kind); !ok {
		return errors.New("kind is tor, country or hosting")
	}
	return nil
}

// NetdataSetIn switches the automatic update of one kind.
type NetdataSetIn struct {
	Kind string `json:"kind" doc:"tor, country or hosting (hosting networks and Bing)"`
	Auto bool   `json:"auto" doc:"update by itself: Tor daily, country monthly, hosting weekly"`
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
		Name: "netdata.status", Summary: "The downloaded network data (country file, Tor exit list, hosting networks and Bing): age, size, the last error and which servers have it.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (NetdataStatus, error) { return h.status(ctx) },
	})
	actions.Register(r, actions.Def[NetdataSetIn, NetdataQueued]{
		Name: "netdata.set", Summary: "Switch the automatic download of the Tor exit list (daily), the country file (monthly) or the hosting networks and Bing (weekly) on or off. Switching on contacts the source.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in NetdataSetIn) string { return in.Kind },
		Execute: func(ctx context.Context, _ actions.Call, in NetdataSetIn) (NetdataQueued, error) {
			return h.set(ctx, in)
		},
	})
	actions.Register(r, actions.Def[NetdataKindIn, NetdataQueued]{
		Name: "netdata.refresh", Summary: "Queue a download of the Tor exit list, the country file or the hosting networks and Bing now. The answer says queued, not done.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in NetdataKindIn) string { return in.Kind },
		Execute: func(ctx context.Context, _ actions.Call, in NetdataKindIn) (NetdataQueued, error) {
			k, _ := netdata.ParseKind(in.Kind)
			if err := h.change(ctx, k, func(r *netdataRow) { r.tried = sql.NullInt64{Int64: askedFor, Valid: true} }); err != nil {
				return NetdataQueued{}, err
			}
			return h.queue(ctx)
		},
	})
	actions.Register(r, actions.Def[NetdataKindIn, NetdataQueued]{
		Name: "netdata.remove", Summary: "Delete a downloaded list or file here and, by a queued job, on the servers, and switch its download off. Rules that need it stop matching. Needs a fresh second factor.",
		// It switches protection data off, and forgets the size a new list is held against.
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true, Sensitive: true,
		Target: func(in NetdataKindIn) string { return in.Kind },
		Execute: func(ctx context.Context, _ actions.Call, in NetdataKindIn) (NetdataQueued, error) {
			return h.remove(ctx, in)
		},
	})
	actions.Register(r, actions.Def[NetdataAcceptIn, NetdataAccepted]{
		Name: "netdata.tor_accept", Summary: "Accept the Tor exit list that was refused because it was much shorter than the one before. Needs a fresh second factor.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true, Sensitive: true,
		Target: func(NetdataAcceptIn) string { return "tor" },
		Execute: func(ctx context.Context, _ actions.Call, in NetdataAcceptIn) (NetdataAccepted, error) {
			return h.torAccept(ctx, in.SHA256)
		},
	})
	actions.Register(r, actions.Def[actions.None, NetdataRan]{
		Name: "netdata.run_refresh", Summary: "System only (the netdata job): download what is due or was asked for, and send the files to the servers that need them.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true,
		System: "downloads only from the addresses in the binary, and only what an admin switched on or asked for",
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
	parts                    map[string]hostingPart // hosting only
}

func (r netdataRow) requested() bool { return r.tried.Valid && r.tried.Int64 == askedFor }

type hostingPart struct {
	Entries   int64  `json:"entries,omitempty"`
	FetchedAt int64  `json:"fetched_at,omitempty"`
	Error     string `json:"error,omitempty"`
}

// hostingState is the row of the hosting data as meta keeps it.
type hostingState struct {
	Auto      bool                   `json:"auto"`
	ListDate  string                 `json:"list_date,omitempty"`
	SHA       string                 `json:"sha256,omitempty"`
	Error     string                 `json:"error,omitempty"`
	Entries   int64                  `json:"entries,omitempty"`
	FetchedAt int64                  `json:"fetched_at,omitempty"`
	Tried     *int64                 `json:"tried_at,omitempty"`
	Parts     map[string]hostingPart `json:"parts,omitempty"`
}

type querier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readNetdataRow(ctx context.Context, q querier, k netdata.Kind) (netdataRow, error) {
	r := netdataRow{kind: k, parts: map[string]hostingPart{}}
	if k != netdata.Hosting {
		err := q.QueryRowContext(ctx, `SELECT auto, ifnull(list_date, ''), ifnull(entries, 0), ifnull(sha256, ''), ifnull(fetched_at, 0), tried_at, last_error FROM netdata WHERE kind = ?`, k.Name()).
			Scan(&r.auto, &r.listDate, &r.entries, &r.sha, &r.fetchedAt, &r.tried, &r.lastError)
		return r, err
	}
	var raw string
	err := q.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, metaHosting).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return r, nil
	}
	var st hostingState
	if err == nil {
		err = json.Unmarshal([]byte(raw), &st)
	}
	if err != nil {
		return r, fmt.Errorf("reading the state of the hosting data: %w", err)
	}
	r.auto, r.listDate, r.sha, r.lastError, r.entries, r.fetchedAt = st.Auto, st.ListDate, st.SHA, st.Error, st.Entries, st.FetchedAt
	if st.Tried != nil {
		r.tried = sql.NullInt64{Int64: *st.Tried, Valid: true}
	}
	if st.Parts != nil {
		r.parts = st.Parts
	}
	return r, nil
}

func (h *netdataHub) row(ctx context.Context, k netdata.Kind) (netdataRow, error) {
	return readNetdataRow(ctx, h.g.DB.R, k)
}

func (h *netdataHub) exec(ctx context.Context, q string, args ...any) error {
	return h.g.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, q, args...)
		return err
	})
}

// change reads a row, alters it and writes it back in one transaction.
func (h *netdataHub) change(ctx context.Context, k netdata.Kind, alter func(*netdataRow)) error {
	return h.g.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		r, err := readNetdataRow(ctx, tx, k)
		if err != nil {
			return err
		}
		alter(&r)
		if k != netdata.Hosting {
			_, err = tx.ExecContext(ctx, `UPDATE netdata SET auto = ?, list_date = nullif(?, ''), entries = CASE WHEN ? = '' THEN NULL ELSE ? END,
				sha256 = nullif(?, ''), fetched_at = nullif(?, 0), tried_at = ?, last_error = ? WHERE kind = ?`,
				r.auto, r.listDate, r.sha, r.entries, r.sha, r.fetchedAt, r.tried, r.lastError, k.Name())
			return err
		}
		st := hostingState{Auto: r.auto, ListDate: r.listDate, SHA: r.sha, Error: r.lastError, Entries: r.entries, FetchedAt: r.fetchedAt, Parts: r.parts}
		if r.tried.Valid {
			st.Tried = &r.tried.Int64
		}
		raw, err := json.Marshal(st)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, metaHosting, string(raw))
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
	k, _ := netdata.ParseKind(in.Kind)
	if err := h.change(ctx, k, func(r *netdataRow) { r.auto = in.Auto }); err != nil {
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
	if err := h.change(ctx, k, func(r *netdataRow) { *r = netdataRow{kind: k} }); err != nil {
		return NetdataQueued{}, err
	}
	paths := []string{netdata.Path(h.dir(), k)}
	switch k {
	case netdata.Tor:
		paths = append(paths, h.refusedPath())
	case netdata.Hosting:
		for _, src := range h.hosting {
			paths = append(paths, h.partPath(src))
		}
	}
	for _, p := range paths {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return NetdataQueued{}, fmt.Errorf("removing the data: %w", err)
		}
	}
	if err := h.exec(ctx, `INSERT OR IGNORE INTO meta(key, value) VALUES (?, '1')`, removedKey(k)); err != nil {
		return NetdataQueued{}, err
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
	sum := sha256.Sum256(b)
	return &NetdataRefused{Entries: n, FetchedAt: at.Unix(), SHA256: hex.EncodeToString(sum[:])}, b
}

func (h *netdataHub) torAccept(ctx context.Context, seen string) (NetdataAccepted, error) {
	if !h.mu.TryLock() {
		return NetdataAccepted{}, actions.Conflict("a download is running; try again when it ended")
	}
	defer h.mu.Unlock()
	ref, b := h.refused()
	if ref == nil {
		return NetdataAccepted{}, actions.Conflict("there is no refused Tor list to accept")
	}
	if !strings.EqualFold(ref.SHA256, seen) {
		return NetdataAccepted{}, actions.Conflict("another Tor list was refused since you looked; look at it first")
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
	return h.change(ctx, k, func(r *netdataRow) {
		r.listDate, r.entries, r.sha, r.fetchedAt, r.lastError = listDate, entries, sha, fetched, ""
	})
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

// unfinished is stored while a download runs; every end of it replaces the words.
const unfinished = "the download did not finish"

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

// ---- hosting networks and Bing ----

func (h *netdataHub) partPath(s hostingSource) string {
	return filepath.Join(h.dir(), "hosting-"+s.key+".src")
}

// replace writes a new file and puts it where path is.
func (h *netdataHub) replace(path string, data []byte) error {
	f, err := h.temp()
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, werr := f.Write(data)
	if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// hostingList downloads one source and returns its stored list and how many ranges it has.
func (h *netdataHub) hostingList(ctx context.Context, s hostingSource) (list []byte, n int, err error) {
	err = h.fetch(ctx, s.url, hostingTimeout, s.lim.Download+1, func(r io.Reader) error {
		p, err := s.parse(r, s.lim.Download)
		if err == nil {
			list, n, err = s.lim.Encode(p)
		}
		if err != nil {
			return netdataError("refused: " + strings.TrimPrefix(err.Error(), "netdata: "))
		}
		return nil
	})
	return list, n, err
}

// refreshHosting downloads each source. One that fails keeps what it gave before and is
// named; the others are not spoiled by it.
func (h *netdataHub) refreshHosting(ctx context.Context, prev netdataRow) error {
	now := h.now()
	parts := prev.parts
	var failed []string
	fail := func(s hostingSource, why string) {
		p := parts[s.key]
		p.Error = why
		parts[s.key] = p
		failed = append(failed, s.name+": "+why)
	}
	fresh := false
	for _, s := range h.hosting {
		list, n, err := h.hostingList(ctx, s)
		if err == nil {
			// Held against the list in use. Removing the data is the way to take another one.
			if prev, rerr := os.ReadFile(h.partPath(s)); rerr == nil {
				switch {
				case int64(n)*2 < parts[s.key].Entries:
					err = netdataError("refused: shrank by more than 50 %")
				case s.lim.Doubled(prev, list):
					err = netdataError("refused: grew to more than twice the list in use; to take it, remove the data and download it again")
				}
			}
		}
		if err == nil && h.replace(h.partPath(s), list) != nil {
			err = netdataError("the list could not be stored")
		}
		if err != nil {
			fail(s, err.Error()) // hostingList gives ServerDock's own words
			continue
		}
		parts[s.key] = hostingPart{Entries: int64(n), FetchedAt: now.Unix()}
		fresh = true
	}
	// The kept parts are parsed again, each by itself.
	var hosting, bing [][]byte
	var entries int64
	for _, s := range h.hosting {
		b, err := os.ReadFile(h.partPath(s))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil {
			_, err = s.lim.Check(b)
		}
		if err != nil {
			_ = os.Remove(h.partPath(s))
			fail(s, "the kept list was damaged")
			continue
		}
		entries += parts[s.key].Entries
		if s.bing {
			bing = append(bing, b)
		} else {
			hosting = append(hosting, b)
		}
	}
	save := func() error {
		return h.change(ctx, netdata.Hosting, func(r *netdataRow) { r.parts = parts })
	}
	if err := save(); err != nil {
		return err
	}
	if fresh {
		if err := h.installHosting(ctx, hosting, bing, entries, now); err != nil {
			return err
		}
	}
	if len(failed) > 0 {
		return netdataError(strings.Join(failed, "; "))
	}
	return nil
}

func (h *netdataHub) installHosting(ctx context.Context, hosting, bing [][]byte, entries int64, now time.Time) error {
	hl, err := netdata.MergeRanges(hosting...)
	if err != nil {
		return netdataError("the data could not be stored")
	}
	bl, err := netdata.MergeRanges(bing...)
	if err != nil {
		return netdataError("the data could not be stored")
	}
	data, err := netdata.EncodeDownloaded(hl, bl)
	if err != nil {
		return netdataError("refused: " + strings.TrimPrefix(err.Error(), "netdata: "))
	}
	tmp := netdata.Path(h.dir(), netdata.Hosting) + ".new"
	if err := h.replace(tmp, data); err != nil {
		return netdataError("the data could not be stored")
	}
	defer os.Remove(tmp)
	if err := h.install(ctx, netdata.Hosting, tmp, now.UTC().Format(time.DateOnly), entries, now.Unix()); err != nil {
		return netdataError("the data could not be stored")
	}
	return nil
}

// NetdataDaily queues the job when something is due; the daily run calls it.
func (g *GuardDeps) NetdataDaily(ctx context.Context) {
	if g.Jobs == nil {
		return
	}
	h := newNetdataHub(g)
	for _, k := range netdataKinds {
		r, err := h.row(ctx, k)
		if err == nil && (r.requested() || (r.auto && !h.dueAt(r).After(h.now()))) {
			_, _, err = g.Jobs.EnqueueSystem(ctx, jobs.KindNetdataRefresh, h.now())
		}
		if err != nil && g.Log != nil {
			g.Log.Warn("the network data download could not be queued", "kind", k.Name(), "err", err.Error())
		}
	}
}

// ---- the job ----

// dueAt is when an automatic kind is to be downloaded next; zero: now.
func (h *netdataHub) dueAt(r netdataRow) time.Time {
	if !r.tried.Valid || r.requested() || (r.sha != "" && r.lastError == "" && h.master(r) == 0) {
		return time.Time{}
	}
	every := netdataEvery
	if r.kind == netdata.Hosting {
		if every = hostingEvery; r.lastError != "" {
			every = hostingRetry
		}
	}
	at := time.Unix(r.tried.Int64, 0).Add(every)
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
	retry, advanced, err := h.sendAll(ctx)
	if err != nil {
		return err
	}
	return h.requeue(ctx, retry, advanced)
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
		// Until the download ends, the row says that it did not: a process that stops here leaves
		// that behind, instead of a button that was pressed and nothing to see.
		tried := sql.NullInt64{Int64: h.now().Unix(), Valid: true}
		if err := h.change(ctx, k, func(r *netdataRow) { r.tried, r.lastError = tried, unfinished }); err != nil {
			return err
		}
		switch k {
		case netdata.Tor:
			err = h.refreshTor(ctx, r)
		case netdata.Country:
			err = h.refreshCountry(ctx, r)
		default:
			err = h.refreshHosting(ctx, r)
		}
		if err != nil {
			var own netdataError
			if !errors.As(err, &own) {
				own = "the download failed"
				h.g.Log.Warn("a network data download failed", "kind", k.Name(), "err", err.Error())
			}
			if err := h.change(ctx, k, func(r *netdataRow) { r.lastError = string(own) }); err != nil {
				return err
			}
			// One alert per episode: the key names the last good file.
			h.g.Alerts.ShieldEpisode(fmt.Sprintf("netdata:%s:%d", k.Name(), r.fetchedAt), "The "+netdataTitle(k)+" could not be updated",
				"What was downloaded before stays in use. Cause: "+string(own))
		}
	}
	return nil
}

func netdataTitle(k netdata.Kind) string {
	switch k {
	case netdata.Country:
		return "country data"
	case netdata.Hosting:
		return "list of hosting networks and Bing"
	}
	return "Tor exit list"
}

// requeue queues the next run, if anything is left to do.
func (h *netdataHub) requeue(ctx context.Context, retry, advanced bool) error {
	var next time.Time
	want := func(at time.Time) {
		if next.IsZero() || at.Before(next) {
			next = at
		}
	}
	if !retry || advanced {
		h.retries = 0
	}
	if retry {
		// Twice as long after each run in which no server advanced, up to a day.
		want(h.now().Add(min(netdataRetry<<min(h.retries, 10), maxRetryGap)))
		if !advanced {
			h.retries++
		}
	}
	for _, k := range netdataKinds {
		r, err := h.row(ctx, k)
		if err != nil {
			return err
		}
		if r.requested() {
			want(h.now())
		} else if r.auto && k != netdata.Hosting { // the daily run queues that one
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
	setting := "g.log_country = 1"
	switch k {
	case netdata.Tor:
		setting = "g.sensitive_tor = 1"
	case netdata.Hosting: // Bing's crawlers are never banned
		setting = "(g.sensitive_hosting = 1 OR g.bans <> 'off' OR g.probes <> 'off')"
	}
	rows, err := h.g.DB.R.QueryContext(ctx, `SELECT name FROM servers WHERE state = 'enrolled' AND (
		EXISTS (SELECT 1 FROM guard_rules WHERE service_id IS NULL AND state <> 'off')
		OR name IN (SELECT p.server_name FROM services s JOIN projects p ON p.id = s.project_id
			WHERE EXISTS (SELECT 1 FROM app_guard g WHERE g.service_id = s.id AND `+setting+`)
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

var errNoNetdata = errors.New("the server cannot take network data")

// lease gives the ops of a server whose agent has guard/1.
func (h *netdataHub) lease(ctx context.Context, server string) (*Lease, error) {
	if server == "" {
		if h.g.Ops == nil {
			return nil, errNoNetdata
		}
		info, _, err := h.g.Ops.ServerInfo(ctx)
		if err != nil {
			return nil, err
		}
		if !info.HasCap(agent.CapGuard) {
			return nil, errNoNetdata
		}
		return &Lease{Ops: h.g.Ops, release: func() {}}, nil
	}
	if h.g.Servers == nil {
		return nil, errNoNetdata
	}
	return h.g.Servers.cfg.Resolver.For(ctx, RemoteServer(server), agent.CapGuard)
}

func putPiece(ctx context.Context, ops *agentops.Client, a netdata.PutArgs) (netdata.PutResult, error) {
	var res netdata.PutResult
	err := ops.GuardCall(ctx, agent.OpNetdataPut, a, &res)
	return res, err
}

// send brings one server up to the row's file, from where it stopped last time. advanced:
// the server took at least one piece.
func (h *netdataHub) send(ctx context.Context, ops *agentops.Client, r netdataRow) (advanced bool, err error) {
	a := netdata.PutArgs{Kind: r.kind.Name()}
	if r.sha == "" {
		a.Remove = true
		_, err := putPiece(ctx, ops, a)
		return false, err
	}
	f, err := os.Open(netdata.Path(h.dir(), r.kind))
	if err != nil {
		return false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return false, err
	}
	a.SHA256, a.Size = r.sha, st.Size()
	res, err := putPiece(ctx, ops, a) // how far is it?
	buf := make([]byte, netdata.PieceBytes)
	for i := int64(0); err == nil && !res.Done; i++ {
		if i > a.Size/netdata.PieceBytes+4 || res.Have < 0 || res.Have >= a.Size {
			return advanced, errors.New("the transfer does not end")
		}
		n, rerr := f.ReadAt(buf, res.Have)
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return advanced, rerr
		}
		a.Offset, a.Data = res.Have, buf[:n]
		res, err = putPiece(ctx, ops, a)
		advanced = advanced || (err == nil && (res.Done || res.Have > a.Offset))
	}
	return advanced, err
}

// removedKey marks in meta that data of a kind was once removed.
func removedKey(k netdata.Kind) string { return "netdata_removed_" + k.Name() }

// targets lists who has to hear of a kind: with a file, the servers that need it. After a
// removal, every enrolled server, whatever its apps say now: it may still hold the file.
func (h *netdataHub) targets(ctx context.Context, r netdataRow) ([]string, error) {
	if r.sha != "" {
		return h.needs(ctx, r.kind)
	}
	var n int
	if err := h.g.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM meta WHERE key = ?`, removedKey(r.kind)).Scan(&n); err != nil || n == 0 {
		return nil, err
	}
	rows, err := h.g.DB.R.QueryContext(ctx, `SELECT name FROM servers WHERE state = 'enrolled' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{""}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// sendAll sends each kind where it is needed. retry: a connected server did not get its
// file; advanced: at least one server took a piece. A server that is offline or too old gets
// it after its next sync.
func (h *netdataHub) sendAll(ctx context.Context) (retry, advanced bool, err error) {
	budget, stop := context.WithTimeout(ctx, h.sendFor)
	defer stop()
	for _, k := range netdataKinds {
		r, err := h.row(ctx, k)
		if err != nil {
			return false, advanced, err
		}
		if r.sha != "" && h.master(r) == 0 {
			continue // the file is gone here; the next download brings it
		}
		servers, err := h.targets(ctx, r)
		if err != nil {
			return false, advanced, err
		}
		if len(servers) == 0 {
			continue
		}
		// A retry begins with another server, so that one that hangs does not keep the rest out.
		at := h.turn % len(servers)
		for _, s := range append(servers[at:len(servers):len(servers)], servers[:at]...) {
			if budget.Err() != nil {
				h.turn++
				return true, advanced, ctx.Err()
			}
			sctx, cancel := context.WithTimeout(budget, serverSendTime)
			lease, err := h.lease(sctx, s)
			if err == nil {
				took, err := h.send(WithLease(sctx, lease), lease.Ops, r)
				advanced = advanced || took
				if err != nil {
					retry = true
					h.g.Log.Warn("network data could not be sent to a server", "server", s, "kind", k.Name(), "err", agent.CleanText(err.Error(), 200))
				}
				lease.Release()
			}
			cancel()
		}
	}
	if retry {
		h.turn++
	}
	return retry, advanced, nil
}

// onServer asks one server how far it is with the row's file.
func (h *netdataHub) onServer(ctx context.Context, server string, r netdataRow) NetdataServer {
	out := NetdataServer{Server: server, State: "unknown", Size: h.master(r)}
	ctx, cancel := context.WithTimeout(ctx, probeTime)
	defer cancel()
	lease, err := h.lease(ctx, server)
	switch {
	case errors.Is(err, errNoNetdata) || errors.Is(err, ErrAgentTooOld):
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
		// While this process downloads, the words are not yet true.
		if it.Error == unfinished {
			if h.mu.TryLock() {
				h.mu.Unlock()
			} else {
				it.Error, it.Pending = "", true
			}
		}
		if k == netdata.Hosting {
			it.NotIncluded = hostingNotIncluded
			for _, src := range h.hosting {
				p := r.parts[src.key]
				it.Parts = append(it.Parts, NetdataPart{Name: src.name, URL: src.url, Entries: p.Entries, FetchedAt: p.FetchedAt, Error: p.Error})
			}
		}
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

// QueueNetdata queues the job when there is something a server may have to hear: a file to
// send, or, for data that was removed, an enrolled server that may still hold it.
// Call it after a server's sync, and when an app or a rule that needs the data reaches one.
func (g *GuardDeps) QueueNetdata(ctx context.Context) error {
	if g.Jobs == nil {
		return nil
	}
	h := newNetdataHub(g)
	for _, k := range netdataKinds {
		r, err := h.row(ctx, k)
		if err != nil {
			return err
		}
		send := r.sha != ""
		if !send {
			servers, err := h.targets(ctx, r)
			if err != nil {
				return err
			}
			send = len(servers) > 1 // more than this server, which lost the file at the removal
		}
		if send {
			_, _, err = g.Jobs.EnqueueSystem(ctx, jobs.KindNetdataRefresh, time.Now())
			return err
		}
	}
	return nil
}

// AfterSync is SyncConfig.QueueNetdata: a server that was just synced may need a file. The
// job looks at every server itself.
func (g *GuardDeps) AfterSync(ctx context.Context, server string) {
	if err := g.QueueNetdata(ctx); err != nil {
		g.Log.Warn("the network data job was not queued", "server", server, "err", agent.CleanText(err.Error(), 200))
	}
}

// NetdataOnServer says whether a server has the current data of a kind ("tor", "country" or
// "hosting"); "" is this server. ok is false when nothing was downloaded.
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
