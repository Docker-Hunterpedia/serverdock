package hostjob

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// inputs is one good input for every action of the server's pages, and whether it changes
// something and asks for a code.
var inputs = map[string]struct {
	in           string
	change, code bool
}{
	ActionStatus:           {`{}`, false, false},
	ActionServices:         {`{}`, false, false},
	ActionLogs:             {`{"source":"docker"}`, false, false},
	ActionLogsFollow:       {`{"token":"x.y"}`, false, false},
	ActionSettings:         {`{}`, false, false},
	ActionService:          {`{"unit":"nginx.service","op":"restart"}`, true, false},
	ActionServiceImportant: {`{"unit":"docker.service","op":"restart"}`, true, true},
	ActionTimeZone:         {`{"zone":"Europe/Berlin"}`, true, false},
	ActionCleanPackages:    {`{}`, true, false},
	ActionCleanLogs:        {`{}`, true, true},
	ActionSwapMake:         {`{"size_gb":2}`, true, true},
	ActionSwapRemove:       {`{}`, true, true},
	ActionAutoUpdates:      {`{"on":true,"day":"sun","hour":4,"restart":true}`, true, true},
	ActionEnable:           {`{}`, true, true},
	ActionRecorded:         {`{"job":"unit.restart","values":{"unit":"serverdock.service"},"state":"succeeded","request_id":"` + testID + `"}`, false, false},
}

// Every button and page is for a signed-in administrator, with a recent code where D4 says.
func TestActionsPolicy(t *testing.T) {
	r := newRig(t)
	reg := registry(t, r.d)
	end := time.Now().Add(time.Hour)
	fresh := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, end).WithCode(end)
	stale := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, end)
	var registered []string
	for _, a := range reg.List() {
		registered = append(registered, a.Name)
	}
	if len(registered) != len(inputs) {
		t.Fatalf("registered %v: every action needs a line in this test", registered)
	}
	for name, c := range inputs {
		if !slices.Contains(registered, name) {
			t.Fatalf("%s is not registered", name)
		}
		in := json.RawMessage(c.in)
		for who, a := range map[string]actions.Actor{
			"an admin token":   actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin),
			"an AI client":     actions.MCPActor("t", actions.RoleAdmin),
			"a webhook":        actions.WebhookActor("h", UnitServerDock),
			"a member":         actions.UserActor("m", actions.RoleMember, actions.ScopeWrite, end).WithCode(end),
			"a member's token": actions.TokenActor("t", actions.RoleMember, actions.ScopeWrite),
		} {
			if _, err := reg.Invoke(context.Background(), a, name, in, actions.Options{}); !errors.Is(err, actions.ErrDenied) {
				t.Errorf("%s ran %s: %v", who, name, err)
			}
		}
		if name == ActionRecorded {
			continue
		}
		var de *actions.DeniedError
		_, err := reg.Invoke(context.Background(), stale, name, in, actions.Options{})
		if asked := errors.As(err, &de) && de.Code == "mfa_required"; asked != c.code {
			t.Errorf("%s with no recent code: %v", name, err)
		}
		r.q.payloads = nil
		r.d.EnableUpdates = func(context.Context, string) (int64, error) { return 1, nil }
		_, err = reg.Invoke(context.Background(), fresh, name, in, actions.Options{})
		if c.change && name != ActionEnable {
			if err != nil || len(r.q.payloads) != 1 {
				t.Errorf("%s: %v (%d queued)", name, err, len(r.q.payloads))
				continue
			}
			if p, err := decodePayload(r.q.payloads[0]); err != nil || p.RequestedBy != "1" {
				t.Errorf("%s queued %s: %v", name, r.q.payloads[0], err)
			}
		}
	}
}

func invoke(t *testing.T, r *rig, reg *actions.Registry, name, in string) (actions.Result, error) {
	t.Helper()
	end := time.Now().Add(time.Hour)
	a := actions.UserSessionActor("1", "sess", actions.RoleAdmin, actions.ScopeAdmin, end).WithCode(end)
	return reg.Invoke(context.Background(), a, name, json.RawMessage(in), actions.Options{})
}

