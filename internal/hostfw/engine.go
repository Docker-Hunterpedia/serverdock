package hostfw

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostchange"
)

// Host is the server's firewall as root changes it.
type Host struct {
	Sys *Sys
	// Header is the first line of the units ServerDock writes.
	Header string
	BootID func() string
	// Mono is CLOCK_MONOTONIC, the timer's clock.
	Mono func() int64
	Say  func(format string, a ...any)
	// Hook is called after each step; an error ends the run there (a test's kill).
	Hook func(step string) error
	// Step says where a change is: saving, applying, verifying.
	Step func(step string)
}

func (h *Host) step(s string) {
	if h.Step != nil {
		h.Step(s)
	}
}

func (h *Host) hook(step string) error {
	if h.Hook == nil {
		return nil
	}
	return h.Hook(step)
}

func (h *Host) say(format string, a ...any) {
	if h.Say != nil {
		h.Say(format, a...)
	}
}

// ApplyInput is a checked choice and the change it becomes.
type ApplyInput struct {
	Rule    Rule
	ID      string
	Session string
	// The ufw take-over (D9).
	ReplaceUFW bool
	UFWSeen    string
	UFWWider   []string
	UFWLost    int
}

func (h *Host) marker() bool {
	_, err := os.Lstat(h.Sys.P(OffMarker))
	return err == nil
}

func (h *Host) loaded(ctx context.Context) (bool, error) {
	out, err := h.Sys.Run(ctx, "nft", "list", "tables")
	if err != nil {
		return false, err
	}
	for _, l := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(l) == "table inet "+Table {
			return true, nil
		}
	}
	return false, nil
}

func (h *Host) load(ctx context.Context, path string) error {
	out, err := h.Sys.Run(ctx, "nft", "-j", "-f", h.Sys.P(path))
	if err != nil {
		h.say("nft: %s", cleanName(string(out)))
	}
	return err
}

func (h *Host) ufwActive(ctx context.Context) (bool, error) {
	if !h.Sys.has("ufw") {
		return false, nil
	}
	out, err := h.Sys.Run(ctx, "ufw", "status")
	if err != nil {
		return false, err
	}
	return strings.Contains(string(out), "Status: active"), nil
}

func (h *Host) unitState(ctx context.Context, verb, unit string) string {
	// is-active, is-enabled and is-failed end with another status for most words.
	out, _ := h.Sys.Run(ctx, "systemctl", verb, unit)
	line, _, _ := strings.Cut(string(out), "\n")
	return strings.TrimSpace(line)
}

func (h *Host) firewalld(ctx context.Context) bool {
	switch h.unitState(ctx, "is-active", "firewalld.service") {
	case "active", "activating", "reloading":
		return true
	}
	return false
}

func (h *Host) trustedDefaultRoute(ctx context.Context) (string, error) {
	for _, family := range []string{"-4", "-6"} {
		out, err := h.Sys.Run(ctx, "ip", family, "-j", "route", "show", "table", "all")
		if err != nil {
			return "", err
		}
		dev, err := DefaultRouteTrusted(out)
		if err != nil || dev != "" {
			return dev, err
		}
	}
	return "", nil
}

func (h *Host) stopTimer(ctx context.Context) {
	hostchange.StopTimer(ctx, h.Sys.Run, UndoUnit)
}

func (h *Host) armTimer(ctx context.Context) error {
	out, err := hostchange.ArmTimer(ctx, h.Sys.Run, UndoUnit, WaitSeconds, "systemctl", "start", Unit)
	if err != nil {
		h.say("the timer could not be armed: %s", cleanName(string(out)))
	}
	return err
}

// clearFailed forgets an earlier failed load of the unit, which would be said for ever.
func (h *Host) clearFailed(ctx context.Context) {
	if err := h.systemctl(ctx, "reset-failed", Unit); err != nil {
		h.say("%v", err)
	}
}

// shows says whether the kernel has our table exactly when on. A reading that fails shows
// nothing.
func (h *Host) shows(ctx context.Context, on bool) bool {
	if !h.Sys.has("nft") {
		return !on
	}
	loaded, err := h.loaded(ctx)
	return err == nil && loaded == on
}

