package hostpanel

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/cfranges"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/connproof"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostfw"
	. "github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// The service's side of the firewall (plan 0050): the actions, the one timer that exists
// only while a change waits, and the sync after the public ports change. It reads root's
// files; only root changes anything.

// The actions.
const (
	ActionFirewall      = "host.firewall"
	ActionFirewallSet   = "host.firewall_set"
	ActionFirewallKeep  = "host.firewall_keep"
	ActionFirewallBack  = "host.firewall_back"
	ActionFirewallEvent = "host.firewall_recorded"
)

// CodeKeepRetry is the error code of a Keep that the page sends again on a new connection.
const CodeKeepRetry = "keep_retry"

// The fixed texts.
const (
	TextKeepRetry   = "This connection is older than the new rules. Trying again on a new one."
	TextKeepSession = "Only the session that made the change can keep it. It goes back by itself."
	TextNoProxy     = "ServerDock's own proxy does not serve this panel, so it cannot prove that you would still get in. The firewall was not changed."
	TextNotOwn      = "Your own address is not in the list, so SSH would be closed to you. Nothing was changed."
	TextWentBack    = "That change already went back."
	TextRestoreFail = "The old rules could not be loaded; the firewall is off."
	textFWRemoved   = "The firewall should be on, and its rules are gone. Turn it on again on the Firewall tab of the server."
	textFWNotLoaded = "The firewall should be on, and its rules were not loaded at boot. See `systemctl status serverdock-firewall` on the server."
	alertFWTitle    = "The server's firewall is not on"
	syncRetries     = 5
	syncRetryWait   = 3 * time.Second
	timerMargin     = 3 * time.Second
	// overdueWait is how long past its time a change is left to the timer before root is
	// asked to take it back, and how long between two such questions.
	overdueWait = 10 * time.Second
	overdueNext = time.Minute

	alertFWPortsTitle = "The firewall could not be brought up to date with the open ports"
	textFWPorts       = "A port that was opened may still be closed, or a closed one open. Open the Firewall tab of the server."
	textFWIface       = "The way to the internet now leaves by a VPN or container interface, which the firewall lets everything in from. The open ports are not brought up to date until that changes. Open the Firewall tab of the server."
	firewallAskLimit  = 45 * time.Second
)

// PortApp is the app or database behind one of ServerDock's own ports.
type PortApp struct {
	Service string `json:"service" doc:"<project>/<service>"`
	// Database: database access, closed with databases.close_access. Web: the app's public
	// HTTP port, cleared with services.set_public_port. Neither: ports.close.
	Database bool `json:"database,omitempty"`
	Web      bool `json:"web,omitempty"`
}

// firewallSide is what the service keeps about the firewall between two calls: nothing
// runs while no change waits.
type firewallSide struct {
	read sync.Mutex // one root read at a time

	mu      sync.Mutex
	waiting string // the change that waits
	timer   *time.Timer
	ready   bool // the public ports were sent once: a sync before would remove them
	syncing bool
	again   bool
	stopped bool
	wg      sync.WaitGroup
	state   string // what root last read, "" after a change until the next read
	stale   bool   // a sync failed for good, and no later one succeeded

	// ctx ends what runs on the side when ServerDock stops.
	ctx    context.Context
	cancel context.CancelFunc
}

// context is the side's own, made at the first use. The lock is held.
func (s *firewallSide) context() context.Context {
	if s.ctx == nil {
		s.ctx, s.cancel = context.WithCancel(context.Background())
	}
	return s.ctx
}

// FirewallState is what root last read of the firewall, "" when nothing was read since it
// was changed.
func (d *Deps) FirewallState() string {
	d.fw.mu.Lock()
	defer d.fw.mu.Unlock()
	return d.fw.state
}

func (d *Deps) firewallSaw(state string) {
	d.fw.mu.Lock()
	d.fw.state = state
	d.fw.mu.Unlock()
}

