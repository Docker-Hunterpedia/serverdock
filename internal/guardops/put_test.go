package guardops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/Docker-Hunterpedia/serverdock/internal/reqlog"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/proxy"
	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
)

type agentUnderTest struct {
	*server
	logs *bytes.Buffer
}

func start(t *testing.T, data string) agentUnderTest {
	t.Helper()
	var logs bytes.Buffer
	s := newServer(data, proxy.NewApplier(proxy.Config{DataDir: data}), slog.New(slog.NewTextHandler(&logs, nil)))
	s.Load(context.Background())
	return agentUnderTest{server: s, logs: &logs}
}

func (a agentUnderTest) doPut(t *testing.T, service int64, p *edgepolicy.Policy) edgepolicy.PutResult {
	t.Helper()
	args := edgepolicy.PutArgs{Service: service, Policy: p}
	if p != nil {
		args.Version = p.Version
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.put(context.Background(), raw, nil)
	if err != nil {
		t.Fatalf("guard_put %d: %v", service, err)
	}
	return out.(edgepolicy.PutResult)
}

func (a agentUnderTest) doRead(t *testing.T) edgepolicy.ReadResult {
	t.Helper()
	out, err := a.read(context.Background(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return out.(edgepolicy.ReadResult)
}

func versioned(v int64) *edgepolicy.Policy {
	return &edgepolicy.Policy{Version: v, RequestID: edgepolicy.RequestIDSeparate}
}

func TestPutSaveRestartRemove(t *testing.T) {
	data := t.TempDir()
	a := start(t, data)
	if r := a.doPut(t, 7, versioned(2)); !r.Saved {
		t.Fatal(r.Reason)
	}
	a.doPut(t, 0, &edgepolicy.Policy{Version: 1, LogMB: 200})
	for _, p := range []string{"guard", "guard/7.json"} {
		st, err := os.Stat(filepath.Join(data, p))
		if err != nil || st.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s: %v %v", p, st.Mode(), err)
		}
	}
	a = start(t, data) // a restart, the hub away
	if got := a.doRead(t); len(got.Policies) != 2 || got.Policies[1] != (edgepolicy.Held{Service: 7, Version: 2, Hash: versioned(2).Hash()}) || got.Unreadable != nil {
		t.Fatalf("%+v", got)
	}
	a.doPut(t, 7, versioned(1)) // a restored database has a lower version
	if got := a.doRead(t); got.Policies[1].Version != 1 {
		t.Errorf("%+v", got)
	}
	if r := a.doPut(t, 7, nil); !r.Saved {
		t.Fatal(r.Reason)
	}
	if got := start(t, data).doRead(t); len(got.Policies) != 1 {
		t.Errorf("after the removal: %+v", got)
	}
}

// A failed save keeps the policy in force and leaves no older one on disk, which would take
// its place after a restart; when that cannot be helped either, the answer says so.
func TestAFailedSaveLeavesNoOlderFile(t *testing.T) {
	data := t.TempDir()
	a := start(t, data)
	a.doPut(t, 3, versioned(1))
	// The disk is full: the file cannot be written.
	a.euid++ // checkDir now refuses, so save fails
	r := a.doPut(t, 3, versioned(2))
	if r.Saved || r.Reason == "" {
		t.Fatalf("%+v", r)
	}
	a.euid--
	if got := a.doRead(t); len(got.Policies) != 1 || got.Policies[0].Version != 2 {
		t.Errorf("not in force: %+v", got)
	}
	if _, err := os.Stat(a.file(3)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the older file is still there: %v", err)
	}
	// Neither removing nor emptying works: the answer says what a restart would do.
	a.euid++
	a.remove = func(string) error { return errors.New("read-only file system") }
	if err := os.Mkdir(a.file(3), 0o700); err != nil { // a directory cannot be emptied, by root either
		t.Fatal(err)
	}
	if r = a.doPut(t, 3, versioned(4)); r.Saved || !strings.Contains(r.Reason, "older") {
		t.Errorf("%+v", r)
	}
	if r := a.doPut(t, 3, nil); r.Saved || !strings.Contains(r.Reason, "restart") {
		t.Errorf("%+v", r)
	}
	// A removal that fails empties the file, so nothing comes back.
	a.euid--
	if err := os.Remove(a.file(3)); err != nil {
		t.Fatal(err)
	}
	a.remove = os.Remove
	a.doPut(t, 3, versioned(5))
	a.remove = func(string) error { return errors.New("read-only file system") }
	if r := a.doPut(t, 3, nil); !r.Saved {
		t.Errorf("%+v", r)
	}
	if got := start(t, data).doRead(t); len(got.Policies) != 0 {
		t.Errorf("came back: %+v", got)
	}
}

func TestSavedFilesAreChecked(t *testing.T) {
	data := t.TempDir()
	a := start(t, data)
	for id := range int64(6) {
		a.doPut(t, id+1, versioned(1))
	}
	secret := "/very-secret-prefix"
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(a.file(1), []byte(`{"service":1,"policy":{"version":1,"excluded":["`+secret+`?"]}}`), 0o600))
	must(os.WriteFile(a.file(2), []byte(`{"service":9,"policy":{"version":1}}`), 0o600))
	must(os.Chmod(a.file(3), 0o620))
	must(os.Remove(a.file(4)))
	must(os.Symlink(a.file(5), a.file(4)))
	must(os.WriteFile(a.file(6), bytes.Repeat([]byte(" "), maxFile+1), 0o600))
	tmp := filepath.Join(data, "guard", "policy.123.tmp")
	must(os.WriteFile(tmp, []byte("x"), 0o600))
	must(os.WriteFile(filepath.Join(data, "guard", "007.json"), []byte("x"), 0o600))
	a = start(t, data)
	got := a.doRead(t)
	if len(got.Policies) != 1 || got.Policies[0].Service != 5 || len(got.Unreadable) != 5 {
		t.Fatalf("%+v", got)
	}
	if _, err := os.Stat(tmp); err == nil {
		t.Error("a temporary file was not swept")
	}
	b, _ := json.Marshal(got)
	if strings.Contains(string(b)+a.logs.String(), "secret") {
		t.Error("a policy was quoted")
	}
	a.doPut(t, 1, versioned(2))
	if got := a.doRead(t); len(got.Unreadable) != 4 {
		t.Errorf("a new policy clears its report: %+v", got.Unreadable)
	}
	// A directory others can write, or a link to one, is not read.
	must(os.Chmod(filepath.Join(data, "guard"), 0o777))
	if got := start(t, data).doRead(t); len(got.Policies) != 0 || len(got.Unreadable) != 1 || got.Unreadable[0].Service != -1 {
		t.Errorf("%+v", got)
	}
}

func TestPutRefusesWhatItDoesNotKnow(t *testing.T) {
	a := start(t, t.TempDir())
	for _, raw := range []string{
		`{"service":-1,"version":1,"policy":null}`,
		`{"service":"../..","version":1,"policy":null}`,
		`{"service":9007199254740993,"version":1,"policy":null}`,
		`{"service":1,"version":2,"policy":{"version":1}}`,
		`{"service":1,"version":1,"policy":{"version":1,"secretfield":1}}`,
		`{"service":1,"version":1,"policy":{"version":1,"excluded":["secretpath"]}}`,
		`{"service":0,"version":1,"policy":{"version":1,"browser_check":true}}`,
	} {
		_, err := a.put(context.Background(), json.RawMessage(raw), nil)
		var oe *agent.OpError
		if !errors.As(err, &oe) || oe.Code != agent.CodeInvalid || strings.Contains(oe.Msg, "secret") {
			t.Errorf("%s: %v", raw, err)
		}
	}
	if got := a.doRead(t); len(got.Policies) != 0 || strings.Contains(a.logs.String(), "secret") {
		t.Errorf("%+v %s", got, a.logs)
	}
}

// The largest policy, as it is encoded (escapes included), fits guard_put's request line.
func TestTheLargestPolicyFitsItsRequestLine(t *testing.T) {
	p := &edgepolicy.Policy{Version: 1 << 62}
	for i := 0; ; i++ {
		p.Rules = append(p.Rules, edgepolicy.Rule{ID: int64(i + 1), Name: "n", Action: edgepolicy.ActionBlock,
			Match: edgepolicy.Match{UserAgent: []string{strings.Repeat("<", 256)}}})
		if p.Validate() != nil {
			p.Rules = p.Rules[:i]
			break
		}
	}
	line, err := agent.MarshalRequest(agent.OpGuardPut, edgepolicy.PutArgs{Service: edgepolicy.MaxService, Version: p.Version, Policy: p}, agent.ProtocolVersion)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.ParseV1Request(line[:len(line)-1]); err != nil {
		t.Fatalf("%d bytes: %v", len(line), err)
	}
	if len(line) < edgepolicy.MaxBytes-2000 || len(line) > agent.MaxRequestLine {
		t.Errorf("%d bytes", len(line))
	}
}

// guard_read names the content of a policy only while it is on disk as it is in force.
func TestOnlyASavedPolicyHasAHash(t *testing.T) {
	data := t.TempDir()
	a := start(t, data)
	a.doPut(t, 3, versioned(1))
	want := versioned(1).Hash()
	if got := a.doRead(t).Policies; len(got) != 1 || got[0].Hash != want {
		t.Fatalf("%+v", got)
	}
	if got := start(t, data).doRead(t).Policies; len(got) != 1 || got[0].Hash != want {
		t.Fatalf("after a restart: %+v", got)
	}
	if err := errors.Join(os.RemoveAll(filepath.Join(data, "guard")), os.WriteFile(filepath.Join(data, "guard"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	if a.doPut(t, 3, versioned(2)).Saved {
		t.Fatal("saved")
	}
	if got := a.doRead(t).Policies; len(got) != 1 || got[0].Hash != "" {
		t.Errorf("%+v", got)
	}
}

// A start drops what is past the days of the saved policy, beside the start itself.
func TestTheStartExpiresOldLogs(t *testing.T) {
	data := t.TempDir()
	dir := filepath.Join(data, reqlog.Dir, "3")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "1.log")
	line := (&reqlog.Entry{Time: time.Now().AddDate(0, 0, -40).UnixMilli(), Status: 200}).AppendLine(nil)
	if err := os.WriteFile(old, line, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(proxy.CloseRequestLogs)
	start(t, data)
	for range 500 {
		if b, err := os.ReadFile(old); errors.Is(err, os.ErrNotExist) || err == nil && len(b) == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("the old log is still there")
}
