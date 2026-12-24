package agentops

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
)

// memTarget is a target of another kind than S3, as the server's function gives one. The real
// ones are tested in internal/backup/targets.
type memTarget struct {
	stream.Target
	objects map[string][]byte
}

type memUpload struct {
	bytes.Buffer
	m   *memTarget
	key string
}

func (u *memUpload) Close() error { u.m.objects[u.key] = u.Bytes(); return nil }
func (u *memUpload) Abort()       {}

func (m *memTarget) NewUpload(_ context.Context, key string) (stream.ObjectWriter, error) {
	return &memUpload{m: m, key: key}, nil
}

func (m *memTarget) GetObject(_ context.Context, key string) (io.ReadCloser, int64, error) {
	b, ok := m.objects[key]
	if !ok {
		return nil, 0, fs.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(b)), int64(len(b)), nil
}

func (m *memTarget) Close() {}

// The backup ops use whatever target the server's function opens, and the arguments carry
// the secret to the agent and nowhere else.
func TestBackupOpsOnOtherTargets(t *testing.T) {
	const password = "sftp-op-password-canary"
	mem := &memTarget{objects: map[string][]byte{}}
	var got TargetArgs
	r, _, args := backupRig(t, func(d *Deps) {
		d.OpenTarget = func(a TargetArgs) (stream.Target, error) { got = a; return mem, nil }
	})
	ctx := context.Background()
	args.Key = "serverdock/shop-db/x.sdbk"
	args.Target = TargetArgs{Kind: TargetSFTP, SFTP: &SFTPTarget{Host: "h.example", Port: 22, User: "backup", HostKey: "ssh-ed25519 AAAA", Password: Hide(password)}}
	dump := []byte(strings.Repeat("PGDMP custom format bytes ", 30000))
	r.fd.execOut = dump
	res, err := r.cl.BackupRun(ctx, args)
	if err != nil || got.SFTP.Password.Get() != password || len(mem.objects) != 1 {
		t.Fatal(err)
	}
	v := args
	v.Wrapped, v.Dump.Cmd, v.Dump.Env = "", nil, nil
	v.DumpBytes, v.DumpSHA256, v.RawBytes = res.DumpBytes, res.DumpSHA256, res.RawBytes
	if _, err := r.cl.BackupVerify(ctx, v); err != nil {
		t.Fatalf("verify: %v", err)
	}
	v.Key = "serverdock/shop-db/gone.sdbk"
	if _, err := r.cl.BackupVerify(ctx, v); !IsCode(err, agent.CodeNotFound) {
		t.Errorf("a missing copy: %v", err)
	}
	// Without the server's function the agent has only S3.
	r2, _, a2 := backupRig(t)
	a2.Target = args.Target
	if _, err := r2.cl.BackupRun(ctx, a2); !IsCode(err, agent.CodePolicy) {
		t.Error(err)
	}
}