func (d *Deps) mono() int64 {
	if d.Mono != nil {
		return d.Mono()
	}
	return connproof.Now()
}

func (d *Deps) fwPending() (hostfw.Change, hostfw.Settings, bool, error) {
	return hostfw.ReadPending(d.FS, d.UID, d.GID, d.currentBootID())
}

func (d *Deps) fwSettings() (hostfw.Settings, error) {
	return hostfw.ReadSettings(d.FS, d.UID, d.GID)
}

// quick asks root for one quick change and returns why it did not happen, "" when it did.
func (d *Deps) quick(ctx context.Context, name string, values map[string]string, into any) (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, firewallAskLimit)
	defer cancel()
	res, err := Call(ctx, d.socket(), Request{ID: hex.EncodeToString(b), Job: name, Values: Values(values)}, nil)
	switch {
	case errors.Is(err, ErrNotReached):
		return "", actions.Unavailable(TextNotReached)
	case err != nil:
		return "", actions.Unavailable(TextUnknown)
	case res.State != StateSucceeded:
		if res.Reason == "" {
			res.Reason = ReasonCommand
		}
		return res.Reason, nil
	}
	if into != nil && json.Unmarshal(res.Data, into) != nil {
		return "", actions.Unavailable(TextUnknown)
	}
	return "", nil
}

// FirewallOut is the output of host.firewall.
type FirewallOut struct {
	State     string              `json:"state" doc:"on, off, waiting, removed, not_loaded, restore_failed, console_off or unknown"`
	On        bool                `json:"on" doc:"the confirmed rules are loaded"`
	SSH       string              `json:"ssh" doc:"everybody or these"`
	Addresses []string            `json:"addresses"`
	Keep      []string            `json:"keep" doc:"ports kept open by hand, tcp/N or udp/N"`
	Ports     []FirewallPort      `json:"ports" doc:"what listens on the server, not only for itself"`
	SSHPorts  []int               `json:"ssh_ports"`
	Docker    []hostfw.DockerPort `json:"docker" doc:"published by containers through Docker: they do not pass this firewall"`
	Warnings  []string            `json:"warnings"`
	Blocker   string              `json:"blocker,omitempty" doc:"why turning on would be refused now"`
	Iface     string              `json:"iface,omitempty"`
	NeedsNft  bool                `json:"needs_nft,omitempty" doc:"turning on installs the package nftables first"`
	UFW       *hostfw.UFW         `json:"ufw,omitempty"`
	UFWOff    bool                `json:"ufw_off,omitempty" doc:"this firewall turned ufw off: it stays off when the firewall is turned off"`
	// While a change waits.
	ChangeID    string `json:"change_id,omitempty"`
	SecondsLeft int    `json:"seconds_left,omitempty"`
	CanKeep     bool   `json:"can_keep,omitempty" doc:"this session made the change"`
	// Address is the person's own, "" when the server cannot know it (a local tunnel, Cloudflare).
	Address string `json:"address,omitempty"`
}

// FirewallPort is a listening port with its app.
type FirewallPort struct {
	hostfw.Port
	App *PortApp `json:"app,omitempty"`
}

// ownAddress is the person's address when SSH would see the same one: not loopback, not a
// local container (a tunnel) and not Cloudflare.
func (d *Deps) ownAddress(ctx context.Context) string {
	a, err := netip.ParseAddr(connproof.From(ctx).Client)
	if err != nil || a.IsLoopback() || a.IsUnspecified() || cfranges.Contains(a) {
		return ""
	}
	local := d.LocalNets
	if local == nil {
		local = containerNets
	}
	if slices.ContainsFunc(local(), func(p netip.Prefix) bool { return p.Contains(a) }) {
		return ""
	}
	return a.String()
}

