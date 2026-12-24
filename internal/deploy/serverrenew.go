package deploy

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
)

// Agent certificate renewal on the hub (plan 0033 D1, D2, ADR 0032). renewIfDue is the one
// renewal-only entry: server_info, the ops gate taken exclusively, and the exchange, bounded at 60 s
// per server. It never lists containers or applies routes. Three triggers call it: the daily
// housekeeping run, the end of a remote job, and "Renew now". It adds no timer,
// goroutine or job kind.

const (
	// RenewWithin is how long before its expiry a certificate is renewed (on the hub's clock).
	RenewWithin = 120 * 24 * time.Hour
	// RenewStable is how long a session must have been attached before it is asked to renew.
	RenewStable = 10 * time.Minute
	// RenewBound bounds one server's renewal.
	RenewBound = 60 * time.Second
	// Warn30 and Warn7 are the days left at which a certificate that was not renewed is a warning.
	Warn30 = 30 * 24 * time.Hour
	Warn7  = 7 * 24 * time.Hour
)

// RenewRegistry is what renewal needs of the registry: *servers.Registry.
type RenewRegistry interface {
	Get(ctx context.Context, name string) (servers.Server, error)
	List(ctx context.Context) ([]servers.Server, error)
	IssueNext(ctx context.Context, name string, csrDER []byte, baseSerial, actorKind, actorID string) (servers.Issued, error)
	FinishRenew(ctx context.Context, name, actorKind, actorID string, intent int64, err error)
	ExpireNext(ctx context.Context) ([]string, error)
	Paused(s servers.Server) (servers.Pause, bool)
}

// RenewState is what the last renewal attempt of a server did, kept in memory until the next one.
type RenewState struct {
	At      time.Time
	Done    bool   // the certificate was renewed and the session closed so that it dials with it
	Failed  string // the cleaned reason an attempt failed
	Skipped string // why the daily run did not renew, "skipped today: ..."
	Retried bool   // the end of a job already tried a skipped renewal once; no more until the next daily run
}

// RenewMode says who asks and whether the 120-day threshold is waived ("Renew now").
type RenewMode struct {
	ActorKind, ActorID string
	Waive              bool
	afterJob           bool // the end-of-job retry: it never restarts the 24 h window of the skip it retries
}

// SystemRenew is the mode of the daily run, the sync and the end of a job.
var SystemRenew = RenewMode{ActorKind: "system", ActorID: "system"}

// setRenewal records what an attempt did. A refusal does not replace a failure recorded in the last 24 hours with a
// weaker "skipped" (the failure is what the operator needs to see), and the end-of-job retry keeps
// the time of the skip it retries and marks it as used.
func (ss *ServerSync) setRenewal(name string, st RenewState, afterJob bool) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.renewal == nil {
		ss.renewal = map[string]RenewState{}
	}
	k := strings.ToLower(name)
	prev, had := ss.renewal[k]
	if had && st.Skipped != "" && prev.Failed != "" && st.At.Sub(prev.At) < 24*time.Hour {
		return // a newer skip does not hide a failure from today; one older than a day is replaced
	}
	if afterJob && had && !st.Done {
		st.At, st.Retried = prev.At, true
	}
	ss.renewal[k] = st
}

// startRenewing marks the exchange of a server as running; the false return means one already is.
func (ss *ServerSync) startRenewing(name string) (stop func(), ok bool) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.renewing == nil {
		ss.renewing = map[string]bool{}
	}
	k := strings.ToLower(name)
	if ss.renewing[k] {
		return nil, false
	}
	ss.renewing[k] = true
	return func() { ss.mu.Lock(); delete(ss.renewing, k); ss.mu.Unlock() }, true
}

// Renewal returns what the last renewal attempt of the server did (ok false: none since the start).
func (ss *ServerSync) Renewal(name string) (RenewState, bool) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	st, ok := ss.renewal[strings.ToLower(name)]
	return st, ok
}

