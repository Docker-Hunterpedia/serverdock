package agentops

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

func TestVolumeEnsureMustExistAndMustBeNew(t *testing.T) {
	r := newRig(t)
	if err := r.cl.VolumeMustExist(ctx5(t), volName7, 7); !IsCode(err, agent.CodeNotFound) {
		t.Fatalf("missing volume: %v", err)
	}
	if len(r.fd.volumes) != 0 {
		t.Fatal("must_exist created a volume")
	}
	if err := r.cl.VolumeCreateNew(ctx5(t), volName7, 7); err != nil {
		t.Fatal(err)
	}
	if err := r.cl.VolumeCreateNew(ctx5(t), volName7, 7); !IsCode(err, agent.CodeConflict) {
		t.Fatalf("a volume that exists: %v", err)
	}
	if err := r.cl.VolumeMustExist(ctx5(t), volName7, 7); err != nil {
		t.Fatal(err)
	}
	// An ordinary ensure sends neither field, so an older agent knows the whole request.
	b, _ := json.Marshal(VolumeArgs{Name: volName7, Service: 7})
	if strings.Contains(string(b), "must") {
		t.Fatalf("request %s", b)
	}
}

func TestDataVolumeNames(t *testing.T) {
	plain := policy.VolumeDockerName(testInstance, 7, "data")
	for name, ok := range map[string]bool{
		plain: true, plain + ".3f9a1c2e": true, plain + ".": false, plain + ".3F9A1C2E": false,
		plain + ".3f9a1c2": false, plain + ".3f9a1c2e.3f9a1c2e": false, "data.3f9a1c2e": false,
	} {
		if got := policy.CheckDataVolumeName(testInstance, 7, name) == nil; got != ok {
			t.Errorf("%q accepted=%v", name, got)
		}
		if got := (VolumeInArgs{Service: 7, Volume: name}).Check() == nil; got != ok {
			t.Errorf("Check %q accepted=%v", name, got)
		}
	}
}

const (
	secretA = "SECRET-s3-0123456789"
	secretB = "SECRET-key-0123456789"
	secretC = "SECRET-pass-0123456789"
)

var (
	testDataKey = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{'k'}, 32))
	testImage   = "sha256:" + strings.Repeat("a", 64)
	testSHA     = strings.Repeat("b", 64)
)

func secretValues() []any {
	s3 := TargetArgs{Kind: TargetS3, S3: Hide(S3Target{Endpoint: "https://s3.example.com", Bucket: "b", SecretKey: secretA})}
	key := TargetArgs{Kind: TargetSFTP, SFTP: &SFTPTarget{Host: "h", Port: 22, User: "u", HostKey: "ssh-ed25519 AAAA", PrivateKey: Hide(secretB)}}
	pw := TargetArgs{Kind: TargetSFTP, SFTP: &SFTPTarget{Host: "h", Port: 22, User: "u", HostKey: "ssh-ed25519 AAAA", Password: Hide(secretC)}}
	dump := DumpSpec{Engine: "postgres", Env: []string{"PGPASSWORD=" + secretC}, Cmd: []string{"pg_dump"}}
	var out []any
	for _, t := range []TargetArgs{s3, key, pw} {
		out = append(out, t, &t,
			ConvertDumpArgs{Deploy: 1, Service: 1, Target: t, Key: "k", DataKey: Hide(testDataKey), Wrapped: "w", Dump: Hide(dump)},
			ConvertLoadArgs{Deploy: 1, Service: 1, Target: t, Key: "k", DataKey: Hide(testDataKey), Dump: Hide(dump)})
	}
	return append(out, newSecretValues()...)
}

// newSecretValues are plan 0042's secret-bearing values: they also marshal without their secrets.
func newSecretValues() []any {
	env := Hide([]string{"PGPASSWORD=" + secretC})
	return []any{
		SFTPTarget{PrivateKey: Hide(secretB), Password: Hide(secretC)},
		DBSetPasswordArgs{Env: env},
		DBCheckArgs{Env: env},
		ConvertStartArgs{Env: env, Command: Hide([]string{"redis-server", "--requirepass", secretC})},
		ConvertDumpArgs{DataKey: Hide(testDataKey), Dump: Hide(DumpSpec{Env: env.Get()})},
		SCRAMSecret{Secret: Hide("SCRAM-SHA-256$" + secretC)},
		TargetSecret{Kind: TargetSFTP, SecretKey: Hide(secretA), PrivateKey: Hide(secretB), Password: Hide(secretC)},
		ExplorerAccountArgs{AdminPassword: Hide(secretA), Password: Hide(secretC)},
		ExplorerReadArgs{Password: Hide(secretC), Pattern: Hide(secretA), Key: Hide([]byte(secretB))},
	}
}