// containerNets are the networks of this server's container bridges.
func containerNets() []netip.Prefix {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []netip.Prefix
	for _, i := range ifaces {
		if i.Name != "docker0" && i.Name != "docker_gwbridge" && !strings.HasPrefix(i.Name, "br-") {
			continue
		}
		addrs, err := i.Addrs()
		if err != nil {
			continue
		}
		for _, x := range addrs {
			if p, err := netip.ParsePrefix(x.String()); err == nil {
				out = append(out, p.Masked())
			}
		}
	}
	return out
}

func (d *Deps) firewallPorts(ctx context.Context, ports []hostfw.Port) []FirewallPort {
	var apps map[string]PortApp
	if d.PortApps != nil {
		apps = d.PortApps(ctx)
	}
	out := make([]FirewallPort, 0, len(ports))
	for _, p := range ports {
		x := FirewallPort{Port: p}
		if a, ok := apps[hostfw.PortName(p.Proto, p.Port)]; ok && p.Owner == hostfw.OwnerServerDock {
			x.App = &a
		}
		out = append(out, x)
	}
	return out
}

// fromSettings is what a waiting change lets in, by the files alone: root is not asked while
// a change waits, so nothing takes Keep's place.
func fromSettings(s hostfw.Settings) []hostfw.Listen {
	var out []hostfw.Listen
	add := func(name, owner, what string) {
		if proto, port, ok := hostfw.ParsePort(name); ok && !slices.ContainsFunc(out, func(l hostfw.Listen) bool { return l.Proto == proto && l.Port == port }) {
			out = append(out, hostfw.Listen{Proto: proto, Port: port, Owner: owner, Name: what})
		}
	}
	for _, p := range s.Found.SSH {
		add(hostfw.PortName("tcp", p), hostfw.OwnerSSH, "SSH")
	}
	for _, n := range s.Found.Own {
		add(n, hostfw.OwnerServerDock, "ServerDock")
	}
	for _, n := range s.Found.Proxy {
		add(n, hostfw.OwnerDocker, "Docker")
	}
	for _, p := range s.Found.WireGuard {
		add(hostfw.PortName("udp", p), hostfw.OwnerWireGuard, "WireGuard")
	}
	for _, n := range s.Keep {
		add(n, hostfw.OwnerOther, "Kept open")
	}
	slices.SortFunc(out, func(a, b hostfw.Listen) int { return a.Port - b.Port })
	return out
}

func (d *Deps) firewallRead(ctx context.Context, c actions.Call, _ actions.None) (FirewallOut, error) {
	d.fw.read.Lock()
	defer d.fw.read.Unlock()
	var data hostfw.Data
	change, s, waiting, err := d.fwPending()
	switch {
	case waiting:
		data = hostfw.EmptyData(hostfw.StateWaiting)
		data.SSH, data.Address, data.Keep, data.SSHPort = s.SSH, s.Addresses, s.Keep, s.Found.SSH
		if s.Format == hostfw.Format {
			data.Ports = hostfw.Ports(fromSettings(s), s, true)
		}
	default:
		data = hostfw.EmptyData(hostfw.StateUnknown)
		if err := d.askRoot(ctx, RootReadFirewall, &data); err != nil {
			return FirewallOut{}, err
		}
		d.firewallSaw(data.State)
		d.firewallAlert(data.State)
		// SSH moved to another port by hand is closed until a sync, and so is what a sync
		// that failed for good left behind: looking at the page is when that is noticed.
		d.fw.mu.Lock()
		stale := d.fw.stale
		d.fw.mu.Unlock()
		if stale || data.On && slices.ContainsFunc(data.Ports, func(p hostfw.Port) bool {
			return p.Owner == hostfw.OwnerSSH && p.Reach == hostfw.ReachClosed
		}) {
			d.SyncFirewall()
		}
	}
	out := FirewallOut{State: data.State, On: data.On, SSH: data.SSH, Addresses: data.Address, Keep: data.Keep,
		SSHPorts: data.SSHPort, Docker: data.Docker, Warnings: data.Warnings, Blocker: data.Blocker, Iface: data.Iface,
		NeedsNft: data.NeedsNft, UFW: data.UFW, UFWOff: data.UFWOff, Address: d.ownAddress(ctx)}
	out.Ports = d.firewallPorts(ctx, data.Ports)
	if waiting && err == nil {
		out.ChangeID = change.ID
		out.SecondsLeft = max(0, int((change.Deadline-d.mono())/int64(time.Second)))
		out.CanKeep = change.Session == c.Actor.SessionID() && change.LoadNS > 0
		d.watchChange(change.ID)
	}
	return out, nil
}

