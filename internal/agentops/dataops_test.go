package agentops

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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
	s3 := TargetArgs{Kind: TargetS3, S3: &S3Target{Endpoint: "https://s3.example.com", Bucket: "b", SecretKey: secretA}}
	key := TargetArgs{Kind: TargetSFTP, SFTP: &SFTPTarget{Host: "h", Port: 22, User: "u", HostKey: "ssh-ed25519 AAAA", PrivateKey: secretB}}
	pw := TargetArgs{Kind: TargetSFTP, SFTP: &SFTPTarget{Host: "h", Port: 22, User: "u", HostKey: "ssh-ed25519 AAAA", Password: secretC}}
	dump := DumpSpec{Engine: "postgres", Env: []string{"PGPASSWORD=" + secretC}, Cmd: []string{"pg_dump"}}
	var out []any
	for _, t := range []TargetArgs{s3, key, pw} {
		out = append(out, t, &t,
			ConvertDumpArgs{Deploy: 1, Service: 1, Target: t, Key: "k", DataKey: testDataKey, Wrapped: "w", Dump: dump},
			ConvertLoadArgs{Deploy: 1, Service: 1, Target: t, Key: "k", DataKey: testDataKey, Dump: dump})
	}
	return append(out, s3.S3, key.SFTP, pw.SFTP, dump,
		BackupArgs{Target: *s3.S3, DataKey: testDataKey, Dump: dump},
		DBSetPasswordArgs{Env: dump.Env},
		ConvertStartArgs{Env: dump.Env},
		SCRAMSecret{Secret: "SCRAM-SHA-256$" + secretC})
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
	// The request itself must carry them.
	b, err := json.Marshal(secretValues()[0])
	if err != nil || !bytes.Contains(b, []byte(secretA)) {
		t.Fatalf("%s %v", b, err)
	}
}

func TestTargetArgsCheck(t *testing.T) {
	ok := TargetArgs{Kind: TargetLocal, Local: &LocalTarget{Dir: "/data/backups/local", Marker: "m"}}
	if err := ok.Check(); err != nil {
		t.Fatal(err)
	}
	sftp := func(f func(*SFTPTarget)) TargetArgs {
		s := &SFTPTarget{Host: "h", Port: 22, User: "u", HostKey: "k", Password: secretC}
		f(s)
		return TargetArgs{Kind: TargetSFTP, SFTP: s}
	}
	if err := sftp(func(*SFTPTarget) {}).Check(); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]TargetArgs{
		"empty":        {},
		"wrong kind":   {Kind: TargetS3, Local: ok.Local},
		"two":          {Kind: TargetLocal, Local: ok.Local, S3: &S3Target{}},
		"relative":     {Kind: TargetLocal, Local: &LocalTarget{Dir: "backups", Marker: "m"}},
		"no marker":    {Kind: TargetLocal, Local: &LocalTarget{Dir: "/b"}},
		"no host key":  sftp(func(s *SFTPTarget) { s.HostKey = "" }),
		"port":         sftp(func(s *SFTPTarget) { s.Port = 70000 }),
		"both secrets": sftp(func(s *SFTPTarget) { s.PrivateKey = secretB }),
		"no secret":    sftp(func(s *SFTPTarget) { s.Password = "" }),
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
		a := ConvertStartArgs{Deploy: 1, Service: 7, Volume: vol, Image: testImage, Engine: "mysql"}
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
		ConvertLoadArgs{Deploy: 1, Service: 7, Target: TargetArgs{Kind: TargetLocal, Local: &LocalTarget{Dir: "/b", Marker: "m"}}, Key: "a/b",
			DataKey: testDataKey, DumpBytes: 1, DumpSHA256: testSHA, Dump: DumpSpec{Engine: "redis"}}.Check(),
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
		start(func(a *ConvertStartArgs) { a.Env = []string{"novalue"} }),
		start(func(a *ConvertStartArgs) { a.Env = make([]string, maxEnv+1) }),
		start(func(a *ConvertStartArgs) { a.Command = make([]string, maxArgv+1) }),
		start(func(a *ConvertStartArgs) { a.Command = []string{strings.Repeat("a", maxArg+1)} }),
		DBScramSecretArgs{Container: strings.Repeat("c", 64), Service: 7, User: "a'b"}.Check(),
		DBSetPasswordArgs{Deploy: 1, Service: 7, Volume: vol, Image: testImage, Engine: "mysql"}.Check(),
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

func TestDataOpsAreLocalOnly(t *testing.T) {
	for _, op := range dataOps {
		sp, ok := agent.SpecFor(op)
		if !ok || sp.RemoteOK || sp.EnrolledOK || sp.Timeout <= 0 {
			t.Errorf("%s: %+v %v", op, sp, ok)
		}
	}
}
