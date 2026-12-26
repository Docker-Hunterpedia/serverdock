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

// SwitchNotes are the lines a person reads before another volume of a database is put in use:
// databases.list, volumes.list and the answer of the action all say these. since is when the
// version last changed, present and other the versions of the volume in use and of that one;
// all three are "" for a switch between volumes of one version.
func SwitchNotes(engine, since, present, other string) []string {
	written := "What was written since stays in the present volume, which is kept, and is not in the one that is started."
	if since != "" {
		written = "Everything written since " + since[:min(10, len(since))] + " is in the volume of version " + present + ", which is kept, not in that of version " + other + "."
	}
	notes := []string{written}
	settings := "its own server settings"
	switch engine {
	case "postgres":
		settings = "its own access rules and server settings (pg_hba.conf, ALTER SYSTEM)"
	case "mysql":
		settings = "its own server settings (SET PERSIST)"
	}
	switch engine {
	case "postgres", "mysql", "mongodb":
		notes = append(notes, "The password of the app's user (and MySQL's root) in that volume is set to the stored one before it starts.")
	}
	return append(notes, "Everything else in it is as it was then: users removed since come back with the passwords they had, rights taken away since come back, and "+settings+" apply again.")
}

// UpgradeFacts is what holds for every upgrade of an engine's database from version from.
func UpgradeFacts(engine, from string) []string {
	facts := []string{
		"The database is down from the start of the upgrade to its end. A new backup is made first, so it takes longer than the try.",
		"The volume of version " + from + " is kept: going back to it is possible until it is removed.",
		"If the upgrade fails, version " + from + " starts again on its unchanged volume.",
	}
	// What apps have to know about the version that is gone to, from its release notes.
	switch {
	case engine == "mysql" && from == "8.4":
		facts = append(facts, "Apps that use MD5(), SHA1() or SHA() in SQL stop working: MySQL 9.7 has them only in its classic_hashing component, which ServerDock does not install. SHA2() stays. SQL that uses library or external as a name without backquotes fails too.")
	case engine == "postgres" && from == "17":
		facts = append(facts, "PostgreSQL 18 reports a change blocked by ON DELETE or ON UPDATE RESTRICT with error code 23001 instead of 23503: an app that looks for the code must know both.")
	}
	return facts
}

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
