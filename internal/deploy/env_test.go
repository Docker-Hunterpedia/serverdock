package deploy

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

const (
	plainSentinel  = "PLAIN-SENTINEL-value-41"
	secretSentinel = "SECRET-SENTINEL-value-77"
	regSentinel    = "REGISTRY-SENTINEL-pass-93"
)

func testBox(t *testing.T, seed byte) *secretbox.Box {
	t.Helper()
	b, err := secretbox.New(bytes.Repeat([]byte{seed}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type envRig struct {
	*svcRig
	box *secretbox.Box
	svc int64
}

func newEnvRig(t *testing.T) *envRig {
	t.Helper()
	g := newSvcRig(t)
	open(t, g.r)
	box := testBox(t, 7)
	RegisterEnvActions(g.reg, EnvDeps{DB: g.st, Box: box, Now: g.clk.Now, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	g.create("p", "web", nil)
	e := &envRig{svcRig: g, box: box}
	if err := g.st.R.QueryRow(`SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = 'p' AND s.name = 'web'`).Scan(&e.svc); err != nil {
		t.Fatal(err)
	}
	return e
}

type v struct {
	Name   string `json:"name"`
	Value  string `json:"value,omitempty"`
	Secret bool   `json:"secret"`
	Keep   bool   `json:"keep,omitempty"`
}

func (e *envRig) set(base int, vars ...v) (EnvSetOut, error) {
	e.t.Helper()
	if vars == nil {
		vars = []v{}
	}
	return callAs[EnvSetOut](e.svcRig, adminActor(), "services.env_set", m{"service": "p/web", "base_version": base, "vars": vars})
}

func (e *envRig) mustSet(base int, vars ...v) EnvSetOut {
	e.t.Helper()
	out, err := e.set(base, vars...)
	if err != nil {
		e.t.Fatalf("env_set: %v", err)
	}
	return out
}

func (e *envRig) get() EnvGetOut {
	e.t.Helper()
	return must[EnvGetOut](e.svcRig, "services.env_get", m{"service": "p/web"})
}

func (e *envRig) versions() int {
	var n int
	e.st.R.QueryRow(`SELECT count(*) FROM service_env_versions WHERE service_id = ?`, e.svc).Scan(&n)
	return n
}

func (e *envRig) currentID() int64 {
	var id *int64
	e.st.R.QueryRow(`SELECT env_version_id FROM services WHERE id = ?`, e.svc).Scan(&id)
	if id == nil {
		return 0
	}
	return *id
}

// goLive makes the service's live deploy run env version id.
func (e *envRig) goLive(id int64) {
	e.t.Helper()
	d := addDeployWithSnap(e.t, e.st, e.svc, 1, "succeeded", "10.250.0.2", fmt.Sprintf(`{"v":2,"env_version_id":%d}`, id))
	mustExec(e.t, e.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, e.svc)
}

func TestEnvSetEqualToCurrentWritesNothing(t *testing.T) {
	e := newEnvRig(t)
	first := e.mustSet(0, v{Name: "A", Value: "one"}, v{Name: "TOKEN", Value: secretSentinel, Secret: true})
	if first.Version != 1 || first.Applied || e.versions() != 1 {
		t.Fatalf("first save: %+v, %d versions", first, e.versions())
	}
	// The same set, in another order, and a kept secret in place of its value: nothing is written.
	same := e.mustSet(1, v{Name: "TOKEN", Secret: true, Keep: true}, v{Name: "A", Value: "one"})
	if same.Version != 1 || e.versions() != 1 || same.Notice != "No changes." {
		t.Fatalf("equal set: %+v, %d versions", same, e.versions())
	}
	var before, after string
	e.st.R.QueryRow(`SELECT updated_at FROM services WHERE id = ?`, e.svc).Scan(&before)
	e.clk.Add(time.Minute)
	e.mustSet(1, v{Name: "A", Value: "one"}, v{Name: "TOKEN", Value: secretSentinel, Secret: true})
	e.st.R.QueryRow(`SELECT updated_at FROM services WHERE id = ?`, e.svc).Scan(&after)
	if before != after || e.versions() != 1 {
		t.Error("an equal set must not touch the service row")
	}
	// A change of only the flag is a change.
	if out := e.mustSet(1, v{Name: "A", Value: "one"}, v{Name: "TOKEN", Value: secretSentinel}); out.Version != 2 {
		t.Errorf("secret to plain is a new version: %+v", out)
	}
	// An empty set on a service with no variables writes nothing either.
	e2 := newEnvRig(t)
	if out := e2.mustSet(0); out.Version != 0 || e2.versions() != 0 {
		t.Errorf("empty set: %+v", out)
	}
}

func TestEnvSetEqualToLivePointsBack(t *testing.T) {
	e := newEnvRig(t)
	e.mustSet(0, v{Name: "A", Value: "one"})
	v1 := e.currentID()
	e.goLive(v1)
	out := e.mustSet(1, v{Name: "A", Value: "two"})
	if out.Version != 2 || out.Applied || e.versions() != 2 {
		t.Fatalf("a change: %+v", out)
	}
	// Setting it back to the live values points at version 1: no third version.
	back := e.mustSet(2, v{Name: "A", Value: "one"})
	if back.Version != 1 || !back.Applied || e.versions() != 2 || e.currentID() != v1 {
		t.Fatalf("points back: %+v, %d versions, current %d (want %d)", back, e.versions(), e.currentID(), v1)
	}
	if g := e.get(); g.Version != 1 || g.LiveVersion != 1 || !g.Applied {
		t.Errorf("env_get: %+v", g)
	}
	// A live deploy with no variables: an empty set points at none.
	e3 := newEnvRig(t)
	e3.goLive(0)
	e3.mustSet(0, v{Name: "A", Value: "one"})
	if out := e3.mustSet(1); out.Version != 0 || !out.Applied || e3.currentID() != 0 || e3.versions() != 1 {
		t.Errorf("empty set against a live deploy with none: %+v", out)
	}
}

func TestEnvSetBaseVersionMismatchIs409(t *testing.T) {
	e := newEnvRig(t)
	e.mustSet(0, v{Name: "A", Value: "one"})
	_, err := e.set(0, v{Name: "A", Value: "two"})
	wantKind(t, err, actions.ErrConflict)
	if !strings.Contains(err.Error(), "changed since you opened them; reload") {
		t.Errorf("message: %v", err)
	}
	_, err = e.set(5, v{Name: "A", Value: "two"})
	wantKind(t, err, actions.ErrConflict)
	if e.versions() != 1 {
		t.Error("a refused save wrote a version")
	}
}

func TestEnvSetKeepRefusedUnlessTheNewEntryIsSecret(t *testing.T) {
	e := newEnvRig(t)
	const plain = "visible-plain-value" // 8 bytes or more, so only the keep rule can refuse it
	e.mustSet(0, v{Name: "SECRET", Value: secretSentinel, Secret: true}, v{Name: "PLAIN", Value: plain})
	refused := func(why string, want string, vars ...v) {
		t.Helper()
		_, err := e.set(1, vars...)
		wantKind(t, err, actions.ErrInvalidInput)
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%s: the refusal is not the keep rule (%q): %v", why, want, err)
		}
		if strings.Contains(err.Error(), secretSentinel) || strings.Contains(err.Error(), plain) {
			t.Errorf("%s: an error echoes a value: %v", why, err)
		}
	}
	// keep with secret: false would turn a secret into a plain variable that env_get shows.
	refused("not secret", "keep needs secret: true", v{Name: "SECRET", Keep: true}, v{Name: "PLAIN", Value: plain})
	// keep of a name that is plain in the current version.
	refused("plain in the current version", "no secret to keep", v{Name: "PLAIN", Keep: true, Secret: true}, v{Name: "SECRET", Keep: true, Secret: true})
	// keep of a name that does not exist.
	refused("missing", "no secret to keep", v{Name: "NOPE", Keep: true, Secret: true})
	// keep with a value is ambiguous.
	refused("with a value", "keep takes no value", v{Name: "SECRET", Keep: true, Secret: true, Value: "another-secret-value"})
	if e.versions() != 1 {
		t.Fatalf("a refused keep wrote a version (%d)", e.versions())
	}
	// The accepted form keeps the value and changes the rest.
	out := e.mustSet(1, v{Name: "SECRET", Keep: true, Secret: true}, v{Name: "PLAIN", Value: "changed-plain-value"})
	if out.Version != 2 {
		t.Fatalf("%+v", out)
	}
	rev := must[EnvRevealOut](e.svcRig, "services.env_reveal", m{"service": "p/web", "name": "SECRET"})
	if rev.Value != secretSentinel || rev.Version != 2 {
		t.Errorf("the kept secret changed: %+v", rev)
	}
}

func TestEnvSetRulesRefuseWithoutEchoingValues(t *testing.T) {
	e := newEnvRig(t)
	long := strings.Repeat("v", 30<<10)
	for name, vars := range map[string][]v{
		"short secret":   {{Name: "A", Value: "short", Secret: true}},
		"reserved name":  {{Name: "SD_X", Value: "x"}},
		"bad name":       {{Name: "1BAD", Value: "x"}},
		"duplicate":      {{Name: "A", Value: "x"}, {Name: "A", Value: "y"}},
		"over the cap":   {{Name: "A", Value: long}},
		"control char":   {{Name: "A", Value: "a\x01b"}},
		"keep + no flag": {{Name: "A", Keep: true}},
	} {
		_, err := e.set(0, vars...)
		wantKind(t, err, actions.ErrInvalidInput)
		for _, bad := range []string{"short", "a\x01b", long[:50]} {
			if strings.Contains(err.Error(), bad) && bad != "short" {
				t.Errorf("%s: the error echoes a value: %v", name, err)
			}
		}
	}
	if e.versions() != 0 {
		t.Error("a refused save wrote a version")
	}
}

func TestSecretFlagComesFromTheDecryptedDocument(t *testing.T) {
	e := newEnvRig(t)
	e.mustSet(0, v{Name: "SECRET", Value: secretSentinel, Secret: true}, v{Name: "PLAIN", Value: "visible"})
	// Tamper with the display column: it claims the opposite for both. (The
	// immutability trigger is dropped for the test only.)
	mustExec(t, e.st, `DROP TRIGGER service_env_versions_immutable`)
	mustExec(t, e.st, `UPDATE service_env_versions SET names_json = '[{"name":"SECRET","secret":false},{"name":"PLAIN","secret":true}]'`)
	g := e.get()
	for _, o := range g.Vars {
		switch o.Name {
		case "SECRET":
			if !o.Secret || o.Value != nil {
				t.Errorf("the secret follows names_json: %+v", o)
			}
		case "PLAIN":
			if o.Secret || o.Value == nil || *o.Value != "visible" {
				t.Errorf("the plain variable follows names_json: %+v", o)
			}
		}
	}
	if _, err := callAs[EnvRevealOut](e.svcRig, adminActor(), "services.env_reveal", m{"service": "p/web", "name": "PLAIN"}); !errors.Is(err, actions.ErrInvalidInput) {
		t.Errorf("reveal of a variable the document calls plain: %v", err)
	}
	if r := must[EnvRevealOut](e.svcRig, "services.env_reveal", m{"service": "p/web", "name": "SECRET"}); r.Value != secretSentinel {
		t.Errorf("reveal: %+v", r)
	}
}

func TestEnvGetNeverReturnsSecretValuesOrLengths(t *testing.T) {
	e := newEnvRig(t)
	e.mustSet(0, v{Name: "SHORT", Value: "12345678", Secret: true}, v{Name: "LONG", Value: strings.Repeat("L", 500), Secret: true}, v{Name: "PLAIN", Value: "visible"})
	raw, err := json.Marshal(e.get())
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, leak := range []string{"12345678", strings.Repeat("L", 8)} {
		if strings.Contains(s, leak) {
			t.Fatalf("env_get returned a secret: %s", s)
		}
	}
	var out struct {
		Vars []map[string]any `json:"vars"`
	}
	json.Unmarshal(raw, &out)
	for _, o := range out.Vars {
		if o["secret"] == true && len(o) != 2 { // name and secret only: no value, no length, no hash
			t.Errorf("a secret entry carries more than its name and flag: %v", o)
		}
	}
	if !strings.Contains(s, `"value":"visible"`) {
		t.Errorf("a plain value is missing: %s", s)
	}
	// The same shape whatever the lengths.
	e2 := newEnvRig(t)
	e2.mustSet(0, v{Name: "SHORT", Value: strings.Repeat("z", 9), Secret: true}, v{Name: "LONG", Value: strings.Repeat("y", 4000), Secret: true}, v{Name: "PLAIN", Value: "visible"})
	raw2, _ := json.Marshal(e2.get())
	if !bytes.Equal(raw, raw2) {
		t.Errorf("env_get differs with the secret lengths:\n%s\n%s", raw, raw2)
	}
}

func TestEnvActionsPermissions(t *testing.T) {
	e := newEnvRig(t)
	e.mustSet(0, v{Name: "SECRET", Value: secretSentinel, Secret: true})
	get := m{"service": "p/web"}
	if _, err := callAs[EnvGetOut](e.svcRig, writeTok, "services.env_get", get); err != nil {
		t.Errorf("a write token reads env_get: %v", err)
	}
	for name, a := range map[string]actions.Actor{"read token": readTok, "mcp": actions.MCPActor("1", actions.RoleAdmin)} {
		if _, err := callAs[EnvGetOut](e.svcRig, a, "services.env_get", get); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: env_get %v", name, err)
		}
	}
	set := m{"service": "p/web", "base_version": 1, "vars": []v{{Name: "A", Value: "x"}}}
	for name, a := range map[string]actions.Actor{"write token": writeTok, "read token": readTok, "mcp": actions.MCPActor("1", actions.RoleAdmin)} {
		if _, err := callAs[EnvSetOut](e.svcRig, a, "services.env_set", set); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: env_set %v", name, err)
		}
	}
	if _, err := callAs[EnvSetOut](e.svcRig, adminTok, "services.env_set", set); err != nil {
		t.Errorf("an admin token saves variables (QM3b-1): %v", err)
	}
}

func TestRevealNeedsFreshTwoFactorAndDeniesTokensAndMCP(t *testing.T) {
	e := newEnvRig(t)
	e.mustSet(0, v{Name: "SECRET", Value: secretSentinel, Secret: true})
	in := m{"service": "p/web", "name": "SECRET"}
	stale := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(-time.Minute))
	_, err := callAs[EnvRevealOut](e.svcRig, stale, "services.env_reveal", in)
	var de *actions.DeniedError
	if !errors.As(err, &de) || de.Code != "mfa_required" {
		t.Errorf("without fresh 2FA: %v", err)
	}
	for name, a := range map[string]actions.Actor{"admin token": adminTok, "write token": writeTok, "read token": readTok, "mcp": actions.MCPActor("1", actions.RoleAdmin),
		"write user": actions.UserActor("1", actions.RoleAdmin, actions.ScopeWrite, time.Now().Add(time.Hour))} {
		out, err := callAs[EnvRevealOut](e.svcRig, a, "services.env_reveal", in)
		if !errors.Is(err, actions.ErrDenied) || out.Value != "" {
			t.Errorf("%s: %v %+v", name, err, out)
		}
	}
	out := must[EnvRevealOut](e.svcRig, "services.env_reveal", in)
	if out.Value != secretSentinel {
		t.Errorf("an admin with fresh 2FA: %+v", out)
	}
	// The audit trail names the variable and never the value.
	var args string
	if err := e.st.R.QueryRow(`SELECT args_json FROM audit_log WHERE action = 'services.env_reveal' AND phase = 'intent' ORDER BY id DESC LIMIT 1`).Scan(&args); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(args, secretSentinel) || !strings.Contains(args, "SECRET") {
		t.Errorf("reveal's audit args: %s", args)
	}
	// The unknown and the plain cases.
	_, err = callAs[EnvRevealOut](e.svcRig, adminActor(), "services.env_reveal", m{"service": "p/web", "name": "MISSING"})
	wantKind(t, err, actions.ErrNotFound)
}

// failFirst fails the n-th audit append (intent rows come first).
type failAt struct {
	inner actions.Sink
	n     int
	calls int
}

func (f *failAt) Append(ctx context.Context, e audit.Entry) (int64, error) {
	f.calls++
	if f.calls == f.n {
		return 0, errors.New("disk full")
	}
	return f.inner.Append(ctx, e)
}
func (f *failAt) Denied(ctx context.Context, e audit.Entry) (bool, error) {
	return f.inner.Denied(ctx, e)
}

func TestRevealWritesTheIntentFirstAndRevealsNothingWhenThatFails(t *testing.T) {
	st := openStore(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	box := testBox(t, 7)
	svc := addService(t, st, "web")
	rig := func(sink actions.Sink) *actions.Registry {
		reg := actions.New(sink, log)
		RegisterEnvActions(reg, EnvDeps{DB: st, Box: box, Now: time.Now, Log: log})
		return reg
	}
	reg := rig(al)
	call := func(reg *actions.Registry, name string, in any) (actions.Result, error) {
		raw, _ := json.Marshal(in)
		return reg.Invoke(context.Background(), adminActor(), name, raw, actions.Options{})
	}
	if _, err := call(reg, "services.env_set", m{"service": "p/web", "base_version": 0, "vars": []v{{Name: "SECRET", Value: secretSentinel, Secret: true}}}); err != nil {
		t.Fatal(err)
	}
	// Success: the intent row has a lower id than the outcome row, and no value.
	res, err := call(reg, "services.env_reveal", m{"service": "p/web", "name": "SECRET"})
	if err != nil || res.Out.(EnvRevealOut).Value != secretSentinel || !res.Audited || res.AuditIntentID == 0 {
		t.Fatalf("reveal: %+v %v", res, err)
	}
	var intentID, outcomeID int64
	st.R.QueryRow(`SELECT id FROM audit_log WHERE action = 'services.env_reveal' AND phase = 'intent'`).Scan(&intentID)
	st.R.QueryRow(`SELECT id FROM audit_log WHERE action = 'services.env_reveal' AND phase = 'outcome'`).Scan(&outcomeID)
	if intentID == 0 || outcomeID <= intentID || intentID != res.AuditIntentID {
		t.Errorf("intent %d, outcome %d", intentID, outcomeID)
	}
	// The intent cannot be written: nothing is revealed and the store is not read.
	bad := rig2(t, st, log, &failAt{inner: al, n: 1}, box)
	res, err = call(bad, "services.env_reveal", m{"service": "p/web", "name": "SECRET"})
	if !errors.Is(err, audit.ErrAuditUnavailable) || res.Out != nil {
		t.Fatalf("a failed intent revealed: %+v %v", res, err)
	}
	if err != nil && strings.Contains(err.Error(), secretSentinel) {
		t.Errorf("the error carries the value: %v", err)
	}
	_ = svc
}

// rig2 is a second registry over the same store (names must be unique per registry).
func rig2(t *testing.T, st *store.Store, log *slog.Logger, sink actions.Sink, box *secretbox.Box) *actions.Registry {
	t.Helper()
	reg := actions.New(sink, log)
	RegisterEnvActions(reg, EnvDeps{DB: st, Box: box, Now: time.Now, Log: log})
	return reg
}

func TestEnvVersionsAreSealedForTheirServiceAndVersion(t *testing.T) {
	e := newEnvRig(t)
	e.mustSet(0, v{Name: "SECRET", Value: secretSentinel, Secret: true})
	other := addService(t, e.st, "other")
	// A ciphertext copied under another service id does not open (the AAD binds it).
	var ct []byte
	e.st.R.QueryRow(`SELECT ciphertext FROM service_env_versions WHERE service_id = ?`, e.svc).Scan(&ct)
	mustExec(t, e.st, `INSERT INTO service_env_versions(service_id, version, ciphertext, names_json, actor_kind, actor_id, created_at) VALUES (?, 1, ?, '[]', 'user', '1', 'x')`, other, ct)
	var id int64
	e.st.R.QueryRow(`SELECT id FROM service_env_versions WHERE service_id = ?`, other).Scan(&id)
	if _, _, err := openEnvVersion(context.Background(), e.st.R, e.box, other, id); err == nil {
		t.Fatal("a copied ciphertext opened for another service")
	}
	// Opened under the wrong service id in the WHERE: not found, not a decryption of someone else's row.
	if _, _, err := openEnvVersion(context.Background(), e.st.R, e.box, e.svc, id); !errors.Is(err, errEnvGone) {
		t.Errorf("a row of another service: %v", err)
	}
	// A wrong key answers generically, with no detail.
	wrong := &envActions{EnvDeps{DB: e.st, Box: testBox(t, 9), Now: time.Now, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}}
	_, err := wrong.reveal(context.Background(), EnvRevealIn{Service: "p/web", Name: "SECRET"})
	wantKind(t, err, actions.ErrUnavailable)
	if strings.Contains(err.Error(), secretSentinel) || strings.Contains(err.Error(), "secretbox") {
		t.Errorf("the error says too much: %v", err)
	}
}

func TestEnvSetClearsEnvLostAndPrunesOldVersions(t *testing.T) {
	e := newEnvRig(t)
	mustExec(t, e.st, `UPDATE services SET env_lost = 1 WHERE id = ?`, e.svc)
	if g := e.get(); !g.Lost || g.Version != 0 {
		t.Fatalf("lost: %+v", g)
	}
	// An empty save still clears the flag by writing a version.
	if out := e.mustSet(0); out.Version != 1 {
		t.Fatalf("%+v", out)
	}
	var lost int
	e.st.R.QueryRow(`SELECT env_lost FROM services WHERE id = ?`, e.svc).Scan(&lost)
	if lost != 0 {
		t.Error("env_lost was not cleared")
	}
	// Pruning keeps the newest KeepEnvVersions, the current one and the live one.
	e.goLive(e.currentID())
	for i := 1; i <= KeepEnvVersions+5; i++ {
		e.mustSet(e.get().Version, v{Name: "N", Value: fmt.Sprint(i)})
	}
	var oldest int
	e.st.R.QueryRow(`SELECT MIN(version) FROM service_env_versions WHERE service_id = ?`, e.svc).Scan(&oldest)
	if oldest != 1 { // version 1 is the live deploy's
		t.Errorf("the live version was pruned (oldest %d)", oldest)
	}
	if n := e.versions(); n != KeepEnvVersions+1 {
		t.Errorf("%d versions kept, want %d (newest %d plus the live one)", n, KeepEnvVersions+1, KeepEnvVersions)
	}
}

// ---- the sentinel (rule 7): the env part ----

func TestEnvSecretsNeverReachTheDatabaseBytesAuditRowsLogsOrReads(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	box := testBox(t, 7)
	reg := actions.New(al, log)
	RegisterEnvActions(reg, EnvDeps{DB: st, Box: box, Now: time.Now, Log: log})
	g := &svcRig{t: t, st: st, reg: reg}
	svc := addService(t, st, "web")
	_ = svc
	// A registry credential for the image host, sealed as step 6 will (AAD by host).
	pw, err := box.Seal("registries/docker.io/secret", []byte(regSentinel))
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, st, `INSERT INTO registries(host, username, secret, allow_private, created_at, updated_at) VALUES ('docker.io', 'u', ?, 0, 'x', 'x')`, pw)

	var outputs []string
	collect := func(v any) { b, _ := json.Marshal(v); outputs = append(outputs, string(b)) }
	collect(must[EnvSetOut](g, "services.env_set", m{"service": "p/web", "base_version": 0, "vars": []v{
		{Name: "PLAIN", Value: plainSentinel}, {Name: "SECRET", Value: secretSentinel, Secret: true}}}))
	collect(must[EnvGetOut](g, "services.env_get", m{"service": "p/web"}))
	// Failing calls: validation, a stale base and a keep of a missing secret echo nothing.
	for _, bad := range []m{
		{"service": "p/web", "base_version": 1, "vars": []v{{Name: "SECRET", Value: secretSentinel + "\x01", Secret: true}}},
		{"service": "p/web", "base_version": 0, "vars": []v{{Name: "SECRET", Value: secretSentinel, Secret: true}}},
		{"service": "p/web", "base_version": 1, "vars": []v{{Name: "OTHER", Keep: true, Secret: true}}},
		{"service": "p/web", "base_version": 1, "vars": []v{{Name: "SECRET", Value: secretSentinel, Secret: true}, {Name: "SECRET", Value: secretSentinel, Secret: true}}},
	} {
		_, err := callAs[EnvSetOut](g, adminActor(), "services.env_set", bad)
		if err == nil {
			t.Fatalf("expected a refusal for %v", bad)
		}
		outputs = append(outputs, err.Error())
	}
	rev := must[EnvRevealOut](g, "services.env_reveal", m{"service": "p/web", "name": "SECRET"})
	if rev.Value != secretSentinel {
		t.Fatal("reveal must return the secret to a user with fresh 2FA")
	}

	// Redaction of what the deploy records and keeps: a reason and a log with the sentinels.
	d := addDeployWithSnap(t, st, svc, 1, "failed", "10.250.0.2", `{"v":1,"image_ref":"nginx:1","container_port":8080,"health":{"kind":"tcp","timeout_s":5,"passes":1},"strategy":"blue_green","drain_s":10,"stop_grace_s":0}`)
	secrets := &Secrets{DB: st, Box: box}
	rd, err := secrets.For(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	reason := rd.String("pull failed: " + secretSentinel + " " + regSentinel + " " + plainSentinel)
	if strings.Contains(reason, secretSentinel) || strings.Contains(reason, regSentinel) {
		t.Errorf("a secret survived in a reason: %s", reason)
	}
	if !strings.Contains(reason, plainSentinel) {
		t.Errorf("a plain value is not a secret and is not redacted: %s", reason)
	}
	logRoot := filepath.Join(dir, "deploy-logs")
	src := &fakeLogSrc{}
	src.set("c1", "app says "+secretSentinel+" and "+regSentinel+" and "+plainSentinel+"\n")
	dl := &DeployLogs{Root: logRoot, DB: st, Src: src, Secrets: secrets.For}
	if err := dl.Keep(context.Background(), d, "c1"); err != nil {
		t.Fatal(err)
	}
	text, _, err := dl.ReadRedacted(context.Background(), svc, d)
	if err != nil {
		t.Fatal(err)
	}
	outputs = append(outputs, text)
	if !strings.Contains(text, plainSentinel) {
		t.Errorf("a plain value may appear in a deploy log: %s", text)
	}
	// First with the store open (the write-ahead log still holds the rows), then closed.
	scanDB := func(when string) {
		all := dbBytes(t, dir)
		for _, sn := range []string{secretSentinel, regSentinel} {
			if bytes.Contains(all, []byte(sn)) {
				t.Errorf("%s: %q is in the database bytes", when, sn)
			}
		}
		if bytes.Contains(all, []byte(plainSentinel)) {
			t.Errorf("%s: the plain value is in the database bytes", when)
		}
	}
	scanDB("open")
	st.Close() // checkpoint into the main file
	scanDB("closed")

	var all []byte
	files, _ := filepath.Glob(filepath.Join(dir, "serverdock.db*"))
	logFiles, _ := filepath.Glob(filepath.Join(logRoot, "*", "*"))
	for _, f := range append(files, logFiles...) {
		b, _ := os.ReadFile(f)
		all = append(all, b...)
		if strings.HasSuffix(f, ".gz") { // the file is gzip: read what it holds too
			if zr, err := gzipOpen(b); err == nil {
				all = append(all, zr...)
			}
		}
	}
	if len(files) == 0 || len(logFiles) != 1 {
		t.Fatalf("files: %v %v", files, logFiles)
	}
	for _, s := range []string{secretSentinel, regSentinel} {
		if bytes.Contains(all, []byte(s)) {
			t.Errorf("%q is in the database bytes or a deploy-log file", s)
		}
		if strings.Contains(logs.String(), s) {
			t.Errorf("%q is in the server log", s)
		}
		for _, o := range outputs {
			if strings.Contains(o, s) {
				t.Errorf("%q is in an action output or error: %s", s, o)
			}
		}
	}
	// The plain value is never in the database bytes (it is encrypted) but may be in a log file.
	for _, f := range files {
		b, _ := os.ReadFile(f)
		if bytes.Contains(b, []byte(plainSentinel)) {
			t.Errorf("the plain value is in %s", f)
		}
	}
	if strings.Contains(logs.String(), plainSentinel) {
		t.Error("the plain value is in the server log")
	}
}

func gzipOpen(b []byte) ([]byte, error) {
	zr, err := gzipReader(b)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(zr)
}

func gzipReader(b []byte) (io.Reader, error) { return gzip.NewReader(bytes.NewReader(b)) }

// addDeployWithSnap is addDeploy with a snapshot (deploy snapshots are immutable).
func addDeployWithSnap(t *testing.T, st *store.Store, svc int64, number int, status string, ip any, snap string) int64 {
	t.Helper()
	res, err := st.W.Exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, ip, status, actor_kind, actor_id, created_at)
		VALUES (?, ?, 'deploy', ?, ?, ?, 'user', '1', 'x')`, svc, number, snap, ip, status)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

// resolveKeep refuses on its own what Validate refuses first: the two checks are
// independent, so removing either one must fail a test.
func TestResolveKeepRefusesANonSecretEntryByItself(t *testing.T) {
	cur := envDoc{V: 1, Vars: []envDocVar{{Name: "S", Value: secretSentinel, Secret: true}, {Name: "P", Value: "visible-plain-value"}}}
	for name, in := range map[string]EnvVarIn{
		"flag off":     {Name: "S", Keep: true},
		"plain before": {Name: "P", Keep: true, Secret: true},
		"missing":      {Name: "Z", Keep: true, Secret: true},
	} {
		if _, err := resolveKeep([]EnvVarIn{in}, cur); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	out, err := resolveKeep([]EnvVarIn{{Name: "S", Keep: true, Secret: true}}, cur)
	if err != nil || len(out) != 1 || out[0].Value != secretSentinel || !out[0].Secret {
		t.Errorf("%v %v", out, err)
	}
}
