package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets/sftptest"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
)

// The state archives go to any target through the same interface (plan 0042 A1): upload,
// read back, record and prune over SFTP.
func TestOffsiteStateArchivesOverSFTP(t *testing.T) {
	srv, err := sftptest.Start(&sftptest.Server{Dir: t.TempDir(), Password: "state-password-canary"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	dial := func(ctx context.Context, n, a string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, n, a)
	}
	cfg := agentops.SFTPTarget{Host: srv.Host, Port: srv.Port, User: "backup", HostKey: srv.HostKey, Password: agentops.Hide("state-password-canary")}
	if cfg.Marker, err = targets.MarkSFTP(context.Background(), cfg, stream.DialFunc(dial)); err != nil {
		t.Fatal(err)
	}
	client, err := targets.NewSFTP(cfg, stream.DialFunc(dial))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	g := newOffRig(t)
	g.setStrength(strengthStrong)
	g.src.s3, g.src.info = client, backup.TargetInfo{Endpoint: "sftp://backup@nas:22/."}
	var names []string
	for range statebackup.Keep + 1 {
		names = append(names, g.archive(1<<20))
		if _, err := g.up(names[len(names)-1]); err != nil {
			t.Fatal(err)
		}
	}
	stored, _ := os.ReadDir(filepath.Join(srv.Dir, "serverdock-state"))
	if len(stored) != statebackup.Keep || len(g.remote()) != statebackup.Keep || stored[len(stored)-1].Name() != names[len(names)-1] {
		t.Fatalf("%d files, %d recorded", len(stored), len(g.remote()))
	}
	var b housekeeping.BackupStatusOut
	g.m.remoteStatus(context.Background(), &b, offKeyOnce())
	if b.LocalOnly || b.Remote.Location != "sftp://backup@nas:22/serverdock-state/" {
		t.Fatalf("%v %q", b.LocalOnly, b.Remote.Location)
	}
	// An address of this server is not off-site.
	g.src.info.ThisServer = true
	g.m.remoteStatus(context.Background(), &b, offKeyOnce())
	if !b.LocalOnly || !strings.HasPrefix(b.Remote.Location, "sftp://") {
		t.Fatal(b.LocalOnly)
	}
}
