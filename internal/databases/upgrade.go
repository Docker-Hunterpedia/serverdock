package databases

import (
	"errors"
	"fmt"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// Major-version upgrades (plan 0042, D): what can be upgraded to what, and what an upgrade
// leaves behind.

// UpgradeOf is the version a database of this engine and version runs, and the one it can be
// upgraded to. The error's text is for the user.
func UpgradeOf(engine, version string) (from, to EngineVersion, err error) {
	v := Versions(engine)
	switch {
	case len(v) < 2:
		return from, to, errors.New("ServerDock cannot upgrade this one yet")
	case version == "":
		return from, to, errors.New("the version of this database is not known (its image is not one of ServerDock's), so it cannot be upgraded")
	}
	for i := range v {
		if v[i].Version != version {
			continue
		}
		if i == len(v)-1 {
			return from, to, fmt.Errorf("version %s is the newest that ServerDock offers", version)
		}
		return v[i], v[i+1], nil
	}
	return from, to, fmt.Errorf("ServerDock does not know how to upgrade version %s", version)
}

// Losses are the lines a person acknowledges before an upgrade: what a dump of the service's
// own database does not carry. The names come from the database: untrusted text, cleaned by
// the agent's client.
func Losses(r agentops.DBCheckResult) []string {
	out := []string{}
	for _, l := range []struct {
		what  string
		names []string
	}{{"database", r.Databases}, {"user or role", r.Roles}, {"grant", r.Grants}, {"server setting", r.Settings}, {"definer other than the service's user", r.Definers}, {"SECURITY DEFINER function, which runs with all rights after the upgrade and which everyone may call", r.SecurityDefiners}, {"code that fails when it runs after the upgrade, as MySQL 9.7 has no MD5(), SHA1() or SHA()", r.NoRun}} {
		for _, n := range l.names {
			out = append(out, l.what+": "+n)
		}
	}
	if r.Truncated {
		out = append(out, "more than are listed here")
	}
	return out
}
