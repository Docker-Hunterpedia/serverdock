package agentops

import (
	"context"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
)

// Without an estimate backup_run asks the database for its size; a query that fails only
// leaves it unknown.
func TestRawSizeBeforeTheFirstCopy(t *testing.T) {
	var deps *Deps
	r, _, args := backupRig(t, func(d *Deps) {
		deps = d
		d.OpenTarget = func(TargetArgs) (stream.Target, error) {
			return &memTarget{objects: map[string][]byte{}}, nil
		}
	})
	asked := false
	answer, code := "", 0
	r.fd.execReply = func(cmd []string) (string, int) {
		if cmd[0] == "size" {
			asked = true
			return answer, code
		}
		return "PGDMP dump", 0
	}
	args.Key, args.Dump.SizeCmd = "serverdock/shop-db/x.sdbk", []string{"size"}
	h := &handlers{Deps: *deps}
	for _, c := range []struct {
		out  string
		code int
		want int64
	}{{"171798691840\n", 0, 171798691840}, {"# Memory\r\nused_memory:1234\r\nused_memory_human:1K\r\n", 0, 1234}, {"psql: error", 2, 0}, {"", 0, 0}} {
		answer, code, asked = c.out, c.code, false
		if n, known := h.rawSize(context.Background(), args); n != c.want || known != (c.want > 0) {
			t.Errorf("%q: %d %v", c.out, n, known)
		}
		asked = false
		if _, err := r.cl.BackupRun(context.Background(), args); err != nil || !asked {
			t.Fatal("not asked, or the backup failed:", err)
		}
	}
	args.Estimate, asked = 5, false
	if _, err := r.cl.BackupRun(context.Background(), args); err != nil || asked {
		t.Fatal("with an estimate nothing is asked:", err)
	}
	if stream.SizeWarning(stream.MaxCopy) != "" || !strings.Contains(stream.SizeWarning(stream.MaxCopy+1), "160 GB") {
		t.Fatal("warning")
	}
}
