package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream/s3test"
)

// Plan 0054 S4 to S7, the whole way with the real systemd and the API the page uses: two
// restores that do not start, ten minutes apart, after which the old state and its site are
// back; then try an uploaded file and restore it, ServerDock ends by itself and is started
// again, sign in, go back on the page; restore from storage and go back on the console with
// the lines the page shows.
func TestE2ERestoreFromDashboard(t *testing.T) {
	h := newHost(t)
	h.prepareApp()
	h.fresh("0.2.0")
	h.setServerEnv(appFlags)
	h.restartViaCLI()
	p, _ := h.firstAdmin()
	const passphrase = "e2e-restore: nine tall otters mend a quiet lighthouse"
	h.addSecret("backup passphrase", passphrase)

	// An S3 in memory on Docker's bridge: a target may never be on the loopback address.
	bucket, endpoint := s3OnBridge(t)

	must := func(err error, what string) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	act := func(name string, in, out any) {
		t.Helper()
		must(p.action(name, in, out), name)
	}
	project := func(name string) {
		t.Helper()
		act("services.create", map[string]any{"project": name, "name": "web", "image_ref": "nginx:1.27", "container_port": 80, "deploy": false}, nil)
	}
	apps := func() string {
		t.Helper()
		var out struct {
			Services []struct{ Service string } `json:"services"`
		}
		act("services.list", nil, &out)
		var names []string
		for _, s := range out.Services {
			names = append(names, s.Service)
		}
		slices.Sort(names)
		return strings.Join(names, " ")
	}

	must(p.reauth(), "reauth")
	act("backups.target_set", map[string]any{"endpoint": endpoint, "region": "us-east-1", "bucket": "e2e-state", "access_key": "e2e", "secret_key": "e2e-secret-key",
		"path_style": true, "allow_http": true, "allow_private": true}, nil)
	act("state.set_passphrase", map[string]any{"passphrase": passphrase}, nil)
	project("shop")
	const sitePort = 18081
	ref, err := p.createApp("site", sitePort, "/", true)
	must(err, "creating the site")
	must(p.waitDeploy(ref, 5*time.Minute), "deploying the site")
	site := publicPortGet(sitePort)
	must(site(), "the site before anything")
	before := apps()
	must(p.reauth(), "reauth")
	act("housekeeping.run_now", nil, nil)
	var copyName string
	if !h.waitFor("the backup and its copy in storage", 4*time.Minute, 3*time.Second, func() bool {
		var src sources
		if p.action("state.restore_sources", nil, &src) != nil || len(src.Storage) == 0 {
			return false
		}
		copyName = src.Storage[0].Name
		return true
	}) {
		t.Fatal("no copy in storage")
	}
	var file []byte
	for _, k := range bucket.Keys() {
		if strings.HasSuffix(k, copyName) {
			file = bucket.Object(k)
		}
	}
	if len(file) == 0 {
		t.Fatalf("the bucket does not hold %s: %v", copyName, bucket.Keys())
	}
	project("blog") // after the backup: a restore takes it away

	upload := func() tryView {
		t.Helper()
		must(p.reauth(), "reauth")
		var up struct{ ID string }
		act("state.upload_begin", map[string]any{"size": len(file)}, &up)
		must(p.put("/api/v1/state-archive/"+up.ID, file), "uploading the backup")
		return tryBackup(t, p, "upload", up.ID, passphrase)
	}

	// ---- two restores that do not start ----
	// Every start of the restored state dies just before it would count as passed, as a state
	// that crashes would end it: two tries, then the start that returns the old state. The
	// test build reads this file (testDieOnRestoreTrial).
	const dies = "/etc/serverdock-e2e/restore-trial-dies"
	failing := func(round string) {
		t.Helper()
		view := upload()
		h.must(h.rootSh("mkdir -p /etc/serverdock-e2e && echo yes > "+dies+" && chmod 644 "+dies), "making the trial die")
		restarts, _ := h.status()
		// The journal of an earlier restore stays and says "returned" too: wait for this one.
		journalID := func() (id, phase string) {
			var j struct{ ID, Phase string }
			if r := h.rootSh("cat " + dataDir + "/restore/journal.json 2>/dev/null"); r.Out != "" {
				_ = json.Unmarshal([]byte(r.Out), &j)
			}
			return j.ID, j.Phase
		}
		last, _ := journalID()
		h.confirmRestore(p, "state.restore", view.ID, passphrase)
		if !h.waitFor("the old state to be returned", 4*time.Minute, 2*time.Second, func() bool {
			id, phase := journalID()
			return id != last && phase == "returned"
		}) {
			t.Fatalf("the journal says %s", h.readRoot(dataDir+"/restore/journal.json"))
		}
		h.must(h.rootSh("rm -f "+dies), "letting a trial pass again")
		h.waitReady(3 * time.Minute)
		now, _ := h.status()
		if n := now.Service.NRestarts - restarts.Service.NRestarts; n != 3 {
			t.Errorf("restore %s: %d restarts, want the two tries and the return", round, n)
		}
		h.waitFor("the site to answer again", time.Minute, time.Second, func() bool { return site() == nil })
		// The state from before is the one running: the session still counts, both projects are there.
		if got := apps(); !strings.Contains(got, "blog/web") {
			t.Errorf("restore %s: the apps are %q", round, got)
		}
		if st := restoreStatus(t, p); st.Job == nil || st.Job.State != "failed" || !strings.Contains(st.Job.Error, "did not finish") {
			t.Errorf("restore %s: the job says %+v", round, st.Job)
		}
	}
	failing("one")

	// At once again is refused, with the time from which it works.
	view := upload()
	code, err := p.acc.nextCode()
	must(err, "a code")
	err = p.confirmed("state.restore", map[string]any{"try": view.ID, "name": restoreStatus(t, p).Name, "code": code, "passphrase": passphrase, "open_apps": true}, nil, restoreStatus(t, p).Name)
	var refusal *apiError
	if !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || !strings.Contains(refusal.Error(), "try again at") {
		t.Fatalf("a restore right after a returned one: %v", err)
	}
	var journal struct{ Ended time.Time }
	must(json.Unmarshal([]byte(h.readRoot(dataDir+"/restore/journal.json")), &journal), "the journal")
	time.Sleep(time.Until(journal.Ended.Add(11 * time.Minute)))
	must(p.login(), "signing in again after the wait")
	failing("two")
	// Six starts in all, and systemd has not given up.
	if got := h.active(); got != "active" {
		t.Fatalf("after two failed restores the service is %q", got)
	}
	time.Sleep(time.Until(time.Now().Add(11 * time.Minute)))
	must(p.login(), "signing in again after the wait")

	// ---- upload, try, restore ----
	view = upload()
	if !slices.Contains(view.Comparison.AddedProjects, "blog") || slices.Contains(view.Comparison.AddedProjects, "shop") {
		t.Fatalf("the practice run says the new projects are %v", view.Comparison.AddedProjects)
	}
	h.restoreAndSignIn(p, "state.restore", view.ID, passphrase)
	if got := apps(); got != before {
		t.Fatalf("after the restore the apps are %q, want %q", got, before)
	}
	st := restoreStatus(t, p)
	if st.Last == nil || st.Last.Kind != "restore" || st.Last.Phase != "done" || st.Last.Source != "upload" || st.Back == nil {
		t.Fatalf("after the restore: %+v", st)
	}

	// ---- go back ----
	must(p.reauth(), "reauth")
	view = tryBackup(t, p, "kept", st.Back.Name, "")
	h.restoreAndSignIn(p, "state.restore_back", view.ID, "")
	all := apps()
	if !strings.Contains(all, "blog/web") || !strings.Contains(all, "shop/web") {
		t.Fatalf("after going back the apps are %q", all)
	}
	if st = restoreStatus(t, p); st.Last == nil || st.Last.Kind != "back" || st.Last.Phase != "done" || st.Back != nil {
		t.Fatalf("after going back: %+v", st)
	}

	// ---- from storage ----
	must(p.reauth(), "reauth")
	view = tryBackup(t, p, "storage", copyName, passphrase)
	h.restoreAndSignIn(p, "state.restore", view.ID, passphrase)
	if got := apps(); got != before {
		t.Fatalf("after the restore from storage the apps are %q", got)
	}

	// ---- go back on the console, with the lines the page shows ----
	h.must(h.sh("sudo systemctl stop serverdock"), "the first line")
	r := h.runWithPTY("sudo -u serverdock serverdock state back", "back", 5*time.Second)
	h.must(r, "the second line")
	h.must(h.sh("sudo systemctl start serverdock"), "the third line")
	h.waitReady(3 * time.Minute)
	must(p.login(), "signing in after going back on the console")
	if got := apps(); got != all {
		t.Fatalf("after going back on the console the apps are %q, want %q", got, all)
	}
}

