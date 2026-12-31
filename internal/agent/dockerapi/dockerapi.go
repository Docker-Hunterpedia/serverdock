// Package dockerapi is a minimal Docker Engine API client over the unix
// socket: logs, images, containers, one network and events (ADR 0012). Paths
// are fixed, identifiers are validated, request bodies are Go types that hold
// only the fields ServerDock may set, and there is no shell.
package dockerapi

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// DefaultSocket is the standard Docker socket path.
const DefaultSocket = "/var/run/docker.sock"

// maxFrame bounds one multiplexed log frame.
const maxFrame = 4 << 20

const (
	// MinAPIVersion is the oldest Engine API we accept: Docker Engine 25
	// (maintainer decision Q7, plan 0002). Older daemons are refused.
	MinAPIVersion = "1.44"
	// MaxAPIVersion is the newest API we speak. The client uses
	// min(daemon API, MaxAPIVersion).
	MaxAPIVersion = "1.52"
	// DefaultCallTimeout bounds one short call (inspect, ping, version).
	DefaultCallTimeout = 30 * time.Second
	// stopMargin is added to stop?t=N so the call outlives the daemon's grace.
	stopMargin  = 15 * time.Second
	dialTimeout = 5 * time.Second
	maxBody     = 4 << 20
)

// Client talks to the Docker Engine over a unix socket. Every request goes
// through call (bounded by a per-call deadline) or stream (bounded only by its
// context); there is no transport-wide ResponseHeaderTimeout, which would cut
// legitimate long calls such as stop?t=N.
type Client struct {
	hc     *http.Client
	socket string // the daemon's socket (ExecStdin dials it itself to half-close stdin)

	short time.Duration // deadline for short calls; DefaultCallTimeout, shortened in tests
	slack time.Duration // added to a stop or restart grace period; stopMargin, shortened in tests
	// volRemove is the deadline of VolumeRemove: VolumeRemoveTimeout, shortened in tests.
	volRemove time.Duration

	mu     sync.Mutex
	prefix string // "/v1.xx" once negotiated; success is cached, failure is not
	apiVer string
}

// New returns a client for the socket at path. The http.Client has no Timeout:
// log streams are long-lived and are cancelled only through their context.
func New(socket string) *Client {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: dialTimeout}
			return d.DialContext(ctx, "unix", socket)
		},
		// At most one idle connection, bounded per host (the socket is the only host).
		// Not MaxIdleConns: that global limit evicts the oldest idle connection, and
		// under concurrent calls Go can hand that same connection to a request at the
		// same moment, which then fails with "putIdleConn: too many idle connections".
		// A POST (container start, say) is never retried, so a deploy failed on it in
		// CI (TestIdleLimitDoesNotBreakConcurrentPosts reproduces it).
		// Why: for a bodyless response (204, as a container start answers), Go's readLoop
		// puts the connection back in the idle pool BEFORE it hands the response to the
		// caller, and the global MaxIdleConns LRU eviction triggered by another goroutine's
		// put can close it in that window. MaxIdleConnsPerHost lets the owning readLoop
		// decide after the delivery. Never add MaxIdleConns back "for safety".
		MaxIdleConnsPerHost: 1,
		IdleConnTimeout:     0,
	}
	// A redirect is never followed: the daemon does not redirect, and a followed
	// one could carry a request header (X-Registry-Auth) to another place.
	hc := &http.Client{Transport: newClosing(tr), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &Client{hc: hc, socket: socket, short: DefaultCallTimeout, slack: stopMargin, volRemove: VolumeRemoveTimeout}
}

// Close releases the client's idle connections. In-flight calls are not
// interrupted (cancel their contexts); the client stays usable afterwards, and
// keeps no connection any more.
func (c *Client) Close() { c.hc.CloseIdleConnections() }

// closing is a transport that keeps idle connections until it is closed. An http.Transport
// starts to keep them again with the next request, and a clean-up can outlive Close: its
// connection would stay open for good, since they have no idle time limit.
type closing struct {
	keep, once *http.Transport
	closed     atomic.Bool
}

func newClosing(keep *http.Transport) *closing {
	once := keep.Clone()
	once.DisableKeepAlives = true
	return &closing{keep: keep, once: once}
}