func refusef(format string, a ...any) error {
	return &servers.RenewRefusal{Msg: fmt.Sprintf(format, a...)}
}

func notDue(msg string) error { return &servers.RenewRefusal{Msg: msg, NotDue: true} }

func (ss *ServerSync) renewEnabled() bool { return ss.cfg.Renew != nil }

func (ss *ServerSync) renewBound() time.Duration {
	if ss.cfg.RenewBound > 0 {
		return ss.cfg.RenewBound
	}
	return RenewBound
}

// RenewIfDue renews the certificate of the server whose current session is s, when every condition
// of D1 holds. It returns (true, nil) when the new certificate is installed on the agent and the
// session was closed so that the agent dials with it. A condition that does not hold is a
// *servers.RenewRefusal naming it (409 text for "Renew now"); any other error is a failed attempt.
func (ss *ServerSync) RenewIfDue(ctx context.Context, s *hub.Session, m RenewMode) (done bool, err error) {
	if !ss.renewEnabled() {
		return false, refusef("certificate renewal is off")
	}
	name := s.ID
	defer func() {
		st := RenewState{At: ss.cfg.Now()}
		var ref *servers.RenewRefusal
		switch {
		case err == nil:
			st.Done = true
		case errors.As(err, &ref):
			if ref.NotDue {
				return // nothing to say about a certificate that is not due
			}
			st.Skipped = ref.Msg
		default:
			st.Failed = agent.CleanText(err.Error(), 200)
		}
		ss.setRenewal(name, st, m.afterJob)
	}()
	now := ss.cfg.Now()
	row, err := ss.cfg.Renew.Get(ctx, name)
	if err != nil {
		return false, err
	}
	name = row.Name
	if row.State != servers.StateEnrolled || !row.OwnsSerial(s.Serial()) || ss.cfg.Resolver.cfg.Hub.Replaced(s) || isClosedSession(s) {
		return false, refusef("%s is offline", name)
	}
	if _, up := ss.cfg.Resolver.Upgrading(name); up {
		return false, refusef("%s is upgrading its agent; try again when it is back", name)
	}
	notAfter, perr := time.Parse(time.RFC3339, row.CertNotAfter)
	if perr != nil {
		return false, fmt.Errorf("the certificate's expiry is not readable")
	}
	if !now.Before(notAfter) {
		return false, refusef("%s's certificate expired on %s: re-enroll it", name, notAfter.UTC().Format(time.DateOnly))
	}
	if !m.Waive && notAfter.Sub(now) > RenewWithin {
		return false, notDue(name + "'s certificate is not due for renewal")
	}
	if p, paused := ss.cfg.Renew.Paused(row); paused {
		return false, refusef("renewal is paused: %s (see Needs attention)", p.Text(name))
	}
	if t, perr := time.Parse(time.RFC3339, row.NextIssuedAt); perr == nil && now.Sub(t) < servers.RenewalGap {
		return false, refusef("a renewal was issued at %s; it completes when %s reconnects", t.UTC().Format("2006-01-02 15:04 UTC"), name)
	}
	if age, stable := now.Sub(s.Since), renewStable(); age < stable {
		return false, refusef("%s connected %d minutes ago: wait until it has been connected for %d minutes", name, int(age/time.Minute), int(stable/time.Minute))
	}
	rctx, cancel := context.WithTimeout(ctx, ss.renewBound())
	defer cancel()
	ops := agentops.NewClient(&boundCaller{r: ss.cfg.Resolver, s: s, name: name})
	info, _, ierr := ops.ServerInfo(rctx)
	if agentops.IsTooOld(ierr) || errors.Is(ierr, hub.ErrNeedsV1) {
		return false, refusef("%s's agent cannot renew; upgrade it to the current agent before %s", name, notAfter.UTC().Format(time.DateOnly))
	}
	if ierr != nil {
		return false, fmt.Errorf("asking %s for its facts: %w", name, ierr)
	}
	if !info.HasCap(agent.CapIdentity) {
		return false, refusef("%s's agent cannot renew; upgrade it to the current agent before %s", name, notAfter.UTC().Format(time.DateOnly))
	}
	if f := s.Facts(); f.InstanceChanged || (row.InstanceID != "" && info.Instance != row.InstanceID) {
		return false, refusef("%s's Docker identity changed: revoke it, or re-enroll it if you reinstalled or moved it", name)
	}
	// The gate, taken exclusively: no job starts on this server until the exchange is over, and the
	// session is closed before the gate is given back, so open log streams end with it.
	stop, mine := ss.startRenewing(name)
	if !mine {
		return false, refusef("a renewal of %s is already running", name)
	}
	defer stop()
	release, ok := ss.cfg.Resolver.TryExclusive(name)
	if !ok {
		return false, refusef("a deploy or another operation is running on %s", name)
	}
	defer release()
	return true, ss.exchange(rctx, s, ops, row, m)
}

