package volumes

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

func (g *rig) restoreJob() int64 {
	g.t.Helper()
	return g.must(admin(), "volumes.restore", map[string]any{"service": svc, "backup": g.copies()[0].ID}).(QueuedOut).Job
}

func (g *rig) restored() *rig {
	g.t.Helper()
	g.target()
	if err := g.copyNow("stop"); err != nil {
		g.t.Fatal(err)
	}
	return g
}

func TestRestoreAnswerSaysWhenTheDiskIsChecked(t *testing.T) {
	g := newRig(t).restored()
	out := g.must(admin(), "volumes.restore", map[string]any{"service": svc, "backup": g.copies()[0].ID}).(QueuedOut)
	if !strings.Contains(out.Status, "free disk space") {
		t.Fatal(out.Status)
	}
}

// The agent reads the volume back after the last byte was sent: that is not a stall.
func TestALongReadBackByTheAgentIsNotAStall(t *testing.T) {
	g := newRig(t).restored()
	g.d.stall, g.agent.inWait = 100*time.Millisecond, 500*time.Millisecond
	if err := g.run(g.restoreJob()); err != nil {
		t.Fatal(err)
	}
}

func TestAReadThatStandsStillEndsTheCopyAndTheRestore(t *testing.T) {
	g := newRig(t).restored()
	g.d.stall = 100 * time.Millisecond
	g.hangGets.Store(true)
	if err := g.run(g.restoreJob()); err == nil || !strings.Contains(err.Error(), "no progress") {
		t.Fatal(err)
	}
	if err := g.copyNow("stop"); err == nil || !strings.Contains(err.Error(), "read back: no progress") {
		t.Fatal(err)
	}
}

func TestRetentionKeepsTheCopyOfAQueuedRestore(t *testing.T) {
	g := newRig(t).restored()
	first := g.copies()[0].ID
	g.restoreJob() // queued, not run
	for range 2 {
		if err := g.copyNow("live"); err != nil {
			t.Fatal(err)
		}
	}
	g.d.prune(context.Background(), 1, "data", 1)
	for _, b := range g.copies() {
		if b.ID == first && b.State != "verified" {
			t.Fatal("the copy a queued restore names is ", b.State)
		}
	}
}

func TestAKeepRaisedDuringACopyHolds(t *testing.T) {
	g := newRig(t)
	g.target()
	g.schedule(map[string]any{"mode": "live", "keep": 1})
	if err := g.copyNow("live"); err != nil {
		t.Fatal(err)
	}
	g.agent.res = func(*agentops.VolumeStreamResult) {
		if _, err := g.d.DB.W.Exec(`UPDATE volume_schedules SET keep = 5`); err != nil {
			t.Fatal(err)
		}
	}
	if err := g.copyNow("live"); err != nil {
		t.Fatal(err)
	}
	if got := g.states(); len(got) != 2 || got[0] != "verified" || got[1] != "verified" {
		t.Fatal(got)
	}
}

// A row that stayed filling because its outcome could not be written refuses no later restore.
func TestAFillingRowWithoutAJobIsSettled(t *testing.T) {
	g := newRig(t).restored()
	g.spare("filling", "restore", "0a1b2c3d")
	if err := g.run(g.restoreJob()); err != nil {
		t.Fatal(err)
	}
	if got := g.rows(`SELECT state x FROM spare_volumes`); got != "ready" || len(g.agent.removed) != 1 {
		t.Fatal(got, g.agent.removed)
	}
}

func TestAFailedCopySaysThatTheAppIsDown(t *testing.T) {
	g := newRig(t)
	down := errors.New("the app did not answer after it was started again")
	err := g.d.andDown(context.Background(), jobPayload{Service: 1, Volume: "data"}, &said{msg: "the upload made no progress", limit: true}, down)
	var s *said
	if !errors.As(err, &s) || !s.limit || s.msg != "the upload made no progress" || s.down != down.Error() {
		t.Fatal(err)
	}
}

