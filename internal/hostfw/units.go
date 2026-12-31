package hostfw

import (
	"github.com/Docker-Hunterpedia/serverdock/internal/hostchange"

	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// The two static units (D4). The rules load before the network is up and no ServerDock
// program runs. A restore that fails leaves the server open, not closed.

// UnitDir is where they are.
const UnitDir = "/etc/systemd/system"

// The go-back waits long for the lock, as a wait that runs out opens the server, which is
// for rules that cannot be loaded. A holder takes far less, unless every program it runs
// hangs to its limit; then the server opens, as for any failure. At boot nobody holds it.
const flock = "/usr/bin/flock -w 300 " + LockPath

// UnitTexts are the unit files by name, below header.
func UnitTexts(header string) map[string]string {
	return map[string]string{
		Unit: header + `
[Unit]
Description=ServerDock firewall (the confirmed rules)
DefaultDependencies=no
RequiresMountsFor=/var/lib/serverdock-host
After=local-fs.target nftables.service
Before=network-pre.target shutdown.target
Wants=network-pre.target
OnFailure=` + OpenUnit + `
StartLimitIntervalSec=0

[Service]
Type=oneshot
UMask=0077
ExecStart=` + flock + ` /usr/sbin/nft -j -f ` + Dir + "/" + ActiveFile + `
ExecStartPost=-` + flock + ` /bin/rm -rf ` + PendingDir + `

[Install]
WantedBy=sysinit.target
`,
		OpenUnit: header + `
[Unit]
Description=ServerDock firewall (open: the old rules could not be loaded)
DefaultDependencies=no

[Service]
Type=oneshot
ExecStart=/usr/sbin/nft add table inet ` + Table + `
ExecStart=/usr/sbin/nft delete table inet ` + Table + `
ExecStart=-/bin/rm -rf ` + PendingDir + `
`,
	}
}

// ourUnit says whether the unit file is there, and whether ServerDock wrote it.
func (h *Host) ourUnit(name string) (exists, ours bool) {
	p := h.Sys.P(UnitDir + "/" + name)
	st, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return false, false
	}
	if err != nil || !st.Mode().IsRegular() {
		return true, false
	}
	b, err := h.Sys.read(UnitDir+"/"+name, 8<<10)
	return true, err == nil && strings.HasPrefix(string(b), h.Header)
}

// Units says whether a unit of ours is there, and names one that is not ours.
func (h *Host) Units() (ours bool, foreign string) {
	for name := range UnitTexts(h.Header) {
		switch exists, mine := h.ourUnit(name); {
		case exists && mine:
			ours = true
		case exists:
			foreign = UnitDir + "/" + name
		}
	}
	return ours, foreign
}

// WriteUnits writes the files whose text differs and reloads systemd when one did. The
// caller has seen that none is foreign.
func (h *Host) WriteUnits(ctx context.Context) error {
	changed := false
	for name, text := range UnitTexts(h.Header) {
		abs := UnitDir + "/" + name
		if b, err := h.Sys.read(abs, 8<<10); err == nil && string(b) == text {
			continue
		}
		if err := os.MkdirAll(h.Sys.P(UnitDir), 0o755); err != nil {
			return err
		}
		tmp := h.Sys.P(abs) + ".tmp"
		_ = os.Remove(tmp)
		if err := os.WriteFile(tmp, []byte(text), 0o644); err != nil {
			return err
		}
		if err := os.Chmod(tmp, 0o644); err != nil {
			return err
		}
		if err := os.Rename(tmp, h.Sys.P(abs)); err != nil {
			return err
		}
		changed = true
	}
	if !changed {
		return nil
	}
	if err := hostchange.SyncDir(h.Sys.P(UnitDir)); err != nil {
		return err
	}
	return h.systemctl(ctx, "daemon-reload")
}

func (h *Host) systemctl(ctx context.Context, args ...string) error {
	if out, err := h.Sys.Run(ctx, append([]string{"systemctl"}, args...)...); err != nil {
		return fmt.Errorf("systemctl %s: %v %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}