func isClosedSession(s *hub.Session) bool {
	select {
	case <-s.Closed():
		return true
	default:
		return false
	}
}

// exchange is D2: the agent makes a key and a request, the hub signs it and stores it as next, the
// agent installs the certificate, the hub closes the session. A failure before the issue leaves
// nothing behind on the hub; one after it leaves an unused next that expires after 7 days.
func (ss *ServerSync) exchange(ctx context.Context, s *hub.Session, ops *agentops.Client, row servers.Server, m RenewMode) error {
	name := row.Name
	csrPEM, err := ops.IdentityCSR(ctx)
	if err != nil {
		return fmt.Errorf("the agent of %s could not make a new key: %s", name, cleanOpErr(err))
	}
	blk, rest := pem.Decode([]byte(csrPEM))
	if blk == nil || blk.Type != "CERTIFICATE REQUEST" || len(strings.TrimSpace(string(rest))) != 0 {
		return fmt.Errorf("the agent of %s sent no usable certificate request", name)
	}
	// A renewal replaces the key: a certificate is never issued for the one the session already holds.
	if req, perr := x509.ParseCertificateRequest(blk.Bytes); perr == nil && s.CertKeyIs(req.RawSubjectPublicKeyInfo) {
		return fmt.Errorf("the agent of %s asked for a certificate for the key it already has; nothing was issued", name)
	}
	iss, err := ss.cfg.Renew.IssueNext(ctx, name, blk.Bytes, s.Serial(), m.ActorKind, m.ActorID)
	switch {
	case errors.Is(err, servers.ErrRenewalPending):
		return refusef("a renewal was issued less than a day ago; it completes when %s reconnects", name)
	case errors.Is(err, servers.ErrRenewalPaused):
		return refusef("renewal is paused: a second connection or a replaced certificate of %s was seen (see Needs attention)", name)
	case errors.Is(err, servers.ErrNotEnrolled):
		return refusef("%s is offline", name)
	case err != nil:
		return fmt.Errorf("issuing the certificate: %s", cleanOpErr(err))
	}
	// A next certificate is stored: from here the session ends whatever the install answered, and
	// it is this session that ends, not whichever one the name has by then. Disconnected, never
	// revoked: the agent dials again within seconds, with the new certificate if it took it and
	// with the old one if not.
	defer func() {
		if ss.cfg.Disconnect != nil {
			ss.cfg.Disconnect(s, "renewed")
		}
	}()
	caPEM := ""
	if ss.cfg.CAPEM != nil {
		caPEM = string(ss.cfg.CAPEM())
	}
	certPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: iss.Cert.DER}))
	if err := ops.IdentityInstall(ctx, certPEM, caPEM); err != nil {
		// The next stays registered (the agent may have it); it expires after 7 days, or the next
		// attempt replaces it. Only an answer from the agent is a refusal; a timeout or a broken
		// connection leaves it unknown whether the certificate was written.
		var oe *agent.OpError
		msg := "did not take"
		if !errors.As(err, &oe) {
			msg = "may not have taken"
		}
		ierr := fmt.Errorf("the agent of %s %s the new certificate: %s", name, msg, cleanOpErr(err))
		ss.cfg.Renew.FinishRenew(ctx, name, m.ActorKind, m.ActorID, iss.Intent, ierr)
		return ierr
	}
	renewPause("renew:installed") // the agent has the certificate; its session is still open
	ss.cfg.Renew.FinishRenew(ctx, name, m.ActorKind, m.ActorID, iss.Intent, nil)
	ss.cfg.Log.Info("a server's certificate was renewed; its session was closed so that it connects with the new one", "server", name, "serial", iss.Cert.Serial)
	return nil
}