type sources struct {
	Storage []struct{ Name string } `json:"storage"`
}

type tryView struct {
	ID, State, Error string
	Comparison       struct {
		AddedProjects []string `json:"added_projects"`
		Opens         []struct{ Name string }
	}
}

type restoreState struct {
	Name string
	Try  *tryView
	Last *struct{ Kind, Phase, Source, Error string }
	Back *struct{ Name string }
	Job  *struct{ State, Error string }
}

func restoreStatus(t *testing.T, p *panel) restoreState {
	t.Helper()
	var st restoreState
	if err := p.action("state.restore_status", nil, &st); err != nil {
		t.Fatalf("state.restore_status: %v", err)
	}
	return st
}

func tryBackup(t *testing.T, p *panel, source, name, passphrase string) tryView {
	t.Helper()
	in := map[string]any{"source": source, "name": name}
	if passphrase != "" {
		in["passphrase"] = passphrase
	}
	var out struct{ ID string }
	if err := p.action("state.restore_try", in, &out); err != nil {
		t.Fatalf("trying the %s backup: %v", source, err)
	}
	for end := time.Now().Add(3 * time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
		if st := restoreStatus(t, p); st.Try != nil && st.Try.ID == out.ID && st.Try.State != "running" {
			if st.Try.State != "ok" {
				t.Fatalf("trying the %s backup: %s", source, st.Try.Error)
			}
			return *st.Try
		}
	}
	t.Fatalf("trying the %s backup did not end", source)
	return tryView{}
}