// firewallAlert tells the administrators of a firewall that should be on and is not.
func (d *Deps) firewallAlert(state string) {
	if d.FirewallAlert == nil {
		return
	}
	switch state {
	case hostfw.StateRestoreFailed:
		d.FirewallAlert(alertFWTitle, TextRestoreFail)
	case hostfw.StateRemoved:
		d.FirewallAlert(alertFWTitle, textFWRemoved)
	case hostfw.StateNotLoaded:
		d.FirewallAlert(alertFWTitle, textFWNotLoaded)
	case hostfw.StateOn, hostfw.StateOff, hostfw.StateConsoleOff:
		d.FirewallAlert("", "")
	}
}

// FirewallSetIn is the input of host.firewall_set.
type FirewallSetIn struct {
	On        bool     `json:"on"`
	SSH       string   `json:"ssh" doc:"everybody, or these for the listed addresses only"`
	Addresses []string `json:"addresses,omitempty" doc:"at most 16 addresses or networks that may use SSH"`
	Keep      []string `json:"keep,omitempty" doc:"at most 32 ports of other programs to keep open, tcp/N or udp/N"`
	// The ufw take-over (D9).
	ReplaceUFW bool     `json:"replace_ufw,omitempty" doc:"turn ufw off once the change is kept"`
	UFWSeen    string   `json:"ufw_seen,omitempty" doc:"the digest of the ufw rules that were shown"`
	UFWWider   []string `json:"ufw_wider,omitempty" doc:"the ports of SSH and ServerDock that were accepted to get wider"`
	UFWLost    int      `json:"ufw_lost,omitempty" doc:"how many rules were accepted to be lost"`
}

func (in FirewallSetIn) values(session string) map[string]string {
	v := map[string]string{"state": Off, "ssh": in.SSH, "addresses": strings.Join(in.Addresses, ","), "keep": strings.Join(in.Keep, ",")}
	if in.On {
		v["state"], v["session"] = On, session
	}
	if in.ReplaceUFW {
		v["ufw"], v["ufw_seen"], v["ufw_wider"], v["ufw_lost"] = Yes, in.UFWSeen, strings.Join(in.UFWWider, ","), strconv.Itoa(in.UFWLost)
	}
	for k, s := range v {
		if s == "" {
			delete(v, k)
		}
	}
	return v
}

// Validate implements actions.Validator.
func (in FirewallSetIn) Validate() error {
	if _, err := hostfw.CheckRule(in.On, in.SSH, in.Addresses, in.Keep); err != nil {
		return err
	}
	if slices.ContainsFunc(slices.Concat(in.Addresses, in.Keep, in.UFWWider), func(s string) bool { return strings.Contains(s, ",") }) {
		return errors.New("one value in each entry of a list")
	}
	if _, _, err := CheckJob(Request{Job: JobFirewallSet, Values: Values(in.values("check"))}); err != nil {
		return errors.New("not a setting of the firewall")
	}
	return nil
}