func cleanOpErr(err error) string {
	var oe *agent.OpError
	if errors.As(err, &oe) {
		return agent.CleanText(oe.Msg, 160)
	}
	return agent.CleanText(err.Error(), 160)
}

// dueSoon reports whether a certificate is within the renewal threshold.
func (ss *ServerSync) dueSoon(row servers.Server) bool {
	t, err := time.Parse(time.RFC3339, row.CertNotAfter)
	return err == nil && row.State == servers.StateEnrolled && t.Sub(ss.cfg.Now()) <= RenewWithin
}

// RenewAfterJob is the end of a remote job: when a renewal is due and was skipped today (the server
// was busy at the daily run), it is tried once now. The job no longer holds the gate. The one try
// is all there is until the next daily run: a lasting refusal costs no server_info after every job.
func (ss *ServerSync) RenewAfterJob(ctx context.Context, server string) {
	if !ss.renewEnabled() {
		return
	}
	st, ok := ss.Renewal(server)
	if !ok || st.Skipped == "" || st.Retried || ss.cfg.Now().Sub(st.At) > 24*time.Hour {
		return
	}
	s, ok := ss.cfg.Resolver.CurrentSynced(ctx, RemoteServer(server))
	if !ok {
		return
	}
	m := SystemRenew
	m.afterJob = true
	if _, err := ss.RenewIfDue(ctx, s, m); err != nil {
		var ref *servers.RenewRefusal
		if !errors.As(err, &ref) {
			ss.cfg.Log.Warn("a server's certificate could not be renewed", "server", server, "err", agent.CleanText(err.Error(), 200))
		}
	}
}

// RenewNow is servers.renew: the threshold waived, every other condition kept.
func (ss *ServerSync) RenewNow(ctx context.Context, name, actorKind, actorID string) (servers.RenewOut, error) {
	if !ss.renewEnabled() {
		return servers.RenewOut{}, refusef("certificate renewal is off")
	}
	row, err := ss.cfg.Renew.Get(ctx, name)
	if err != nil {
		return servers.RenewOut{}, err
	}
	s, ok := ss.cfg.Resolver.cfg.Hub.Get(row.Name)
	if row.State != servers.StateEnrolled || !ok || !row.OwnsSerial(s.Serial()) {
		return servers.RenewOut{}, refusef("%s is offline", row.Name)
	}
	rctx, cancel := context.WithTimeout(ctx, ss.renewBound()+10*time.Second)
	defer cancel()
	if _, err := ss.RenewIfDue(rctx, s, RenewMode{ActorKind: actorKind, ActorID: actorID, Waive: true}); err != nil {
		return servers.RenewOut{}, err
	}
	return servers.RenewOut{Name: row.Name, Installed: true}, nil
}

