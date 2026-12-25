package backup

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets/sftptest"
)

const sftpPassword = "sftp-password-canary-42"

type obj = map[string]any

func s3In(name, bucket, prefix string) obj {
	return obj{"name": name, "endpoint": "https://10.255.255.1", "region": "r", "bucket": bucket, "prefix": prefix, "access_key": "AKIDEXAMPLE", "secret_key": secretSentinel}
}

func (g *rig) set(in obj) (TargetOut, error) {
	g.t.Helper()
	out, err := g.call(admin(), "backups.target_set", in)
	o, _ := out.(TargetOut)
	return o, err
}

func (g *rig) must(in obj) TargetOut {
	g.t.Helper()
	o, err := g.set(in)
	if err != nil {
		g.t.Fatal(err)
	}
	return o
}

func (g *rig) list() TargetsOut {
	g.t.Helper()
	out, err := g.call(admin(), "backups.targets", obj{})
	if err != nil {
		g.t.Fatal(err)
	}
	return out.(TargetsOut)
}

func (g *rig) exec(q string, args ...any) {
	g.t.Helper()
	if _, err := g.st.W.Exec(q, args...); err != nil {
		g.t.Fatal(err)
	}
}

// copyIn records a verified copy in a target.
func (g *rig) copyIn(target int64, key string) {
	g.exec(`INSERT INTO backups(service_ref, engine, kind, state, object_key, started_at, target_id) VALUES ('shop/db', 'postgres', 'manual', 'verified', ?, '2026-12-01T00:00:00.000Z', ?)`, key, target)
}

func refused(t *testing.T, err error, part string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), part) {
		t.Errorf("want %q, got %v", part, err)
	}
}

