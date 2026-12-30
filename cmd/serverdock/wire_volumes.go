package main

import (
	"context"
	"errors"
	"net"

	"github.com/Docker-Hunterpedia/serverdock/internal/backup"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/volumes"
)

// wireVolumes is track B's (plan 0042): it sets VolumeJobs, Hooks.CommitSwitch,
// Hooks.Committed, and registers the volume actions.
func wireVolumes(t *tracks, d trackDeps) {
	runner := func() (*deploy.Runner, error) {
		if d.Runner != nil {
			if r := d.Runner(); r != nil {
				return r, nil
			}
		}
		return nil, errors.New("ServerDock is still starting")
	}
	v := &volumes.Deps{
		DB: d.DB, Box: d.Box, OpenWrapped: d.OpenWrapped, Ops: d.Ops, Jobs: d.Jobs, Refresh: d.Refresh,
		Instance: d.Instance, Log: d.Log, Alert: d.VolumeAlert, Loads: d.Loads,
		DockerFree: t.DockerFree,
		Open:       openVolumeTarget(d),
		Version:    (&backup.Deps{DB: d.DB, Box: d.Box, Ops: d.Ops, Log: d.Log}).VolumeVersion,
		Hold: func(ctx context.Context, service int64) (*deploy.AppHold, error) {
			r, err := runner()
			if err != nil {
				return nil, err
			}
			return r.HoldApp(ctx, service)
		},
		Running: func(ctx context.Context, service int64) (string, error) {
			r, err := runner()
			if err != nil {
				return "", err
			}
			return r.RunningCommand(ctx, service)
		},
		Answers: func(ctx context.Context, service int64) bool {
			r, err := runner()
			return err == nil && r.AppAnswers(ctx, service)
		},
		Server: func(ctx context.Context, service int64) (volumes.Ops, bool, func(), error) {
			r, err := runner()
			if err != nil {
				return nil, false, nil, err
			}
			s, err := r.VolumeServer(ctx, service)
			if err != nil || s == nil {
				return nil, false, nil, err
			}
			return s.Ops, s.Several, s.Release, nil
		},
		TryLock: func(service int64) (func(), bool) {
			if d.Locks == nil || d.Locks() == nil {
				return nil, false
			}
			return d.Locks().TryLock(service)
		},
		Lock: func(ctx context.Context, service int64) (func(), error) {
			if d.Locks == nil || d.Locks() == nil {
				return nil, errors.New("ServerDock is still starting")
			}
			return d.Locks().Lock(ctx, service)
		},
	}
	volumes.Register(d.Reg, v)
	t.Hooks.CommitSwitch, t.Hooks.Committed = v.CommitSwitch, v.Committed
	t.VolumeJobs, t.SetInvoker = v.Run, v.SetInvoker
	t.VolumeStart, t.VolumeSettle = v.EnsureSchedules, v.SettleInterrupted
	t.LoadTarget, t.AnalyzeFiles = v.LoadTarget, v.Analyze
}

// openVolumeTarget opens a saved backup target with a dialer that counts what the connection
// accepted: that is a copy's progress (one part of an upload can take minutes).
func openVolumeTarget(d trackDeps) func(context.Context, int64, int64, func(int)) (volumes.Place, error) {
	return func(ctx context.Context, id, estimate int64, sent func(int)) (volumes.Place, error) {
		bd := &backup.Deps{DB: d.DB, Box: d.Box, Log: d.Log, Dirs: d.Dirs}
		if d.S3Dial != nil {
			bd.S3Dial = func(private bool) stream.DialFunc {
				dial := d.S3Dial(private)
				return func(ctx context.Context, network, addr string) (net.Conn, error) {
					c, err := dial(ctx, network, addr)
					if err != nil {
						return nil, err
					}
					return sentConn{c, sent}, nil
				}
			}
		}
		o, tid, err := bd.OpenTarget(ctx, id, estimate)
		if err != nil {
			return volumes.Place{}, err
		}
		return volumes.Place{Target: o.Target, ID: tid, Prefix: o.Info.Prefix, Scrub: o.Scrub}, nil
	}
}

type sentConn struct {
	net.Conn
	sent func(int)
}

func (c sentConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.sent(n)
	return n, err
}
