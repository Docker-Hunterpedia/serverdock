package deploy

import (
	"errors"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Reasons of a data switch (volume_switches.reason).
const (
	SwitchRestore = "restore"
	SwitchUpgrade = "upgrade"
	SwitchUndo    = "undo"
)

// PasswordNote is what a person is told before an old volume of a database is put in use.
const PasswordNote = "The password of the app's user (and MySQL's root) in that volume is set to the stored one before it starts. Everything else in it is as it was then: users removed since come back with the passwords they had, rights taken away since come back, and its own access rules and server settings (pg_hba.conf, ALTER SYSTEM, SET PERSIST) apply again."

// DataSwitch is what a deploy that changes a service's data does to one volume (plan 0042). The
// snapshot's own image, command and mounts are those of the new side; the old side is what the
// service has when the deploy runs.
type DataSwitch struct {
	Reason string `json:"reason"`
	Volume string `json:"volume"` // the user's name, for example "data"
	// FromPart and ToPart are the hidden parts of the two Docker volumes ("" is the first one).
	FromPart string `json:"from_part,omitempty"`
	ToPart   string `json:"to_part,omitempty"`
	// FromVersion and ToVersion are the database's major versions; an upgrade has both.
	FromVersion string `json:"from_version,omitempty"`
	ToVersion   string `json:"to_version,omitempty"`
}

func (d DataSwitch) validate() error {
	switch d.Reason {
	case SwitchRestore, SwitchUpgrade, SwitchUndo:
	default:
		return errors.New("reason must be restore, upgrade or undo")
	}
	if err := policy.ValidateVolumeName(d.Volume); err != nil {
		return err
	}
	if !policy.ValidVolumePart(d.FromPart) || !policy.ValidVolumePart(d.ToPart) || d.FromPart == d.ToPart {
		return errors.New("from_part and to_part must name two volumes")
	}
	for _, v := range []string{d.FromVersion, d.ToVersion} {
		if len(v) > 8 || strings.Trim(v, "0123456789.") != "" {
			return errors.New("a version is digits and dots")
		}
	}
	if d.Reason == SwitchUpgrade && (d.FromVersion == "" || d.ToVersion == "" || d.FromVersion == d.ToVersion) {
		return errors.New("an upgrade needs two versions")
	}
	return nil
}