// DailyServerCerts is the daily housekeeping run's part for the servers' certificates: it clears
// unused next certificates older than 7 days, warns about certificates at 30 and 7 days left
// without a renewal, and renews each connected, synced server past the threshold, one at a time,
// each bound at RenewBound, all inside ctx (the housekeeping task's own bound). It returns one
// sentence for the run's summary ("" when there is nothing to say).
func (ss *ServerSync) DailyServerCerts(ctx context.Context) string {
	if !ss.renewEnabled() {
		return ""
	}
	var renewed, skipped []string
	if names, err := ss.cfg.Renew.ExpireNext(ctx); err != nil {
		ss.cfg.Log.Warn("unused renewals could not be cleared", "err", agent.CleanText(err.Error(), 120))
	} else {
		for _, n := range names {
			ss.auditSystem(ctx, n)
		}
	}
	rows, err := ss.cfg.Renew.List(ctx)
	if err != nil {
		ss.cfg.Log.Warn("the servers could not be listed for the certificate check", "err", agent.CleanText(err.Error(), 120))
		return ""
	}
	// Soonest expiry first: if the run's time ends, what is left out has the most time.
	slices.SortStableFunc(rows, func(a, b servers.Server) int { return strings.Compare(a.CertNotAfter, b.CertNotAfter) })
	for _, row := range rows {
		if row.State != servers.StateEnrolled {
			ss.resolve("server_cert_expiring:" + strings.ToLower(row.Name))
			continue
		}
		justRenewed := false
		if ss.dueSoon(row) {
			switch msg := ss.dailyRenew(ctx, row); {
			case msg == "":
				renewed = append(renewed, row.Name)
				justRenewed = true
			default:
				skipped = append(skipped, row.Name+" ("+msg+")")
			}
		}
		// The warning does not depend on the run's own bound: the row is read again (a renewal
		// just changed it) under a short bound of its own, even when ctx has ended.
		wctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		cur, gerr := ss.cfg.Renew.Get(wctx, row.Name)
		wcancel()
		if gerr == nil {
			ss.warnExpiry(cur, justRenewed)
		}
	}
	var parts []string
	if len(renewed) > 0 {
		parts = append(parts, "server certificates renewed: "+strings.Join(renewed, ", "))
	}
	if len(skipped) > 0 {
		parts = append(parts, "server certificates not renewed today: "+strings.Join(skipped, ", "))
	}
	return strings.Join(parts, "; ")
}

// dailyRenew tries one server and returns "" when it was renewed, or the reason it was not. A
// server that is not connected and synced, or that the task bound ended before it, is recorded.
func (ss *ServerSync) dailyRenew(ctx context.Context, row servers.Server) string {
	record := func(msg string) string {
		ss.setRenewal(row.Name, RenewState{At: ss.cfg.Now(), Skipped: msg}, false)
		return msg
	}
	if ctx.Err() != nil {
		return record("not reached before the daily task's time was up")
	}
	s, ok := ss.cfg.Resolver.CurrentSynced(ctx, RemoteServer(row.Name))
	if !ok {
		return record("not connected and checked")
	}
	rctx, cancel := context.WithTimeout(ctx, ss.renewBound())
	defer cancel()
	_, err := ss.RenewIfDue(rctx, s, SystemRenew)
	if err == nil {
		return ""
	}
	var ref *servers.RenewRefusal
	if errors.As(err, &ref) {
		return strings.TrimPrefix(ref.Msg, row.Name+" ")
	}
	if rctx.Err() != nil || ctx.Err() != nil {
		return "it did not answer in time"
	}
	return agent.CleanText(err.Error(), 120)
}

