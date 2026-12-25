package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

// A volume copy opens a folder target with the folders the server was started with: the
// tracks' own view of the backup settings had none, so every folder was refused.
func TestVolumeCopyOpensAFolderTarget(t *testing.T) {
	st := storetest.Open(t)
	log := slog.New(slog.DiscardHandler)
	al, err := audit.New(st, log)
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	sched, err := jobs.NewScheduler(jobs.Config{Store: jobs.NewStore(st, time.Now), Now: time.Now, Run: func(context.Context, jobs.Job) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	dirs := targets.Dirs{Data: t.TempDir()}
	reg := actions.New(al, log)
	backup.Register(reg, &backup.Deps{DB: st, Box: box, Jobs: sched, Dirs: dirs, Log: log, Now: time.Now})
	admin := actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
	if _, err := reg.Invoke(context.Background(), admin, "backups.target_set", json.RawMessage(`{"kind":"local","name":"disk"}`), actions.Options{}); err != nil {
		t.Fatal(err)
	}
	place, err := openVolumeTarget(trackDeps{DB: st, Box: box, Log: log, Dirs: dirs})(context.Background(), 0, 0, func(int) {})
	if err != nil {
		t.Fatal(err)
	}
	defer place.Close()
	if _, err := place.Target.HeadObject(context.Background(), place.Prefix+"serverdock/probe"); err != nil {
		t.Fatal(err)
	}
}
