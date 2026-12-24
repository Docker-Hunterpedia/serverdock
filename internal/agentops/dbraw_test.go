package agentops

// While database access is open, no container made with raw sockets is started (plan
// 0043, D), on the two paths that start one outside a deploy.

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestATaskWithRawSocketsIsNotStartedWhileADatabaseIsOpen(t *testing.T) {
	r := newRig(t, func(d *Deps) {
		d.DatabaseAccess = func(context.Context) (bool, error) { return true, nil }
	})
	c := r.fd.add(&fakeContainer{Name: "sd-shop-web-t9", Labels: ours(nil)})
	h := &handlers{Deps: r.deps}
	if _, err := h.beginTask(t.Context(), "task_begin", c.ID); err == nil || !strings.Contains(err.Error(), "raw sockets") {
		t.Fatal(err)
	}
	r.fd.mu.Lock()
	defer r.fd.mu.Unlock()
	if slices.ContainsFunc(r.fd.calls, func(s string) bool { return strings.Contains(s, "start") }) || r.fd.find(c.ID) != nil {
		t.Fatal("started, or left behind:", r.fd.calls)
	}
}

// A Redis restore stops the database and starts it again: it is refused before the stop.
func TestARedisRestoreOfAContainerWithRawSocketsIsRefusedBeforeTheStop(t *testing.T) {
	r, _, args := backupRig(t, func(d *Deps) {
		d.DatabaseAccess = func(context.Context) (bool, error) { return true, nil }
	})
	args.Dump = DumpSpec{Engine: "redis", Cmd: []string{"redis-cli", "--rdb", "/data/x"}}
	r.fd.execOut = []byte(strings.Repeat("REDIS0011 bytes ", 100))
	res, err := r.cl.BackupRun(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	args.Wrapped, args.Dump.Cmd = "", nil
	args.DumpBytes, args.DumpSHA256, args.RawBytes = res.DumpBytes, res.DumpSHA256, res.RawBytes
	if _, err := r.cl.BackupRestore(t.Context(), args); err == nil || !strings.Contains(err.Error(), "raw sockets") {
		t.Fatal(err)
	}
	r.fd.mu.Lock()
	defer r.fd.mu.Unlock()
	if slices.ContainsFunc(r.fd.calls, func(s string) bool { return strings.Contains(s, "stop") }) || len(r.fd.archives) != 0 {
		t.Fatal("stopped:", r.fd.calls)
	}
}
