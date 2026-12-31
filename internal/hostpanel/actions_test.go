package hostpanel

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	. "github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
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
	ActionUpdatesSet:       {`{"on":false}`, true, true},
	ActionEnable:           {`{}`, true, true},
	ActionSSHKeys:          {`{}`, false, false},
	ActionSSHSet:           {`{"password":"off","root":"keys","seen":"` + testID + `"}`, true, true},
	// Keep and Go back are done in the request: nothing is queued (TestSSHActions).
	ActionSSHKeep:        {`{"id":"` + testID + `","proof":"tick"}`, false, false},
	ActionSSHBack:        {`{"id":"` + testID + `"}`, false, false},
	ActionSSHWait:        {`{}`, false, false},
	ActionSSHSignIns:     {`{}`, false, false},
	ActionSSHKeyAdd:      {`{"account":"sdops","key":"` + testKey + `","code":"123456"}`, false, false},
	ActionSSHKeyRemove:   {`{"account":"sdops","fingerprint":"` + testFingerprint + `"}`, true, true},
	ActionTerminalOn:     {`{"account":"sdops","code":"123456"}`, false, false},
	ActionTerminalOff:    {`{}`, true, true},
	ActionFolderAllow:    {`{"path":"/srv/backups"}`, true, true},
	ActionFolderRemove:   {`{"path":"/srv/backups"}`, true, true},
	ActionCheck:          {`{}`, false, false},
	ActionRepair:         {`{}`, true, true},
	ActionRepairPackages: {`{}`, true, true},
	ActionFirewall:       {`{}`, false, false},
	ActionFirewallSet:    {`{"on":false,"ssh":"everybody","addresses":[],"keep":[]}`, true, true},
	ActionFirewallKeep:   {`{"id":"` + testID + `"}`, false, false},
	ActionFirewallBack:   {`{"id":"` + testID + `"}`, false, false},
	ActionFirewallEvent:  {`{"event":"went_back"}`, false, false},
	ActionRecorded:       {`{"job":"unit.restart","values":{"unit":"serverdock.service"},"state":"succeeded","request_id":"` + testID + `"}`, false, false},
}

