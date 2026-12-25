package deploy

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

const codeValue = "--require=/x/value-nobody-may-see.js"

var (
	staleAdmin = actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(-time.Minute))
	freshAdmin = actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
)

// setVars saves p/web's variables (name, value pairs) as a, on the version that is current.
func (c *cfgRig) setVars(a actions.Actor, pairs ...string) error {
	c.t.Helper()
	var base int
	if err := c.st.R.QueryRow(`SELECT ifnull((SELECT v.version FROM services s JOIN service_env_versions v ON v.id = s.env_version_id WHERE s.id = ?), 0)`, c.svc).Scan(&base); err != nil {
		c.t.Fatal(err)
	}
	vars := []m{}
	for i := 0; i < len(pairs); i += 2 {
		vars = append(vars, m{"name": pairs[i], "value": pairs[i+1], "secret": false})
	}
	_, err := c.invoke(a, "services.env_set", m{"service": "p/web", "base_version": base, "vars": vars})
	return err
}

// refused wants a denial that names the variable and why, and holds no value.
func refusedVar(t *testing.T, what string, err error, name, why string) {
	t.Helper()
	var de *actions.DeniedError
	if !errors.As(err, &de) || !strings.Contains(de.Reason, "the variable "+name+" ") || !strings.Contains(de.Reason, why) ||
		!strings.Contains(de.Reason, "in the panel") || strings.Contains(de.Reason, "nobody-may-see") {
		t.Errorf("%s: %v", what, err)
	}
}

func TestCodeVariablesBesideABindMountNeedAPerson(t *testing.T) {
	gated := []string{"PATH", "LD_PRELOAD", "LD_LIBRARY_PATH", "LD_AUDIT", "GCONV_PATH", "BASH_ENV", "SHELLOPTS", "PS4", "NODE_OPTIONS", "NODE_PATH",
		"PYTHONPATH", "PYTHONHOME", "PERL5OPT", "PERL5LIB", "RUBYOPT", "RUBYLIB", "JAVA_TOOL_OPTIONS", "_JAVA_OPTIONS", "JDK_JAVA_OPTIONS",
		"PHPRC", "PHP_INI_SCAN_DIR", "DOTNET_STARTUP_HOOKS", "CORECLR_PROFILER_PATH",
		"LUA_INIT", "LUA_INIT_5_4", "ERL_FLAGS", "ERL_AFLAGS", "ERL_ZFLAGS", "ELIXIR_ERL_OPTIONS", "OPENSSL_CONF",
		"NPM_CONFIG_NODE_OPTIONS", "npm_config_node_options", "npm_config_script_shell", "Npm_Config_Script_Shell"}
	c := newCfgRig(t)
	// Without a bind mount every name is free, for a token too.
	if err := c.setVars(adminTok, "NODE_OPTIONS", "a", "LD_PRELOAD", "b"); err != nil {
		t.Fatal(err)
	}
	if err := c.setVars(adminTok); err != nil {
		t.Fatal(err)
	}
	c.addBind("/srv/bind/x", "/x", false)
	for _, name := range gated {
		refusedVar(t, name+" by a token", c.setVars(adminTok, name, codeValue), name, "run other code")
	}
	var de *actions.DeniedError
	if err := c.setVars(staleAdmin, "NODE_OPTIONS", codeValue); !errors.As(err, &de) || de.Code != "mfa_required" {
		t.Errorf("an administrator without a fresh code: %v", err)
	}
	// Every other name, as Linux compares them, stays free.
	free := []string{"ENV", "Path", "node_options", "XLD_PRELOAD", "LDFLAGS", "CORECLR", "NODE_ENV", "FOO", "npm_config_registry", "lua_init", "openssl_conf"}
	for _, name := range free {
		if err := c.setVars(adminTok, name, "1"); err != nil {
			t.Errorf("%s by a token: %v", name, err)
		}
	}
	if err := c.setVars(freshAdmin, "NODE_OPTIONS", codeValue); err != nil {
		t.Fatalf("a person with a fresh code: %v", err)
	}
	// Unchanged beside another change: free. Another value: not. Removed: free.
	if err := c.setVars(adminTok, "NODE_OPTIONS", codeValue, "FOO", "2"); err != nil {
		t.Errorf("another variable changed: %v", err)
	}
	refusedVar(t, "another value", c.setVars(adminTok, "NODE_OPTIONS", codeValue+" ", "FOO", "2"), "NODE_OPTIONS", "run other code")
	if err := c.setVars(adminTok, "FOO", "2"); err != nil {
		t.Errorf("removing it: %v", err)
	}
}