func (t *closing) RoundTrip(r *http.Request) (*http.Response, error) {
	if t.closed.Load() {
		return t.once.RoundTrip(r)
	}
	resp, err := t.keep.RoundTrip(r)
	if t.closed.Load() { // closed while it ran: do not keep this one either
		t.keep.CloseIdleConnections()
	}
	return resp, err
}

// CloseIdleConnections is what http.Client.CloseIdleConnections calls.
func (t *closing) CloseIdleConnections() {
	t.closed.Store(true)
	t.keep.CloseIdleConnections()
}

// parseAPI parses "major.minor".
func parseAPI(v string) (major, minor int, err error) {
	a, b, ok := strings.Cut(v, ".")
	if !ok {
		return 0, 0, fmt.Errorf("bad API version %q", v)
	}
	if major, err = strconv.Atoi(a); err == nil {
		minor, err = strconv.Atoi(b)
	}
	if err != nil || major < 0 || minor < 0 {
		return 0, 0, fmt.Errorf("bad API version %q", v)
	}
	return major, minor, nil
}

func apiLess(a, b string) bool {
	am, an, _ := parseAPI(a)
	bm, bn, _ := parseAPI(b)
	return am < bm || (am == bm && an < bn)
}

// negotiate returns the "/v<version>" path prefix, pinging the daemon on first
// use. c.mu is never held across the ping, so a caller waits only on its own
// context (two first calls may both ping; that is cheap and harmless). A failed
// or refused negotiation is not cached, so a daemon that comes up or is
// upgraded later is picked up on the next call.
func (c *Client) negotiate(ctx context.Context) (string, error) {
	c.mu.Lock()
	prefix := c.prefix
	c.mu.Unlock()
	if prefix != "" {
		return prefix, nil
	}
	pctx, cancel := context.WithTimeout(ctx, c.short)
	defer cancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, "http://docker/_ping", nil)
	if err != nil {
		return "", err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("dockerapi: ping: %w", err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("dockerapi: ping: status %d", resp.StatusCode)
	}
	server := resp.Header.Get("API-Version")
	if _, _, err := parseAPI(server); err != nil {
		return "", fmt.Errorf("dockerapi: ping: %w", err)
	}
	if apiLess(server, MinAPIVersion) {
		return "", fmt.Errorf("dockerapi: Docker API %s is too old; ServerDock needs Docker Engine 25+ (API %s)", server, MinAPIVersion)
	}
	use := server
	if apiLess(MaxAPIVersion, server) {
		use = MaxAPIVersion
	}
	c.mu.Lock()
	c.apiVer, c.prefix = use, "/v"+use
	prefix = c.prefix
	c.mu.Unlock()
	return prefix, nil
}

// forget drops the cached API version so the next call pings again. It runs on
// connection-level errors (the daemon may have restarted or been upgraded) and
// on a 400 (the daemon no longer accepts the negotiated version).
func (c *Client) forget() {
	c.mu.Lock()
	c.prefix, c.apiVer = "", ""
	c.mu.Unlock()
}

// NegotiatedAPI returns the API version in use, or "" before the first
// successful call.
func (c *Client) NegotiatedAPI() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.apiVer
}

