package hostpanel

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	. "github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

type fakeCodes struct {
	used []string
	err  error
}

func (f *fakeCodes) UseCode(_ context.Context, session, code string) error {
	f.used = append(f.used, session+" "+code)
	return f.err
}

// The two actions that outlive a session take a code of their own, each time, and only after
// everything else that could refuse them.
func TestOwnCode(t *testing.T) {
	r := newRig(t)
	codes := &fakeCodes{}
	r.d.Codes, r.d.Hostname = codes, "box"
	reg := registry(t, r.d)
	add := `{"account":"sdops","key":"` + testKey + ` laptop","code":"111111"}`
	on := `{"account":"sdops","code":"222222"}`
	// No code window: the session's recent code is not asked for and would not be enough.
	for name, in := range map[string]string{ActionSSHKeyAdd: add, ActionTerminalOn: on} {
		r.q.payloads, codes.used = nil, nil
		res, err := invoke(t, r, reg, name, in)
		if err != nil || len(codes.used) != 1 || len(r.q.payloads) != 1 {
			t.Fatalf("%s: %v %v %v", name, res, err, codes.used)
		}
		codes.err = errors.New("wrong code")
		r.q.payloads = nil
		if _, err := invoke(t, r, reg, name, in); err == nil || len(r.q.payloads) != 0 {
			t.Errorf("%s with a wrong code: %v, %d queued", name, err, len(r.q.payloads))
		}
		codes.err = nil
		// Busy: the code is not used up.
		r.jobs.job, codes.used = true, nil
		if _, err := invoke(t, r, reg, name, in); err == nil || len(codes.used) != 0 {
			t.Errorf("%s while busy: %v %v", name, err, codes.used)
		}
		r.jobs.job = false
		r.d.Codes = nil
		if _, err := invoke(t, r, reg, name, in); err == nil || len(r.q.payloads) != 0 {
			t.Errorf("%s without a checker of codes: %v", name, err)
		}
		r.d.Codes = codes
	}
	if _, err := invoke(t, r, reg, ActionSSHKeyAdd, `{"account":"sdops","key":"`+testKey+`","code":""}`); err == nil {
		t.Error("a key was added without a code")
	}
	// Root: the server's name is typed.
	for _, in := range []string{
		`{"account":"root","allow_root":true,"code":"222222"}`,
		`{"account":"root","allow_root":true,"server_name":"other","code":"222222"}`,
	} {
		codes.used = nil
		if _, err := invoke(t, r, reg, ActionTerminalOn, in); err == nil || err.Error() != TextTypeName || len(codes.used) != 0 {
			t.Errorf("%s: %v", in, err)
		}
	}
	r.q.payloads = nil
	if _, err := invoke(t, r, reg, ActionTerminalOn, `{"account":"root","allow_root":true,"server_name":"box","code":"222222"}`); err != nil {
		t.Fatal(err)
	}
	if p, _ := decodePayload(r.q.payloads[0]); p.Values["allow_root"] != Yes || p.Values["state"] != On {
		t.Errorf("%+v", p)
	}
	// The console's marker wins, before a code is used; the dashboard's own does not.
	r.file(checks.HostShellOffMarker, "# Written by `serverdock host-shell disable`.\n")
	codes.used = nil
	if _, err := invoke(t, r, reg, ActionTerminalOn, on); err == nil || err.Error() != TextShellConsole || len(codes.used) != 0 {
		t.Errorf("against the console: %v", err)
	}
	r.file(checks.HostShellOffMarker, checks.HostShellPanelOff+"\n")
	if _, err := invoke(t, r, reg, ActionTerminalOn, on); err != nil {
		t.Errorf("after the dashboard's own off: %v", err)
	}
}

