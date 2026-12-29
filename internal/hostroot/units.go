package hostroot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostbase"
)

// The unit files of a connected server's helper (plan 0062 D2): two sockets that systemd
// holds and one service for each connection, so that nothing runs while idle. The names are
// those of the panel's own server: one machine has one home, and a file that this program
// did not write is left alone.

const (
	unitDir    = "/etc/systemd/system"
	unitHeader = "# Written by serverdock-host. Changes are overwritten.\n"
)

var sockets = []string{"serverdock-host-read.socket", "serverdock-host-job.socket"}

func socketUnit(what, path, max string) string {
	return unitHeader + `
[Unit]
Description=ServerDock: ` + what + ` (connected server)

[Socket]
ListenStream=` + path + `
SocketUser=root
SocketGroup=` + AgentUser + `
SocketMode=0660
RemoveOnStop=yes
Accept=yes
MaxConnections=` + max + `

[Install]
WantedBy=sockets.target
`
}

func serviceUnit(what, command, rest string) string {
	return unitHeader + `
[Unit]
Description=ServerDock: ` + what + `
CollectMode=inactive-or-failed

[Service]
ExecStart=` + ProgramPath + ` ` + command + `
StandardInput=socket
StandardOutput=journal
StandardError=journal
` + rest
}

// Units are the four unit texts by name.
func Units() map[string]string {
	return map[string]string{
		sockets[0]: socketUnit("reading the server's services and logs", hostbase.HostReadSocket, "4"),
		sockets[1]: socketUnit("jobs on the server", hostbase.HostJobSocket, "8"),
		// A read changes nothing: the file system is read-only for it.
		"serverdock-host-read@.service": serviceUnit("one read of the server", "read-helper",
			"RuntimeMaxSec=1min\nMemoryMax=128M\nSyslogLevel=notice\nLogLevelMax=notice\n"+
				"NoNewPrivileges=yes\nProtectSystem=strict\nProtectHome=yes\nPrivateTmp=yes\n"),
		// No memory limit: killing a package run halfway is worse than waiting.
		"serverdock-host-job@.service": serviceUnit("one job on the server", "job-helper",
			"Environment=HOME=/root LC_ALL=C PATH=/usr/sbin:/usr/bin:/sbin:/bin\nRuntimeMaxSec=2h\nPrivateTmp=yes\nUMask=0077\n"),
	}
}

// unit says whether a file of that name is there, and whether this program wrote it.
func (g Gate) unit(name string) (there, ours bool) {
	b, err := os.ReadFile(g.p(unitDir + "/" + name))
	if errors.Is(err, fs.ErrNotExist) {
		return false, false
	}
	return true, err == nil && strings.HasPrefix(string(b), unitHeader)
}

// WriteUnits writes the four files. Nothing is written when one of the names is taken.
func (g Gate) WriteUnits() error {
	for name := range Units() {
		if there, ours := g.unit(name); there && !ours {
			return fmt.Errorf("%s/%s was not written by serverdock-host, so nothing is changed", unitDir, name)
		}
	}
	for name, text := range Units() {
		if err := writeRootFile(g.p(unitDir+"/"+name), text); err != nil {
			return err
		}
	}
	return nil
}

// StartSockets enables the sockets and starts them again, so that a changed file counts.
func (g Gate) StartSockets(ctx context.Context) error {
	if err := g.run(ctx, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	for _, verb := range []string{"enable", "reset-failed", "restart"} {
		if err := g.run(ctx, "systemctl", append([]string{verb}, sockets...)...); err != nil {
			return err
		}
	}
	return nil
}

// RemoveUnits stops the sockets this program wrote and removes its files. A job that runs is
// not stopped. A socket that could not be stopped keeps its file, so that the next run tries
// again.
func (g Gate) RemoveUnits(ctx context.Context) error {
	var errs []error
	kept, removed := map[string]bool{}, false
	for _, name := range sockets {
		if _, ours := g.unit(name); ours {
			if err := g.run(ctx, "systemctl", "disable", "--now", name); err != nil {
				errs, kept[name] = append(errs, err), true
			}
		}
	}
	for name := range Units() {
		if _, ours := g.unit(name); ours && !kept[name] {
			if err := os.Remove(g.p(unitDir + "/" + name)); err != nil {
				errs = append(errs, err)
			}
			removed = true
		}
	}
	if removed {
		errs = append(errs, g.run(ctx, "systemctl", "daemon-reload"))
	}
	return errors.Join(errs...)
}
