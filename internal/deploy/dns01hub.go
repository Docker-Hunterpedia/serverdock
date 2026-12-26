package deploy

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// The hub's question to an enrolled server with DNS-01 names (plan 0041): dns01_next stays
// open, the server answers it with the next TXT record its proxy needs, and the hub makes the
// record, so the zone's token never leaves the hub. Everything in the answer is treated as
// hostile. One goroutine and one of the session's streams per such server, only while it has
// such a name and is connected.

const (
	dns01PerHour = 120 // requests of one server, refused ones included
	dns01OpenMax = 8   // records of one server younger than challengeStale
	// dns01ZoneMax is the most rows of one server in one zone, of any age: what creates and
	// removals that keep failing may pile up there. Over it only that zone waits.
	dns01ZoneMax  = 32
	dns01Refusals = 10 // in one session, then the hub stops asking it
	dns01DelayMax = 5 * time.Minute
	// dns01Share is the most Cloudflare calls one server's requests may cause in one
	// cloudflare.RateWindow, so that other servers and the pages always have room in the
	// hub's shared budget. A name costs dns01NameCalls: its record is read and made, then
	// read and removed.
	dns01Share     = cloudflare.MaxCalls / 4
	dns01NameCalls = 4
)

// Tests shorten these.
var (
	dns01Wait  = agent.MaxDNS01Wait
	dns01Delay = time.Second
)

// dns01Asks is what ServerSync keeps of the questions, by lower-case server name.
type dns01Asks struct {
	mu      sync.Mutex
	loops   map[string]*dns01Loop
	used    map[string][]time.Time // the requests of the last hour, across sessions
	stopped map[string]uint64      // the session the hub stopped asking
	calls   map[string][]dns01Cost // Cloudflare calls of the last window, across sessions
	swept   map[string]time.Time   // the last sweep at a server's limit
	running sync.WaitGroup         // the loops, ended ones too until they have returned (tests wait for them)
}

// maySweep lets a server's limit sweep its left-over rows once a window: rows that cannot
// be removed must not use up the server's share.
func (a *dns01Asks) maySweep(server string, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.swept == nil {
		a.swept = map[string]time.Time{}
	}
	if t, ok := a.swept[server]; ok && now.Sub(t) < cloudflare.RateWindow {
		return false
	}
	a.swept[server] = now
	return true
}

// dns01Cost is calls set aside for a server. name is the record whose removal they include,
// "" for none or once it was used.
type dns01Cost struct {
	at   time.Time
	n    int
	name string
}

// pay sets n calls of server's share aside, or reports that the share has no room for them.
func (a *dns01Asks) pay(server string, now time.Time, n int, name string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.calls == nil {
		a.calls = map[string][]dns01Cost{}
	}
	c := a.calls[server]
	for len(c) > 0 && now.Sub(c[0].at) >= cloudflare.RateWindow {
		c = c[1:]
	}
	spent := 0
	for _, x := range c {
		spent += x.n
	}
	ok := spent+n <= dns01Share
	if ok {
		c = append(c, dns01Cost{at: now, n: n, name: name})
	}
	a.calls[server] = c
	return ok
}

// prepaid reports, once, whether the removal of the record was paid for with its making.
func (a *dns01Asks) prepaid(server, name string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, x := range a.calls[server] {
		if x.name == name {
			a.calls[server][i].name = ""
			return true
		}
	}
	return false
}

type dns01Loop struct {
	cancel context.CancelFunc
	again  bool // asked to start while it ran: look once more before ending
}

func (a *dns01Asks) stop(server string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if l := a.loops[server]; l != nil {
		l.cancel()
		delete(a.loops, server)
	}
}

// allow counts one request of server and reports whether it is within the hour's limit.
func (a *dns01Asks) allow(server string, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.used == nil {
		a.used = map[string][]time.Time{}
	}
	u := a.used[server]
	for len(u) > 0 && now.Sub(u[0]) >= time.Hour {
		u = u[1:]
	}
	ok := len(u) < dns01PerHour
	if ok {
		u = append(u, now)
	}
	a.used[server] = u
	return ok
}

