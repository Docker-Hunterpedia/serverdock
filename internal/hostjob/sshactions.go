package hostjob

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// The actions of SSH protection (plan 0060 D6). All are for a signed-in administrator. The
// change itself is a host job; Keep and Go back go to root's helper in the request; the
// countdown reads root's files and never asks root.

// Action names.
const (
	ActionSSHSet     = "host.ssh_set"
	ActionSSHKeep    = "host.ssh_keep"
	ActionSSHBack    = "host.ssh_back"
	ActionSSHWait    = "host.ssh_wait"
	ActionSSHSignIns = "host.ssh_signins"
)

// Fixed texts and alert titles.
const (
	TextSSHNoSignIn = "No new sign-in with a key has been seen. Sign in with a key in a new window, or tick that you did not test SSH."

	AlertSSHChanged  = "SSH sign-in settings were changed"
	AlertSSHWeakened = "SSH protection was weakened"

	// signInsEvery is how often the journal is read at most (D4).
	signInsEvery = 5 * time.Second
	// sshOverdueAfter is root's own grace after the deadline.
	sshOverdueAfter = time.Minute
	// FailedQuiet is the number of failed connections in 24 hours that is told when
	// passwords are not off.
	FailedQuiet = 500
)

// SSHSetIn is the input of host.ssh_set.
type SSHSetIn struct {
	Password string `json:"password" doc:"off, or own (the server's own setting counts)"`
	Root     string `json:"root" doc:"keys, off or own"`
	Seen     string `json:"seen" doc:"protection.seen of host.ssh_keys: refused when the settings differ"`
}

// Validate implements actions.Validator.
func (in SSHSetIn) Validate() error {
	if !(SSHSettings{Password: in.Password, Root: in.Root}).Valid() || !ValidSSHSeen(in.Seen) {
		return errors.New("password is off or own, root is keys, off or own, and seen is what host.ssh_keys gave")
	}
	return nil
}

// SSHKeepIn is the input of host.ssh_keep.
type SSHKeepIn struct {
	ID    string `json:"id" doc:"the change's id"`
	Proof string `json:"proof" doc:"signin: a new sign-in with a key was seen; tick: SSH was not tested"`
}

// Validate implements actions.Validator.
func (in SSHKeepIn) Validate() error {
	if !ValidID(in.ID) || in.Proof != ProofSignIn && in.Proof != ProofTick {
		return errors.New("needs the change's id, and signin or tick")
	}
	return nil
}

// SSHBackIn is the input of host.ssh_back.
type SSHBackIn struct {
	ID string `json:"id"`
}

// Validate implements actions.Validator.
func (in SSHBackIn) Validate() error {
	if !ValidID(in.ID) {
		return errors.New("needs the change's id")
	}
	return nil
}

// SSHDone is the output of host.ssh_keep and host.ssh_back.
type SSHDone struct {
	Done bool `json:"done"`
}

// SSHWaitOut is what root's files say of a change, without asking root.
type SSHWaitOut struct {
	Change *SSHWait `json:"change,omitempty"`
	// Mine: this session made the change, so only it can keep it.
	Mine bool `json:"mine"`
	// Last is the last change: kept, or not.
	LastID     string `json:"last_id"`
	LastKept   bool   `json:"last_kept"`
	Password   string `json:"password"`
	Root       string `json:"root"`
	ConsoleOff bool   `json:"console_off"`
}

// SSHSignInsOut is the sign-ins, and, while a change waits, the one that lets it be kept.
type SSHSignInsOut struct {
	SSHSignIns
	Proof *KeySignIn `json:"proof,omitempty" doc:"a new sign-in with a key of an account that can act as root"`
	Other *KeySignIn `json:"other,omitempty" doc:"a new sign-in that does not count for Keep"`
	// OtherFromHere: other came from this server or a container on it.
	OtherFromHere bool `json:"other_from_here,omitempty"`
}

type signInCache struct {
	sync.Mutex
	at   time.Time
	data SSHSignIns
}

// signIns reads the journal through the read helper, at most every few seconds.
func (d *Deps) signIns(ctx context.Context) (SSHSignIns, error) {
	d.signInCache.Lock()
	defer d.signInCache.Unlock()
	if !d.signInCache.at.IsZero() && d.now().Sub(d.signInCache.at) < signInsEvery {
		return d.signInCache.data, nil
	}
	var out SSHSignIns
	if err := d.ask(ctx, ReadSignIns, nil, &out); err != nil {
		return SSHSignIns{}, err
	}
	d.signInCache.at, d.signInCache.data = d.now(), out
	return out, nil
}