// settle takes a waiting change back: the confirmed rules are loaded and, only once the
// kernel shows them, the timer is stopped and the change forgotten. Otherwise both stay.
// The caller holds the lock. Settings that cannot be read count as off.
func (h *Host) settle(ctx context.Context) bool {
	ctx = context.WithoutCancel(ctx)
	// Turned off at the server, also by hand: nothing is loaded again.
	if h.marker() {
		return h.forgetChange(ctx)
	}
	cur, err := h.settings()
	if err != nil {
		cur = DefaultSettings()
	}
	// Off and no table of ours: that is the old state already.
	if cur.On || !h.shows(ctx, false) {
		if h.load(ctx, Dir+"/"+ActiveFile) != nil || !h.shows(ctx, cur.On) {
			return false
		}
	}
	return h.forgetChange(ctx)
}

// forgetChange drops a waiting change and its timer. The caller holds the lock.
func (h *Host) forgetChange(ctx context.Context) bool {
	h.stopTimer(ctx)
	h.clearFailed(ctx)
	return h.removePending() == nil
}

// overdueAfter is how long after its time a change still is the timer's to take back.
const overdueAfter = 5 * time.Second

// overdue takes back a change whose time has passed, or one that cannot be read: a helper
// that was killed or a timer that was lost blocks nothing. The caller holds the lock.
func (h *Host) overdue(ctx context.Context) {
	change, _, waiting, err := h.pending()
	if err == nil && (!waiting || h.Mono() <= change.Deadline+int64(overdueAfter)) {
		return
	}
	h.say("a change waited past its time and is taken back")
	h.settle(ctx)
}

// Overdue is overdue for who does not hold the lock.
func (h *Host) Overdue(ctx context.Context) {
	if _, _, waiting, err := h.pending(); err == nil && !waiting {
		return
	}
	unlock, err := h.lock(ctx)
	if err != nil {
		return
	}
	defer unlock()
	h.recover()
	h.overdue(ctx)
}

func (h *Host) removePending() error {
	err := os.RemoveAll(h.Sys.P(PendingDir))
	if err == nil {
		err = hostchange.SyncDir(h.Sys.P(Dir))
		if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
	}
	return err
}

// nft makes sure nft is there, installing the package when it is not.
func (h *Host) nft(ctx context.Context) bool {
	if h.Sys.has("nft") {
		return true
	}
	if _, err := h.Sys.Run(ctx, "apt-get", "-o", "DPkg::Lock::Timeout=300", "install", "-y", "--no-install-recommends", "nftables"); err != nil {
		return false
	}
	return h.Sys.has("nft")
}

// otherFirewall refuses turning on beside another firewall.
func (h *Host) otherFirewall(ctx context.Context, in ApplyInput) string {
	ufw, err := h.ufwActive(ctx)
	if err != nil || h.firewalld(ctx) || ufw && !in.ReplaceUFW {
		return ReasonOther
	}
	return ""
}

