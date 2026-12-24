package agentops

// What was once seen of Docker's filter being turned off (plan 0043, E). Fixing the file does
// not change the Docker that runs, and nothing it says tells: the finding is kept in the data
// folder until what runs can have read the fix. Looked at once, at start.

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

const (
	filterRecordFile = "ipv6-filter.json"
	// Where the finding was: daemon.json is read again when Docker restarts; the unit, its
	// drop-ins and environment files only surely after a boot, as a restart of Docker without
	// daemon-reload starts it with the old options.
	offInDaemon = "daemon"
	offInUnit   = "unit"
)

type filterRecord struct {
	Kind    string `json:"kind"`
	BootID  string `json:"boot_id"`
	PIDTime int64  `json:"pid_time_ns"` // the change time of Docker's pid file
}

var errFilterRecord = errors.New("ServerDock cannot read or write ipv6-filter.json in its data folder: see the log")

// rememberFilter looks whether the files turn Docker's filter off, keeps that, and returns why
// IPv6 is refused because of what was seen; nil when nothing holds.
func (h *handlers) rememberFilter() error {
	unit, daemon := checks.FilterOff(hostFS)
	refuse := func(err error) error {
		h.Log.Warn("IPv6 is refused: the record of Docker's filter cannot be used", "folder", h.Data, "err", err)
		return errFilterRecord
	}
	if h.Data == "" { // only tests have none
		return errFilterRecord
	}
	file := filepath.Join(h.Data, filterRecordFile)
	var now filterRecord
	if b, err := hostFS.ReadFile("/proc/sys/kernel/random/boot_id", 64); err == nil {
		now.BootID = strings.TrimSpace(string(b))
	}
	if t, err := hostFS.Changed("/run/docker.pid"); err == nil {
		now.PIDTime = t.UnixNano()
	}

	var old filterRecord
	b, err := osFiles{}.ReadFile(file, 1024)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return refuse(err)
	case json.Unmarshal(b, &old) != nil || old.Kind != offInDaemon && old.Kind != offInUnit:
		return refuse(errors.New("it does not hold a record"))
	}
	held := old
	switch {
	case old.Kind == offInDaemon && old.PIDTime != 0 && now.PIDTime != 0 && now.PIDTime != old.PIDTime,
		old.Kind == offInUnit && old.BootID != "" && now.BootID != "" && now.BootID != old.BootID:
		held = filterRecord{} // what runs can have read the fix
	}
	switch { // the stricter wins
	case unit:
		held = filterRecord{offInUnit, now.BootID, now.PIDTime}
	case daemon && held.Kind != offInUnit:
		held = filterRecord{offInDaemon, now.BootID, now.PIDTime}
	}
	if held.Kind == "" {
		return nil
	}
	// What could not be read then is taken from now, so that it can end one day.
	if held.BootID == "" {
		held.BootID = now.BootID
	}
	if held.PIDTime == 0 {
		held.PIDTime = now.PIDTime
	}
	if held != old {
		if err := writeRecord(file, held); err != nil {
			return refuse(err)
		}
	}
	why := errors.New("Docker's daemon.json turned its filter off and Docker has not restarted since: restart Docker, then ServerDock")
	if held.Kind == offInUnit {
		why = errors.New("Docker's systemd unit turned its filter off since the server started: restart the server")
	}
	h.Log.Warn("IPv6 is refused: Docker's filter was seen turned off", "reason", why)
	return why
}

func writeRecord(file string, r filterRecord) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(file), filterRecordFile+".*.tmp") // mode 0600
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), file)
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return err
	}
	if d, derr := os.Open(filepath.Dir(file)); derr == nil { // best effort: make the rename durable
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// held puts what was remembered over a check's answer: what the files say now speaks first.
func (h *handlers) held(err error) error {
	if h.ipv6.held == nil {
		return err
	}
	if unit, daemon := checks.FilterOff(hostFS); err != nil && (unit || daemon) {
		return err
	}
	return h.ipv6.held
}