// newSignIns are the sign-ins with a key that began after SSH loaded the change: the newest
// that counts for Keep, and the newest that does not. One from here (fromHere) never counts.
func newSignIns(c SSHChange, keys []KeySignIn, fromHere func(string) bool) (proof, other *KeySignIn) {
	boot := strings.ReplaceAll(c.BootID, "-", "")
	for i := range keys {
		k := keys[i]
		if c.LoadNS <= 0 || k.Boot != boot || k.Mono <= c.LoadNS/1000 || slices.Contains(c.Before, k.PID) {
			continue
		}
		if !fromHere(k.Address) && slices.ContainsFunc(c.Provers, func(p SSHProver) bool {
			return p.Account == k.Account && slices.Contains(p.Fingerprints, k.Fingerprint)
		}) {
			proof = &k
		} else {
			other = &k
		}
	}
	return proof, other
}

func (d *Deps) sshSignIns(ctx context.Context) (SSHSignInsOut, error) {
	data, err := d.signIns(ctx)
	if err != nil {
		return SSHSignInsOut{}, err
	}
	out := SSHSignInsOut{SSHSignIns: data}
	if c, waiting, err := ReadSSHChange(d.FS, d.currentBootID()); err == nil && waiting {
		here := d.fromThisServer()
		out.Proof, out.Other = newSignIns(c, data.Keys, here)
		out.OtherFromHere = out.Other != nil && here(out.Other.Address)
	}
	d.judgeSignIns(ctx, data)
	return out, nil
}

// judgeSignIns raises and closes the two alerts of failed sign-ins (D5). There is no process
// that watches: it is looked at by the daily run and by a page view.
func (d *Deps) judgeSignIns(ctx context.Context, data SSHSignIns) {
	if d.SSHAlerts == nil || !data.Known {
		return
	}
	for _, g := range data.Guessed {
		d.SSHAlerts.SSHGuessed(g.Address, g.Account)
	}
	switch {
	case data.Judged:
		d.SSHAlerts.SSHJudged()
		if len(data.Guessed) == 0 {
			d.SSHAlerts.SSHGuessedOver()
		}
	default:
		d.SSHAlerts.SSHUnjudged()
	}
	if data.Failed <= FailedQuiet {
		if !data.More {
			d.SSHAlerts.SSHFailuresOver()
		}
		return
	}
	// Whether passwords work is what root says: the service cannot read every file.
	var keys SSHData
	if d.askRoot(ctx, RootReadKeys, &keys) != nil {
		return
	}
	if keys.SSH.AcceptsPasswords == PasswordOff {
		d.SSHAlerts.SSHFailuresOver()
		return
	}
	d.SSHAlerts.SSHFailures(data.Failed)
}

// EndOverdue asks root once when a change waits past its time, or its record cannot be
// read: that read runs the way back. Nothing else would, when its timer was never armed: the
// change refuses every job (D3).
func (d *Deps) EndOverdue(ctx context.Context) {
	c, waiting, err := ReadSSHChange(d.FS, d.currentBootID())
	mono := Monotonic
	if d.Mono != nil {
		mono = d.Mono
	}
	if err == nil && (!waiting || mono() <= c.Deadline+int64(sshOverdueAfter)) {
		return
	}
	var keys SSHData
	if err := d.askRoot(ctx, RootReadKeys, &keys); err != nil {
		d.log().Warn("a change of SSH that is past its time could not be ended", "err", err.Error())
	}
}

// judgeNotice tells of a way back that failed, from what root says of it (D3).
func (d *Deps) judgeNotice(p SSHProtection) {
	switch {
	case d.SSHAlerts == nil:
	case p.Notice != "":
		d.SSHAlerts.SSHWayFailed(p.Notice)
	case p.State == SSHReady:
		d.SSHAlerts.SSHWayFine()
	}
}

// CheckSSHWayBack asks root once when the last change was not kept: whoever asked for it may
// have closed the browser. It is called at the start and daily.
func (d *Deps) CheckSSHWayBack(ctx context.Context) {
	if checks.HostJobsAvailability(d.FS) != checks.HostJobsOn {
		return
	}
	last := ReadSSHLast(d.FS)
	if last.ID == "" || SSHKept(d.FS, last, last.ID) {
		return
	}
	if _, err := d.sshKeys(ctx); err != nil {
		d.log().Warn("the last SSH change could not be looked at", "err", err.Error())
	}
}

// DailySSH is the daily look at the sign-ins. It does nothing without the server buttons.
func (d *Deps) DailySSH(ctx context.Context) {
	if checks.HostJobsAvailability(d.FS) != checks.HostJobsOn {
		return
	}
	d.CheckSSHWayBack(ctx)
	data, err := d.signIns(ctx)
	if err != nil {
		d.log().Warn("the SSH sign-ins could not be looked at", "err", err.Error())
		return
	}
	d.judgeSignIns(ctx, data)
}