// unexported is what fmt cannot call methods on.
type unexported struct {
	t  TargetArgs
	p  DBSetPasswordArgs
	d  ConvertDumpArgs
	st ConvertStartArgs
	c  DBCheckArgs
	s  SCRAMSecret
}

func TestSecretsStayOutOfJSONAndUnexportedFields(t *testing.T) {
	vals := append(newSecretValues(), secretValues()[0])
	for _, v := range secretValues() {
		switch v.(type) {
		case TargetArgs, ConvertDumpArgs, ConvertLoadArgs:
			vals = append(vals, v)
		}
	}
	for _, v := range vals {
		var js bytes.Buffer
		slog.New(slog.NewJSONHandler(&js, nil)).Info("x", "wrapped", struct{ A any }{v})
		b, err := json.Marshal(struct{ A any }{v})
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range []string{secretA, secretB, secretC, testDataKey} {
			if bytes.Contains(b, []byte(s)) || strings.Contains(js.String(), s) {
				t.Errorf("%T marshals %s: %s %s", v, s, b, js.String())
			}
		}
	}
	all := secretValues()
	s3 := all[0].(TargetArgs)
	u := unexported{t: s3, p: newSecretValues()[1].(DBSetPasswordArgs), d: all[2].(ConvertDumpArgs),
		st: newSecretValues()[3].(ConvertStartArgs), c: newSecretValues()[2].(DBCheckArgs), s: newSecretValues()[5].(SCRAMSecret)}
	out := fmt.Sprintf("%v %+v %#v", u, u, u)
	for _, s := range []string{secretA, secretB, secretC, testDataKey} {
		if strings.Contains(out, s) {
			t.Errorf("unexported fields show %s: %s", s, out)
		}
	}
}

func TestClientWireCarriesTheSecrets(t *testing.T) {
	for _, v := range secretValues() {
		w, ok := v.(interface{ wire() any })
		if !ok {
			continue
		}
		b, err := json.Marshal(w.wire())
		if err != nil {
			t.Fatal(err)
		}
		// The handler's decode gives back what the client had.
		back := reflect.New(reflect.Indirect(reflect.ValueOf(v)).Type())
		if err := agent.DecodeArgs(b, back.Interface()); err != nil {
			t.Fatalf("%T: %v %s", v, err, b)
		}
		if got, want := back.Elem().Interface(), reflect.Indirect(reflect.ValueOf(v)).Interface(); !reflect.DeepEqual(got, want) {
			t.Errorf("%T changed on the wire: %s", v, b)
		}
	}
	var r SCRAMSecret
	good := "SCRAM-SHA-256$4096:c2FsdHNhbHRzYWx0c2FsdA==$" + strings.Repeat("A", 43) + "=:" + strings.Repeat("B", 43) + "="
	b, _ := json.Marshal(SCRAMSecret{Secret: Hide(good)}.Reply())
	if err := agent.DecodeArgs(b, &r); err != nil || r.Secret.Get() != good {
		t.Fatal(err)
	}
}