// Apply is D5. It returns a reason of a refusal or a failure, "" when the change is made:
// turning off is done, anything else waits for Keep.
func (h *Host) Apply(ctx context.Context, in ApplyInput) string {
	if h.marker() {
		return ReasonConsoleOff
	}
	// The package is installed before the lock: that takes minutes, and `firewall off`,
	// Keep and Go back must not wait for it. What refuses anyway is asked first.
	if in.Rule.On && !h.Sys.has("nft") {
		if reason := h.otherFirewall(ctx, in); reason != "" {
			return reason
		}
		if !h.nft(ctx) {
			return ReasonNft
		}
	}
	unlock, err := h.lock(ctx)
	if err != nil {
		return ReasonBusy
	}
	defer unlock()
	// The console may have turned the firewall off while this waited.
	if h.marker() {
		return ReasonConsoleOff
	}
	h.recover()
	h.overdue(ctx)
	if _, _, waiting, err := h.pending(); err != nil || waiting {
		return ReasonPending
	}
	cur, err := h.settings()
	if err != nil {
		// Damaged settings: the choice that was made now replaces them.
		cur = DefaultSettings()
	}
	h.settleForward(ctx, &cur)
	next := Settings{Format: Format, On: in.Rule.On, SSH: in.Rule.SSH, Addresses: in.Rule.Addresses,
		Keep: in.Rule.Keep, Found: cur.Found, ChangeID: in.ID, ForwardDrop: cur.ForwardDrop,
		UFWOff: cur.UFWOff || h.ufwTurnedOff(ctx, cur)}

	// Turning off only removes our rules, so it cannot lock anybody out: it does not wait.
	if !in.Rule.On {
		loaded := false
		if h.Sys.has("nft") {
			if loaded, err = h.loaded(ctx); err != nil {
				return ReasonCommand
			}
		}
		if err := h.commit(Rules(next), next); err != nil {
			h.say("the rules could not be written: %v", err)
			return ReasonCommand
		}
		if loaded && h.load(ctx, Dir+"/"+ActiveFile) != nil {
			return ReasonCommand
		}
		h.clearFailed(ctx)
		return ""
	}

	if reason := h.otherFirewall(ctx, in); reason != "" {
		return reason
	}
	ufw, err := h.ufwActive(ctx)
	if err != nil {
		return ReasonOther
	}
	if ufw {
		if reason := h.checkUFW(ctx, in); reason != "" {
			return reason
		}
		next.ReplaceUFW = true
	}
	if !h.Sys.has("nft") {
		return ReasonNft
	}
	if dev, err := h.trustedDefaultRoute(ctx); err != nil {
		h.say("the routes could not be read: %v", err)
		return ReasonCommand
	} else if dev != "" {
		return ReasonIface
	}
	scan, err := h.Sys.Scan(ctx)
	if err != nil || !scan.ServerDock {
		return ReasonScan
	}
	if scan.SSHBroken {
		return ReasonSSHConfig
	}
	next.Found = scan.Found
	if _, foreign := h.Units(); foreign != "" {
		return ReasonForeign
	}
	// There is always something to go back to.
	if _, err := os.Lstat(h.Sys.P(Dir + "/" + ActiveFile)); errors.Is(err, fs.ErrNotExist) {
		off := DefaultSettings()
		if err := h.commit(Rules(off), off); err != nil {
			h.say("the rules could not be written: %v", err)
			return ReasonCommand
		}
	}
	if err := h.WriteUnits(ctx); err != nil {
		h.say("the units could not be written: %v", err)
		return ReasonCommand
	}

	if h.marker() {
		return ReasonConsoleOff
	}
	h.step("saving")
	rules := Rules(next)
	next.Rules = Digest(rules)
	change := Change{Format: Format, ID: in.ID, BootID: h.BootID(), Session: in.Session,
		Deadline: h.Mono() + int64(WaitSeconds*time.Second)}
	h.step("applying")
	// The way back first, before anything waits: a helper that is killed at any moment
	// after this leaves nothing that stays.
	if err := h.armTimer(ctx); err != nil {
		return ReasonCommand
	}
	if h.hook("armed") != nil {
		return ReasonCommand
	}
	_ = h.removePending()
	err = h.write(PendingDir, ActiveFile, rules)
	if err == nil {
		err = h.writeJSON(PendingDir, SettingsFile, next)
	}
	if err == nil {
		err = h.writeJSON(PendingDir, ChangeFile, change)
	}
	if err != nil {
		h.say("the change could not be written: %v", err)
		h.stopTimer(ctx) // nothing was loaded
		_ = h.removePending()
		return ReasonCommand
	}
	if h.hook("pending") != nil {
		return ReasonCommand
	}
	undo := func() string {
		h.settle(ctx) // what it cannot show as taken back, the timer still holds
		return ReasonCommand
	}
	if err := h.systemctl(ctx, "enable", Unit); err != nil {
		h.say("%v", err)
		return undo()
	}
	if h.load(ctx, PendingDir+"/"+ActiveFile) != nil {
		return undo()
	}
	if h.hook("loaded") != nil {
		return ReasonCommand
	}
	h.step("verifying")
	if loaded, err := h.loaded(ctx); err != nil || !loaded {
		return undo()
	}
	// Keep counts only from a connection that was accepted after this.
	change.LoadNS = h.Mono()
	if err := h.writeJSON(PendingDir, ChangeFile, change); err != nil {
		return undo()
	}
	return ""
}

