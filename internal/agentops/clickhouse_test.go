package agentops

import (
	"context"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// A ClickHouse restore drops the database only after the whole file has arrived and is the
// one that was uploaded.
func TestClickHouseRestore(t *testing.T) {
	r, _, args := backupRig(t)
	ctx := context.Background()
	args.Dump = DumpSpec{Engine: "clickhouse", Cmd: []string{"bash", "-c", "tar"}, Env: []string{"CLICKHOUSE_PASSWORD=db-secret-value"}}
	r.fd.execOut = []byte("TAR BYTES " + strings.Repeat("x", 1000))
	res, err := r.cl.BackupRun(ctx, args)
	if err != nil {
		t.Fatal(err)
	}
	rs := args
	rs.Wrapped = ""
	rs.DumpBytes, rs.DumpSHA256, rs.RawBytes = res.DumpBytes, res.DumpSHA256, res.RawBytes
	rs.Dump.Cmd = []string{"bash", "-c", "DROP AND RESTORE"}
	// ran runs the restore with df answering free KiB, and lists what ran in the container.
	ran := func(a BackupArgs, freeKB string) ([]string, error) {
		r.fd.execs = nil
		r.fd.execOut = []byte("Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/vda 100 1 " + freeKB + " 1% /var/lib/clickhouse\n")
		_, err := r.cl.BackupRestore(ctx, a)
		var out []string
		for _, x := range r.fd.execs {
			out = append(out, x.Cmd[0])
		}
		return out, err
	}
	got, err := ran(rs, "10000000")
	if err != nil || strings.Join(got, " ") != "df install dd bash rm" {
		t.Fatal(got, err)
	}
	last := r.fd.execs[2].Cmd
	if strings.Join(last, " ") != "dd of=/var/lib/clickhouse/backups/sd-restore.tar status=none" {
		t.Fatal(last)
	}
	bad := rs
	bad.DumpSHA256 = strings.Repeat("0", 64)
	got, err = ran(bad, "10000000")
	if err == nil || strings.Contains(strings.Join(got, " "), "bash") {
		t.Fatal("the database was dropped for a file that is not the backup:", got, err)
	}
	if got[len(got)-1] != "rm" {
		t.Fatal("the file was left:", got)
	}
	// Room for the file but not for the restored data beside it: nothing is dropped.
	big := rs
	big.RawBytes = 1 << 30
	got, err = ran(big, "1835008") // 1.5 GiB and the spare
	if !IsCode(err, agent.CodeDiskFull) || strings.Join(got, " ") != "df" {
		t.Fatal("room for one copy only:", got, err)
	}
	got, err = ran(rs, "1000")
	if !IsCode(err, agent.CodeDiskFull) || strings.Join(got, " ") != "df" {
		t.Fatal(got, err)
	}
	if got, err = ran(rs, "-"); err == nil || strings.Join(got, " ") != "df" {
		t.Fatal("unknown free space:", got, err)
	}
}

func TestDFFree(t *testing.T) {
	for in, want := range map[string]int64{"h\n/dev/x 10 1 9 1% /": 9 << 10, "": -1, "h only": -1, "h\n/dev/x 10 1 -9 1% /": -1} {
		got, ok := dfFree(in)
		if ok != (want >= 0) || ok && got != want {
			t.Errorf("%q: %d %v", in, got, ok)
		}
	}
}

// Every engine that a restore test can have starts with its own password and can be asked
// whether it is ready.
func TestRestoreTestDBOfEveryEngine(t *testing.T) {
	pw := strings.Repeat("p", 32)
	for _, engine := range dbEngine {
		d := RestoreTestDB{Test: 1, Engine: engine, User: "app", DBName: "app", Password: pw}
		if err := d.check(); err != nil {
			t.Error(engine, err)
		}
		env, cmd := d.spec()
		if !strings.Contains(strings.Join(append(env, cmd...), " "), pw) {
			t.Error(engine, "starts without the password")
		}
		client := strings.Join(d.clientEnv(), " ")
		if !strings.Contains(client, pw) {
			t.Error(engine, "has no client environment of its own:", client)
		}
		a := BackupArgs{Service: 1, Key: "k", DataKey: "", Dump: DumpSpec{Engine: engine},
			Target: TargetArgs{Kind: TargetLocal, Local: &LocalTarget{Dir: "/b", Marker: "m"}}}
		if _, err := a.check(false); err == nil || !strings.Contains(err.Error(), "data key") {
			t.Error(engine, "is not known to the backup ops:", err)
		}
	}
}
