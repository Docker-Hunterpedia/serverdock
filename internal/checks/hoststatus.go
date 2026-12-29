package checks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// The host status file (plan 0015 D10, C2): root writes it, the service reads it. It is
// the only way facts that need root (sshd -T, the firewall) reach the panel, and it holds
// no secret. Root owns the directory (0755) and the file (0644); the service never writes
// either. (The `updates/` directory below it, plan 0030, is different: it holds apt output,
// cleaned and redacted but treated as sensitive, so it is 0750 and its files 0640, readable
// by the service's group only. See hostupdates.go.)
const (
	HostStateDir = "/var/lib/serverdock-host"
	// HostSSHChange and HostFirewallChange are there while a change waits for Keep.
	HostSSHChange      = HostStateDir + "/ssh/pending/change.json"
	HostFirewallChange = HostStateDir + "/firewall/pending/change.json"
	HostStatusPath     = HostStateDir + "/status.json"
	MaxHostStatus      = 8 << 10
	HostStatusFormat   = 1
)

// Firewall kinds the status file records.
const (
	FirewallUFW       = "ufw"
	FirewallFirewalld = "firewalld"
	FirewallNone      = "none"
	FirewallUnknown   = "unknown"
)

// HostStatus is the whole file. Later parts (the ShieldDock firewall, add-ons) are new
// fields with their own format bump.
type HostStatus struct {
	Format int               `json:"format"`
	Checks *HostStatusChecks `json:"checks,omitempty"`
}

// HostStatusChecks is the part `doctor` writes.
type HostStatusChecks struct {
	WrittenAt   time.Time `json:"written_at"`
	SSHPassword Tri       `json:"ssh_password"`
	Firewall    string    `json:"firewall"`
}

// Validate refuses any value outside the enumerations, a missing time and a format this
// program does not know.
func (h *HostStatus) Validate() error {
	if h.Format != HostStatusFormat {
		return fmt.Errorf("host status format %d is not %d", h.Format, HostStatusFormat)
	}
	if c := h.Checks; c != nil {
		if c.WrittenAt.IsZero() {
			return errors.New("host status checks have no time")
		}
		switch c.SSHPassword {
		case TriOn, TriOff, TriUnknown:
		default:
			return errors.New("host status ssh_password is not on, off or unknown")
		}
		switch c.Firewall {
		case FirewallUFW, FirewallFirewalld, FirewallNone, FirewallUnknown:
		default:
			return errors.New("host status firewall is not a known kind")
		}
	}
	return nil
}

// ErrNoHostStatus means the file does not exist (doctor has not run as root yet).
var ErrNoHostStatus = errors.New("no host status file")

// ReadHostStatus reads the file strictly: no link in the last position, a regular file
// owned by root that nobody else can write, at most 8 KiB, one JSON document with no
// unknown field, and values from the enumerations only.
func ReadHostStatus(fsys FS, path string) (*HostStatus, error) {
	st, err := fsys.Lstat(path)
	if err != nil {
		if isNotExist(err) {
			return nil, ErrNoHostStatus
		}
		return nil, errors.New("the host status file could not be read")
	}
	if !st.IsRegular() || st.UID != 0 || st.Mode.Perm()&0o022 != 0 {
		return nil, errors.New("the host status file is not a root-owned regular file")
	}
	b, err := fsys.ReadFileNoFollow(path, MaxHostStatus)
	if err != nil {
		return nil, errors.New("the host status file could not be read")
	}
	return DecodeHostStatus(b)
}

// DecodeHostStatus is the strict decoder ReadHostStatus uses (and the fuzz target).
func DecodeHostStatus(b []byte) (*HostStatus, error) {
	if len(b) > MaxHostStatus {
		return nil, ErrTooLarge
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var h HostStatus
	if err := dec.Decode(&h); err != nil {
		return nil, errors.New("the host status file is not valid")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("the host status file has more than one document")
	}
	if err := h.Validate(); err != nil {
		return nil, err
	}
	return &h, nil
}

// WriteHostStatus writes the file as root: the directory is created (or set) root 0755 when it is
// missing or narrower and must be a real, root-owned directory nobody else can write; the file is
// written to a new temporary file (O_EXCL, O_NOFOLLOW), synced and renamed over the old
// one, so a reader sees the old file or the new one, never a part.
func WriteHostStatus(dir string, h *HostStatus) error {
	if err := h.Validate(); err != nil {
		return err
	}
	b, err := json.Marshal(h)
	if err != nil {
		return err
	}
	if len(b) > MaxHostStatus {
		return ErrTooLarge
	}
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s is not a directory that only its owner can write", dir)
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && sys.Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("%s is not owned by this user", dir)
	}
	// Mkdir's mode is filtered by the umask (serverdock runs under 0077), and an older
	// run may have left the directory 0700: the service reads the file as another user,
	// so the directory must be searchable by everyone (0755, still writable only by root).
	if st.Mode().Perm() != 0o755 {
		if err := os.Chmod(dir, 0o755); err != nil {
			return err
		}
	}
	tmp := filepath.Join(dir, fmt.Sprintf(".status.%d.tmp", os.Getpid()))
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o644)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, "status.json")); err != nil {
		return err
	}
	ok = true
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}