// The activity log, the status and the alert name a key by its fingerprint; its text and the
// person's name of it are in none.
func TestWhatIsKeptOfAKey(t *testing.T) {
	r := newRig(t)
	var alerts []string
	r.d.Alert = func(job int64, title, detail string) { alerts = append(alerts, title+" | "+detail) }
	values := map[string]string{"account": "sdops", "key": testKey + " secret-laptop-name"}
	p := Payload{Job: JobKeyAdd, Values: values, RequestID: testID}
	for _, state := range []string{StateSucceeded, StateUnknown, StateInterrupted, StateFailed} {
		r.d.record(7, p, state)
	}
	if len(alerts) != 3 || !strings.Contains(alerts[0], "sdops") || !strings.Contains(alerts[0], testFingerprint) {
		t.Errorf("alerts %v", alerts)
	}
	for _, s := range append(alerts, r.act.calls...) {
		if strings.Contains(s, "secret-laptop-name") || strings.Contains(s, strings.Fields(testKey)[1]) {
			t.Errorf("the key's text or name is kept: %s", s)
		}
	}
	in := RecordedIn{Job: JobKeyAdd, Values: Recorded(JobKeyAdd, values), State: StateSucceeded, RequestID: testID}
	if err := in.Validate(); err != nil {
		t.Errorf("what is recorded is refused: %v", err)
	}
	raw, _ := json.Marshal(p)
	if _, err := decodePayload(raw); err != nil {
		t.Errorf("payload: %v", err)
	}
	// The largest key that is added fits.
	raw, _ = json.Marshal(Payload{Job: JobKeyAdd, Values: map[string]string{"account": "sdops", "key": rsaKey(16384) + " " + strings.Repeat("n", 100)}, RequestID: testID})
	if _, err := decodePayload(raw); err != nil {
		t.Errorf("a large key: %v (%d bytes)", err, len(raw))
	}
	// Terminal off, a removed key and a removed folder raise nothing.
	alerts = nil
	r.d.record(8, Payload{Job: JobTerminalSet, Values: map[string]string{"state": Off}, RequestID: testID}, StateSucceeded)
	r.d.record(9, Payload{Job: JobKeyRemove, Values: map[string]string{"account": "a", "fingerprint": testFingerprint}, RequestID: testID}, StateSucceeded)
	r.d.record(10, Payload{Job: JobFolderDrop, Values: map[string]string{"path": "/srv/b"}, RequestID: testID}, StateSucceeded)
	if len(alerts) != 0 {
		t.Errorf("alerts %v", alerts)
	}
	r.d.record(11, Payload{Job: JobTerminalSet, Values: map[string]string{"state": On, "account": "sdops", "allow_root": No}, RequestID: testID}, StateSucceeded)
	r.d.record(12, Payload{Job: JobFolderAdd, Values: map[string]string{"path": "/srv/b"}, RequestID: testID}, StateSucceeded)
	if len(alerts) != 2 {
		t.Errorf("alerts %v", alerts)
	}
}

// A folder that a target uses stays, and both folder jobs wait for other jobs: they restart
// ServerDock.
func TestFolderRefusals(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	v := map[string]string{"path": "/srv/b"}
	if got := r.d.Refuse(ctx, JobFolderDrop, v, 0); got != TextFolderUnknown {
		t.Errorf("without a way to ask: %q", got)
	}
	used, ask := true, error(nil)
	r.d.FolderInUse = func(context.Context, string) (bool, error) { return used, ask }
	if got := r.d.Refuse(ctx, JobFolderDrop, v, 0); got != TextFolderInUse {
		t.Errorf("in use: %q", got)
	}
	used, ask = false, errors.New("x")
	if got := r.d.Refuse(ctx, JobFolderDrop, v, 0); got != TextFolderUnknown {
		t.Errorf("not answered: %q", got)
	}
	ask = nil
	r.jobs.others = []jobs.RunningJob{{ID: 3}}
	for _, job := range []string{JobFolderAdd, JobFolderDrop} {
		if got := r.d.Refuse(ctx, job, v, 0); got != TextOtherJobs {
			t.Errorf("%s while a job runs: %q", job, got)
		}
	}
	r.jobs.others = nil
	for _, job := range []string{JobFolderAdd, JobFolderDrop} {
		if got := r.d.Refuse(ctx, job, v, 0); got != "" {
			t.Errorf("%s: %q", job, got)
		}
	}
}