func TestAVariableACommandUsesNeedsAPerson(t *testing.T) {
	argv := `["/bin/app","--x=$(EXTRA)"]`
	for what, set := range map[string]func(*cfgRig){
		"start command": func(c *cfgRig) { mustExec(c.t, c.st, `UPDATE services SET command_json = ? WHERE id = ?`, argv, c.svc) },
		"worker": func(c *cfgRig) {
			mustExec(c.t, c.st, `UPDATE services SET processes_json = ? WHERE id = ?`, `[{"name":"w","command":`+argv+`,"replicas":1}]`, c.svc)
		},
		"before deploy": func(c *cfgRig) {
			mustExec(c.t, c.st, `UPDATE services SET before_deploy_json = ? WHERE id = ?`, `{"command":`+argv+`,"timeout_s":60}`, c.svc)
		},
		"after deploy": func(c *cfgRig) {
			mustExec(c.t, c.st, `UPDATE services SET after_deploy_json = ? WHERE id = ?`, `{"command":`+argv+`,"timeout_s":60}`, c.svc)
		},
		"entrypoint": func(c *cfgRig) {
			mustExec(c.t, c.st, `UPDATE services SET run_json = ? WHERE id = ?`, `{"entrypoint":`+argv+`}`, c.svc)
		},
		"health check": func(c *cfgRig) {
			mustExec(c.t, c.st, `UPDATE services SET run_json = ? WHERE id = ?`, `{"healthcheck":{"command":`+argv+`}}`, c.svc)
		},
		"cron job": func(c *cfgRig) {
			mustExec(c.t, c.st, `INSERT INTO cron_jobs(service_id, name, schedule, timezone, command_json, timeout_s, enabled, created_at, updated_at) VALUES (?, 'j', '* * * * *', 'UTC', ?, 60, 0, 1, 1)`, c.svc, argv)
		},
		"the live version's command": func(c *cfgRig) {
			c.fixture(1, snapWith(func(s *Snapshot) { s.Command = []string{"/bin/app", "$(EXTRA)"} }), true)
		},
	} {
		c := newCfgRig(t)
		c.addBind("/srv/bind/x", "/x", false)
		if err := c.setVars(adminTok, "EXTRA", "before"); err != nil {
			t.Fatalf("%s: nothing uses it yet: %v", what, err)
		}
		set(c)
		refusedVar(t, what, c.setVars(adminTok, "EXTRA", codeValue), "EXTRA", "as $(EXTRA)")
		if err := c.setVars(adminTok, "EXTRA", "before", "OTHER", "1"); err != nil {
			t.Errorf("%s: an unchanged value and another variable: %v", what, err)
		}
	}
}

// Going back to the live version's variables writes no version, and is asked all the same.
func TestPointingBackToACodeVariableNeedsAPerson(t *testing.T) {
	c := newCfgRig(t)
	live := c.envVersion(1, envDocVar{Name: "NODE_OPTIONS", Value: codeValue})
	c.pointAt(live)
	c.fixture(1, snapWith(func(s *Snapshot) { s.EnvVersion, s.EnvVersionID = 1, live }), true)
	c.addBind("/srv/bind/x", "/x", false)
	if err := c.setVars(adminTok, "FOO", "1"); err != nil {
		t.Fatal(err)
	}
	refusedVar(t, "back to the live set", c.setVars(adminTok, "NODE_OPTIONS", codeValue), "NODE_OPTIONS", "run other code")
	var cur sql.NullInt64
	if err := c.st.R.QueryRow(`SELECT env_version_id FROM services WHERE id = ?`, c.svc).Scan(&cur); err != nil || cur.Int64 == live {
		t.Fatalf("the service points at the live version again: %v %v", cur, err)
	}
}