func TestServiceActions(t *testing.T) {
	r := newRig(t)
	reg := registry(t, r.d)
	for in, want := range map[string]string{
		`{"unit":"docker.service","op":"restart"}`:  TextImportant,
		`{"unit":"sshd.service","op":"restart"}`:    TextImportant,
		`{"unit":"fail2ban.service","op":"stop"}`:   TextImportant,
		`{"unit":"ufw.service","op":"start"}`:       reasonText(ReasonProtected),
		`{"unit":"serverdock.service","op":"stop"}`: reasonText(ReasonProtected),
		`{"unit":"docker.service","op":"stop"}`:     reasonText(ReasonProtected),
		`{"unit":"-H","op":"stop"}`:                 "invalid",
		`{"unit":"x.target","op":"stop"}`:           "invalid",
		`{"unit":"nginx.service","op":"reload"}`:    "invalid",
		`{"unit":"nginx.service","op":"daemon-up"}`: "invalid",
	} {
		if _, err := invoke(t, r, reg, ActionService, in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", in, err)
		}
	}
	if len(r.q.payloads) != 0 {
		t.Fatalf("queued %s", r.q.payloads)
	}
	if _, err := invoke(t, r, reg, ActionServiceImportant, `{"unit":"docker.service","op":"restart"}`); err != nil {
		t.Fatal(err)
	}
	p, err := decodePayload(r.q.payloads[0])
	if err != nil || p.Job != JobUnitRestart || p.Values["allow"] != AllowImportant {
		t.Errorf("%+v %v", p, err)
	}
	// Another of the three, seen only in the transaction.
	r.q.err = &jobs.HostBusyError{Kind: jobs.KindUpdate}
	if _, err := invoke(t, r, reg, ActionServiceImportant, `{"unit":"serverdock.service","op":"restart"}`); err == nil || !strings.Contains(err.Error(), TextSelfUpdate) {
		t.Errorf("%v", err)
	}
}

// D3: restarting Docker or ServerDock is refused as restarting the server is; other units and
// starting are not.
func TestCutOffRefusals(t *testing.T) {
	r := newRig(t)
	r.jobs.others = []jobs.RunningJob{{ID: 3}}
	for _, c := range []struct {
		job, unit, want string
	}{
		{JobUnitRestart, "docker.service", TextOtherJobs},
		{JobUnitRestart, "containerd.service", TextOtherJobs},
		{JobUnitRestart, UnitServerDock, TextOtherJobs},
		{JobUnitRestart, "nginx.service", ""},
		{JobUnitStart, "docker.service", ""},
	} {
		if got := r.d.Refuse(context.Background(), c.job, map[string]string{"unit": c.unit}, 0); got != c.want {
			t.Errorf("%s %s: %q", c.job, c.unit, got)
		}
	}
}

// A full disk: the panel cannot promise the cleaning, and says what to run instead.
func TestDiskFullText(t *testing.T) {
	r := newRig(t)
	reg := registry(t, r.d)
	r.q.err = syscall.ENOSPC
	if _, err := invoke(t, r, reg, ActionCleanPackages, `{}`); err == nil || !strings.Contains(err.Error(), TextDiskFull) {
		t.Errorf("%v", err)
	}
	b, _ := json.Marshal(Payload{Job: JobDiskClean, Values: map[string]string{"what": CleanLogs}, RequestID: testID})
	r.q.err = nil
	if err := r.d.RunJob(context.Background(), jobs.Job{ID: 7, Payload: b}); err == nil || err.Error() != TextDiskFull {
		t.Errorf("%v", err)
	}
}

