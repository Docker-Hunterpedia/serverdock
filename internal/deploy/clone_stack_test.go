package deploy

import (
	"strconv"
	"testing"
)

// A copy of a project keeps what its Compose file last said (plan 0044), sealed for the copy,
// and nobody has claimed the copy's first account.
func TestCloneCopiesTheAppliedStack(t *testing.T) {
	c := cloneRig(t)
	ct, err := c.box.Seal(stackAAD(1), []byte(`{"web":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, c.st, `INSERT INTO compose_stacks(project_id, applied, source, template, template_version, account, applied_at) VALUES (1, ?, 'template', 'umami', '1', 'claimed', 'x')`, ct)
	if _, err := c.clone(adminActor(), m{"from": cloneMe, "to": "staging", "secrets": "copy"}); err != nil {
		t.Fatal(err)
	}
	var pid int64
	var sealed []byte
	var rest string
	if err := c.st.R.QueryRow(`SELECT s.project_id, s.applied, s.template || s.template_version || s.account FROM compose_stacks s JOIN projects p ON p.id = s.project_id WHERE p.name = 'staging'`).Scan(&pid, &sealed, &rest); err != nil {
		t.Fatal(err)
	}
	plain, err := c.box.Open(stackAAD(pid), sealed)
	if err != nil || string(plain) != `{"web":{}}` || rest != "umami1unclaimed" {
		t.Fatalf("%s %q %v (project %s)", plain, rest, err, strconv.FormatInt(pid, 10))
	}
}

// The record holds the values of secret variables: a copy without secrets does not get it.
func TestCloneWithoutSecretsLeavesTheAppliedStackBehind(t *testing.T) {
	c := cloneRig(t)
	ct, err := c.box.Seal(stackAAD(1), []byte(`{"web":{"env.PW":"s\\u0000hunter2-hunter2"}}`))
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, c.st, `INSERT INTO compose_stacks(project_id, applied, source, applied_at) VALUES (1, ?, 'file', 'x')`, ct)
	if _, err := c.clone(adminActor(), m{"from": cloneMe, "to": "staging", "secrets": "names"}); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := c.st.R.QueryRow(`SELECT count(*) FROM compose_stacks s JOIN projects p ON p.id = s.project_id WHERE p.name = 'staging' AND s.applied IS NULL AND s.source = 'file'`).Scan(&left); err != nil || left != 1 {
		t.Fatal(left, err)
	}
}

// Plan 0044: what a claim wrote is as at first in the copy, whose account is nobody's.
func TestCloneStartsATemplatesVariableOver(t *testing.T) {
	var notes []string
	got, err := cloneVars(CloneIn{Secrets: CloneCopySecrets}, cloneSource{name: "web", reset: map[string]string{"SIGNUPS_ALLOWED": "true"},
		vars: []envDocVar{{Name: "SIGNUPS_ALLOWED", Value: "false"}, {Name: "OTHER", Value: "false"}}}, nil, func(f string, a ...any) { notes = append(notes, f) })
	if err != nil || len(got) != 2 || got[0].Value != "true" || got[1].Value != "false" || len(notes) != 1 {
		t.Fatalf("%+v %v %v", got, notes, err)
	}
}