func TestRollbackToOtherCodeVariablesNeedsAPerson(t *testing.T) {
	r := newProgRig(t)
	code := r.envVersion(1, envDocVar{Name: "NODE_OPTIONS", Value: codeValue})
	plain := r.envVersion(2, envDocVar{Name: "FOO", Value: "1"})
	withEnv := func(id int64, n int) snapMod { return func(s *Snapshot) { s.EnvVersion, s.EnvVersionID = n, id } }
	first := r.run("p", "nginx:1", withEnv(code, 1))
	second := r.run("p", "nginx:1", withEnv(plain, 2))
	r.run("p", "nginx:1", withEnv(plain, 2))
	r.pointAt(plain)
	r.addBind("/srv/bind/x", "/x", false)
	_, err := r.back(adminTok, "p", first)
	refusedVar(t, "an admin token", err, "NODE_OPTIONS", "run other code")
	var de *actions.DeniedError
	if _, err := r.back(staleAdmin, "p", first); !errors.As(err, &de) || de.Code != "mfa_required" {
		t.Errorf("without a fresh code: %v", err)
	}
	if _, err := r.back(adminTok, "p", second); err != nil {
		t.Errorf("to other plain values: %v", err)
	}
	if _, err := r.back(freshAdmin, "p", first); err != nil {
		t.Errorf("a person with a fresh code: %v", err)
	}
	// What the live version has already is no change.
	r.run("p", "nginx:1", withEnv(code, 1))
	if _, err := r.back(adminTok, "p", second); err != nil {
		t.Errorf("removing it: %v", err)
	}
}

// The variables of the version's serverdock.toml run with it too.
func TestRollbackToACodeVariableOfTheFileNeedsAPerson(t *testing.T) {
	r := newProgRig(t)
	var file int64
	if err := r.st.WriteTx(context.Background(), func(tx *sql.Tx) (err error) {
		file, err = storeConfig(context.Background(), tx, r.box, r.svc, []byte("version = 1\n[env]\nNODE_OPTIONS = \""+codeValue+"\"\n"), "x")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, r.st, `UPDATE git_sources SET config_path = 'serverdock.toml' WHERE service_id = ?`, r.svc)
	first := r.run("p", "nginx:1", func(s *Snapshot) { s.ConfigFileID = file })
	r.run("p", "nginx:1")
	r.addBind("/srv/bind/x", "/x", false)
	_, err := r.back(adminTok, "p", first)
	refusedVar(t, "an admin token", err, "NODE_OPTIONS", "run other code")
}

// The rule is asked again in the transaction that queues the rollback: here the live version
// has the variable at the request, and another one, without it, by the time it is queued.
func TestRollbackAsksTheVariableRuleAgainInItsTransaction(t *testing.T) {
	r := newProgRig(t)
	code := r.envVersion(1, envDocVar{Name: "NODE_OPTIONS", Value: codeValue})
	with := func(s *Snapshot) { s.EnvVersion, s.EnvVersionID = 1, code }
	first := r.run("p", "nginx:1", with)
	plain := r.run("p", "nginx:1")
	r.run("p", "nginx:1", with)
	r.addBind("/srv/bind/x", "/x", false)
	r.q.before = func() { r.took("p", plain) }
	_, err := r.back(adminTok, "p", first)
	refusedVar(t, "the live version changed meanwhile", err, "NODE_OPTIONS", "run other code")
}

// A live version whose snapshot today's rules refuse (an older ServerDock's) does not block a
// save with a message about the master key.
func TestAnOldLiveSnapshotDoesNotBlockTheVariables(t *testing.T) {
	c := newCfgRig(t)
	d := addDeployWithSnap(t, c.st, c.svc, 1, "succeeded", "10.250.9.251", `{"image_ref":"nginx:1"}`)
	mustExec(t, c.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, c.svc)
	c.addBind("/srv/bind/x", "/x", false)
	if err := c.setVars(adminTok, "FOO", "1"); err != nil {
		t.Fatal(err)
	}
}

// An older version whose command takes $(X) can come back and then be redeployed with the X of
// today: X is a person's to set while that version can run, in either order.
func TestAVariableAnOlderVersionsCommandUsesNeedsAPerson(t *testing.T) {
	older := func(s *Snapshot) { s.Command = []string{"/bin/app", "$(X)"} }
	// Saved first, to roll back to the old command afterwards.
	r := newProgRig(t)
	first := r.run("p", "nginx:1", older)
	r.run("p", "nginx:1")
	r.addBind("/srv/bind/x", "/x", false)
	refusedVar(t, "save, then roll back", r.setVars(adminTok, "X", codeValue), "X", "as $(X)")
	if _, err := r.back(adminTok, "p", first); err != nil {
		t.Fatal(err)
	}
	// The rollback queued first, the save after it.
	r = newProgRig(t)
	r.run("p", "nginx:1")
	number := r.run("p", "nginx:1")
	r.addBind("/srv/bind/x", "/x", false)
	raw, err := snapWith(older).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"queued", "running"} {
		number++
		d := addDeployWithSnap(t, r.st, r.svc, number, status, "", string(raw))
		refusedVar(t, status+", then save", r.setVars(adminTok, "X", codeValue), "X", "as $(X)")
		mustExec(t, r.st, `UPDATE deploys SET status = 'failed' WHERE id = ?`, d)
	}
	// A version that never ran and never will does not count.
	if err := r.setVars(adminTok, "X", codeValue); err != nil {
		t.Errorf("only a failed version uses it: %v", err)
	}
}