// ReasonSession: Keep from another session than the one that applied.
const ReasonSession = "firewall_session"

func (h *Host) exists(path string) bool {
	_, err := os.Lstat(h.Sys.P(path))
	return err == nil
}

// Keep confirms the change id of the session that applied it.
func (h *Host) Keep(ctx context.Context, id, session string) string {
	unlock, err := h.lock(ctx)
	if err != nil {
		return ReasonBusy
	}
	defer unlock()
	if h.marker() {
		return ReasonConsoleOff
	}
	h.recover()
	h.overdue(ctx)
	change, _, waiting, err := h.pending()
	if err != nil {
		return ReasonCommand
	}
	if !waiting {
		s, err := h.settings()
		if err != nil || s.ChangeID != id {
			return ReasonGone
		}
		// A Keep that was cut short after the files were in place.
		if h.load(ctx, Dir+"/"+ActiveFile) != nil || !h.shows(ctx, s.On) {
			return ReasonCommand
		}
		h.stopTimer(ctx)
		h.clearFailed(ctx)
		return h.dropUFW(ctx, s)
	}
	switch {
	case change.ID != id || change.LoadNS <= 0:
		return ReasonGone
	case change.Session != session:
		return ReasonSession
	}
	// Keep only renames: a full disk must not send a change back. The settings move first,
	// so that a Keep that was cut short finds them in one of the two places.
	if h.exists(PendingDir + "/" + SettingsFile) {
		_, next, _, err := h.pending()
		if err != nil || next.Format != Format || next.ChangeID != id {
			return ReasonCommand
		}
		if err := h.rename(PendingDir+"/"+SettingsFile, Dir+"/"+NextSettingsFile); err != nil {
			return ReasonCommand
		}
		if h.hook("moved-settings") != nil {
			return ReasonCommand
		}
	}
	next, err := readSettingsFile(h.fsys(), NextSettingsFile, uint32(h.Sys.RootUID), uint32(h.Sys.GID))
	moved := err == nil && next.ChangeID == id
	if h.exists(PendingDir + "/" + ActiveFile) {
		if !moved {
			return ReasonCommand
		}
		if err := h.rename(PendingDir+"/"+ActiveFile, Dir+"/"+ActiveFile); err != nil {
			return ReasonCommand
		}
		if h.hook("moved-rules") != nil {
			return ReasonCommand
		}
	}
	if moved {
		if err := h.rename(Dir+"/"+NextSettingsFile, Dir+"/"+SettingsFile); err != nil {
			return ReasonCommand
		}
	}
	h.recover()
	s, err := h.settings()
	if err != nil || s.ChangeID != id {
		return ReasonCommand
	}
	if h.hook("moved") != nil {
		return ReasonCommand
	}
	if err := h.removePending(); err != nil {
		return ReasonCommand
	}
	if h.load(ctx, Dir+"/"+ActiveFile) != nil || !h.shows(ctx, s.On) {
		return ReasonCommand
	}
	h.stopTimer(ctx)
	h.clearFailed(ctx)
	return h.dropUFW(ctx, s)
}

// Back starts the restore unit, which takes the lock itself, then stops the timer once the
// kernel shows the old rules.
func (h *Host) Back(ctx context.Context, id string) string {
	unlock, err := h.lock(ctx)
	if err != nil {
		return ReasonBusy
	}
	change, _, waiting, err := h.pending()
	if err == nil && waiting && h.marker() {
		h.settle(ctx)
		unlock()
		return ReasonConsoleOff
	}
	unlock()
	if err != nil || !waiting || change.ID != id {
		return ReasonGone
	}
	if err := h.systemctl(ctx, "start", Unit); err != nil {
		h.say("%v", err)
		return ReasonCommand
	}
	s, err := h.settings()
	if err == nil && s.ChangeID == id {
		return ReasonGone // Keep came first
	}
	_, _, waiting, perr := h.pending()
	if err != nil || perr != nil || waiting || !h.shows(ctx, s.On) {
		return ReasonCommand
	}
	h.stopTimer(ctx)
	h.clearFailed(ctx)
	return ""
}