// Screens get the app's state in its own field, not as a part of the error's text.
func TestAppDownIsItsOwnField(t *testing.T) {
	g := newRig(t)
	g.target()
	if err := g.copyNow("stop"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.d.DB.W.Exec(`UPDATE volume_backups SET state = 'failed', error = ?`, errorColumn("no progress", "the app did not answer")); err != nil {
		t.Fatal(err)
	}
	last := func() *BackupOut {
		return g.must(admin(), "volumes.list", map[string]any{"service": svc}).(ListOut).Volumes[0].LastBackup
	}
	up := false
	g.d.Answers = func(context.Context, int64) bool { return up }
	for _, b := range []BackupOut{g.copies()[0], *last()} {
		if b.Error != "no progress" || b.AppDown != "the app did not answer" {
			t.Fatalf("%+v", b)
		}
	}
	// It is kept until the app answers again, and then gone for good.
	up = true
	if b := g.copies()[0]; b.Error != "no progress" || b.AppDown != "" {
		t.Fatalf("%+v", b)
	}
	up = false
	if b := last(); b.AppDown != "" || b.Error != "no progress" {
		t.Fatalf("%+v", b)
	}
}

func TestAKeptVolumeHasTheSizeOfItsLastCopy(t *testing.T) {
	g := newRig(t).restored()
	g.spare("kept", "restore", "0a1b2c3d")
	spare := func() SpareOut {
		return g.must(admin(), "volumes.list", map[string]any{"service": svc}).(ListOut).Volumes[0].Spares[0]
	}
	if s := spare(); s.SizeBytes != 0 || s.SizeAt != "" {
		t.Fatal("a size that nothing measured: ", s)
	}
	if _, err := g.d.DB.W.Exec(`UPDATE volume_backups SET part = '0a1b2c3d'`); err != nil {
		t.Fatal(err)
	}
	if s := spare(); s.SizeBytes != 10 || s.SizeAt == "" {
		t.Fatal(s)
	}
}

// A kill during the read-back leaves a complete object that no row will ever count.
func TestSettleInterruptedDeletesTheObject(t *testing.T) {
	g := newRig(t).restored()
	if _, err := g.d.DB.W.Exec(`UPDATE volume_backups SET state = 'failed', error = 'interrupted by restart', finished_at = ?`, g.now.UTC().Format(timeLayout)); err != nil {
		t.Fatal(err)
	}
	g.d.SettleInterrupted(context.Background(), g.now.Add(-time.Hour))
	if keys := g.bucket.Keys(); len(keys) != 0 {
		t.Fatal(keys)
	}
}

func TestAnOverdueStopCopyWaitsForItsNextTime(t *testing.T) {
	for mode, moved := range map[string]bool{"stop": true, "live": false} {
		g := newRig(t)
		g.target()
		g.schedule(map[string]any{"mode": mode})
		next := func() time.Time {
			at, ok, err := g.sched.Store().QueuedScheduledVolumeBackup(context.Background(), 1, "data")
			if err != nil || !ok {
				t.Fatal(ok, err)
			}
			return at
		}
		was := next()
		g.now = was.Add(9 * time.Hour) // ServerDock was off over the slot
		if err := g.d.EnsureSchedules(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := next(); moved != got.After(g.now) || !moved && !got.Equal(was) {
			t.Fatal(mode, was, got, jobs.KindVolumeBackupScheduled)
		}
	}
}

// Copies from a token never delete the others: they are counted by themselves.
func TestATokensCopiesNeverPushOutOthers(t *testing.T) {
	g := newRig(t)
	g.target()
	g.schedule(map[string]any{"mode": "live", "keep": 2, "schedule": "@daily"})
	for range 2 {
		if err := g.copyNow("live"); err != nil {
			t.Fatal(err)
		}
	}
	token := actions.TokenActor("9", actions.RoleAdmin, actions.ScopeAdmin)
	in := map[string]any{"service": svc, "volume": "data", "mode": "live"}
	for range 3 {
		g.now = g.now.Add(11 * time.Minute)
		if err := g.run(g.must(token, "volumes.backup", in).(QueuedOut).Job); err != nil {
			t.Fatal(err)
		}
	}
	verified := map[string]int{}
	for _, b := range g.copies() {
		if b.State == "verified" {
			verified[b.Kind]++
		}
	}
	if verified["manual"] != 2 || verified["token"] != 2 {
		t.Fatal(verified)
	}
}

func TestFileNamesOnlyForASignedInAdministrator(t *testing.T) {
	g := newRig(t)
	g.target()
	g.agent.res = func(r *agentops.VolumeStreamResult) {
		r.Changed, r.ChangedNames = 2, []string{"salaries.db", "wal"}
	}
	if err := g.copyNow("live"); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		actor actions.Actor
		names bool
	}{
		"admin":       {admin(), true},
		"read token":  {actions.TokenActor("9", actions.RoleAdmin, actions.ScopeRead), false},
		"admin token": {actions.TokenActor("9", actions.RoleAdmin, actions.ScopeAdmin), false},
	} {
		list := g.must(c.actor, "volumes.list", map[string]any{"service": svc}).(ListOut).Volumes[0].LastBackup
		backups := g.must(c.actor, "volumes.backups", map[string]any{"service": svc, "volume": "data"}).(BackupsOut).Backups[0]
		for _, got := range []BackupOut{*list, backups} {
			if got.ChangedFiles != 2 || (len(got.ChangedNames) == 2) != c.names || !c.names && got.ChangedNames != nil {
				t.Error(name, got.ChangedFiles, got.ChangedNames)
			}
		}
	}
}

// removing is an agent that lets a switch be tried while it removes a volume.
type removing struct {
	Ops
	during func()
}

func (r removing) VolumeRemove(ctx context.Context, name string, service int64) error {
	r.during()
	return r.Ops.VolumeRemove(ctx, name, service)
}

func TestNoSwitchGoesToAVolumeThatIsBeingRemoved(t *testing.T) {
	g := newRig(t)
	g.live()
	id := g.spare("kept", "restore", "0a1b2c3d")
	var switched error
	g.d.Ops = removing{Ops: g.d.Ops, during: func() {
		_, switched = g.confirm("volumes.switch", map[string]any{"service": svc, "volume": "data", "to": id})
	}}
	if _, err := g.confirm("volumes.remove_kept", map[string]any{"service": svc, "spare": id}); err != nil {
		t.Fatal(err)
	}
	if switched == nil {
		t.Fatal("a switch to a volume that was being removed was queued")
	}
}

// A copy, a restore or the running switch holds the service's lock: the deletion is refused at
// once, never done hours after it was confirmed.
func TestRemoveKeptNeverWaitsForTheLock(t *testing.T) {
	g := newRig(t)
	id := g.spare("kept", "restore", "0a1b2c3d")
	unlock, err := g.d.Lock(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	unlock = sync.OnceFunc(unlock)
	defer unlock()
	done := make(chan error, 1)
	go func() {
		_, err := g.confirm("volumes.remove_kept", map[string]any{"service": svc, "spare": id})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "is running") || len(g.agent.removed) != 0 {
			t.Fatal(err, g.agent.removed)
		}
	case <-time.After(5 * time.Second):
		t.Error("remove_kept waited for the lock")
		unlock()
		<-done
	}
}

// atOnce sends n calls together and counts the accepted ones.
func atOnce(n int, call func() error) (accepted int) {
	var wg sync.WaitGroup
	var mu sync.Mutex
	start := make(chan struct{})
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if call() == nil {
				mu.Lock()
				accepted++
				mu.Unlock()
			}
		}()
	}
	close(start)
	wg.Wait()
	return accepted
}

