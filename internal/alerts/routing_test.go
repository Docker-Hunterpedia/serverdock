package alerts

// Plan 0038 C: which channels an alert and the daily digest go to.

import (
	"context"
	"slices"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/notify"
)

// routed records the channel of each send.
type routed struct {
	fakeSender
	to []string
}

func (r *routed) SendTo(ctx context.Context, c notify.Channel, m notify.Message) error {
	if err := r.fakeSender.SendTo(ctx, c, m); err != nil {
		return err
	}
	r.to = append(r.to, c.Name)
	return nil
}

func TestAlertsGoToTheirProjectsChannels(t *testing.T) {
	e, _, c, st := rig(t)
	seedService(t, st) // project shop (1), service api (1)
	ts := "2026-12-10T12:00:00.000Z"
	exec(t, st, `INSERT INTO projects(id, name, created_at) VALUES (2, 'blog', ?)`, ts)
	exec(t, st, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (2, 2, 'web', 'nginx:1', 'running', 60, 3, 'blue_green', 10, 10, ?, ?)`, ts, ts)
	chans := []notify.Channel{{ID: 1, Name: "all"}, {ID: 2, Name: "shop", Projects: []int64{1}}, {ID: 3, Name: "blog", Projects: []int64{2}}}
	f := &routed{fakeSender: fakeSender{chans: chans}}
	e.Sender = f
	send := func(a Alert, want ...string) {
		t.Helper()
		f.to = nil
		e.Raise(a)
		e.Wait()
		if !slices.Equal(f.to, want) {
			t.Fatalf("%s went to %v, want %v", a.Key, f.to, want)
		}
	}
	loud := Alert{Key: "deploy_failed:1", Kind: KindDeployFailed, Service: 1, Title: "Deploy failed", Detail: "x"}
	send(loud, "all", "shop")
	c.add(RemindAfter)
	send(loud, "all", "shop") // "Still happening" goes where the alert went
	send(Alert{Key: "high_cpu:2", Kind: KindHighCPU, Service: 2, Title: "High CPU"}, "all", "blog")
	send(Alert{Key: "disk_low:data", Kind: KindDiskLow, Title: "Disk"}, "all", "shop", "blog")
	send(Alert{Key: "cert:1", Kind: KindCertExpiring, Service: 1, Also: []int64{1, 2}, Title: "Certificate"}, "all", "shop", "blog")
	// A service that is gone: the channels for every alert, not other projects'.
	send(Alert{Key: "cert:2", Kind: KindCertExpiring, Also: []int64{99, 2}, Title: "One of the services is gone"}, "all", "blog")
	send(Alert{Key: "gone:9", Kind: KindUnhealthy, Also: []int64{99}, Title: "Gone"}, "all")
	f.chans = chans[1:] // none for every alert: nobody, never another project's channel (plan 0047 F1)
	send(Alert{Key: "gone:10", Kind: KindUnhealthy, Also: []int64{99}, Title: "Gone"})
	f.chans = chans
	if f.chans[1].Name != "shop" || len(f.chans) != 3 {
		t.Fatal("routing changed the sender's list")
	}

	// No channel for this project: recorded as no_channels, without a slot of the cap.
	f.chans = chans[2:]
	send(Alert{Key: "backup_failed:1", Kind: KindBackupFailed, Service: 1, Title: "Backup failed"})
	var state string
	if err := st.R.QueryRow(`SELECT send_state FROM alerts WHERE key = 'backup_failed:1'`).Scan(&state); err != nil || state != SendNoChannels {
		t.Fatalf("state %q %v", state, err)
	}
}

func TestDigestOnlyToChannelsForEverything(t *testing.T) {
	e, _, _, _ := rig(t)
	f := &routed{fakeSender: fakeSender{chans: []notify.Channel{{ID: 1, Name: "shop", Projects: []int64{1}}, {ID: 2, Name: "all"}}}}
	e.Sender = f
	res, err := e.SendDigest(context.Background(), notify.Message{Title: "digest"})
	if err != nil || res != DigestSent || !slices.Equal(f.to, []string{"all"}) {
		t.Fatalf("%v %v %v", res, err, f.to)
	}
	f.chans, f.to = f.chans[:1], nil
	if res, err := e.SendDigest(context.Background(), notify.Message{Title: "digest"}); err != nil || res != DigestNoChannels || f.to != nil {
		t.Fatalf("%v %v %v", res, err, f.to)
	}
}

// Plan 0047 F1: a channel names apps beside projects, and one whose lists name nothing any
// more (all deleted, or unreadable) is still a limited channel.
func TestAlertsGoToTheChannelsOfTheirApp(t *testing.T) {
	e, _, _, st := rig(t)
	seedService(t, st) // project shop (1), service api (1)
	ts := "2026-12-10T12:00:00.000Z"
	exec(t, st, `INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (2, 1, 'web', 'nginx:1', 'running', 60, 3, 'blue_green', 10, 10, ?, ?)`, ts, ts)
	chans := []notify.Channel{
		{ID: 1, Name: "app", Services: []int64{2}, Limited: true},
		{ID: 2, Name: "both", Projects: []int64{9}, Services: []int64{1}, Limited: true},
		{ID: 3, Name: "emptied", Limited: true}, // its apps or projects are all gone, or its list cannot be read
	}
	f := &routed{fakeSender: fakeSender{chans: chans}}
	e.Sender = f
	send := func(a Alert, want ...string) {
		t.Helper()
		f.to = nil
		e.Raise(a)
		e.Wait()
		if !slices.Equal(f.to, want) {
			t.Fatalf("%s went to %v, want %v", a.Key, f.to, want)
		}
	}
	send(Alert{Key: "high_cpu:2", Kind: KindHighCPU, Service: 2, Title: "High CPU"}, "app")
	send(Alert{Key: "deploy_failed:1", Kind: KindDeployFailed, Service: 1, Title: "Deploy failed"}, "both")
	// About the server: every channel, the emptied one too.
	send(Alert{Key: "disk_low:data", Kind: KindDiskLow, Title: "Disk"}, "app", "both", "emptied")
	// About an app that is gone: no limited channel, so it is shown as not sent.
	send(Alert{Key: "gone:9", Kind: KindUnhealthy, Also: []int64{99}, Title: "Gone"})
	var state string
	if err := st.R.QueryRow(`SELECT send_state FROM alerts WHERE key = 'gone:9'`).Scan(&state); err != nil || state != SendNoChannels {
		t.Fatalf("state %q %v", state, err)
	}
	// The list of image updates names apps of any project: no limited channel gets it.
	send(Alert{Key: "update_available", Kind: KindUpdateAvailable, Title: "Image updates available (1)", Detail: "shop/web"})
	f.chans = append([]notify.Channel{{ID: 4, Name: "all"}}, chans...)
	send(Alert{Key: "update_available", Kind: KindUpdateAvailable, Title: "Image updates available (2)", Detail: "shop/api, shop/web"}, "all")
	f.chans = chans
	// No digest goes to a channel limited to apps, or to an emptied one.
	f.to = nil
	if res, err := e.SendDigest(context.Background(), notify.Message{Title: "digest"}); err != nil || res != DigestNoChannels || f.to != nil {
		t.Fatalf("%v %v %v", res, err, f.to)
	}
}