func TestAccessSettings(t *testing.T) {
	r := newRig(t)
	on := true
	r.d.Terminal = func() (string, bool) { return "sdops", on }
	r.d.FolderProblem = func(p string) string {
		if p == "/mnt/gone" {
			return "not mounted"
		}
		return ""
	}
	if got := r.d.terminalSetting(); got != (TerminalSetting{State: TerminalOn, Account: "sdops"}) {
		t.Errorf("%+v", got)
	}
	on = false
	if got := r.d.terminalSetting(); got.State != TerminalOff || got.Account != "" {
		t.Errorf("%+v", got)
	}
	r.file(checks.HostShellOffMarker, "# console\n")
	if got := r.d.terminalSetting(); got.State != TerminalOffConsole {
		t.Errorf("%+v", got)
	}
	r.file(checks.HostFoldersPath, "# x\n/srv/b\n/mnt/gone\n")
	r.file(checks.HostFoldersDropIn, "ReadWritePaths=-/srv/b\nReadWritePaths=-/mnt/gone\n")
	if got := r.d.folders(); !slices.Equal(got, []FolderInfo{{Path: "/mnt/gone", Problem: "not mounted"}, {Path: "/srv/b"}}) {
		t.Errorf("%+v", got)
	}
	r.file(checks.HostFoldersDropIn, "")
	r.file(checks.HostFoldersPath, "/etc\n")
	if got := r.d.folders(); len(got) != 0 {
		t.Errorf("a list that is not root's: %+v", got)
	}
}

// Without the helpers, the list of keys is not made up.
func TestSSHKeysWithoutAnAnswer(t *testing.T) {
	r := newRig(t)
	reg := registry(t, r.d)
	a := actions.UserSessionActor("1", "sess", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
	if _, err := reg.Invoke(context.Background(), a, ActionSSHKeys, json.RawMessage(`{}`), actions.Options{}); err == nil {
		t.Error("an answer out of nothing")
	}
}

// A connection that closes without a byte is "not asked" only when root's record does not
// hold the request.
func TestDroppedConnection(t *testing.T) {
	for name, c := range map[string]struct {
		record func(r *rig)
		want   string
	}{
		"no record yet":             {func(*rig) {}, TextNotReached},
		"a record that is not ours": {func(r *rig) { r.file(checks.HostJobsDir+"/"+RecordFile, "{}") }, TextUnknown},
	} {
		r := newRig(t)
		c.record(r)
		n := r.helper(func(Request, net.Conn) {})
		err := r.d.RunJob(context.Background(), job(false))
		if err == nil || err.Error() != c.want || n.Load() != 1 {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// What cannot wait for the running job can be done on the server.
func TestRefusalNamesTheConsole(t *testing.T) {
	r := newRig(t)
	r.jobs.job = true
	reg := registry(t, r.d)
	for name, c := range map[string][2]string{
		ActionTerminalOff:  {`{}`, "sudo serverdock host-shell disable"},
		ActionSSHKeyRemove: {`{"account":"sdops","fingerprint":"` + testFingerprint + `"}`, "authorized_keys"},
	} {
		if _, err := invoke(t, r, reg, name, c[0]); err == nil || !strings.Contains(err.Error(), c[1]) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := failureText(JobFolderDrop, ReasonRestart, ""); !strings.Contains(got, "without the folder") {
		t.Error(got)
	}
	if got := reasonText(JobFolderAdd, ReasonRestartLeft); strings.Contains(got, "was taken back") {
		t.Error(got)
	}
	if got := failureText(JobFolderAdd, ReasonDockerRoot, DetailNoDocker); !strings.Contains(got, "was not found") || !ValidDetail(DetailNoDocker) {
		t.Error(got)
	}
}

// The list and the drop-in that differ are said.
func TestFoldersThatDiffer(t *testing.T) {
	r := newRig(t)
	r.file(checks.HostFoldersPath, "/srv/listed\n/srv/both\n")
	r.file(checks.HostFoldersDropIn, "[Service]\nReadWritePaths=-/srv/both\nReadWritePaths=-/srv/written\nReadWritePaths=-/etc\n")
	got := r.d.folders()
	if len(got) != 3 || got[0] != (FolderInfo{Path: "/srv/both"}) || got[1].Path != "/srv/listed" || !strings.Contains(got[1].Problem, "do not name") ||
		got[2].Path != "/srv/written" || !strings.Contains(got[2].Problem, "Left over") {
		t.Errorf("%+v", got)
	}
}