func TestCallsSentAtOnceQueueOneCopy(t *testing.T) {
	for _, mode := range []string{"stop", "live"} {
		g := newRig(t)
		g.target()
		g.schedule(map[string]any{"mode": mode})
		token := actions.TokenActor("9", actions.RoleAdmin, actions.ScopeAdmin)
		n := atOnce(24, func() error {
			_, err := g.call(token, "volumes.backup", map[string]any{"service": svc, "volume": "data", "mode": mode})
			return err
		})
		if n != 1 {
			t.Error(mode, n, "copies were accepted")
		}
	}
}

// Every attempt of a token with Stop counts, a failed one too; a person's copy does not.
func TestATokensStopCopyIsOneAttemptInSixHours(t *testing.T) {
	g := newRig(t)
	g.target()
	g.schedule(nil)
	if err := g.copyNow("stop"); err != nil {
		t.Fatal(err)
	}
	token := actions.TokenActor("9", actions.RoleAdmin, actions.ScopeAdmin)
	in := map[string]any{"service": svc, "volume": "data", "mode": "stop"}
	g.agent.err = errors.New("no")
	if err := g.run(g.must(token, "volumes.backup", in).(QueuedOut).Job); err == nil {
		t.Fatal("the copy did not fail")
	}
	if _, err := g.call(token, "volumes.backup", in); err == nil || !strings.Contains(err.Error(), "once in 6 hours") {
		t.Fatal(err)
	}
}