// restoreAndSignIn confirms with the typed name and a code, waits until systemd has started
// ServerDock again on the prepared state, sees the old session refused and signs in.
func (h *host) restoreAndSignIn(p *panel, action, try, passphrase string) {
	h.t.Helper()
	before, _ := h.status()
	h.confirmRestore(p, action, try, passphrase)
	if !h.waitFor("ServerDock to restart on the prepared state", 4*time.Minute, 2*time.Second, func() bool {
		now, _ := h.status()
		return now.Service.ActiveState == "active" && now.Service.MainPID != before.Service.MainPID &&
			strings.Contains(h.readRoot(dataDir+"/restore/journal.json"), `"done"`)
	}) {
		h.t.Fatalf("no restart; the journal says %s", h.readRoot(dataDir+"/restore/journal.json"))
	}
	h.waitReady(2 * time.Minute)
	after, _ := h.status()
	// A clean exit that systemd answered with a start of its own, not a crash.
	if after.Service.NRestarts <= before.Service.NRestarts || after.Service.ExecMainStatus != 0 {
		h.t.Errorf("restarts %d to %d, exit status %d", before.Service.NRestarts, after.Service.NRestarts, after.Service.ExecMainStatus)
	}
	var e *apiError
	if err := p.action("state.restore_status", nil, nil); !errors.As(err, &e) || e.Status != http.StatusUnauthorized {
		h.t.Fatalf("the session from before the restore: %v", err)
	}
	if err := p.login(); err != nil {
		h.t.Fatalf("signing in after the restore: %v", err)
	}
}

// confirmRestore confirms with the typed name and a new code.
func (h *host) confirmRestore(p *panel, action, try, passphrase string) {
	h.t.Helper()
	st := restoreStatus(h.t, p)
	code, err := p.acc.nextCode()
	if err != nil {
		h.t.Fatal(err)
	}
	in := map[string]any{"try": try, "name": st.Name, "code": code}
	if passphrase != "" {
		in["passphrase"] = passphrase
		in["open_apps"] = true
	}
	if err := p.confirmed(action, in, nil, st.Name); err != nil {
		h.t.Fatalf("%s: %v", action, err)
	}
}

// confirmed runs a destructive action with the typed value.
func (p *panel) confirmed(name string, in, out any, confirm string) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return p.send("POST", "/api/v1/actions/"+name, b, map[string]string{"Content-Type": "application/json", "SD-Confirm": confirm}, out)
}

// put sends a file as the page does.
func (p *panel) put(path string, body []byte) error {
	return p.send("PUT", path, body, nil, nil)
}

func (p *panel) send(method, path string, body []byte, headers map[string]string, out any) error {
	req, err := http.NewRequest(method, "https://"+panelAddr+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Origin", "https://"+panelAddr)
	req.Header.Set("X-SD-CSRF", p.csrf)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := p.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		_ = json.Unmarshal(b, &e)
		return &apiError{resp.StatusCode, e.Error.Code, e.Error.Message}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

// s3OnBridge serves an in-memory S3 on the address of docker0.
func s3OnBridge(t *testing.T) (*s3test.Fake, string) {
	t.Helper()
	ifc, err := net.InterfaceByName("docker0")
	if err != nil {
		t.Fatal(err)
	}
	addrs, err := ifc.Addrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
			ln, err := net.Listen("tcp", net.JoinHostPort(n.IP.String(), "0"))
			if err != nil {
				t.Fatal(err)
			}
			bucket := s3test.New()
			srv := &http.Server{Handler: bucket, ReadHeaderTimeout: 10 * time.Second}
			go func() { _ = srv.Serve(ln) }()
			t.Cleanup(func() { _ = srv.Close() })
			return bucket, "http://" + ln.Addr().String()
		}
	}
	t.Fatal("docker0 has no IPv4 address")
	return nil, ""
}