// warnExpiry raises (or closes) the 30- and 7-day warning of one server. An active pause is named,
// with its reason and when it ends.
//
// Nothing is said (raised or closed) in the run that just installed a new certificate. A pending
// next that is not used yet does not silence the alert: when installs fail every day the daily run
// issues again, so a pending next is always there, and the alert must go on.
func (ss *ServerSync) warnExpiry(row servers.Server, justRenewed bool) {
	if justRenewed {
		return
	}
	key := "server_cert_expiring:" + strings.ToLower(row.Name)
	t, err := time.Parse(time.RFC3339, row.CertNotAfter)
	if err != nil || row.State != servers.StateEnrolled {
		ss.resolve(key)
		return
	}
	left := t.Sub(ss.cfg.Now())
	if left > Warn30 {
		ss.resolve(key)
		return
	}
	days := int(left / (24 * time.Hour))
	title := row.Name + "'s certificate expires in " + strconv.Itoa(max(days, 0)) + " days"
	detail := ""
	switch {
	case left <= 0:
		title = row.Name + "'s certificate has expired"
		detail = "Re-enroll it: ask for a new token (servers add " + row.Name + " --reenroll) and run serverdock agent enroll --force on it."
	default:
		if p, paused := ss.cfg.Renew.Paused(row); paused {
			detail = "Renewal is paused since " + p.Since.UTC().Format("2006-01-02 15:04 UTC") + ": " + p.Text(row.Name) + ". Revoke and re-enroll it, or wait until " + p.Until.UTC().Format("2006-01-02 15:04 UTC") + "."
		} else if st, ok := ss.Renewal(row.Name); ok && st.Failed != "" {
			detail = "It was not renewed: " + st.Failed + ". Use Renew now, or re-enroll it before it expires."
		} else if row.NextIssuedAt != "" {
			detail = "A new certificate was issued on " + issuedDate(row.NextIssuedAt) + " and is not in use yet. Use Renew now, or re-enroll it before it expires."
		} else if ok && st.Skipped != "" {
			detail = "It was not renewed: " + st.Skipped + ". Use Renew now, or re-enroll it before it expires."
		} else {
			detail = "It has not been renewed yet. Use Renew now, or re-enroll it before it expires."
		}
	}
	ss.raise(alerts.Alert{Key: key, Kind: alerts.KindServerCertExpiring, Title: title, Detail: detail})
}

func issuedDate(stamp string) string {
	if t, err := time.Parse(time.RFC3339, stamp); err == nil {
		return t.UTC().Format(time.DateOnly)
	}
	return stamp
}

// SignalAlert turns a hub signal into an alert (loud for the two takeover signals) or nothing.
func (ss *ServerSync) SignalAlert(sg hub.Signal) {
	name := sg.Server
	switch sg.Kind {
	case hub.SignalTakeover:
		ss.raise(alerts.Alert{Key: "server_session_takeover:" + strings.ToLower(name), Kind: alerts.KindServerTakeover,
			Title:  "Two connections for " + name + " were live at once",
			Detail: "Two connections for " + name + " were live at once, from " + sg.From + " and " + sg.To + ". If you did not run a second copy of " + name + "'s agent, revoke it and re-enroll. Renewal of its certificate is paused for 24 hours."})
	case hub.SignalOldCert:
		ss.raise(alerts.Alert{Key: "server_old_cert_in_use:" + strings.ToLower(name), Kind: alerts.KindServerOldCert,
			Title:  "A replaced certificate of " + name + " is still trying to connect",
			Detail: "A replaced certificate of " + name + " tried to connect from " + sg.From + " more than 15 minutes after it was replaced. The real agent switches within seconds, so this may be a copy of its key. If you did not expect it, revoke " + name + " and re-enroll. Renewal of its certificate is paused for 24 hours."})
	}
}

// auditSystem writes a system audit pair for a renewal housekeeping step (no key, no secret).
func (ss *ServerSync) auditSystem(ctx context.Context, name string) {
	if ss.cfg.Audit == nil {
		return
	}
	e := audit.Entry{ActorKind: "system", ActorID: "system", Action: "servers.renew", Target: name, Risk: "mutate",
		Phase: audit.PhaseIntent, Result: audit.ResultPending, ArgsJSON: `{"cleared_unused_next":true}`}
	id, err := ss.cfg.Audit.Append(ctx, e)
	if err == nil {
		e.Phase, e.Result, e.IntentID, e.ArgsJSON, e.Error = audit.PhaseOutcome, audit.ResultOK, id, "", ""
		_, err = ss.cfg.Audit.Append(ctx, e)
	}
	if err != nil {
		ss.cfg.Log.Warn("the audit rows of a cleared renewal could not be written", "server", name, "err", agent.CleanText(err.Error(), 120))
	}
}