// Every button and page is for a signed-in administrator, with a recent code where D4 says.
func TestActionsPolicy(t *testing.T) {
	r := newRig(t)
	reg := registry(t, r.d)
	end := time.Now().Add(time.Hour)
	fresh := actions.UserSessionActor("1", "sess", actions.RoleAdmin, actions.ScopeAdmin, end).WithCode(end)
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
		if name == ActionRecorded || name == ActionFirewallEvent {
			continue
		}
		var de *actions.DeniedError
		_, err := reg.Invoke(context.Background(), stale, name, in, actions.Options{})
		if asked := errors.As(err, &de) && de.Code == "mfa_required"; asked != c.code {
			t.Errorf("%s with no recent code: %v", name, err)
		}
		r.q.payloads = nil
		r.d.EnableUpdates = func(context.Context, string) (int64, error) { return 1, nil }
		r.d.FolderInUse = func(context.Context, string) (bool, error) { return false, nil }
		_, err = reg.Invoke(context.Background(), fresh, name, in, actions.Options{})
		// The two that take a code of their own are in TestOwnCode.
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
		`{"unit":"ufw.service","op":"start"}`:       reasonText("", ReasonProtected),
		`{"unit":"serverdock.service","op":"stop"}`: reasonText("", ReasonProtected),
		`{"unit":"docker.service","op":"stop"}`:     reasonText("", ReasonProtected),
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
	r.helper(func(_ Request, c net.Conn) {
		_, _ = c.Write([]byte(`{"result":{"state":"succeeded","data":{"services":[{"name":"nginx.service"}]}}}` + "\n"))
	})
	r.d.ReadSocket = r.d.Socket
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

func TestLogsAndFollow(t *testing.T) {
	r := newRig(t)
	var asked []Request
	data := `{"lines":[{"time":"t","source":"ssh.service","priority":6,"text":"password hunter2 seen"}],"cursor":"s=1;i=2","truncated":false,"persistent":true}`
	r.helper(func(req Request, c net.Conn) {
		asked = append(asked, req)
		_, _ = c.Write([]byte(`{"result":{"state":"succeeded","data":` + data + `}}` + "\n"))
	})
	r.d.ReadSocket = r.d.Socket
	var fresh []bool
	r.d.Hide = func(_ context.Context, l []string, follow bool) ([]string, error) {
		fresh = append(fresh, !follow)
		for i := range l {
			l[i] = strings.ReplaceAll(l[i], "hunter2", "[redacted]")
		}
		return l, nil
	}
	store := &sinkSpy{}
	reg := actions.New(store, r.d.log())
	Register(reg, r.d)

	res, err := invoke(t, r, reg, ActionLogs, `{"source":"service","unit":"ssh.service","search":"SEEN"}`)
	if err != nil {
		t.Fatal(err)
	}
	out := res.Out.(LogsOut)
	if len(out.Lines) != 1 || out.Lines[0].Text != "password [redacted] seen" || out.Token == "" || !out.Persistent {
		t.Fatalf("%+v", out)
	}
	// Who and which unit, never the search text or a line.
	recorded := store.text()
	if !strings.Contains(recorded, "ssh.service") || strings.Contains(recorded, "SEEN") || strings.Contains(recorded, "hunter2") || strings.Contains(recorded, "seen") {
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
	// Opening reads the secrets anew, following need not; the helper gets no search.
	if !slices.Equal(fresh, []bool{true, false}) || asked[0].Values["search"] != nil || string(asked[0].Values["wide"]) != `"yes"` {
		t.Errorf("%v %v", fresh, asked[0].Values)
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
	r.d.Hide = func(context.Context, []string, bool) ([]string, error) { return nil, errors.New("no key") }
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

// A search must not tell what a hidden text holds: every beginning of a secret, and the whole
// of it, give the answer a wrong one gives. And a line is cut only after it was hidden.
func TestSearchCannotReadASecret(t *testing.T) {
	const secret = "s3cr3t-Value-0042"
	r := newRig(t)
	long := strings.Repeat("a", MaxLine-4) + secret
	data := JournalData{Lines: []LogLine{{Text: "the key is " + secret, Source: "app"}, {Text: "nothing here", Source: "app"}, {Text: long, Source: "app"}},
		Cursor: "s=9;i=9", Persistent: true}
	b, _ := json.Marshal(data)
	r.helper(func(req Request, c net.Conn) {
		_, _ = c.Write([]byte(`{"result":{"state":"succeeded","data":` + string(b) + `}}` + "\n"))
	})
	r.d.ReadSocket = r.d.Socket
	r.d.Hide = func(_ context.Context, l []string, _ bool) ([]string, error) {
		for i := range l {
			l[i] = strings.ReplaceAll(l[i], secret, "[redacted]")
		}
		return l, nil
	}
	reg := registry(t, r.d)
	search := func(s string) string {
		raw, _ := json.Marshal(LogsIn{Source: SourceDocker, Search: s})
		res, err := invoke(t, r, reg, ActionLogs, string(raw))
		if err != nil {
			t.Fatal(err)
		}
		out := res.Out.(LogsOut)
		follow, _ := json.Marshal(FollowIn{Token: out.Token, Search: s})
		res, err = invoke(t, r, reg, ActionLogsFollow, string(follow))
		if err != nil {
			t.Fatal(err)
		}
		again := res.Out.(LogsOut)
		out.Token, again.Token = "", ""
		got, _ := json.Marshal([]LogsOut{out, again})
		return string(got)
	}
	wrong := search("zzzz-not-there")
	for i := 1; i <= len(secret); i++ {
		p := secret[:i]
		if strings.Contains("the key is [redacted] nothing here app "+strings.Repeat("a", MaxLine), strings.ToLower(p)) {
			continue // a letter the visible text holds too
		}
		if got := search(p); got != wrong {
			t.Errorf("%q: %s, not %s", p, got, wrong)
		}
	}
	all, err := invoke(t, r, reg, ActionLogs, `{"source":"docker"}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range all.Out.(LogsOut).Lines {
		if strings.Contains(l.Text, secret[:4]) || len(l.Text) > MaxLine {
			t.Errorf("%d bytes end %q", len(l.Text), l.Text[max(0, len(l.Text)-20):])
		}
	}
	// The search does filter what is shown.
	if strings.Contains(wrong, "nothing here") || strings.Contains(search("NOTHING"), "the key is") || !strings.Contains(search("NOTHING"), "nothing here") {
		t.Errorf("not filtered: %s", wrong)
	}
	if got := search("REDACTED"); !strings.Contains(got, "the key is [redacted]") {
		t.Errorf("what is shown cannot be found: %s", got)
	}
}

func TestSearchKeepsTheNewestPage(t *testing.T) {
	r := newRig(t)
	var data JournalData
	for i := range 900 {
		data.Lines = append(data.Lines, LogLine{Text: "match " + strconv.Itoa(i)})
	}
	b, _ := json.Marshal(data)
	r.helper(func(_ Request, c net.Conn) {
		_, _ = c.Write([]byte(`{"result":{"state":"succeeded","data":` + string(b) + `}}` + "\n"))
	})
	r.d.ReadSocket = r.d.Socket
	r.d.Hide = func(_ context.Context, l []string, _ bool) ([]string, error) { return l, nil }
	res, err := invoke(t, r, registry(t, r.d), ActionLogs, `{"source":"docker","search":"match"}`)
	if err != nil {
		t.Fatal(err)
	}
	out := res.Out.(LogsOut)
	if len(out.Lines) != MaxLogLines || !out.Truncated || out.Lines[0].Text != "match 400" || out.Lines[499].Text != "match 899" {
		t.Errorf("%d %v", len(out.Lines), out.Truncated)
	}
}

// The settings carry what the panel knows, also when the server cannot be asked on a full disk.
func TestServerSettings(t *testing.T) {
	r := newRig(t)
	free := uint64(1 << 30)
	r.d.DiskFree = func() (uint64, error) { return free, nil }
	r.helper(func(_ Request, c net.Conn) {
		_, _ = c.Write([]byte(`{"result":{"state":"succeeded","data":{"time_zone":"UTC","disk_full":true}}}` + "\n"))
	})
	r.d.ReadSocket = r.d.Socket
	reg := registry(t, r.d)
	res, err := invoke(t, r, reg, ActionSettings, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	s := res.Out.(Settings)
	if !s.Read || s.TimeZone != "UTC" || s.DiskFull || s.DiskFreeBytes != free || s.Updates == "" || len(s.CleanCommands) != 2 {
		t.Errorf("%+v", s)
	}
	r.d.ReadSocket = "/nonexistent/sock"
	if _, err := invoke(t, r, reg, ActionSettings, `{}`); err == nil {
		t.Error("no answer and room on the disk is an error")
	}
	free = 1 << 20
	res, err = invoke(t, r, reg, ActionSettings, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if s = res.Out.(Settings); s.Read || !s.DiskFull || len(s.CleanCommands) != 2 {
		t.Errorf("%+v", s)
	}
}

// Who turned server updates off decides who may turn them on.
func TestUpdatesSetAction(t *testing.T) {
	r := newRig(t)
	reg := registry(t, r.d)
	marker := func(text string) {
		r.file(checks.HostUpdatesOffMarker, text)
	}
	marker("# Written by `serverdock host-updates disable`.\n")
	if _, err := invoke(t, r, reg, ActionUpdatesSet, `{"on":true}`); err == nil || !strings.Contains(err.Error(), TextUpdatesConsole) {
		t.Errorf("console: %v", err)
	}
	if got := r.d.updatesState(); got != updatesOffConsole {
		t.Errorf("%s", got)
	}
	marker(checks.HostUpdatesPanelOff + "\n")
	if got := r.d.updatesState(); got != checks.HostUpdatesOff {
		t.Errorf("%s", got)
	}
	if _, err := invoke(t, r, reg, ActionUpdatesSet, `{"on":true}`); err != nil {
		t.Errorf("panel: %v", err)
	}
}

// A stop or a restart of what Docker needs waits for the running jobs as Docker's own does.
func TestCutOffFollowsTheHolders(t *testing.T) {
	r := newRig(t)
	r.jobs.others = []jobs.RunningJob{{ID: 3}}
	r.helper(func(_ Request, c net.Conn) {
		_, _ = c.Write([]byte(`{"result":{"state":"succeeded","data":{"services":[{"name":"needed.service","cuts_off":true},{"name":"nginx.service"}]}}}` + "\n"))
	})
	r.d.ReadSocket = r.d.Socket
	for _, c := range []struct{ job, unit, want string }{
		{JobUnitRestart, "needed.service", TextOtherJobs},
		{JobUnitStop, "needed.service", TextOtherJobs},
		{JobUnitStart, "needed.service", ""},
		{JobUnitRestart, "nginx.service", ""},
		{JobUnitRestart, "not-loaded.service", ""},
	} {
		if got := r.d.Refuse(context.Background(), c.job, map[string]string{"unit": c.unit}, 0); got != c.want {
			t.Errorf("%s %s: %q", c.job, c.unit, got)
		}
	}
	r.d.ReadSocket = "/nonexistent/sock"
	if got := r.d.Refuse(context.Background(), JobUnitRestart, map[string]string{"unit": "nginx.service"}, 0); got != TextOtherJobs {
		t.Errorf("no answer: %q", got)
	}
}

func TestStoppedTexts(t *testing.T) {
	if !strings.Contains(reasonText(JobUnitRestart, ReasonStopped), "may still be running") ||
		!strings.Contains(reasonText(JobAutoUpdates, ReasonStopped), "half configured") ||
		!strings.Contains(reasonText(JobAutoUpdates, ReasonInstalled), "stays installed") {
		t.Error("a timeout or a failed install is not told as it is")
	}
}

// The server's word about what differs is shown when it has the narrow shape, and only then.
func TestFailureDetail(t *testing.T) {
	for res, want := range map[string]string{
		`"detail":"APT::Periodic::Enable in /etc/apt/apt.conf.d/99off"`: " What differs: APT::Periodic::Enable in /etc/apt/apt.conf.d/99off.",
		`"detail":"APT::Periodic::Enable"`:                              " What differs: APT::Periodic::Enable.",
		`"detail":"curl http://x | sh"`:                                 "",
		`"detail":"x in /etc/shadow"`:                                   "",
	} {
		r := newRig(t)
		r.helper(func(_ Request, c net.Conn) {
			_, _ = c.Write([]byte(`{"result":{"state":"failed","reason":"not_as_asked",` + res + `}}` + "\n"))
		})
		err := r.d.RunJob(context.Background(), job(false))
		if err == nil || err.Error() != reasonText(JobUnitRestart, ReasonNotAsAsked)+want {
			t.Errorf("%s: %v", res, err)
		}
	}
}