func TestSCRAMFormat(t *testing.T) {
	k := strings.Repeat("A", 43) + "="
	good := "SCRAM-SHA-256$4096:c2FsdHNhbHRzYWx0c2FsdA==$" + k + ":" + k
	if !scramRe().MatchString(good) {
		t.Error("a real secret is refused")
	}
	for _, bad := range []string{"SCRAM-SHA-256$x", "SCRAM-SHA-256$4096:c2FsdA==$" + k, "md5abc", good + "\n", good + "'", "SCRAM-SHA-256$0:c2FsdA==$" + k + ":" + k} {
		if scramRe().MatchString(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestSecretsNeverPrint(t *testing.T) {
	for _, v := range secretValues() {
		var js, tx bytes.Buffer
		slog.New(slog.NewJSONHandler(&js, nil)).Info("x", "args", v, "err", fmt.Errorf("failed with %v", v))
		slog.New(slog.NewTextHandler(&tx, nil)).Info("x", "args", v)
		all := fmt.Sprintf("%v|%+v|%#v|%s|%q|", v, v, v, v, v) + fmt.Sprint(v) + js.String() + tx.String() +
			errors.Join(fmt.Errorf("%+v", v)).Error() + fmt.Sprintf("%v %#v", []any{v}, struct{ A any }{v})
		for _, s := range []string{secretA, secretB, secretC, testDataKey} {
			if strings.Contains(all, s) {
				t.Errorf("%T shows %s: %s", v, s, all)
			}
		}
	}
}

func TestTargetArgsCheck(t *testing.T) {
	ok := TargetArgs{Kind: TargetLocal, Local: &LocalTarget{Dir: "/data/backups/local", Marker: "m"}}
	if err := ok.Check(); err != nil {
		t.Fatal(err)
	}
	sftp := func(f func(*SFTPTarget)) TargetArgs {
		s := &SFTPTarget{Host: "h", Port: 22, User: "u", HostKey: "k", Password: Hide(secretC)}
		f(s)
		return TargetArgs{Kind: TargetSFTP, SFTP: s}
	}
	if err := sftp(func(*SFTPTarget) {}).Check(); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]TargetArgs{
		"empty":        {},
		"wrong kind":   {Kind: TargetS3, Local: ok.Local},
		"two":          {Kind: TargetLocal, Local: ok.Local, S3: Hide(S3Target{})},
		"relative":     {Kind: TargetLocal, Local: &LocalTarget{Dir: "backups", Marker: "m"}},
		"no marker":    {Kind: TargetLocal, Local: &LocalTarget{Dir: "/b"}},
		"no host key":  sftp(func(s *SFTPTarget) { s.HostKey = "" }),
		"port":         sftp(func(s *SFTPTarget) { s.Port = 70000 }),
		"both secrets": sftp(func(s *SFTPTarget) { s.PrivateKey = Hide(secretB) }),
		"no secret":    sftp(func(s *SFTPTarget) { s.Password = Hidden[string]{} }),
	} {
		err := v.Check()
		if err == nil {
			t.Errorf("%s accepted", name)
		} else if strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestDataOpArgsBounds(t *testing.T) {
	vol := policy.VolumeDockerName(testInstance, 7, "data")
	out := func(f func(*VolumeOutArgs)) error {
		a := VolumeOutArgs{Service: 7, Volume: vol, MaxS: 60}
		f(&a)
		return a.Check()
	}
	start := func(f func(*ConvertStartArgs)) error {
		a := ConvertStartArgs{Deploy: 1, Service: 7, Volume: vol, Image: testImage, Engine: "mysql", Version: "8.4"}
		f(&a)
		return a.Check()
	}
	good := []error{
		out(func(*VolumeOutArgs) {}),
		out(func(a *VolumeOutArgs) { a.Hold, a.Grace, a.MaxS = strings.Repeat("c", 64), MaxGraceS, MaxVolumeCopyS }),
		start(func(*ConvertStartArgs) {}),
		DBReadyArgs{Container: strings.Repeat("c", 64), Service: 7, Engine: "clickhouse"}.Check(),
		DBScramSecretArgs{Container: strings.Repeat("c", 64), Service: 7, User: "app"}.Check(),
		ConvertEndArgs{Service: 7}.Check(),
		DBCheckArgs{Container: strings.Repeat("c", 64), Service: 7, Engine: "postgres", Env: Hide([]string{"PGPASSWORD=x"})}.Check(),
		ConvertLoadArgs{Deploy: 1, Service: 7, Target: TargetArgs{Kind: TargetLocal, Local: &LocalTarget{Dir: "/b", Marker: "m"}}, Key: "a/b",
			DataKey: Hide(testDataKey), DumpBytes: 1, DumpSHA256: testSHA, Dump: Hide(DumpSpec{Engine: "redis"})}.Check(),
	}
	for i, err := range good {
		if err != nil {
			t.Errorf("good %d: %v", i, err)
		}
	}
	bad := []error{
		out(func(a *VolumeOutArgs) { a.MaxS = 0 }),
		out(func(a *VolumeOutArgs) { a.MaxS = MaxVolumeCopyS + 1 }),
		out(func(a *VolumeOutArgs) { a.Grace = MaxGraceS + 1 }),
		out(func(a *VolumeOutArgs) { a.Hold = "abc" }),
		out(func(a *VolumeOutArgs) { a.Image = "alpine" }),
		out(func(a *VolumeOutArgs) { a.Service = 0 }),
		start(func(a *ConvertStartArgs) { a.Deploy = 0 }),
		start(func(a *ConvertStartArgs) { a.Engine = "oracle" }),
		start(func(a *ConvertStartArgs) { a.Env = Hide([]string{"novalue"}) }),
		start(func(a *ConvertStartArgs) { a.Env = Hide(make([]string, maxEnv+1)) }),
		start(func(a *ConvertStartArgs) { a.Command = Hide(make([]string, maxArgv+1)) }),
		start(func(a *ConvertStartArgs) { a.Command = Hide([]string{strings.Repeat("a", maxArg+1)}) }),
		DBScramSecretArgs{Container: strings.Repeat("c", 64), Service: 7, User: "a'b"}.Check(),
		DBSetPasswordArgs{Deploy: 1, Service: 7, Volume: vol, Image: testImage, Engine: "mysql", Version: "8.4"}.Check(),
		start(func(a *ConvertStartArgs) { a.Version = "" }),
		start(func(a *ConvertStartArgs) { a.Engine = "postgres" }),
		start(func(a *ConvertStartArgs) { a.Version = "5.7" }),
		DBCheckArgs{Container: strings.Repeat("c", 64), Service: 7, Engine: "mysql"}.Check(),
		out(func(a *VolumeOutArgs) { a.Service = 1; a.Volume = policy.VolumeDockerName(testInstance, 2, "data") }),
		VolumeInArgs{Service: 7, Volume: policy.VolumeDockerName(testInstance, 70, "data")}.Check(),
		ConvertEndArgs{Service: 7, Deploy: -1}.Check(),
		ConvertDumpArgs{}.Check(),
		ConvertLoadArgs{}.Check(),
	}
	for i, err := range bad {
		if err == nil {
			t.Errorf("bad %d accepted", i)
		}
	}
	if (VolumeStreamResult{Entries: MaxVolumeEntries + 1}).Valid() || (VolumeStreamResult{TreeSHA256: "x"}).Valid() || !(VolumeStreamResult{Bytes: 1}).Valid() {
		t.Error("result bounds")
	}
}

// Data ops never go to a RemoteOK peer, and only the two volume streams of plan 0042 B7 to an
// enrolled server: the database ops stay local.
func TestDataOpsAreLocalOnly(t *testing.T) {
	for _, op := range dataOps {
		sp, ok := agent.SpecFor(op)
		enrolled := op == agent.OpVolumeOut || op == agent.OpVolumeIn
		if !ok || sp.RemoteOK || sp.EnrolledOK != enrolled || sp.Timeout <= 0 {
			t.Errorf("%s: %+v %v", op, sp, ok)
		}
	}
}

// The sealed format of a target secret is fixed, and reading it back gives the values.
func TestTargetSecretSealedFormat(t *testing.T) {
	in := TargetSecret{Kind: TargetSFTP, SecretKey: Hide("a"), PrivateKey: Hide("b"), Password: Hide("c")}
	b, err := in.Plaintext()
	if err != nil || string(b) != `{"kind":"sftp","secret_key":"a","private_key":"b","password":"c"}` {
		t.Fatal(string(b), err)
	}
	var out TargetSecret
	if err := json.Unmarshal(b, &out); err != nil || out.SecretKey.Get() != "a" || out.PrivateKey.Get() != "b" || out.Password.Get() != "c" {
		t.Fatal(out, err)
	}
	if b, _ = (TargetSecret{Kind: TargetS3}).Plaintext(); string(b) != `{"kind":"s3"}` {
		t.Fatal(string(b))
	}
}