// Why a restore did not happen is in volumes.list, without what Docker says about files.
func TestVolumesListSaysWhyTheLastRestoreFailed(t *testing.T) {
	g := newRig(t).restored()
	reader := actions.TokenActor("r", actions.RoleAdmin, actions.ScopeRead)
	last := func() *RestoreOut {
		return g.must(reader, "volumes.list", map[string]any{"service": svc}).(ListOut).Volumes[0].LastRestore
	}
	if r := last(); r != nil {
		t.Fatal("a restore that never was: ", r)
	}
	job := g.restoreJob()
	if r := last(); r.State != "waiting" || r.Backup != g.copies()[0].ID || r.QueuedAt == "" {
		t.Fatalf("%+v", r)
	}
	fail := func(job int64, code, msg string) *RestoreOut {
		g.agent.inErr = &agent.OpError{Code: code, Msg: msg}
		err := g.run(job)
		if err == nil {
			t.Fatal("the restore did not fail")
		}
		// What the scheduler records.
		if _, e := g.d.DB.W.Exec(`UPDATE jobs SET state = 'failed', error = ? WHERE id = ?`, err.Error(), job); e != nil {
			t.Fatal(e)
		}
		return last()
	}
	const full = "not enough free disk space: the restore needs 9 MB and 1 MB are free"
	if r := fail(job, agent.CodeDiskFull, full); r.State != "failed" || r.Reason != full || r.Spare != 0 {
		t.Fatalf("%+v", r)
	}
	if r := fail(g.restoreJob(), agent.CodeDocker, "cannot write /data/customers.csv"); strings.Contains(r.Reason, "customers") || !strings.Contains(r.Reason, "Docker") {
		t.Fatalf("%+v", r)
	}
	g.agent.inErr = nil
	if err := g.run(g.restoreJob()); err != nil {
		t.Fatal(err)
	}
	if r := last(); r.State != "done" || r.Spare == 0 || r.Reason != "" {
		t.Fatalf("%+v", r)
	}
}