// syncDNS01 starts or stops the question to a server, after its sync.
func (ss *ServerSync) syncDNS01(server string, _ *Lease) { ss.DNS01Changed(server) }

// dns01Names are the DNS-01 names of the apps on server.
func (ss *ServerSync) dns01Names(ctx context.Context, server string) ([]string, error) {
	all, err := domainstore.NamesByServer(ctx, ss.cfg.DB.R)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range all {
		if n.DNS && strings.EqualFold(n.Server, server) {
			out = append(out, n.Name)
		}
	}
	arriving, err := ss.arrivingDNS01(ctx, server) // plan 0046 A
	return append(out, arriving...), err
}

// DNS01Changed starts the question to server when it has a DNS-01 name and none runs, and
// ends it when the last such name is gone. It does not wait.
func (ss *ServerSync) DNS01Changed(server string) {
	if ss.cfg.DNS01 == nil {
		return
	}
	k := strings.ToLower(server)
	names, err := ss.dns01Names(context.Background(), server)
	if err != nil {
		ss.cfg.Log.Warn("the DNS-01 names of a server could not be read", "server", server, "err", err.Error())
		return
	}
	if len(names) == 0 {
		ss.dns01.stop(k)
		ss.resolveDNS01(server, "")
		ss.resolveDNS01(server, ":panel")
		return
	}
	a := &ss.dns01
	a.mu.Lock()
	defer a.mu.Unlock()
	if l := a.loops[k]; l != nil {
		l.again = true
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	l := &dns01Loop{cancel: cancel}
	if a.loops == nil {
		a.loops = map[string]*dns01Loop{}
	}
	a.loops[k] = l
	a.running.Go(func() { ss.askDNS01(ctx, server, l) })
}

// endDNS01 drops the loop unless it was asked to look once more.
func (ss *ServerSync) endDNS01(k string, l *dns01Loop) bool {
	a := &ss.dns01
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.loops[k] != l {
		return true
	}
	if l.again {
		l.again = false
		return false
	}
	l.cancel()
	delete(a.loops, k)
	return true
}

func (ss *ServerSync) resolveDNS01(server, key string) {
	if ss.cfg.Resolve != nil {
		ss.cfg.Resolve(alerts.DNS01Refused(server, key, "").Key)
	}
}

func (ss *ServerSync) raiseDNS01(server, key, why string) {
	if ss.cfg.Raise != nil {
		ss.cfg.Raise(alerts.DNS01Refused(server, key, why))
	}
}

// warnPanelCovered says in Needs attention which DNS-01 name the hub answers nothing for,
// since it covers a name of the panel: a --panel-host given at a later start cannot be refused.
func (ss *ServerSync) warnPanelCovered(ctx context.Context, server string, names []string) {
	panel, err := ss.panelNames(ctx)
	if err != nil {
		return
	}
	for _, n := range names {
		if p := coveredPanelName(dnsBase(n), panel); p != "" {
			ss.raiseDNS01(server, ":panel", "The DNS check of "+n+" on "+server+" covers the panel's name "+agent.CleanText(p, 253)+
				", so ServerDock makes no DNS record for it. Remove that domain, or give the panel a name outside it.")
			return
		}
	}
	ss.resolveDNS01(server, ":panel")
}

func (ss *ServerSync) panelNames(ctx context.Context) ([]string, error) {
	var hosts []string
	if ss.cfg.PanelHosts != nil {
		hosts = ss.cfg.PanelHosts()
	}
	return panelNames(ctx, ss.cfg.DB.R, hosts)
}

// askDNS01 is the loop of one server. It ends when the server has no DNS-01 name, cannot be
// reached (its next sync starts it again), or was refused too often in this session.
func (ss *ServerSync) askDNS01(ctx context.Context, server string, l *dns01Loop) {
	k := strings.ToLower(server)
	var (
		lease    *Lease
		done     *proxyspec.DNS01Done
		delay    time.Duration // before the next question
		backoff  time.Duration
		refusals int
		seq      uint64
		warned   bool
	)
	slower := func() {
		backoff = min(max(2*backoff, dns01Delay), dns01DelayMax)
		delay = backoff
	}
	for {
		if delay > 0 {
			t := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
			delay = 0
		}
		names, err := ss.dns01Names(ctx, server)
		if err != nil || len(names) == 0 {
			if ss.endDNS01(k, l) {
				return
			}
			continue
		}
		if lease == nil {
			if lease, err = ss.cfg.Resolver.ForQuestion(ctx, RemoteServer(server)); err != nil {
				lease = nil
				if ss.endDNS01(k, l) {
					return
				}
				slower()
				continue
			}
			if lease.Seq != seq {
				seq, refusals, warned = lease.Seq, 0, false
			}
		}
		ss.dns01.mu.Lock()
		stopped := ss.dns01.stopped[k] == seq
		ss.dns01.mu.Unlock()
		if stopped {
			if ss.endDNS01(k, l) {
				return
			}
			lease = nil
			slower()
			continue
		}
		if !warned {
			ss.warnPanelCovered(ctx, server, names)
			warned = true
		}
		asked := time.Now()
		req, err := lease.Ops.DNS01Next(ctx, agentops.DNS01NextArgs{WaitS: int(dns01Wait / time.Second), Done: done})
		refused := false
		switch {
		case ctx.Err() != nil:
			return
		case errors.Is(err, agentops.ErrBadReply):
			refused = true
		case err != nil:
			lease = nil // the session may be gone: ask the resolver again
			slower()
			continue
		}
		done = nil
		if err == nil {
			if req == (proxyspec.DNS01Request{}) {
				if time.Since(asked) < dns01Wait/2 {
					slower() // an empty answer that did not wait
				} else {
					backoff = 0
				}
				continue
			}
			code, stale := ss.dns01Handle(ctx, server, lease.Seq, req)
			if stale { // a new session is offered the record again
				lease = nil
				slower()
				continue
			}
			refused = code == domains.CodeDNSRefused
			done = &proxyspec.DNS01Done{ID: req.ID, OK: code == "", Code: code}
		}
		if done != nil && done.Code == domains.CodeDNSLimit {
			// Not a refusal: the loop goes on. The wait does not double, since the records'
			// removals, which make room, are queued behind.
			delay = dns01Delay
			continue
		}
		if !refused {
			backoff = 0
			ss.resolveDNS01(server, "")
			continue
		}
		if refusals++; refusals >= dns01Refusals {
			ss.dns01.mu.Lock()
			if ss.dns01.stopped == nil {
				ss.dns01.stopped = map[string]uint64{}
			}
			ss.dns01.stopped[k] = seq
			ss.dns01.mu.Unlock()
			ss.raiseDNS01(server, "", server+" asked for DNS records that ServerDock refused 10 times, so it is not asked again until it reconnects. Its certificates by DNS check are not renewed meanwhile.")
			continue // ends above
		}
		slower()
	}
}

// dns01Handle does one request of server, in session seq, and returns "" or why not. stale
// means that the session ended meanwhile: nothing is answered, and the server offers the
// record again in the next one.
func (ss *ServerSync) dns01Handle(ctx context.Context, server string, seq uint64, req proxyspec.DNS01Request) (code string, stale bool) {
	const refused = domains.CodeDNSRefused
	s := ss.cfg.DNS01
	if !ss.dns01.allow(strings.ToLower(server), ss.cfg.Now()) {
		return domains.CodeDNSLimit, false
	}
	base, ok := strings.CutPrefix(req.Name, challengeLabel)
	if req.ID <= 0 || !ok || !challengeValue(req.Value) || len(req.Name) > 253 {
		return refused, false
	}
	// The server's session, asked again right before anything changes.
	current := func(ctx context.Context) error {
		if sn, ok := ss.cfg.Resolver.CurrentSynced(ctx, RemoteServer(server)); !ok || sn.Seq != seq {
			return errors.New("the server's session ended")
		}
		return nil
	}
	allowed := func(ctx context.Context) error {
		if err := current(ctx); err != nil {
			return err
		}
		if _, ok, err := domainstore.DNSNameZone(ctx, ss.cfg.DB.R, server, base); err != nil || !ok {
			return errNotOurCheck
		}
		panel, err := ss.panelNames(ctx)
		if err != nil || coveredPanelName(base, panel) != "" {
			return errNotOurCheck
		}
		return nil
	}
	if current(ctx) != nil {
		return "", true
	}
	var err error
	k, record := strings.ToLower(server), req.Name+" "+req.Value
	switch req.Op {
	case proxyspec.DNS01Present:
		if allowed(ctx) != nil {
			return refused, false
		}
		if code := ss.dns01Room(ctx, server, base, req); code != "" {
			return code, false
		}
		if !ss.dns01.pay(k, ss.cfg.Now(), dns01NameCalls, record) {
			return domains.CodeDNSLimit, false
		}
		err = s.present(ctx, server, req.Name, req.Value, allowed)
	case proxyspec.DNS01Cleanup:
		// Only rows this server's own presents made match, whatever it names.
		var rows []domainstore.Challenge
		rows, err = domainstore.Challenges(ctx, ss.cfg.DB.R, `server_name = ? COLLATE NOCASE AND name = ? AND content = ?`, server, req.Name, req.Value)
		if err == nil && len(rows) > 0 {
			if !ss.dns01.prepaid(k, record) && !ss.dns01.pay(k, ss.cfg.Now(), 2, "") {
				return domains.CodeDNSLimit, false
			}
			err = s.cleanUp(ctx, server, req.Name, req.Value)
		}
	default:
		return refused, false
	}
	var ce *domains.CheckError
	switch {
	case err == nil:
		return "", false
	case current(ctx) != nil:
		return "", true
	case errors.As(err, &ce):
		ss.cfg.Log.Warn("a DNS record a server asked for was not made", "server", server, "name", req.Name, "err", err.Error())
		return ce.Code, false
	}
	ss.cfg.Log.Warn("a DNS record a server asked for was not removed", "server", server, "name", req.Name, "err", err.Error())
	return domains.CodeDNSAPIDown, false
}

// dns01Room returns "" when the server may have one more record for base, or why not. Young
// rows count for the server; rows that could not be removed count only for their own zone,
// so one broken zone does not hold up the others.
func (ss *ServerSync) dns01Room(ctx context.Context, server, base string, req proxyspec.DNS01Request) string {
	s := ss.cfg.DNS01
	zone, ok, err := domainstore.DNSNameZone(ctx, ss.cfg.DB.R, server, base)
	if err != nil || !ok {
		return domains.CodeDNSAPIDown
	}
	stale := s.now().Add(-challengeStale).UTC().Format(domainstore.TimeLayout)
	var all, young, old, inZone int // old: what a sweep would try, and so pays for
	count := func() error {
		return ss.cfg.DB.R.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE created_at >= ?1), count(*) FILTER (WHERE created_at < ?1 AND `+zoneAnswers+`),
			count(*) FILTER (WHERE zone_id = ?2)
			FROM dns_records WHERE kind = 'challenge' AND server_name = ?3 COLLATE NOCASE AND NOT (name = ?4 AND content = ?5)`,
			stale, zone, server, req.Name, req.Value).Scan(&all, &young, &old, &inZone)
	}
	err = count()
	k := strings.ToLower(server)
	// At the limit the left-over rows are swept first (plan 0041).
	if err == nil && all >= dns01OpenMax && old > 0 && ss.dns01.maySweep(k, ss.cfg.Now()) &&
		ss.dns01.pay(k, ss.cfg.Now(), 2*min(old, challengeSweep), "") {
		s.sweepChallenges(ctx, `server_name = ? COLLATE NOCASE`, server)
		err = count()
	}
	switch {
	case err != nil:
		return domains.CodeDNSAPIDown
	case young >= dns01OpenMax || inZone >= dns01ZoneMax:
		return domains.CodeDNSLimit
	}
	return ""
}
