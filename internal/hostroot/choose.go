package hostroot

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// What root on a connected server chooses (plan 0062 D4). Only root's own commands call
// these: the folder they write to is root's, so nobody else can.

var (
	// ErrOwnPanel: the machine has a panel of its own, and its buttons are that panel's.
	ErrOwnPanel = errors.New("This server has its own panel. Use that one.")
	// ErrOff: `off` was chosen on this server; the installer does not undo it.
	ErrOff = errors.New("the root helper was turned off on this server; only `sudo serverdock-host on` turns it on again")
)

// Words say what a level lets the panel do, as the command prints it.
var Words = map[Level]string{
	LevelUpdates: "The panel can install waiting updates and restart this server, at most 3 times in 24 hours.",
	LevelCare: "The panel can install waiting updates and restart this server, at most 3 times in 24 hours. " +
		"It can read the system's logs and settings, delete cached packages and logs older than 14 days, " +
		"start, stop and restart services that are not protected, restart Docker and SSH, turn automatic updates off, " +
		"make or remove swap and set the time zone.",
}

func (g Gate) there(abs string) bool {
	_, err := os.Lstat(g.p(abs))
	return !errors.Is(err, fs.ErrNotExist)
}

// OwnPanel says this machine has a panel of its own.
func (g Gate) OwnPanel() bool { return g.there(PanelUnit) }

// TurnedOff says `off` was chosen here.
func (g Gate) TurnedOff() bool { return g.there(OffMarker) }

// write records the level for the panel this server is connected to now.
func (g Gate) write(l Level) error {
	if l != LevelUpdates && l != LevelCare {
		return fmt.Errorf("the level is %s or %s", LevelUpdates, LevelCare)
	}
	panel, err := g.Panel()
	if err != nil {
		return fmt.Errorf("this server is not connected to a panel: %w", err)
	}
	return writeRootFile(g.p(LevelFile), string(l)+" "+panel+"\n")
}

// On is `serverdock-host on [--level]`: the only thing that removes `off`.
func (g Gate) On(l Level) error {
	if g.there(PanelUnit) {
		return ErrOwnPanel
	}
	// The level first: a run cut in between stays off.
	if err := g.write(l); err != nil {
		return err
	}
	if err := os.Remove(g.p(OffMarker)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Install is the agent installer's --host updates: the level updates for this panel, also
// if it was care. It does not undo `off`.
func (g Gate) Install() error {
	switch {
	case g.there(PanelUnit):
		return ErrOwnPanel
	case g.there(OffMarker):
		return ErrOff
	}
	return g.write(LevelUpdates)
}

// Off is `serverdock-host off`. The level goes first: that needs no space, so it works on a
// full disk, and without a level everything is refused. The marker makes it last over
// later installs.
func (g Gate) Off() error {
	level := g.p(LevelFile)
	rerr := os.Remove(level)
	if errors.Is(rerr, fs.ErrNotExist) {
		rerr = nil
	}
	if rerr == nil {
		rerr = syncDir(filepath.Dir(level))
	}
	err := writeRootFile(g.p(OffMarker), "# Written by `serverdock-host off`. Turn the root helper on with: sudo serverdock-host on\n")
	switch {
	case err == nil:
		return nil
	case rerr != nil:
		return fmt.Errorf("the helper could NOT be turned off: %w", errors.Join(rerr, err))
	}
	return fmt.Errorf("the helper is off now, but a later install with --host updates would turn it on again, because this could not be recorded: %w", err)
}