// A live copy after a Stop copy that left the app down does not take the warning away.
func TestAVolumeKeepsAppDownAfterALaterCopy(t *testing.T) {
	g := newRig(t)
	g.target()
	if err := g.copyNow("stop"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.d.DB.W.Exec(`UPDATE volume_backups SET error = ?`, errorColumn("", "the app did not answer")); err != nil {
		t.Fatal(err)
	}
	up := false
	g.d.Answers = func(context.Context, int64) bool { return up }
	if err := g.copyNow("live"); err != nil {
		t.Fatal(err)
	}
	volume := func() VolumeOut {
		return g.must(admin(), "volumes.list", map[string]any{"service": svc}).(ListOut).Volumes[0]
	}
	if v := volume(); v.AppDown != "the app did not answer" || v.LastBackup.AppDown != "" {
		t.Fatalf("%q %+v", v.AppDown, v.LastBackup)
	}
	up = true
	if v := volume(); v.AppDown != "" {
		t.Fatal(v.AppDown)
	}
}

// tokenCopy is one copy that a token asked for, ten minutes after the one before.
func (g *rig) tokenCopy() error {
	g.t.Helper()
	g.now = g.now.Add(11 * time.Minute)
	token := actions.TokenActor("9", actions.RoleAdmin, actions.ScopeAdmin)
	return g.run(g.must(token, "volumes.backup", map[string]any{"service": svc, "volume": "data", "mode": "live"}).(QueuedOut).Job)
}

func (g *rig) count(where string) (n int) {
	g.t.Helper()
	if err := g.d.DB.R.QueryRow(`SELECT count(*) FROM volume_backups WHERE state = 'verified' AND ` + where).Scan(&n); err != nil {
		g.t.Fatal(err)
	}
	return n
}

// filesOf is a volume of n files.
func filesOf(n int) map[string]string {
	m := map[string]string{}
	for i := range n {
		m[fmt.Sprintf("f%02d", i)] = "0123456789"
	}
	return m
}

func TestTokenCopiesDoNotPileUpWhileAWarningIsOpen(t *testing.T) {
	g := newRig(t)
	g.target()
	g.schedule(map[string]any{"mode": "live", "keep": 2})
	for _, n := range []int{20, 2} { // the second is much smaller
		g.agent.files = filesOf(n)
		if err := g.copyNow("live"); err != nil {
			t.Fatal(err)
		}
	}
	for range 6 {
		if err := g.tokenCopy(); err != nil {
			t.Fatal(err)
		}
	}
	if tok, rest := g.count(`kind = 'token'`), g.count(`kind <> 'token'`); tok != 2 || rest != 2 {
		t.Fatal(tok, "token copies,", rest, "others")
	}
}

func TestShrinkingTokenCopiesDoNotHideTheWarning(t *testing.T) {
	g := newRig(t)
	g.target()
	g.schedule(map[string]any{"mode": "live", "keep": 2})
	g.agent.files = filesOf(20)
	for range 2 {
		if err := g.copyNow("live"); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []int{12, 8} {
		g.agent.files = filesOf(n)
		if err := g.tokenCopy(); err != nil {
			t.Fatal(err)
		}
	}
	g.agent.files = filesOf(5)
	for range 2 {
		if err := g.copyNow("live"); err != nil {
			t.Fatal(err)
		}
	}
	if c := g.copies()[0]; c.Warning == "" {
		t.Fatalf("the copy was not warned: %+v", c)
	}
	if n := g.count(`kind <> 'token' AND entries > 15`); n != 2 {
		t.Fatal(n, "full copies are left")
	}
}

func TestALimitHitByATokensCopyDoesNotPauseTheSchedule(t *testing.T) {
	g := newRig(t)
	g.target()
	g.schedule(map[string]any{"mode": "live"})
	g.agent.err = &agent.OpError{Code: agent.CodeTimeout, Msg: "the copy took longer than its limit"}
	if err := g.tokenCopy(); err == nil || strings.Contains(err.Error(), "paused") {
		t.Fatal(err)
	}
	v := g.must(admin(), "volumes.list", map[string]any{"service": svc}).(ListOut).Volumes[0]
	if v.Paused != "" || v.NextRun == "" {
		t.Fatalf("%+v", v)
	}
}

// A token's copy that took long says nothing about the schedule's next one.
func TestATokensSlowCopyDoesNotPauseTheSchedule(t *testing.T) {
	g := newRig(t)
	g.target()
	g.schedule(map[string]any{"mode": "stop", "max_minutes": 5})
	token := actions.TokenActor("9", actions.RoleAdmin, actions.ScopeAdmin)
	if err := g.run(g.must(token, "volumes.backup", map[string]any{"service": svc, "volume": "data", "mode": "stop"}).(QueuedOut).Job); err != nil {
		t.Fatal(err)
	}
	slow := func(kind string) {
		if _, err := g.d.DB.W.Exec(`UPDATE volume_backups SET copy_ms = ? WHERE kind = ?`, 6*60*1000, kind); err != nil {
			t.Fatal(err)
		}
	}
	slow("token")
	if err := g.copyNow("stop"); err != nil {
		t.Fatal(err)
	}
	slow("manual")
	if err := g.copyNow("stop"); err == nil || !strings.Contains(err.Error(), "the last copy took 6 minutes") {
		t.Fatal(err)
	}
}

func TestAPersonIsNotRefusedForATokensWaitingCopy(t *testing.T) {
	g := newRig(t)
	g.target()
	g.schedule(map[string]any{"mode": "live"})
	token := actions.TokenActor("9", actions.RoleAdmin, actions.ScopeAdmin)
	in := map[string]any{"service": svc, "volume": "data", "mode": "live"}
	job := g.must(token, "volumes.backup", in).(QueuedOut).Job
	person := g.must(admin(), "volumes.backup", in).(QueuedOut).Job
	if _, err := g.d.DB.W.Exec(`UPDATE jobs SET state = 'cancelled' WHERE id = ?`, person); err != nil {
		t.Fatal(err)
	}
	if _, err := g.d.DB.W.Exec(`UPDATE jobs SET state = 'running' WHERE id = ?`, job); err != nil {
		t.Fatal(err)
	}
	if _, err := g.call(admin(), "volumes.backup", in); err == nil || !strings.Contains(err.Error(), "API token asked for is running") {
		t.Fatal(err)
	}
}

func TestATokensCopiesAreTenMinutesApart(t *testing.T) {
	g := newRig(t)
	g.target()
	g.schedule(map[string]any{"mode": "live"})
	g.agent.err = errors.New("no")
	if err := g.tokenCopy(); err == nil {
		t.Fatal("the copy did not fail")
	}
	g.agent.err = nil
	g.now = g.now.Add(8 * time.Minute)
	token := actions.TokenActor("9", actions.RoleAdmin, actions.ScopeAdmin)
	in := map[string]any{"service": svc, "volume": "data", "mode": "live"}
	if _, err := g.call(token, "volumes.backup", in); err == nil || !strings.Contains(err.Error(), "once in 10 minutes") {
		t.Fatal(err)
	}
	if err := g.tokenCopy(); err != nil {
		t.Fatal(err)
	}
}