// call performs one request bounded by timeout (covering headers and the whole
// body, which is capped at 4 MiB) and returns the status and body. reqBody, if
// non-nil, is sent as application/json.
func (c *Client) call(ctx context.Context, timeout time.Duration, method, path string, reqBody []byte) (int, []byte, error) {
	prefix, err := c.negotiate(ctx)
	if err != nil {
		return 0, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var rdr io.Reader
	if reqBody != nil {
		rdr = bytes.NewReader(reqBody)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+prefix+path, rdr)
	if err != nil {
		return 0, nil, err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		if ctx.Err() == nil {
			c.forget() // not our own deadline or cancel: the daemon may have changed
		}
		return 0, nil, fmt.Errorf("dockerapi: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusBadRequest {
		c.forget()
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return 0, nil, fmt.Errorf("dockerapi: %w", err)
	}
	return resp.StatusCode, body, nil
}

// stream starts a request whose response body lives as long as ctx (log
// follow, events, image pull). Only a 200 response is returned; any other
// status becomes an *APIError. The body is unbounded, but the response headers
// must arrive within the short deadline: a daemon that accepts the request and
// never answers does not hold the caller. reqBody, if non-nil, is sent as
// application/json.
func (c *Client) stream(ctx context.Context, method, path string, reqBody []byte) (*http.Response, error) {
	return c.streamWith(ctx, method, path, reqBody, nil, nil)
}

// streamWith is stream with request headers and an optional scrub for the text
// of an error response: a registry or the daemon could echo a header value
// back, so scrub (when set) runs on the raw error body before it is cleaned
// into an *APIError. The headers go on this request only.
func (c *Client) streamWith(ctx context.Context, method, path string, reqBody []byte, hdr map[string]string, scrub func(string) string) (*http.Response, error) {
	prefix, err := c.negotiate(ctx)
	if err != nil {
		return nil, err
	}
	sctx, cancel := context.WithCancel(ctx)
	var rdr io.Reader
	if reqBody != nil {
		rdr = bytes.NewReader(reqBody)
	}
	req, err := http.NewRequestWithContext(sctx, method, "http://docker"+prefix+path, rdr)
	if err != nil {
		cancel()
		return nil, err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	hdrTimer := time.AfterFunc(c.short, cancel)
	resp, err := c.hc.Do(req)
	timedOut := !hdrTimer.Stop() // true when the timer fired (before or just after headers)
	if err != nil {
		cancel()
		if timedOut && ctx.Err() == nil {
			return nil, fmt.Errorf("dockerapi: no response headers within %v: %w", c.short, context.DeadlineExceeded)
		}
		if ctx.Err() == nil {
			c.forget()
		}
		return nil, fmt.Errorf("dockerapi: %w", err)
	}
	if timedOut && ctx.Err() == nil {
		resp.Body.Close()
		cancel()
		return nil, fmt.Errorf("dockerapi: no response headers within %v: %w", c.short, context.DeadlineExceeded)
	}
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusBadRequest {
			c.forget()
		}
		// The error body is read under the short deadline too: a daemon that
		// sends headers and then stalls must not hold the caller (Events).
		bt := time.AfterFunc(c.short, cancel)
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		bt.Stop()
		resp.Body.Close()
		cancel()
		return nil, newAPIErrorScrub(path, resp.StatusCode, body, scrub)
	}
	resp.Body = &cancelBody{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

// cancelBody releases the stream's context when the body is closed.
type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

// Info reports the engine and the negotiated API version (for the startup log).
// It reads /version only: Facts is the one reader of both endpoints, and Info and
// DataRoot share its two parsers, so no field is read by two different pieces of code.
func (c *Client) Info(ctx context.Context) (engine, api string, err error) {
	v, err := c.readVersion(ctx)
	if err != nil {
		return "", "", err
	}
	return v.Version, c.NegotiatedAPI(), nil
}

// readVersion reads /version: the engine's version string and its newest API.
func (c *Client) readVersion(ctx context.Context) (versionFacts, error) {
	st, body, err := c.call(ctx, c.short, http.MethodGet, "/version", nil)
	if err != nil {
		return versionFacts{}, err
	}
	if err := statusErr("version", st, body, http.StatusOK); err != nil {
		return versionFacts{}, err
	}
	var v struct {
		Version    string
		APIVersion string `json:"ApiVersion"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return versionFacts{}, fmt.Errorf("dockerapi: version: %w", err)
	}
	return versionFacts{Version: agent.CleanText(v.Version, 64), APIVersion: agent.CleanText(v.APIVersion, 16)}, nil
}

type versionFacts struct{ Version, APIVersion string }

// infoFacts is what /info gives that ServerDock keeps.
type infoFacts struct {
	ID                string
	MemTotal          int64
	NCPU              int
	Containers        int // all containers, running or not
	ContainersRunning int
	DockerRootDir     string // cleaned, for display (HostFacts)
	// FirewallBackend is in /info from API 1.49.
	FirewallBackend struct{ Driver string }
	// DriverStatus and Containerd say whether images are in containerd's store, and where.
	DriverStatus [][]string
	Containerd   struct{ Address string }
	rawRoot      string // as Docker sent it: the path itself, for the bind rules
}

// readInfo reads /info: memory, CPUs and the data root.
func (c *Client) readInfo(ctx context.Context) (infoFacts, error) {
	st, body, err := c.call(ctx, c.short, http.MethodGet, "/info", nil)
	if err != nil {
		return infoFacts{}, err
	}
	if err := statusErr("info", st, body, http.StatusOK); err != nil {
		return infoFacts{}, err
	}
	var i infoFacts
	if err := json.Unmarshal(body, &i); err != nil {
		return infoFacts{}, fmt.Errorf("dockerapi: info: %w", err)
	}
	i.MemTotal, i.NCPU = max(i.MemTotal, 0), max(i.NCPU, 0)
	i.Containers, i.ContainersRunning = max(i.Containers, 0), max(i.ContainersRunning, 0)
	i.rawRoot = i.DockerRootDir
	i.DockerRootDir = agent.CleanText(i.DockerRootDir, 512)
	return i, nil
}

// Counts returns how many containers exist and how many run, from one short GET /info
// (plan 0017 D4). Only system.docker calls it, on a page load.
func (c *Client) Counts(ctx context.Context) (running, total int, err error) {
	i, err := c.readInfo(ctx)
	if err != nil {
		return 0, 0, err
	}
	return i.ContainersRunning, i.Containers, nil
}

// Stop stops a container, giving it graceSeconds before the daemon kills it.
// The call is bounded by graceSeconds plus a margin, not by the 30 s default.
func (c *Client) Stop(ctx context.Context, id string, graceSeconds int) error {
	if !agent.ValidContainerID(id) {
		return errors.New("dockerapi: invalid container id")
	}
	if graceSeconds < 0 || graceSeconds > 3600 {
		return errors.New("dockerapi: stop grace out of range")
	}
	timeout := time.Duration(graceSeconds)*time.Second + c.slack
	st, body, err := c.call(ctx, timeout, http.MethodPost, "/containers/"+url.PathEscape(id)+"/stop?t="+strconv.Itoa(graceSeconds), nil)
	if err != nil {
		return err
	}
	return statusErr("container stop", st, body, http.StatusNoContent, http.StatusNotModified)
}

var _ agent.FollowLogSource = (*Client)(nil)

// Logs streams a container's logs (stdout and stderr, following) into w until
// ctx is cancelled or the container's log stream ends. For non-TTY containers
// the 8-byte-header multiplexed stream is demultiplexed; for TTY containers
// the raw stream is copied.
func (c *Client) Logs(ctx context.Context, id string, tail int, w io.Writer) error {
	return c.LogsFollow(ctx, id, tail, true, w)
}

// LogsFollow is Logs with an explicit follow flag. With follow false Docker
// ends the stream after the tail, so the call returns when the tail is written.
func (c *Client) LogsFollow(ctx context.Context, id string, tail int, follow bool, w io.Writer) error {
	return c.logs(ctx, id, tail, follow, time.Time{}, w)
}

// LogsSince is LogsFollow (not following) for output since t only: a zero t means
// all of it. The BuildKit readiness failure uses it with the container's last start,
// so one app's build never shows an earlier run's lines (another app's build).
func (c *Client) LogsSince(ctx context.Context, id string, tail int, since time.Time, w io.Writer) error {
	return c.logs(ctx, id, tail, false, since, w)
}

// OwnedLogs is a log source for a remote agent: it reads only containers that
// carry this agent's own instance label (plan 0031 D2, D3). A container without it,
// whatever its name, is refused with agent.ErrRefusedUnowned.
type OwnedLogs struct {
	c        *Client
	instance string
}

var _ agent.FollowLogSource = (*OwnedLogs)(nil)

// NewOwnedLogs returns the log source that reads only containers labelled with instance.
func NewOwnedLogs(c *Client, instance string) *OwnedLogs { return &OwnedLogs{c: c, instance: instance} }

// Logs streams the tail and follows (agent.LogSource).
func (o *OwnedLogs) Logs(ctx context.Context, id string, tail int, w io.Writer) error {
	return o.LogsFollow(ctx, id, tail, true, w)
}

// LogsFollow streams the tail, following or not (agent.FollowLogSource).
func (o *OwnedLogs) LogsFollow(ctx context.Context, id string, tail int, follow bool, w io.Writer) error {
	if o.instance == "" {
		return agent.ErrRefusedUnowned // fail closed: no own instance, no logs
	}
	return o.c.logsOwned(ctx, id, tail, follow, time.Time{}, o.instance, w)
}

func (c *Client) logs(ctx context.Context, id string, tail int, follow bool, since time.Time, w io.Writer) error {
	return c.logsOwned(ctx, id, tail, follow, since, "", w)
}

// fullIDRe is the full id Docker reports for a container.
var fullIDRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9a-f]{64}$`) })

// logsOwned reads the container's logs. The inspect that reads Config.Tty also reads
// the labels and the full id: with owner set, a container that does not carry
// serverdock.instance=owner is refused, and the logs request then uses the inspected
// 64-hex id, never the name or prefix the caller sent, so a name re-pointed between
// the two calls cannot read another container.
func (c *Client) logsOwned(ctx context.Context, id string, tail int, follow bool, since time.Time, owner string, w io.Writer) error {
	if !agent.ValidContainerID(id) {
		return errors.New("dockerapi: invalid container id")
	}
	if tail < agent.MinTail || tail > agent.MaxTail {
		return errors.New("dockerapi: tail out of range")
	}
	followV := "0"
	if follow {
		followV = "1"
	}
	q := url.Values{"follow": {followV}, "stdout": {"1"}, "stderr": {"1"}, "tail": {strconv.Itoa(tail)}}
	if !since.IsZero() {
		q.Set("since", fmt.Sprintf("%d.%09d", since.Unix(), since.Nanosecond()))
	}
	return c.readLogs(ctx, id, owner, q, w)
}

// readLogs is the log request with the query q, for logsOwned and logsWindow.
func (c *Client) readLogs(ctx context.Context, id, owner string, q url.Values, w io.Writer) error {
	if !agent.ValidContainerID(id) {
		return errors.New("dockerapi: invalid container id")
	}
	esc := url.PathEscape(id)
	var info struct {
		ID     string `json:"Id"`
		Config struct {
			Tty    bool
			Labels map[string]string
		}
	}
	st, body, err := c.call(ctx, c.short, http.MethodGet, "/containers/"+esc+"/json", nil)
	if err != nil {
		return err
	}
	if st != http.StatusOK {
		return fmt.Errorf("dockerapi: inspect: status %d", st)
	}
	if err := json.Unmarshal(body, &info); err != nil {
		return fmt.Errorf("dockerapi: inspect: %w", err)
	}
	if owner != "" && info.Config.Labels["serverdock.instance"] != owner {
		return agent.ErrRefusedUnowned
	}
	if fullIDRe().MatchString(info.ID) {
		esc = info.ID
	} else if owner != "" {
		return errors.New("dockerapi: inspect: no container id")
	}
	resp, err := c.stream(ctx, http.MethodGet, "/containers/"+esc+"/logs?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if info.Config.Tty {
		_, err = io.Copy(w, resp.Body)
	} else {
		err = demuxLog(w, resp.Body, q.Get("follow") == "1")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// Demux copies the payloads of a Docker multiplexed stream (8-byte header:
// stream type, 3 zero bytes, big-endian uint32 length) to dst, stdout and
// stderr interleaved.
func Demux(dst io.Writer, src io.Reader) error {
	var hdr [8]byte
	for {
		if _, err := io.ReadFull(src, hdr[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return nil // clean end at a frame boundary
			}
			return err
		}
		if hdr[0] > 2 {
			return fmt.Errorf("dockerapi: bad stream type %d", hdr[0])
		}
		n := binary.BigEndian.Uint32(hdr[4:])
		if n > maxFrame {
			return fmt.Errorf("dockerapi: frame too large (%d)", n)
		}
		if _, err := io.CopyN(dst, src, int64(n)); err != nil {
			if errors.Is(err, io.EOF) {
				return io.ErrUnexpectedEOF
			}
			return err
		}
	}
}

// DataRoot returns the daemon's data root (Docker Root Dir) from /info. The
// agent checks free space there before a pull, and a create's bind check asks for
// it once. It is the DockerRootDir of Facts, read without /version.
func (c *Client) DataRoot(ctx context.Context) (string, error) {
	i, err := c.readInfo(ctx)
	if err != nil {
		return "", err
	}
	// The RAW path, never the cleaned one: cleaning removes characters, so the cleaned text
	// can name a different directory than the daemon's, and the bind rules judge this path.
	return i.rawRoot, nil
}

// ImageStore is where Docker keeps what it loads.
type ImageStore struct {
	Root string // the data root, as Docker sent it
	// Containerd is set with the containerd image store; Socket is then containerd's.
	Containerd bool
	Socket     string
}

// ImageStore reads the data root and the image store from /info.
func (c *Client) ImageStore(ctx context.Context) (ImageStore, error) {
	i, err := c.readInfo(ctx)
	if err != nil {
		return ImageStore{}, err
	}
	s := ImageStore{Root: i.rawRoot, Socket: i.Containerd.Address}
	for _, kv := range i.DriverStatus {
		if len(kv) == 2 && kv[0] == "driver-type" && strings.HasPrefix(kv[1], "io.containerd.snapshotter.") {
			s.Containerd = true
		}
	}
	return s, nil
}

// HostFacts is what the control plane keeps about the Docker host (in memory):
// the engine, its API, memory, CPUs and data root.
type HostFacts struct {
	// FirewallBackend is the daemon's firewall ("iptables", "nftables"); "" before API 1.49.
	FirewallBackend string
	Version         string // the engine's version string, cleaned and capped (never parsed here)
	// DaemonAPIVersion is the newest API the daemon supports (/version ApiVersion),
	// not the version the client negotiated (NegotiatedAPI).
	DaemonAPIVersion string
	MemTotal         int64 // bytes
	NCPU             int
	DockerRootDir    string
	// ID is Docker's own id of this daemon ("" when it reports none).
	ID string
}

// Facts reads /version and /info. Info and DataRoot are each one half of it.
func (c *Client) Facts(ctx context.Context) (HostFacts, error) {
	v, err := c.readVersion(ctx)
	if err != nil {
		return HostFacts{}, err
	}
	i, err := c.readInfo(ctx)
	if err != nil {
		return HostFacts{}, err
	}
	// A daemon that reports no memory or no CPUs (or a reply that is not /info) is a failed
	// read: a total of 0 would make every limit look too large, or be taken for a real host.
	if i.MemTotal <= 0 || i.NCPU <= 0 {
		return HostFacts{}, errors.New("dockerapi: info: the daemon reported no memory or no CPUs")
	}
	return HostFacts{Version: v.Version, DaemonAPIVersion: v.APIVersion, MemTotal: i.MemTotal, NCPU: i.NCPU, DockerRootDir: i.DockerRootDir, FirewallBackend: agent.CleanText(i.FirewallBackend.Driver, 32), ID: agent.CleanText(i.ID, 64)}, nil
}

// ParseEngineVersion reads the major and minor number from the start of an
// engine version string ("28.0.1", "28.0.0-rc.1", "25.0.3+azure"). It is
// lenient about what follows and strict about the start: anything that does not
// begin with digits, a dot and digits is ok=false, and the caller then makes no
// claim about the version.
func ParseEngineVersion(s string) (major, minor int, ok bool) {
	num := func(s string) (n int, rest string, ok bool) {
		i := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == 0 || i > 6 {
			return 0, s, false
		}
		n, _ = strconv.Atoi(s[:i])
		return n, s[i:], true
	}
	major, rest, ok := num(s)
	if !ok || !strings.HasPrefix(rest, ".") {
		return 0, 0, false
	}
	minor, _, ok = num(rest[1:])
	if !ok {
		return 0, 0, false
	}
	return major, minor, true
}

// Pre28 reports whether the engine version is known and older than 28.0.0.
// known is false when the string is not recognised: nothing is then claimed.
func Pre28(version string) (pre, known bool) {
	major, _, ok := ParseEngineVersion(version)
	if !ok {
		return false, false
	}
	return major < 28, true
}
