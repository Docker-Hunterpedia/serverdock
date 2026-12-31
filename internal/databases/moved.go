package databases

import (
	"context"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// Moved is a database that came from another panel (plan 0056 D10): it keeps its major
// version, database name, user and password, so that only the host name changes in the apps.
type Moved struct {
	Project, Name string
	Engine        string // postgres, mysql, mongodb or redis
	Version       string // the major version, as databases.engine_version holds it
	DBName, User  string // "" for redis
	password      string
}

// WithPassword is m with its password. The password goes into a secret variable and nowhere
// else.
func (m Moved) WithPassword(p string) Moved { m.password = p; return m }

// String keeps the password out of anything that prints the struct.
func (m Moved) String() string { return "[database " + m.Project + "/" + m.Name + "]" }

// GoString is String, for %#v.
func (m Moved) GoString() string { return m.String() }

// Check says why m cannot be a managed database, or nil. What it refuses moves as an
// ordinary app with its volume.
func (m Moved) Check() error {
	in := CreateIn{Project: m.Project, Name: m.Name, Engine: m.Engine}
	if err := in.Validate(); err != nil {
		return actions.InvalidInput("%v", err)
	}
	if _, ok := m.version(); !ok || m.Engine == ClickHouse {
		return refuse("this engine or version cannot be a managed database here")
	}
	switch {
	case len(m.password) < 8 || len(m.password) > 256 || strings.ContainsAny(m.password, "\x00\r\n"), strings.Contains(m.password, "${{"):
		return refuse("the old password cannot be used for a managed database: it needs 8 to 256 characters on one line")
	case m.Engine == Redis:
		if m.DBName != "" || m.User != "" {
			return refuse("redis has no database or user name")
		}
		return nil
	case !dbNameRe().MatchString(m.User) || !dbNameRe().MatchString(m.DBName):
		return refuse("the database and user name must be a lowercase letter, then lowercase letters, digits and _ (31 at most)")
	case m.Engine == MySQL && (m.User == "root" || agentops.MySQLSystemDatabase(m.DBName)):
		return refuse("root and MySQL's own databases cannot be the database of an app")
	case m.Engine == MongoDB && (m.DBName == "admin" || m.DBName == "config" || m.DBName == "local"):
		return refuse("admin, config and local are MongoDB's own")
	}
	return nil
}

func (m Moved) version() (EngineVersion, bool) {
	for _, v := range versions[m.Engine] {
		if v.Version == m.Version {
			return v, true
		}
	}
	return EngineVersion{}, false
}

// MakeMoved makes the database as databases.create makes one, with what came with it.
// Nothing is deployed. It is no action: only the move calls it, as the person who started it.
func (d Deps) MakeMoved(ctx context.Context, c actions.Call, m Moved) error {
	if err := m.Check(); err != nil {
		return err
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Host == nil {
		d.Host = ThisHost
	}
	if _, err := d.offered(ctx, m.Project, m.Engine, ""); err != nil {
		return err
	}
	v, _ := m.version()
	t := templates[m.Engine]
	env := []map[string]any{{"name": t.PassVar, "value": m.password, "secret": true}}
	if t.UserVar != "" {
		env = append(env, map[string]any{"name": t.UserVar, "value": m.User, "secret": false})
	}
	if t.DBVar != "" {
		env = append(env, map[string]any{"name": t.DBVar, "value": m.DBName, "secret": false})
	}
	if t.RootVar != "" {
		root, err := password()
		if err != nil {
			return err
		}
		env = append(env, map[string]any{"name": t.RootVar, "value": root, "secret": true})
	}
	return d.make(ctx, c, made{project: m.Project, name: m.Name, engine: m.Engine, image: v.Image, dataDir: v.DataDir, dbName: m.DBName, user: m.User, env: env})
}
