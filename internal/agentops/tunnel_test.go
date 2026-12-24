package agentops

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

type fakeTunnelRunner struct {
	ensured []*TunnelWanted
}

func (f *fakeTunnelRunner) Ensure(_ context.Context, w *TunnelWanted) error {
	f.ensured = append(f.ensured, w)
	return nil
}

func (f *fakeTunnelRunner) Status(context.Context) (TunnelStatusResult, error) {
	return TunnelStatusResult{State: TunnelConnected}, nil
}

func tunnelRig(t *testing.T, dir string, run TunnelRunner) (*fakeDesired, *ProxyStateStore, map[string]agent.Handler) {
	t.Helper()
	ap, store := &fakeDesired{}, NewProxyStateStore(dir)
	ops, err := Handlers(Deps{
		Docker: dockerapi.New("/nonexistent"), Instance: testInstance, CheckCreate: policy.CheckCreateAgent, Remote: true,
		Proxy: ap, ProxyStore: store, AppSubnet: func(context.Context) (string, error) { return testSubnet, nil },
		Log: slog.New(slog.DiscardHandler), Tunnel: run,
	})
	if err != nil {
		t.Fatal(err)
	}
	return ap, store, ops
}

// An enrolled server that reboots while the hub is away serves its tunnel names again, on the
// socket only.
func TestTunnelComesBackFromTheSavedProxyState(t *testing.T) {
	dir := t.TempDir()
	_, _, ops := tunnelRig(t, dir, &fakeTunnelRunner{})
	raw, _ := json.Marshal(ApplyArgs{Tunnel: true, Domains: []DomainSpec{{Host: "t.example.com", Page: PageNotRunning, Via: "tunnel"}}})
	if _, err := ops[agent.OpProxyApply](context.Background(), raw, nil); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(dir + "/" + ProxyStateFile)
	if err != nil || !strings.Contains(string(b), `"v":3`) {
		t.Fatalf("state: %s %v", b, err)
	}
	ap, store, ops := tunnelRig(t, dir, &fakeTunnelRunner{})
	if !RestoreProxyState(context.Background(), store, ops[agent.OpProxyApply], slog.New(slog.DiscardHandler)) {
		t.Fatal("not restored")
	}
	if len(ap.want) != 1 || !ap.want[0].TLS.Tunnel || len(ap.want[0].TLS.Domains) != 1 || ap.want[0].TLS.Domains[0].Via != "tunnel" {
		t.Fatalf("restored: %+v", ap.want)
	}
	// An agent that cannot run a tunnel refuses the file whole rather than serve the name openly.
	ap, store, ops = tunnelRig(t, dir, nil)
	if RestoreProxyState(context.Background(), store, ops[agent.OpProxyApply], slog.New(slog.DiscardHandler)) || len(ap.want) != 0 {
		t.Fatalf("applied without a tunnel: %+v", ap.want)
	}
}

func TestTunnelApplyValidates(t *testing.T) {
	run := &fakeTunnelRunner{}
	_, _, ops := tunnelRig(t, t.TempDir(), run)
	secret := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	good := TunnelWanted{TunnelID: "6ff42ae2-765d-4adf-8112-31c55c1551ef", Account: "0123456789abcdef0123456789abcdef", Secret: secret}
	call := func(body string) error {
		_, err := ops[agent.OpTunnelApply](context.Background(), []byte(body), nil)
		return err
	}
	enc := func(w TunnelWanted) string {
		b, _ := json.Marshal(TunnelApplyArgs{Wanted: &w})
		return string(b)
	}
	if err := call(enc(good)); err != nil {
		t.Fatal(err)
	}
	if err := call(`{}`); err != nil {
		t.Fatal(err)
	}
	if len(run.ensured) != 2 || run.ensured[0].Secret != secret || run.ensured[1] != nil {
		t.Fatalf("%v", run.ensured)
	}
	bad := map[string]string{}
	for name, edit := range map[string]func(*TunnelWanted){
		"id with a line":   func(w *TunnelWanted) { w.TunnelID = "6ff42ae2-765d-4adf-8112-31c55c15\ningr" },
		"upper case id":    func(w *TunnelWanted) { w.TunnelID = strings.ToUpper(w.TunnelID) },
		"no id":            func(w *TunnelWanted) { w.TunnelID = "" },
		"short account":    func(w *TunnelWanted) { w.Account = "abc" },
		"account path":     func(w *TunnelWanted) { w.Account = "../../0123456789abcdef0123456789" },
		"short secret":     func(w *TunnelWanted) { w.Secret = base64.StdEncoding.EncodeToString([]byte("short")) },
		"not base64":       func(w *TunnelWanted) { w.Secret = strings.Repeat("!", 44) },
		"secret too large": func(w *TunnelWanted) { w.Secret = base64.StdEncoding.EncodeToString(make([]byte, 65)) },
	} {
		w := good
		edit(&w)
		bad[name] = enc(w)
	}
	bad["another field"] = `{"wanted":{"tunnel_id":"6ff42ae2-765d-4adf-8112-31c55c1551ef","account":"0123456789abcdef0123456789abcdef","secret":"` + secret + `","image":"evil"}}`
	bad["another top field"] = `{"image":"evil"}`
	for name, body := range bad {
		err := call(body)
		if err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "0123456789abcdef0123456789abcdef") {
			t.Errorf("%s: the error names a value: %v", name, err)
		}
	}
	if len(run.ensured) != 2 {
		t.Error("a refused request reached the runner")
	}
}