// A job holds shell text, and an old row can hold anything: neither blocks a save or a
// rollback, for names that no command uses.
func TestShellJobsAndUnreadableVersionsDoNotBlock(t *testing.T) {
	for what, argv := range map[string]string{
		"a substitution": `["sh","-c","tar czf /x/$(date +%F).tgz /data"]`,
		"a line break":   `["sh","-c","a\\nb $(date)"]`,
		"not a list":     `{"$(":1}`,
	} {
		r := newProgRig(t)
		other := r.envVersion(1, envDocVar{Name: "FOO", Value: "old"})
		first := r.run("p", "nginx:1", func(s *Snapshot) { s.EnvVersion, s.EnvVersionID = 1, other })
		r.run("p", "nginx:1")
		addDeployWithSnap(t, r.st, r.svc, 9, "queued", "", `{"command":"$(FOO)"}`)
		mustExec(t, r.st, `INSERT INTO cron_jobs(service_id, name, schedule, timezone, command_json, timeout_s, enabled, created_at, updated_at) VALUES (?, 'j', '* * * * *', 'UTC', ?, 60, 0, 1, 1)`, r.svc, argv)
		r.addBind("/srv/bind/x", "/x", false)
		if err := r.setVars(adminTok, "BAR", "1"); err != nil {
			t.Errorf("%s: a save: %v", what, err)
		}
		if _, err := r.back(adminTok, "p", first); err != nil {
			t.Errorf("%s: a rollback: %v", what, err)
		}
	}
}

// The live version's serverdock.toml is gone (the secrets were forgotten): going back to
// another version is still possible, with what it brings counted as added.
func TestRollbackAwayFromAVersionWhoseFileIsGone(t *testing.T) {
	r := newProgRig(t)
	var file int64
	if err := r.st.WriteTx(context.Background(), func(tx *sql.Tx) (err error) {
		file, err = storeConfig(context.Background(), tx, r.box, r.svc, []byte("version = 1\n[env]\nFOO = \"1\"\n"), "x")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	code := r.envVersion(1, envDocVar{Name: "NODE_OPTIONS", Value: codeValue})
	plain := r.run("p", "nginx:1")
	with := r.run("p", "nginx:1", func(s *Snapshot) { s.EnvVersion, s.EnvVersionID = 1, code })
	mustExec(t, r.st, `UPDATE git_sources SET config_path = 'serverdock.toml' WHERE service_id = ?`, r.svc)
	lost := r.run("p", "nginx:1", func(s *Snapshot) { s.ConfigFileID = file })
	r.run("p", "nginx:1", func(s *Snapshot) { s.ConfigFileID = file })
	mustExec(t, r.st, `UPDATE service_config_files SET body = NULL`)
	r.addBind("/srv/bind/x", "/x", false)
	_, err := r.back(adminTok, "p", with)
	refusedVar(t, "to a code variable", err, "NODE_OPTIONS", "run other code")
	if _, err := r.back(adminTok, "p", plain); err != nil {
		t.Errorf("to a plain version: %v", err)
	}
	// The version to go back to must be readable: what it brings is not known otherwise.
	if _, err := r.back(adminTok, "p", lost); err == nil {
		t.Error("a rollback to a version whose file is gone was queued")
	}
}