func (d *Deps) firewallSet(ctx context.Context, c actions.Call, in FirewallSetIn) (EnqueueOut, error) {
	rule, err := hostfw.CheckRule(in.On, in.SSH, in.Addresses, in.Keep)
	if err != nil {
		return EnqueueOut{}, actions.InvalidInput("%s", err.Error())
	}
	if in.On {
		// Keep proves a new connection by the proxy's header: without it nothing is applied.
		if connproof.From(ctx).Accepted == 0 {
			return EnqueueOut{}, actions.Conflict("%s", TextNoProxy)
		}
		if own := d.ownAddress(ctx); rule.SSH == hostfw.SSHThese && own != "" {
			a, _ := netip.ParseAddr(own)
			if !slices.ContainsFunc(rule.Addresses, func(s string) bool { p, err := hostfw.ParseAddress(s); return err == nil && p.Contains(a) }) {
				return EnqueueOut{}, actions.Conflict("%s", TextNotOwn)
			}
		}
	}
	return d.enqueue(ctx, c, JobFirewallSet, in.values(c.Actor.SessionID()))
}

// FirewallChangeIn names a change that waits.
type FirewallChangeIn struct {
	ID string `json:"id" doc:"change_id of host.firewall"`
}

// Validate implements actions.Validator.
func (in FirewallChangeIn) Validate() error {
	if !ValidID(in.ID) {
		return errors.New("not the id of a change")
	}
	return nil
}

// FirewallDoneOut is the output of Keep and Go back.
type FirewallDoneOut struct {
	Done    bool   `json:"done"`
	Message string `json:"message,omitempty" doc:"what is still to do"`
}

// firewallKeep takes Keep only from the session that applied the change, and only over a
// connection that was accepted after the new rules were loaded.
func (d *Deps) firewallKeep(ctx context.Context, c actions.Call, in FirewallChangeIn) (FirewallDoneOut, error) {
	change, _, waiting, err := d.fwPending()
	if err != nil {
		return FirewallDoneOut{}, actions.Unavailable(TextUnknown)
	}
	if waiting && change.ID == in.ID {
		if change.Session != c.Actor.SessionID() {
			return FirewallDoneOut{}, actions.Conflict("%s", TextKeepSession)
		}
		conn := connproof.From(ctx)
		if change.LoadNS <= 0 || conn.Accepted <= change.LoadNS {
			conn.Reconnect = true
			return FirewallDoneOut{}, actions.ConflictCode(CodeKeepRetry, "%s", TextKeepRetry)
		}
	}
	reason, err := d.quick(ctx, QuickKeep, map[string]string{"id": in.ID, "session": c.Actor.SessionID()}, nil)
	if err != nil {
		return FirewallDoneOut{}, err
	}
	out := FirewallDoneOut{Done: true}
	switch reason {
	case "":
	case hostfw.ReasonUFWStillOn:
		out.Message = TextUFWStillOn
	case hostfw.ReasonUFWForward:
		out.Message = TextUFWForward
	case ReasonBusy:
		return FirewallDoneOut{}, actions.RateLimited(TextReadBusy)
	default:
		return FirewallDoneOut{}, actions.Conflict("%s", reasonText(QuickKeep, reason))
	}
	d.forgetChange(in.ID)
	d.SyncFirewall()
	return out, nil
}

func (d *Deps) firewallBack(ctx context.Context, _ actions.Call, in FirewallChangeIn) (FirewallDoneOut, error) {
	reason, err := d.quick(ctx, QuickBack, map[string]string{"id": in.ID}, nil)
	switch {
	case err != nil:
		return FirewallDoneOut{}, err
	case reason == ReasonBusy:
		return FirewallDoneOut{}, actions.RateLimited(TextReadBusy)
	case reason != "":
		return FirewallDoneOut{}, actions.Conflict("%s", reasonText(QuickBack, reason))
	}
	d.forgetChange(in.ID)
	d.SyncFirewall()
	return FirewallDoneOut{Done: true}, nil
}

// ---- while a change waits ----