func TestLogsAndFollow(t *testing.T) {
	r := newRig(t)
	var asked []Request
	data := `{"lines":[{"time":"t","source":"ssh.service","priority":6,"text":"password hunter2 seen"}],"cursor":"s=1;i=2","truncated":false,"persistent":true}`
	r.helper(func(req Request, c net.Conn) {
		asked = append(asked, req)
		_, _ = c.Write([]byte(`{"result":{"state":"succeeded","data":` + data + `}}` + "\n"))
	})
	r.d.ReadSocket = r.d.Socket
	r.d.Hide = func(_ context.Context, l []string) ([]string, error) {
		for i := range l {
			l[i] = strings.ReplaceAll(l[i], "hunter2", "[redacted]")
		}
		return l, nil
	}
	store := &sinkSpy{}
	reg := actions.New(store, r.d.log())
	Register(reg, r.d)

	res, err := invoke(t, r, reg, ActionLogs, `{"source":"service","unit":"ssh.service","search":"the-search-text"}`)
	if err != nil {
		t.Fatal(err)
	}
	out := res.Out.(LogsOut)
	if len(out.Lines) != 1 || out.Lines[0].Text != "password [redacted] seen" || out.Token == "" || !out.Persistent {
		t.Fatalf("%+v", out)
	}
	// Who and which unit, never the search text or a line.
	recorded := store.text()
	if !strings.Contains(recorded, "ssh.service") || strings.Contains(recorded, "the-search-text") || strings.Contains(recorded, "hunter2") || strings.Contains(recorded, "seen") {
		t.Errorf("recorded: %s", recorded)
	}
	n := len(store.entries)
	follow := func(token string) (actions.Result, error) {
		raw, _ := json.Marshal(FollowIn{Token: token})
		return invoke(t, r, reg, ActionLogsFollow, string(raw))
	}
	if _, err := follow(out.Token); err != nil {
		t.Fatal(err)
	}
	if last := asked[len(asked)-1]; string(last.Values["after"]) != `"s=1;i=2"` || string(last.Values["unit"]) != `"ssh.service"` || last.Job != ReadJournal {
		t.Errorf("followed with %v", last.Values)
	}
	if len(store.entries) != n {
		t.Error("following is audited each time")
	}
	calls := len(asked)
	refused := func(what, token string) {
		t.Helper()
		if _, err := follow(token); err == nil || !strings.Contains(err.Error(), TextFollowExpired) {
			t.Errorf("%s: %v", what, err)
		}
	}
	refused("no token", "")
	refused("a changed token", "A"+out.Token)
	other := actions.UserSessionActor("1", "another", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
	raw, _ := json.Marshal(FollowIn{Token: out.Token})
	if _, err := reg.Invoke(context.Background(), other, ActionLogsFollow, raw, actions.Options{}); err == nil {
		t.Error("another session followed")
	}
	r.clock = r.clock.Add(followAge)
	refused("an old token", out.Token)
	if len(asked) != calls {
		t.Error("the helper was asked without a good token")
	}

	// A secret that cannot be read: no lines.
	r.d.Hide = func(context.Context, []string) ([]string, error) { return nil, errors.New("no key") }
	if res, err := invoke(t, r, reg, ActionLogs, `{"source":"kernel"}`); err == nil || !strings.Contains(err.Error(), TextNoSecrets) || res.Out != nil {
		t.Errorf("%v %+v", err, res.Out)
	}
}

// A fifth reader, or a helper that ended, is told the server is busy.
func TestReadWithoutAnAnswer(t *testing.T) {
	r := newRig(t)
	reg := registry(t, r.d)
	r.helper(func(Request, net.Conn) {})
	r.d.ReadSocket = r.d.Socket
	if _, err := invoke(t, r, reg, ActionServices, `{}`); !errors.Is(err, actions.ErrRateLimited) {
		t.Errorf("%v", err)
	}
	r.d.ReadSocket = "/nonexistent/sock"
	if _, err := invoke(t, r, reg, ActionSettings, `{}`); !errors.Is(err, actions.ErrUnavailable) {
		t.Errorf("%v", err)
	}
}

type sinkSpy struct{ entries []audit.Entry }

func (s *sinkSpy) Append(_ context.Context, e audit.Entry) (int64, error) {
	s.entries = append(s.entries, e)
	return int64(len(s.entries)), nil
}
func (s *sinkSpy) Denied(context.Context, audit.Entry) (bool, error) { return true, nil }
func (s *sinkSpy) text() string {
	b, _ := json.Marshal(s.entries)
	return string(b)
}
