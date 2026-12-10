package main

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The S3 backup target's secret key (plan 0008) is an app secret (secretbox.AppColumns):
// with a lost master key, --forget-app-secrets must delete it like the other app
// secrets, or the reset cannot set up a new key and the server cannot start.
func TestForgetAppSecretsDeletesTheBackupTarget(t *testing.T) {
	a := seedAdmin(t)
	st, err := store.Open(context.Background(), a.data)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := os.ReadFile(secretbox.KeyPath(a.data))
	box, _ := secretbox.New(key)
	ct, _ := box.Seal("backup_target/secret", []byte("s3-secret-sentinel-0123456789"))
	if _, err := st.W.Exec(`INSERT INTO backup_target(id, endpoint, region, bucket, access_key, secret, updated_at)
		VALUES (1, 'https://s3.example.com', 'us-east-1', 'bkt', 'AKID', ?, '`+appTS+`')`, ct); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if err := os.Remove(secretbox.KeyPath(a.data)); err != nil {
		t.Fatal(err)
	}
	// Without the flag the reset is refused and nothing changes.
	if code, _, _ := runReset(t, a.data, "--yes"); code == 0 {
		t.Fatal("a reset without --forget-app-secrets went ahead with a lost key")
	}
	if dbCount(t, a.data, `SELECT count(*) FROM backup_target`) != 1 {
		t.Fatal("the refused reset changed the backup target")
	}
	code, out, errOut := runReset(t, a.data, "--yes", "--forget-app-secrets")
	if code != 0 {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	if strings.Contains(out+errOut, "s3-secret-sentinel") {
		t.Error("the secret was printed")
	}
	if !strings.Contains(out, "S3 backup target") {
		t.Errorf("the output does not name the backup target:\n%s", out)
	}
	if n := dbCount(t, a.data, `SELECT count(*) FROM backup_target`); n != 0 {
		t.Errorf("%d backup targets left", n)
	}
	if _, err := os.Stat(secretbox.KeyPath(a.data)); err != nil {
		t.Errorf("no new master key: %v", err)
	}
	// A second reset has nothing to forget and succeeds without the flag.
	if code, out, errOut := runReset(t, a.data, "--yes"); code != 0 {
		t.Fatalf("second reset: exit %d\n%s%s", code, out, errOut)
	}
}