// watchChange holds one timer for the deadline of the change id, so that a go-back nobody
// watches is seen.
func (d *Deps) watchChange(id string) {
	change, _, waiting, err := d.fwPending()
	after := timerMargin
	if err == nil && waiting {
		if left := time.Duration(change.Deadline - d.mono()); left > -overdueWait {
			after += max(0, left)
		} else {
			after = overdueNext
		}
	}
	d.fw.mu.Lock()
	if d.fw.stopped || d.fw.waiting == id && d.fw.timer != nil {
		d.fw.mu.Unlock()
		return
	}
	// Also while its timer runs right now: it is nil then.
	old := d.fw.waiting
	if old == id {
		old = ""
	}
	if d.fw.timer != nil {
		d.fw.timer.Stop()
	}
	d.fw.waiting = id
	d.fw.timer = time.AfterFunc(min(after, 2*time.Minute), func() { d.settleChange(id) })
	d.fw.mu.Unlock()
	// A change that a new one replaces before its timer ran: its end is logged now.
	if old != "" {
		d.logIfWentBack(old)
	}
}

// forgetChange stops following the change id and says whether it was still followed.
func (d *Deps) forgetChange(id string) bool {
	d.fw.mu.Lock()
	defer d.fw.mu.Unlock()
	if d.fw.waiting != id {
		return false
	}
	if d.fw.timer != nil {
		d.fw.timer.Stop()
	}
	d.fw.waiting, d.fw.timer = "", nil
	return true
}

// logIfWentBack logs a change that no longer waits and was not kept.
func (d *Deps) logIfWentBack(id string) {
	if s, err := d.fwSettings(); err != nil || s.ChangeID != id {
		d.firewallEvent(FirewallEventIn{Event: EventWentBack})
	}
}

// settleChange is what the timer does: a change that is gone and was not kept went back.
func (d *Deps) settleChange(id string) {
	d.fw.mu.Lock()
	if d.fw.stopped || d.fw.waiting != id {
		d.fw.mu.Unlock()
		return
	}
	d.fw.timer = nil
	ctx := d.fw.context()
	d.fw.wg.Add(1)
	d.fw.mu.Unlock()
	defer d.fw.wg.Done()
	change, _, waiting, err := d.fwPending()
	if err != nil || waiting && change.ID == id {
		// A helper that was killed or a timer that was lost: root takes back what is past
		// its time when it is asked to sync.
		if err != nil || time.Duration(d.mono()-change.Deadline) > overdueWait {
			_, _ = d.quick(ctx, QuickSync, nil, &hostfw.Synced{})
		}
		if change, _, waiting, err = d.fwPending(); err != nil || waiting && change.ID == id {
			d.watchChange(id)
			return
		}
	}
	// Whoever ends the following of a change logs its end, so it is logged once.
	if d.forgetChange(id) {
		d.logIfWentBack(id)
	}
	d.SyncFirewall()
}

// watchApplied follows a change that the job just made.
func (d *Deps) watchApplied() {
	d.firewallSaw("")
	if change, _, waiting, err := d.fwPending(); err == nil && waiting {
		d.watchChange(change.ID)
	} else {
		d.SyncFirewall()
	}
}

// StartFirewall is called once when ServerDock starts: a change that waits is followed, and
// a firewall that should be on and is not is said. It does not hold the start up.
func (d *Deps) StartFirewall(ctx context.Context) {
	if change, _, waiting, err := d.fwPending(); err == nil && waiting {
		d.watchChange(change.ID)
		return
	}
	if s, err := d.fwSettings(); err != nil || !s.On {
		return
	}
	d.fw.mu.Lock()
	defer d.fw.mu.Unlock()
	side := d.fw.context()
	d.fw.wg.Add(1)
	go func() {
		defer d.fw.wg.Done()
		var data hostfw.Data
		if d.askRoot(side, RootReadFirewall, &data) == nil {
			d.firewallSaw(data.State)
			d.firewallAlert(data.State)
		}
	}()
}