// Synced is what a sync changed.
type Synced struct {
	Opened []string `json:"opened"`
	Closed []string `json:"closed"`
}

func foundNames(f Found) []string {
	out := slices.Concat(f.Own, f.Proxy)
	for _, p := range f.SSH {
		out = append(out, PortName("tcp", p))
	}
	for _, p := range f.WireGuard {
		out = append(out, PortName("udp", p))
	}
	return sortNames(out)
}

func union[E cmp.Ordered](a, b []E) []E {
	out := slices.Concat(a, b)
	slices.Sort(out)
	return slices.Compact(out)
}

// Sync reads the listeners again and rewrites the rules from the confirmed settings (D2).
// It takes no values, so it can only let in what SSH, ServerDock, docker-proxy or WireGuard
// listen on now. It does nothing, and says nothing, unless our table is loaded, nothing
// waits, there is no console marker and the saved rules are of this format. A reading that
// fails is a failed sync.
func (h *Host) Sync(ctx context.Context) (Synced, string) {
	out := Synced{Opened: []string{}, Closed: []string{}}
	if !h.Sys.has("nft") {
		return out, ""
	}
	unlock, err := h.lock(ctx)
	if err != nil {
		return out, ReasonBusy
	}
	defer unlock()
	h.recover()
	h.overdue(ctx)
	if h.marker() {
		return out, ""
	}
	switch _, _, waiting, err := h.pending(); {
	case err != nil:
		return out, ReasonCommand
	case waiting:
		return out, ""
	}
	cur, err := h.settings()
	if err != nil {
		return out, ReasonCommand
	}
	h.settleForward(ctx, &cur)
	if !cur.On || cur.Format != Format {
		return out, ""
	}
	switch loaded, err := h.loaded(ctx); {
	case err != nil:
		return out, ReasonCommand
	case !loaded:
		return out, ""
	}
	// When the way to the internet leaves by a trusted interface nothing is changed: the
	// loaded rules stay, and the page and an alert say so.
	switch dev, err := h.trustedDefaultRoute(ctx); {
	case err != nil:
		return out, ReasonCommand
	case dev != "":
		return out, ReasonIface
	}
	scan, err := h.Sys.Scan(ctx)
	if err != nil || !scan.ServerDock {
		return out, ReasonScan
	}
	next := cur
	// Only ServerDock's own ports are closed here. SSH, a VPN or a container may not be up
	// yet: their ports stay until a change with a way back (D2).
	next.Found = Found{Own: scan.Found.Own,
		SSH:       union(cur.Found.SSH, scan.Found.SSH),
		Proxy:     sortNames(union(cur.Found.Proxy, scan.Found.Proxy)),
		WireGuard: union(cur.Found.WireGuard, scan.Found.WireGuard)}
	rules := Rules(next)
	if Digest(rules) == cur.Rules {
		// Loaded again: an earlier sync may have saved these and been cut before the load.
		if h.load(ctx, Dir+"/"+ActiveFile) != nil {
			return out, ReasonCommand
		}
		return out, ""
	}
	old, now := foundNames(cur.Found), foundNames(next.Found)
	for _, n := range now {
		if !slices.Contains(old, n) {
			out.Opened = append(out.Opened, n)
		}
	}
	for _, n := range old {
		if !slices.Contains(now, n) {
			out.Closed = append(out.Closed, n)
		}
	}
	if err := h.commit(rules, next); err != nil {
		return Synced{}, ReasonCommand
	}
	if h.load(ctx, Dir+"/"+ActiveFile) != nil {
		// The loaded rules are the old ones still: the files say so again.
		_ = h.commit(Rules(cur), cur)
		return Synced{}, ReasonCommand
	}
	return out, ""
}

// ErrMarker: the firewall is off and the marker that keeps it off could not be written.
var ErrMarker = errors.New("the marker could not be written")

// ErrLeft: the rules are removed, and something after that failed.
var ErrLeft = errors.New("the rules are removed, but not everything else")

// ErrUnseen: without nft it cannot be told whether the rules are still in the kernel.
var ErrUnseen = errors.New("nft is not installed, so it cannot be told whether the rules are still in the kernel: restart the server to clear them")

