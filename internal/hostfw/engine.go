package hostfw

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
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
	// A unit that is not there is not an error worth saying.
	_, _ = h.Sys.Run(ctx, "systemctl", "stop", UndoTimer)
}

func (h *Host) armTimer(ctx context.Context) error {
	for _, args := range [][]string{{"stop", UndoTimer, UndoUnit + ".service"}, {"reset-failed", UndoTimer, UndoUnit + ".service"}} {
		_, _ = h.Sys.Run(ctx, append([]string{"systemctl"}, args...)...)
	}
	// Without AccuracySec systemd may make 60 s into 84 s (research 10).
	out, err := h.Sys.Run(ctx, "systemd-run", "--collect", "--quiet", "--unit="+UndoUnit,
		"--on-active="+strconv.Itoa(WaitSeconds)+"s", "--timer-property=AccuracySec=100ms",
		"systemctl", "start", Unit)
	if err != nil {
		h.say("the timer could not be armed: %s", cleanName(string(out)))
	}
	return err
}

func (h *Host) removePending() error {
	err := os.RemoveAll(h.Sys.P(PendingDir))
	if err == nil {
		err = syncDir(h.Sys.P(Dir))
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
	if _, err := h.Sys.Run(ctx, "apt-get", "install", "-y", "--no-install-recommends", "nftables"); err != nil {
		return false
	}
	return h.Sys.has("nft")
}

// Apply is D5. It returns a reason of a refusal or a failure, "" when the change is made:
// turning off is done, anything else waits for Keep.
func (h *Host) Apply(ctx context.Context, in ApplyInput) string {
	if h.marker() {
		return ReasonConsoleOff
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
		Keep: in.Rule.Keep, Found: cur.Found, ChangeID: in.ID, ForwardDrop: cur.ForwardDrop}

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
		return ""
	}

	ufw, err := h.ufwActive(ctx)
	if err != nil {
		return ReasonOther
	}
	if h.firewalld(ctx) || ufw && !in.ReplaceUFW {
		return ReasonOther
	}
	if ufw {
		if reason := h.checkUFW(ctx, in); reason != "" {
			return reason
		}
		next.ReplaceUFW = true
	}
	if !h.nft(ctx) {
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
		_ = h.removePending()
		return ReasonCommand
	}
	if h.hook("pending") != nil {
		return ReasonCommand
	}
	h.step("applying")
	// The way back first. Without it nothing is applied.
	if err := h.armTimer(ctx); err != nil {
		_ = h.removePending()
		return ReasonCommand
	}
	if h.hook("armed") != nil {
		return ReasonCommand
	}
	undo := func() string {
		if loaded, err := h.loaded(ctx); err == nil && loaded {
			// Only when the load got that far: back to the confirmed rules now.
			if h.load(ctx, Dir+"/"+ActiveFile) != nil {
				return ReasonCommand // the timer is still armed
			}
		}
		h.stopTimer(ctx)
		_ = h.removePending()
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
		if h.load(ctx, Dir+"/"+ActiveFile) != nil {
			return ReasonCommand
		}
		h.stopTimer(ctx)
		return h.dropUFW(ctx, s)
	}
	switch {
	case change.ID != id || change.LoadNS <= 0:
		return ReasonGone
	case change.Session != session:
		return ReasonSession
	}
	if _, err := os.Lstat(h.Sys.P(PendingDir + "/" + ActiveFile)); err == nil {
		_, next, _, err := h.pending()
		if err != nil || next.Format != Format {
			return ReasonCommand
		}
		if err := h.writeJSON(Dir, NextSettingsFile, next); err != nil {
			return ReasonCommand
		}
		if err := h.rename(PendingDir+"/"+ActiveFile, Dir+"/"+ActiveFile); err != nil {
			return ReasonCommand
		}
		if h.hook("moved-rules") != nil {
			return ReasonCommand
		}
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
	if h.load(ctx, Dir+"/"+ActiveFile) != nil {
		return ReasonCommand
	}
	h.stopTimer(ctx)
	return h.dropUFW(ctx, s)
}

// Back starts the restore unit, which takes the lock itself, then stops the timer.
func (h *Host) Back(ctx context.Context, id string) string {
	unlock, err := h.lock(ctx)
	if err != nil {
		return ReasonBusy
	}
	change, _, waiting, err := h.pending()
	unlock()
	if err != nil || !waiting || change.ID != id {
		return ReasonGone
	}
	if err := h.systemctl(ctx, "start", Unit); err != nil {
		h.say("%v", err)
		return ReasonCommand
	}
	h.stopTimer(ctx)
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

// Sync reads the listeners again and rewrites the rules from the confirmed settings (D2).
// It takes no values, so it can only let in what SSH, ServerDock, docker-proxy or WireGuard
// listen on now. It does nothing unless our table is loaded, nothing waits, there is no
// console marker and the saved rules are of this format.
func (h *Host) Sync(ctx context.Context) (Synced, string) {
	out := Synced{Opened: []string{}, Closed: []string{}}
	if h.marker() || !h.Sys.has("nft") {
		return out, ""
	}
	unlock, err := h.lock(ctx)
	if err != nil {
		return out, ReasonBusy
	}
	defer unlock()
	if h.marker() {
		return out, ""
	}
	h.recover()
	if _, _, waiting, err := h.pending(); err != nil || waiting {
		return out, ""
	}
	cur, err := h.settings()
	if err == nil {
		h.settleForward(ctx, &cur)
	}
	if err != nil || !cur.On || cur.Format != Format {
		return out, ""
	}
	if loaded, err := h.loaded(ctx); err != nil || !loaded {
		return out, ""
	}
	// When the way to the internet leaves by a trusted interface nothing is changed: the
	// loaded rules stay, and the page says so.
	if dev, err := h.trustedDefaultRoute(ctx); err != nil || dev != "" {
		return out, ""
	}
	scan, err := h.Sys.Scan(ctx)
	if err != nil || !scan.ServerDock {
		return out, ReasonScan
	}
	next := cur
	next.Found = scan.Found
	if scan.SSHBroken {
		next.Found.SSH = cur.Found.SSH
	}
	rules := Rules(next)
	if Digest(rules) == cur.Rules {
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

// ConsoleOff is `serverdock firewall off` (D6): it needs no free space. mark, when given,
// writes the marker as the last step, while the lock is still held, so that nothing that
// waits for the lock turns the firewall on again.
func (h *Host) ConsoleOff(ctx context.Context, mark func() error) error {
	unlock, err := h.lock(ctx)
	if err != nil {
		return errors.New("another change of the firewall holds its lock; try again")
	}
	defer unlock()
	h.stopTimer(ctx)
	// Before the settings that remember it are removed.
	if s, err := h.settings(); err == nil {
		h.settleForward(ctx, &s)
	}
	if h.Sys.has("nft") {
		if loaded, err := h.loaded(ctx); err != nil || loaded {
			if _, err := h.Sys.Run(ctx, "nft", "delete", "table", "inet", Table); err != nil {
				return errors.New("the rules could not be removed: run sudo nft delete table inet " + Table)
			}
		}
	}
	if err := h.removePending(); err != nil {
		return err
	}
	if ours, _ := h.Units(); ours {
		if err := h.systemctl(ctx, "disable", Unit); err != nil {
			return err
		}
	}
	for _, f := range []string{ActiveFile, SettingsFile, NextSettingsFile} {
		if err := os.Remove(h.Sys.P(Dir + "/" + f)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if mark != nil {
		if err := mark(); err != nil {
			return fmt.Errorf("%w: %v", ErrMarker, err)
		}
	}
	return nil
}

// Remove is uninstall's part: the table, the units, the files and the marker.
func (h *Host) Remove(ctx context.Context) error {
	ours, _ := h.Units()
	_, serr := os.Lstat(h.Sys.P(Dir))
	if ours || serr == nil {
		if err := h.ConsoleOff(ctx, nil); err != nil {
			return err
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
		return h.systemctl(ctx, "daemon-reload")
	}
	return nil
}
