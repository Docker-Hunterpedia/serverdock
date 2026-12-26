//go:build integration

package backup

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// An S3 backup made before a master key re-key still opens afterwards: the wrapped data key of the
// object carries the id of the key that sealed it, and the server's OpenWrapped (secretbox.OpenBackup)
// opens it with the retired key. Without that file it fails with ErrWrongKey, never with a wrong
// key's garbage. Release blocker for plan 0033 (it runs in the CI integration-packages job).
func TestOldS3BackupRestoresAfterRekey(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	meta := secretbox.SQLMeta{R: st.R, W: st.W}
	oldBox, _, err := secretbox.LoadOrCreate(ctx, dir, meta, nil)
	if err != nil {
		t.Fatal(err)
	}
	const objectKey = "serverdock/shop-db/20261201T000000Z.sdbk"
	dataKey := bytes.Repeat([]byte{0x42}, 32)
	wrapped, err := oldBox.Seal("backups/"+objectKey, dataKey) // what a backup run stores in the object's header
	if err != nil {
		t.Fatal(err)
	}

	if _, err := secretbox.Rekey(ctx, secretbox.RekeyConfig{DataDir: dir, DB: st.W, Snapshot: st.Snapshot}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(secretbox.KeyPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	curBox, err := secretbox.New(raw)
	if err != nil {
		t.Fatal(err)
	}
	if curBox.KeyID() == oldBox.KeyID() {
		t.Fatal("the key did not change")
	}
	// The wiring of the server: Deps.OpenWrapped = secretbox.OpenBackup over the current key.
	d := &Deps{OpenWrapped: func(aad string, ct []byte) ([]byte, error) { return secretbox.OpenBackup(dir, curBox, aad, ct) }}
	got, err := d.OpenWrapped("backups/"+objectKey, wrapped)
	if err != nil || !bytes.Equal(got, dataKey) {
		t.Fatalf("the old backup's data key did not open after the re-key: %v", err)
	}
	// A backup made after the re-key opens with the current key.
	fresh, _ := curBox.Seal("backups/"+objectKey, dataKey)
	if got, err := d.OpenWrapped("backups/"+objectKey, fresh); err != nil || !bytes.Equal(got, dataKey) {
		t.Fatalf("a new backup: %v", err)
	}
	// Without the retired file the old backup cannot be opened, and says why.
	p, _ := secretbox.RetiredPath(dir, oldBox.KeyID())
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if _, err := d.OpenWrapped("backups/"+objectKey, wrapped); !errors.Is(err, secretbox.ErrWrongKey) {
		t.Fatalf("without the retired key: %v", err)
	}
}