func TestSeveralTargets(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	g.deps.Dirs = targets.Dirs{Data: t.TempDir()}
	local := g.must(obj{"kind": "local"})
	if !local.Default || local.StateArchives || local.Dir != g.deps.Dirs.Default() || local.Warning != WarnThisServer || local.Problem != "" {
		t.Fatalf("%+v", local)
	}
	a := g.must(s3In("A", "bkt-a", "one/"))
	if a.Default || !a.StateArchives {
		t.Fatalf("the first target away from this disk takes the state archives: %+v", a)
	}
	for _, c := range []struct {
		in   obj
		part string
	}{
		{s3In("a", "other", ""), "named"},
		{s3In("B", "bkt-a", "one/"), "same place"},
		{s3In("B", "bkt-a", "one/two/"), "same place"},
		{s3In("B", "bkt-a", ""), "same place"},
		{obj{"kind": "local", "name": "again"}, "same place"},
		{obj{"kind": "local", "name": "free", "dir": t.TempDir()}, "--backup-root"},
	} {
		_, err := g.set(c.in)
		refused(t, err, c.part)
	}
	b := g.must(s3In("B", "bkt-a", "two/"))
	for i := range MaxTargets - 3 {
		g.must(s3In(string(rune('C'+i)), "bkt-"+string(rune('c'+i))+"x", ""))
	}
	_, err := g.set(s3In("Z", "bkt-z", ""))
	refused(t, err, "8 backup targets already")

	// State archives have their own choice, and never go to a local folder.
	if _, err := g.call(admin(), "backups.target_default", obj{"id": b.ID}); err != nil {
		t.Fatal(err)
	}
	_, err = g.call(admin(), "backups.target_default", obj{"id": local.ID, "state_archives": true})
	refused(t, err, "on this server's disk already")
	if info, ok, err := g.deps.TargetInfo(context.Background()); err != nil || !ok || info.Bucket != "bkt-a" || info.Prefix != "one/" {
		t.Fatalf("%+v %v %v", info, ok, err)
	}

	// Once a copy is there only the credentials can change.
	g.copyIn(a.ID, "one/serverdock/shop-db/x.sdbk")
	for name, change := range map[string]obj{
		"bucket": {"bucket": "moved"}, "prefix": {"prefix": "three/"}, "endpoint": {"endpoint": "https://10.255.255.2"},
	} {
		in := s3In("A", "bkt-a", "one/")
		in["id"] = a.ID
		for k, v := range change {
			in[k] = v
		}
		_, err := g.set(in)
		if err == nil || !strings.Contains(err.Error(), "place cannot be changed") {
			t.Errorf("%s: %v", name, err)
		}
	}
	in := s3In("A renamed", "bkt-a", "one/")
	in["id"], in["secret_key"], in["region"] = a.ID, "another-secret-key", "r2"
	g.must(in)
	_, err = g.set(obj{"id": a.ID, "kind": "local"})
	refused(t, err, "kind cannot be changed")

	// Removing: refused while used; no copy is deleted; the row stays without its secret.
	remove := func(id int64, name string) (TargetRemoveOut, error) {
		out, err := g.call(admin(), "backups.target_remove", obj{"id": id, "name": name}, name)
		o, _ := out.(TargetRemoveOut)
		return o, err
	}
	_, err = remove(b.ID, "B")
	refused(t, err, "default target")
	_, err = remove(a.ID, "A renamed")
	refused(t, err, "state archives")
	if _, err := g.call(admin(), "backups.target_default", obj{"id": 0, "state_archives": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.call(admin(), "backups.target_use", obj{"service": "shop/db", "id": a.ID}); err != nil {
		t.Fatal(err)
	}
	_, err = remove(a.ID, "A renamed")
	refused(t, err, "use")
	if _, err := g.call(admin(), "backups.target_use", obj{"service": "shop/db", "id": 0}); err != nil {
		t.Fatal(err)
	}
	_, err = remove(a.ID, "B")
	refused(t, err, "no backup target")
	out, err := remove(a.ID, "A renamed")
	if err != nil || out.Unreachable != 1 {
		t.Fatal(out, err)
	}
	var secrets, copies int
	g.st.R.QueryRow(`SELECT count(*) FROM backup_targets WHERE id = ? AND secret IS NULL AND removed_at IS NOT NULL`, a.ID).Scan(&secrets)
	g.st.R.QueryRow(`SELECT count(*) FROM backups WHERE state = 'verified'`).Scan(&copies)
	if secrets != 1 || copies != 1 {
		t.Fatal(secrets, copies)
	}
	_, err = g.deps.targetOf(context.Background(), 1)
	refused(t, err, "was removed")
	raw, _ := json.Marshal(g.list())
	var audit string
	g.st.R.QueryRow(`SELECT group_concat(args_json, '|') FROM audit_log`).Scan(&audit)
	if strings.Contains(string(raw)+audit, secretSentinel) || strings.Contains(string(raw)+audit, "another-secret-key") {
		t.Fatal("a secret leaked")
	}
	// No token may add, choose, probe or remove.
	token := actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin)
	for name, in := range map[string]obj{"backups.target_set": s3In("T", "ttt", ""), "backups.target_default": {"id": b.ID},
		"backups.target_use": {"service": "shop/db", "id": b.ID}, "backups.target_probe_host": {"host": "example.com"}, "backups.target_remove": {"id": b.ID, "name": "B"}} {
		if _, err := g.call(token, name, in, "B"); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A stored secret is kept only for the same server, user and host key.
func TestKeepSecretOnlyForTheSameServer(t *testing.T) {
	g := newRig(t)
	g.deps.S3Dial = dialLoopback
	srv := startSFTP(t)
	other := startSFTP(t)
	base := obj{"kind": "sftp", "name": "N", "host": "10.255.255.1", "port": 22, "user": "backup", "auth": "password", "password": sftpPassword, "host_key": srv.HostKey}
	saved := g.must(base)
	if saved.Fingerprint == "" || !strings.HasPrefix(saved.Fingerprint, "SHA256:") || saved.Auth != "password" || !saved.HasSecret {
		t.Fatalf("%+v", saved)
	}
	keep := func(change obj) obj {
		in := obj{"id": saved.ID, "keep_secret": true}
		for k, v := range base {
			if k != "password" {
				in[k] = v
			}
		}
		for k, v := range change {
			in[k] = v
		}
		return in
	}
	g.must(keep(obj{"folder": "somewhere"}))
	for name, change := range map[string]obj{
		"host": {"host": "10.255.255.9"}, "port": {"port": 2222}, "user": {"user": "root"}, "host key": {"host_key": other.HostKey}, "auth": {"auth": "key"},
	} {
		if _, err := g.set(keep(change)); !errors.Is(err, actions.ErrInvalidInput) {
			t.Errorf("sftp %s: %v", name, err)
		}
	}
	s := g.must(s3In("S", "bkt", ""))
	for name, change := range map[string]obj{"endpoint": {"endpoint": "https://10.255.255.7"}, "access key": {"access_key": "OTHERKEY"}} {
		in := s3In("S", "bkt", "")
		delete(in, "secret_key")
		in["id"], in["keep_secret"] = s.ID, true
		for k, v := range change {
			in[k] = v
		}
		if _, err := g.set(in); !errors.Is(err, actions.ErrInvalidInput) {
			t.Errorf("s3 %s: %v", name, err)
		}
	}
	// With a key ServerDock makes it and shows the public half only.
	k := g.must(obj{"kind": "sftp", "name": "K", "host": "10.255.255.3", "user": "backup", "host_key": srv.HostKey})
	if !strings.HasPrefix(k.PublicKey, `restrict,command="internal-sftp" ssh-ed25519 `) || k.Port != 22 || k.Auth != "key" {
		t.Fatalf("%+v", k)
	}
	tg, err := g.deps.targetByID(context.Background(), k.ID)
	if err != nil || !strings.Contains(tg.Args.SFTP.PrivateKey.Get(), "PRIVATE KEY") {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(g.list())
	if strings.Contains(string(raw), "PRIVATE") || strings.Contains(string(raw), sftpPassword) {
		t.Fatal("a secret is shown")
	}
}

func dialLoopback(bool) stream.DialFunc {
	return func(ctx context.Context, n, a string) (net.Conn, error) {
		_, port, err := net.SplitHostPort(a)
		if err != nil {
			return nil, err
		}
		return (&net.Dialer{}).DialContext(ctx, n, net.JoinHostPort("127.0.0.1", port))
	}
}

func startSFTP(t *testing.T) *sftptest.Server {
	t.Helper()
	s, err := sftptest.Start(&sftptest.Server{Dir: t.TempDir(), Password: sftpPassword})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func TestProbeAndTest(t *testing.T) {
	g := newRig(t)
	g.deps.S3Dial = dialLoopback
	srv := startSFTP(t)
	out, err := g.call(admin(), "backups.target_probe_host", obj{"host": "sftp.test", "port": srv.Port})
	if err != nil || out.(ProbeOut).HostKey != srv.HostKey || out.(ProbeOut).KeyType != "ssh-ed25519" || srv.Sessions != 0 {
		t.Fatal(out, err)
	}
	saved := g.must(obj{"kind": "sftp", "name": "N", "host": "sftp.test", "port": srv.Port, "user": "backup", "auth": "password", "password": sftpPassword, "host_key": srv.HostKey})
	res, err := g.call(admin(), "backups.target_test", obj{"id": saved.ID})
	if err != nil || !res.(TestOut).OK {
		t.Fatal(res, err)
	}
	if left, _ := filepath.Glob(filepath.Join(srv.Dir, "*")); len(left) != 1 || filepath.Base(left[0]) != ".serverdock-target" {
		t.Errorf("left: %q", left)
	}
	// The password is in no answer and not in the audit log.
	var audit string
	if err := g.st.R.QueryRow(`SELECT group_concat(args_json, '|') FROM audit_log`).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	shown, _ := json.Marshal([]any{saved, res, g.list()})
	if strings.Contains(audit+string(shown), sftpPassword) {
		t.Error("the SFTP password was returned or recorded")
	}
	for range probesPerMinute {
		_, err = g.call(admin(), "backups.target_probe_host", obj{"host": "sftp.test", "port": srv.Port})
	}
	if !errors.Is(err, actions.ErrRateLimited) {
		t.Error(err)
	}
	// A local folder that lost its marker says so.
	g.deps.Dirs = targets.Dirs{Data: t.TempDir()}
	l := g.must(obj{"kind": "local"})
	if res, err := g.call(admin(), "backups.target_test", obj{"id": l.ID}); err != nil || !res.(TestOut).OK {
		t.Fatal(res, err)
	}
	if err := os.Remove(filepath.Join(l.Dir, ".serverdock-target")); err != nil {
		t.Fatal(err)
	}
	res, err = g.call(admin(), "backups.target_test", obj{"id": l.ID})
	if err != nil || res.(TestOut).OK || !strings.Contains(res.(TestOut).Message, "Is the disk mounted") {
		t.Error(res, err)
	}
}

// The S3 target of an earlier version becomes target 1 at the first start that has the
// master key; until then nothing is lost and backups wait.
func TestFirstStartMovesTheOldTarget(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	sealed, err := g.deps.Box.Seal(legacyAAD, []byte(secretSentinel))
	if err != nil {
		t.Fatal(err)
	}
	g.exec(`INSERT INTO backup_target(id, endpoint, region, bucket, prefix, access_key, secret, path_style, allow_http, allow_private, updated_at)
		VALUES (1, 'https://s3.example.com', 'r', 'old-bucket', 'p/', 'AKID', ?, 1, 0, 1, '2026-11-01T00:00:00.000Z')`, sealed)
	g.exec(`INSERT INTO backups(service_id, service_ref, engine, kind, state, object_key, started_at) VALUES (1, 'shop/db', 'postgres', 'manual', 'verified', 'p/x', '2026-11-02T00:00:00.000Z')`)
	box := g.deps.Box
	g.deps.Box = nil
	if err := g.deps.firstStart(context.Background()); err != nil {
		t.Fatal(err)
	}
	if l := g.list(); l.Waiting != WaitingForKey || len(l.Targets) != 0 {
		t.Fatalf("%+v", l)
	}
	_, err = g.call(admin(), "backups.run", obj{"service": "shop/db"})
	refused(t, err, WaitingForKey)
	g.deps.Box = box
	_, err = g.set(s3In("new", "bkt", ""))
	refused(t, err, WaitingForKey)
	for range 2 { // and a second start changes nothing
		if err := g.deps.firstStart(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	l := g.list()
	if l.Waiting != "" || len(l.Targets) != 1 {
		t.Fatalf("%+v", l)
	}
	one := l.Targets[0]
	if one.ID != 1 || !one.Default || !one.StateArchives || one.Bucket != "old-bucket" || !one.PathStyle || !one.AllowPrivate || one.Copies != 1 {
		t.Fatalf("%+v", one)
	}
	tg, err := g.deps.targetOf(context.Background(), 1)
	if err != nil || tg.Args.S3.Get().SecretKey != secretSentinel || tg.PlaceSince != "2026-11-01T00:00:00.000Z" || tg.Args.Kind != agentops.TargetS3 {
		t.Fatal(tg.PlaceSince, err)
	}
	var old int
	g.st.R.QueryRow(`SELECT count(*) FROM backup_target`).Scan(&old)
	if old != 0 {
		t.Fatal("the old row is still there")
	}
}

// The next copy is expected to be as large as the last verified one (the S3 part size
// depends on it).
func TestBackupRunCarriesTheEstimate(t *testing.T) {
	g := newRig(t)
	g.database("postgres")
	g.target()
	g.manualBackup()
	g.exec(`UPDATE backups SET stored_bytes = ? WHERE state = 'verified'`, int64(stream.LargeFrom)+1)
	g.manualBackup()
	if n := len(g.ops.runs); n != 2 || g.ops.runs[0].Estimate != 0 || g.ops.runs[1].Estimate != stream.LargeFrom+1 {
		t.Fatalf("%d runs", n)
	}
}

// A request that is given up while its folder is set up does not leave an empty marker.
func TestMarkerOfACancelledRequest(t *testing.T) {
	g := newRig(t)
	g.deps.S3Dial = dialLoopback
	srv, err := sftptest.Start(&sftptest.Server{Dir: t.TempDir(), Password: sftpPassword,
		Delay: map[byte]time.Duration{3: time.Second}}) // the answer to "open"
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	one := g.must(obj{"kind": "sftp", "name": "N", "host": "sftp.test", "port": srv.Port, "user": "backup", "auth": "password", "password": sftpPassword, "host_key": srv.HostKey})
	read, err := g.deps.targetByID(context.Background(), one.ID)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_ = g.deps.ensurePlaced(ctx, &read) // storing it fails: the request is gone
	time.Sleep(time.Second)             // a server still opens what it was asked to
	got, err := os.ReadFile(filepath.Join(srv.Dir, ".serverdock-target"))
	if err != nil || len(strings.TrimSpace(string(got))) != 32 {
		t.Fatalf("%q %v", got, err)
	}
}