func (d *Deps) sshWait(c actions.Call) SSHWaitOut {
	s, _ := ReadSSHSettings(d.FS)
	last := ReadSSHLast(d.FS)
	out := SSHWaitOut{LastID: last.ID, LastKept: SSHKept(d.FS, last, last.ID), Password: s.Password, Root: s.Root}
	_, err := d.FS.Lstat(SSHOffMarker)
	out.ConsoleOff = err == nil
	change, waiting, err := ReadSSHChange(d.FS, d.currentBootID())
	if err == nil && waiting {
		mono := Monotonic
		if d.Mono != nil {
			mono = d.Mono
		}
		out.Change = &SSHWait{ID: change.ID, SecondsLeft: int(max(0, change.Deadline-mono()) / int64(time.Second)),
			Password: change.New.Password, Root: change.New.Root, Unfinished: change.LoadNS <= 0}
		out.Mine = change.Session == c.Actor.SessionID()
	}
	return out
}

// quick asks root's helper for a change that is done in the request.
func (d *Deps) quick(ctx context.Context, job string, values map[string]string) (SSHDone, error) {
	switch checks.HostJobsAvailability(d.FS) {
	case checks.HostJobsOn:
	case checks.HostJobsOff:
		return SSHDone{}, actions.Conflict("%s", TextConsoleOff)
	default:
		return SSHDone{}, actions.Conflict("%s", TextNotOn)
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return SSHDone{}, err
	}
	// Going back may take a moment; a caller that goes away does not stop it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
	defer cancel()
	res, err := Call(ctx, d.socket(), Request{ID: hex.EncodeToString(b), Job: job, Values: Values(values)}, nil)
	switch {
	case errors.Is(err, ErrNotReached):
		return SSHDone{}, actions.Unavailable(TextNotReached)
	case err != nil:
		return SSHDone{}, actions.Unavailable(TextUnknown)
	case res.State != StateSucceeded:
		return SSHDone{}, actions.Conflict("%s", reasonText(job, res.Reason))
	}
	return SSHDone{Done: true}, nil
}

// weakens says the change takes a limit of ServerDock's away or loosens one.
func weakens(old, next SSHSettings) bool {
	return old.Password == SSHOff && next.Password != SSHOff ||
		old.Root == SSHOff && next.Root != SSHOff || old.Root == SSHKeys && next.Root == SSHOwn
}

func registerSSH(r *actions.Registry, d *Deps) {
	const needs = " Needs a signed-in session"
	actions.Register(r, actions.Def[SSHSetIn, EnqueueOut]{
		Name: ActionSSHSet, Summary: "Turn SSH sign-in by password off or limit root's sign-in. A stricter setting goes back by itself unless host.ssh_keep confirms it within 3 minutes." + needs + " and a recent two-factor code.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, RecentCode: true,
		Target: func(in SSHSetIn) string { return "password " + in.Password + ", root " + in.Root },
		Execute: func(ctx context.Context, c actions.Call, in SSHSetIn) (EnqueueOut, error) {
			if c.Actor.SessionID() == "" {
				return EnqueueOut{}, actions.Unavailable("this needs a signed-in session")
			}
			return d.enqueue(ctx, c, JobSSHSet, map[string]string{"password": in.Password, "root": in.Root, "seen": in.Seen, "session": c.Actor.SessionID()})
		},
	})
	actions.Register(r, actions.Def[SSHKeepIn, SSHDone]{
		Name: ActionSSHKeep, Summary: "Keep the SSH change that waits. Only the session that made it can." + needs + ".",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in SSHKeepIn) string { return "kept after: " + in.Proof },
		Execute: func(ctx context.Context, c actions.Call, in SSHKeepIn) (SSHDone, error) {
			if in.Proof == ProofSignIn {
				change, waiting, err := ReadSSHChange(d.FS, d.currentBootID())
				if err == nil && waiting {
					data, err := d.signIns(ctx)
					if err != nil {
						return SSHDone{}, err
					}
					if proof, _ := newSignIns(change, data.Keys, d.fromThisServer()); proof == nil {
						return SSHDone{}, actions.Conflict("%s", TextSSHNoSignIn)
					}
				}
			}
			return d.quick(ctx, QuickSSHKeep, map[string]string{"id": in.ID, "proof": in.Proof, "session": c.Actor.SessionID()})
		},
	})
	actions.Register(r, actions.Def[SSHBackIn, SSHDone]{
		Name: ActionSSHBack, Summary: "Take the SSH change that waits back now." + needs + ".",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(SSHBackIn) string { return "SSH settings" },
		Execute: func(ctx context.Context, _ actions.Call, in SSHBackIn) (SSHDone, error) {
			return d.quick(ctx, QuickSSHBack, map[string]string{"id": in.ID})
		},
	})
	actions.Register(r, actions.Def[actions.None, SSHWaitOut]{
		Name: ActionSSHWait, Summary: "The SSH change that waits for Keep and ServerDock's two settings, from files. Session only.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(_ context.Context, c actions.Call, _ actions.None) (SSHWaitOut, error) { return d.sshWait(c), nil },
	})
	actions.Register(r, actions.Def[actions.None, SSHSignInsOut]{
		Name: ActionSSHSignIns, Summary: "SSH sign-ins of the last 24 hours: failed connections by address, and sign-ins with a key. No name of a failed try. Session only.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (SSHSignInsOut, error) {
			return d.sshSignIns(ctx)
		},
	})
}