// Forget is for `firewall enable`, before the marker goes: a change that still waits after
// the firewall was turned off by hand would load its old rules once the marker is gone, and a
// go-back that found nothing to load would be said as a failure from then on.
func (h *Host) Forget(ctx context.Context) {
	if unlock, err := h.lock(ctx); err == nil {
		defer unlock()
		if _, _, waiting, err := h.pending(); (err != nil || waiting) && h.marker() {
			h.forgetChange(ctx)
		}
	}
	if ours, _ := h.Units(); ours {
		h.clearFailed(ctx)
	}
}

// ConsoleOff is `serverdock firewall off` (D6): it needs no free space. mark, when given,
// writes the marker as soon as the rules are gone, while the lock is still held, so that
// nothing that waits for the lock turns the firewall on again.
func (h *Host) ConsoleOff(ctx context.Context, mark func() error) error {
	unlock, err := h.lock(ctx)
	if err != nil {
		return errors.New("another change of the firewall holds its lock: try again, or run sudo nft delete table inet " + Table)
	}
	defer unlock()
	// Ctrl-C or a dropped SSH session must not leave it half done, without its marker.
	// Every program has its own limit.
	ctx = context.WithoutCancel(ctx)
	// Read before the settings that remember it are removed.
	var forward []string
	s, serr := h.settings()
	if serr == nil {
		forward = s.ForwardDrop
	}
	_, _, waiting, perr := h.pending()
	unseen := !h.Sys.has("nft") && (serr != nil || s.On || perr != nil || waiting)
	// The timer is stopped after the table is gone: while it cannot be removed, a waiting
	// change still goes back. The lock holds the timer's unit back meanwhile.
	if h.Sys.has("nft") {
		if loaded, err := h.loaded(ctx); err != nil || loaded {
			if _, err := h.Sys.Run(ctx, "nft", "delete", "table", "inet", Table); err != nil {
				return errors.New("the rules could not be removed: run sudo nft delete table inet " + Table)
			}
		}
	}
	if !h.shows(ctx, false) {
		return errors.New("it cannot be told whether the rules are removed: run sudo nft delete table inet " + Table)
	}
	// The marker first: from here on `off` wins, whatever of the rest fails. Stopping the
	// timer can take long when systemd does not answer.
	var left []error
	if unseen {
		left = append(left, ErrUnseen)
	}
	if mark != nil {
		if err := mark(); err != nil {
			left = append(left, fmt.Errorf("%w: %v", ErrMarker, err))
		}
	}
	h.stopTimer(ctx)
	if err := h.removePending(); err != nil {
		left = append(left, err)
	}
	if ours, _ := h.Units(); ours {
		if err := h.systemctl(ctx, "disable", Unit); err != nil {
			left = append(left, err)
		}
		h.clearFailed(ctx)
	}
	for _, f := range []string{ActiveFile, SettingsFile, NextSettingsFile} {
		if err := os.Remove(h.Sys.P(Dir + "/" + f)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			left = append(left, err)
		}
	}
	// Last: nothing of this stands between a locked-out person and the open server.
	h.restoreForward(ctx, forward)
	if len(left) > 0 {
		return fmt.Errorf("%w: %w", ErrLeft, errors.Join(left...))
	}
	return nil
}

// Remove is uninstall's part: the table, the units, the files and the marker.
func (h *Host) Remove(ctx context.Context) error {
	ours, _ := h.Units()
	_, serr := os.Lstat(h.Sys.P(Dir))
	var left error
	if ours || serr == nil {
		// Rules that are gone leave nothing to keep the units and files for.
		if err := h.ConsoleOff(ctx, nil); err != nil && !errors.Is(err, ErrLeft) {
			return err
		} else {
			left = err
		}
	}
	for name := range UnitTexts(h.Header) {
		if exists, mine := h.ourUnit(name); exists && mine {
			if err := os.Remove(h.Sys.P(UnitDir + "/" + name)); err != nil {
				return err
			}
		}
	}
	if err := os.RemoveAll(h.Sys.P(Dir)); err != nil {
		return err
	}
	if err := os.Remove(h.Sys.P(OffMarker)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if ours {
		return errors.Join(left, h.systemctl(ctx, "daemon-reload"))
	}
	return left
}