// watchWaiting follows a change that somebody was refused for: a helper that was killed
// left nobody watching it.
func (d *Deps) watchWaiting() {
	if change, _, waiting, err := d.fwPending(); err == nil && waiting {
		d.watchChange(change.ID)
	}
}

// FirewallWaiting says that a firewall change waits for Keep, and follows it, for what must
// not start meanwhile.
func (d *Deps) FirewallWaiting() bool {
	if !checks.ChangeWaits(d.FS, checks.HostFirewallChange) {
		return false
	}
	d.watchWaiting()
	return true
}

// StopFirewall ends the timer and what runs on the side.
func (d *Deps) StopFirewall() {
	d.fw.mu.Lock()
	d.fw.stopped = true
	if d.fw.timer != nil {
		d.fw.timer.Stop()
		d.fw.timer = nil
	}
	d.fw.context()
	d.fw.cancel()
	d.fw.mu.Unlock()
	d.fw.wg.Wait()
}

// ---- the sync ----

// PortsSent is told after the public ports were sent and confirmed, also the first time:
// before that they are not bound, and a sync would close them.
func (d *Deps) PortsSent() {
	d.fw.mu.Lock()
	d.fw.ready = true
	d.fw.mu.Unlock()
	d.SyncFirewall()
}

// SyncFirewall asks root to read the listeners again, when the firewall is on and nothing
// waits. It returns at once; calls while one runs make one more.
func (d *Deps) SyncFirewall() {
	if s, err := d.fwSettings(); err != nil || !s.On {
		return
	}
	d.fw.mu.Lock()
	defer d.fw.mu.Unlock()
	if d.fw.stopped || !d.fw.ready {
		return
	}
	if d.fw.syncing {
		d.fw.again = true
		return
	}
	d.fw.syncing = true
	d.fw.wg.Add(1)
	go d.syncLoop()
}

func (d *Deps) syncLoop() {
	defer d.fw.wg.Done()
	d.fw.mu.Lock()
	ctx := d.fw.context()
	d.fw.mu.Unlock()
	for tries := 0; ; {
		reason, waits := d.syncOnce(ctx)
		failed := reason != ""
		d.fw.mu.Lock()
		if failed && tries < syncRetries && !d.fw.stopped {
			tries++
			d.fw.mu.Unlock()
			if d.sleep(ctx, syncRetryWait) != nil {
				return
			}
			continue
		}
		if d.fw.again && !d.fw.stopped {
			d.fw.again, tries = false, 0
			d.fw.mu.Unlock()
			continue
		}
		stale, stopped := d.fw.stale, d.fw.stopped
		if !waits {
			d.fw.stale = failed
		}
		d.fw.mu.Unlock()
		// Told while "syncing" still holds, so that a later run cannot resolve it first.
		if d.FirewallPortsAlert != nil && !stopped {
			switch {
			case reason == hostfw.ReasonIface:
				d.FirewallPortsAlert(alertFWPortsTitle, textFWIface)
			case failed:
				d.FirewallPortsAlert(alertFWPortsTitle, textFWPorts)
			case stale && !waits:
				d.FirewallPortsAlert("", "")
			}
		}
		d.fw.mu.Lock()
		if d.fw.again && !d.fw.stopped {
			d.fw.again, tries = false, 0
			d.fw.mu.Unlock()
			continue
		}
		d.fw.syncing, d.fw.again = false, false
		d.fw.mu.Unlock()
		return
	}
}

// syncOnce returns why it failed, "" when it did not, to be tried again. waits says that
// nothing was looked at, because a change waits.
func (d *Deps) syncOnce(ctx context.Context) (failed string, waits bool) {
	switch _, _, waiting, err := d.fwPending(); {
	case err != nil:
		return "unreadable", false
	case waiting:
		return "", true // the go-back or Keep syncs
	}
	var out hostfw.Synced
	reason, err := d.quick(ctx, QuickSync, nil, &out)
	switch {
	case err != nil || reason != "":
		d.log().Warn("the firewall could not be brought up to date with the ports", "reason", reason)
		if reason == "" {
			reason = "no answer"
		}
		return reason, false
	case len(out.Opened)+len(out.Closed) > 0:
		d.firewallEvent(FirewallEventIn{Event: EventSynced, Opened: out.Opened, Closed: out.Closed})
	}
	return "", false
}

