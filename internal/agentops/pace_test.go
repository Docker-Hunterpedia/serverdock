package agentops

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
)

type slowTarget struct{ memTarget }

type slowUpload struct{ stream.ObjectWriter }

func (u slowUpload) Write(p []byte) (int, error) {
	time.Sleep(20 * time.Millisecond)
	return u.ObjectWriter.Write(p)
}

func (s *slowTarget) NewUpload(ctx context.Context, key string) (stream.ObjectWriter, error) {
	up, err := s.memTarget.NewUpload(ctx, key)
	return slowUpload{up}, err
}

// A target that takes the copy too slowly is given up, with the reason.
func TestSlowUploadIsEnded(t *testing.T) {
	rate, window := minRate, paceWindow
	t.Cleanup(func() { minRate, paceWindow = rate, window })
	r, _, args := backupRig(t, func(d *Deps) {
		d.OpenTarget = func(TargetArgs) (stream.Target, error) {
			return &slowTarget{memTarget{objects: map[string][]byte{}}}, nil
		}
	})
	r.fd.execOut = []byte("PGDMP dump")
	args.Key = "serverdock/shop-db/x.sdbk"
	paceWindow = 10 * time.Millisecond
	if _, err := r.cl.BackupRun(context.Background(), args); err == nil || !strings.Contains(err.Error(), "64 KB per second") {
		t.Fatal(err)
	}
	minRate = 1
	if _, err := r.cl.BackupRun(context.Background(), args); err != nil {
		t.Fatal("fast enough:", err)
	}
}