// ---- the activity log ----

// The events nobody asked for.
const (
	EventWentBack = "went_back"
	EventSynced   = "ports_changed"
)

// FirewallEventIn is the input of host.firewall_recorded.
type FirewallEventIn struct {
	Event  string   `json:"event" doc:"went_back or ports_changed"`
	Opened []string `json:"opened,omitempty" sd:"audit"`
	Closed []string `json:"closed,omitempty" sd:"audit"`
}

// Validate implements actions.Validator.
func (in FirewallEventIn) Validate() error {
	if in.Event != EventWentBack && in.Event != EventSynced || len(in.Opened)+len(in.Closed) > 400 {
		return errors.New("not an event of the firewall")
	}
	for _, p := range slices.Concat(in.Opened, in.Closed) {
		if _, _, ok := hostfw.ParsePort(p); !ok {
			return errors.New("not a port")
		}
	}
	return nil
}

func (d *Deps) firewallEvent(in FirewallEventIn) {
	if d.Act == nil {
		return
	}
	raw, _ := json.Marshal(in)
	ctx, cancel := context.WithTimeout(context.Background(), recordTimeout)
	defer cancel()
	id := make([]byte, 8)
	_, _ = rand.Read(id)
	if _, err := d.Act.Invoke(ctx, ActionFirewallEvent, raw, actions.Options{RequestID: jobs.RequestID(int64(id[0])<<8|int64(id[1]), 2)}); err != nil {
		d.log().Warn("a firewall event could not be recorded", "event", in.Event)
	}
}

func registerFirewall(r *actions.Registry, d *Deps) {
	actions.Register(r, actions.Def[actions.None, FirewallOut]{
		Name: ActionFirewall, Summary: "The server's firewall: whether it is on, what listens and who reaches it. Session only.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: d.firewallRead,
	})
	change(r, ActionFirewallSet, "Turn the server's firewall on or off, limit who may use SSH and choose which other ports stay open. A change that is not kept within 60 seconds goes back by itself; turning off does not wait.", true,
		func(in FirewallSetIn) string {
			if in.On {
				return "firewall on, SSH for " + in.SSH
			}
			return "firewall off"
		}, d.firewallSet)
	for _, a := range []struct {
		name, summary string
		run           func(context.Context, actions.Call, FirewallChangeIn) (FirewallDoneOut, error)
	}{
		{ActionFirewallKeep, "Keep the firewall change that waits. Only the session that made it can, over a connection opened after the change. Needs a signed-in session.", d.firewallKeep},
		{ActionFirewallBack, "Go back to the old firewall rules now. Needs a signed-in session.", d.firewallBack},
	} {
		actions.Register(r, actions.Def[FirewallChangeIn, FirewallDoneOut]{
			Name: a.name, Summary: a.summary, Risk: actions.RiskMutate, Scope: actions.ScopeAdmin,
			Sensitive: true, SessionOnly: true,
			Target:  func(FirewallChangeIn) string { return "firewall change" },
			Execute: a.run,
		})
	}
	actions.Register(r, actions.Def[FirewallEventIn, RecordedOut]{
		Name: ActionFirewallEvent, Summary: "Record what happened to the firewall by itself (only ServerDock itself can run this, as the system).",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true,
		System: "record that a firewall change went back by itself, or that the open ports changed with what listens (plan 0050)",
		Target: func(in FirewallEventIn) string { return "firewall " + in.Event },
		Execute: func(context.Context, actions.Call, FirewallEventIn) (RecordedOut, error) {
			return RecordedOut{Recorded: true}, nil
		},
	})
}
