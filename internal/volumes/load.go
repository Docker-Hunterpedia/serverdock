package volumes

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/loadfile"
	"github.com/Docker-Hunterpedia/serverdock/internal/loads"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Loading an archive of files into a volume (plan 0057, D5): a restore with another source. The
// files go into a new volume beside the app's own, and volumes.switch puts it in use.

// spareLoad is the reason of a volume a load filled.
const spareLoad = "load"

// The choices of the owner.
const (
	ownerVolume  = "volume"
	ownerArchive = "archive"
)

// LoadIn is the input of volumes.load.
type LoadIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
	Upload  string `json:"upload" doc:"the id of an archive that was uploaded and checked (loads.begin)"`
	// StripTop leaves out the one folder that holds everything.
	StripTop bool   `json:"strip_top,omitempty" doc:"leave out the single folder that holds everything"`
	Owner    string `json:"owner,omitempty" doc:"volume: every file gets the owner the volume's files have now; archive (default): as the archive says"`
}

// Validate implements actions.Validator.
func (in LoadIn) Validate() error {
	if in.Upload == "" || len(in.Upload) > 32 {
		return errors.New("upload is an upload's id")
	}
	if in.Owner != "" && in.Owner != ownerVolume && in.Owner != ownerArchive {
		return errors.New("owner is volume or archive")
	}
	return ServiceIn{in.Service}.Validate()
}

type loadJob struct {
	Service  int64  `json:"service"`
	Volume   string `json:"volume"`
	Load     string `json:"load"`
	StripTop string `json:"strip_top,omitempty"`
	Owner    bool   `json:"owner,omitempty"`
	UID      int    `json:"uid,omitempty"`
	GID      int    `json:"gid,omitempty"`
}

// LoadTarget says whether files can be loaded into a volume of a service (loads.begin).
func (d *Deps) LoadTarget(ctx context.Context, service int64, name string) error {
	v, err := d.load(ctx, d.DB.R, service, name)
	if err != nil {
		return err
	}
	if v.engine != "" {
		return actions.Conflict("this volume holds a managed database's files: load a dump instead")
	}
	return nil
}

// loadable is what has to hold when a load into a volume is asked for and again when it runs.
func (d *Deps) loadable(ctx context.Context, service int64, name string) (volume, error) {
	if err := d.LoadTarget(ctx, service, name); err != nil {
		return volume{}, err
	}
	v, err := d.load(ctx, d.DB.R, service, name)
	if err != nil {
		return v, err
	}
	if err := d.settleDeadRestores(ctx, service); err != nil {
		return v, err
	}
	var waiting int
	if err := d.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM spare_volumes WHERE service_id = ? AND volume = ? AND reason IN ('restore', 'load') AND state IN ('filling', 'ready')`, service, name).Scan(&waiting); err != nil {
		return v, err
	}
	if waiting > 0 {
		return v, actions.Conflict("a restored or loaded copy of this volume waits already: switch to it or remove it first")
	}
	return v, nil
}

func parseOwner(s string) (uid, gid int, ok bool) {
	n, err := fmt.Sscanf(s, "%d:%d", &uid, &gid)
	return uid, gid, err == nil && n == 2 && uid >= 0 && gid >= 0
}

func (d *Deps) queueLoad(ctx context.Context, a actions.Call, in LoadIn) (QueuedOut, error) {
	if d.Loads == nil {
		return QueuedOut{}, actions.Unavailable("loading files is not available on this server")
	}
	id, err := d.serviceID(ctx, in.Service)
	if err != nil {
		return QueuedOut{}, err
	}
	owner := loads.Owner{User: a.Actor.ID(), Session: a.Actor.SessionID()}
	l, err := d.Loads.Owned(ctx, owner, in.Upload)
	if errors.Is(err, loads.ErrNotFound) || err == nil && (l.Service != id || l.Kind != loads.Volume) {
		return QueuedOut{}, actions.NotFound("no such upload for %s", in.Service)
	}
	if err != nil {
		return QueuedOut{}, err
	}
	if l.State != loads.Ready {
		return QueuedOut{}, actions.Conflict("the file is not ready to be loaded")
	}
	if _, err := d.loadable(ctx, id, l.Volume); err != nil {
		return QueuedOut{}, err
	}
	if err := deploy.RestoreRefusal(ctx, d.DB.R, id, a.Actor); err != nil {
		return QueuedOut{}, err
	}
	var f loadfile.Findings
	if err := json.Unmarshal(l.Findings, &f); err != nil || f.Volume == nil {
		return QueuedOut{}, errors.New("volumes: the first reading of the file is gone")
	}
	p := loadJob{Service: id, Volume: l.Volume, Load: l.ID}
	if in.StripTop {
		if f.Volume.Top == "" {
			return QueuedOut{}, actions.InvalidInput("the archive has no single folder to leave out")
		}
		p.StripTop = f.Volume.Top
	}
	if in.Owner == ownerVolume {
		var ok bool
		if p.UID, p.GID, ok = parseOwner(f.Volume.Owner); !ok {
			return QueuedOut{}, actions.InvalidInput("the volume has no single owner: keep the archive's")
		}
		p.Owner = true
	}
	if err := d.Loads.Claim(ctx, owner, l.ID, false, false); err != nil {
		return QueuedOut{}, actions.Conflict("%s", err.Error())
	}
	payload, _ := json.Marshal(p)
	job, err := d.Jobs.Enqueue(ctx, jobs.NewJob{Kind: jobs.KindVolumeLoad, LockKey: jobs.LockKey(id), Actor: jobs.ActorOf(a.Actor), Payload: payload, TimeoutS: jobs.BackupJobTimeoutS})
	if err != nil {
		d.Loads.Unclaim(ctx, l.ID)
		if errors.Is(err, jobs.ErrDataSwitching) {
			return QueuedOut{}, actions.Conflict("%s", err.Error())
		}
		return QueuedOut{}, err
	}
	if err := d.Loads.Queued(ctx, l.ID, job); err != nil {
		return QueuedOut{}, err
	}
	return QueuedOut{Service: in.Service, Job: job, Status: "queued"}, nil
}

// runLoad runs one queued load into a new volume.
func (d *Deps) runLoad(ctx context.Context, job int64) (runOut, error) {
	var raw string
	if err := d.DB.R.QueryRowContext(ctx, `SELECT payload_json FROM jobs WHERE id = ?`, job).Scan(&raw); err != nil {
		return runOut{}, errors.New("the job cannot be read")
	}
	var p loadJob
	if err := json.Unmarshal([]byte(raw), &p); err != nil || p.Service < 1 || d.Loads == nil {
		return runOut{}, errors.New("the job has no volume")
	}
	ctx, done, err := d.on(ctx, p.Service)
	if err != nil {
		return runOut{State: loads.Failed}, err
	}
	defer done()
	unlock, err := d.Lock(ctx, p.Service)
	if err != nil {
		return runOut{}, context.Cause(ctx)
	}
	defer unlock()
	err = d.loadInto(ctx, job, p)
	state, msg := loads.Done, ""
	if err != nil {
		state, msg = loads.Failed, "the files could not be loaded; see ServerDock's log"
		var s *said
		var ue *actions.UserError
		var refused *loadfile.Refused
		switch {
		case errors.As(err, &s):
			msg = s.msg
		case errors.As(err, &ue):
			msg = ue.Error()
		case errors.As(err, &refused):
			msg = refused.Msg
		case ctx.Err() != nil:
			msg = "cancelled"
		default:
			d.Log.Warn("a load into a volume failed", "service", p.Service, "err", agent.CleanText(err.Error(), 200))
		}
		msg += ". Nothing was changed: the app keeps its volume."
	}
	if ferr := d.Loads.Finish(context.WithoutCancel(ctx), p.Load, state, msg, nil); ferr != nil {
		d.Log.Error("the end of a load could not be written", "service", p.Service, "err", ferr.Error())
	}
	if err != nil {
		return runOut{State: "failed"}, actions.Conflict("%s", msg)
	}
	return runOut{State: "ready"}, nil
}

func (d *Deps) loadInto(ctx context.Context, job int64, p loadJob) (err error) {
	l, err := d.Loads.Get(ctx, p.Load)
	if err != nil || l.State != loads.Running || l.Service != p.Service {
		return failf("the uploaded file is gone: upload it again")
	}
	path, err := d.Loads.Path(l.ID)
	if err != nil {
		return err
	}
	if !sameFile(ctx, path, l.SHA256) {
		return failf("the uploaded file is not the one that was checked: upload it again")
	}
	opts := loadfile.Options{StripTop: p.StripTop, Owner: p.Owner, UID: p.UID, GID: p.GID}
	// Once for the size of what will be written, with the choices applied.
	var sum loadfile.Sum
	if sum, err = rewriteFile(path, io.Discard, opts); err != nil {
		return err
	}
	// Before anything is written. On another server the agent looks at its own disk.
	if _, remote := ctx.Value(serverKey{}).(onServer); d.DockerFree != nil && !remote {
		free, err := d.DockerFree(ctx)
		if err != nil {
			return failf("the free disk space cannot be read")
		}
		// An entry takes a block of the disk, however small it is.
		need := uint64(sum.Bytes) + uint64(sum.Entries)*4096 + policy.MinFreeBytes
		if mb := func(n uint64) uint64 { return (n + 1<<20 - 1) >> 20 }; free < need {
			return failf("not enough free space on Docker's disk: the files need %d MB free (%d MB unpacked, and 1 GB that stays free) and %d MB are", mb(need), mb(need-policy.MinFreeBytes), mb(free))
		}
	}
	v, err := d.loadable(ctx, p.Service, p.Volume)
	if err != nil {
		return err
	}
	if cerr := deploy.CleanSpares(ctx, d.DB, d.ops(ctx), v.instance, []int64{p.Service}, nil, d.Log); cerr != nil {
		d.Log.Warn("the volumes of failed restores could not be cleaned up", "service", p.Service, "err", cerr.Error())
	}
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return err
	}
	part := hex.EncodeToString(b[:])
	name, err := deploy.DockerVolumeName(v.instance, p.Service, p.Volume, part)
	if err != nil {
		return err
	}
	now := d.Now().UTC().Format(timeLayout)
	res, err := d.DB.W.ExecContext(ctx, `INSERT INTO spare_volumes(service_id, volume, part, state, reason, target, raw_bytes, job_id, created_at, since)
		VALUES (?, ?, ?, 'filling', ?, ?, ?, ?, ?, ?)`, p.Service, p.Volume, part, spareLoad, v.target, sum.Bytes, job, now, now)
	if err != nil {
		return err
	}
	spare, err := res.LastInsertId()
	if err != nil {
		return err
	}
	settle := func(q string, args ...any) error {
		_, err := d.DB.W.ExecContext(context.WithoutCancel(ctx), q, args...)
		return err
	}
	made := false
	defer func() {
		if err == nil {
			return
		}
		if made {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deploy.VolumeRemoveBound)
			if rerr := d.ops(ctx).VolumeRemove(rctx, name, p.Service); rerr != nil && !agentops.IsCode(rerr, agent.CodeNotFound) {
				d.Log.Warn("the volume of a failed load could not be removed yet", "service", p.Service, "err", agent.CleanText(rerr.Error(), 160))
			}
			cancel()
		}
		if serr := settle(`UPDATE spare_volumes SET state = 'failed', error = 'the load did not finish', since = ? WHERE id = ? AND state = 'filling'`, d.Now().UTC().Format(timeLayout), spare); serr != nil {
			d.Log.Error("a failed load could not be recorded", "service", p.Service, "err", serr.Error())
		}
	}()
	if err := d.ops(ctx).VolumeCreateNew(ctx, name, p.Service); err != nil {
		if agentops.IsCode(err, agent.CodeConflict) {
			if serr := settle(`DELETE FROM spare_volumes WHERE id = ? AND state = 'filling'`, spare); serr != nil {
				return serr
			}
			return failf("the new volume's name is taken; start again")
		}
		d.Log.Warn("the new volume of a load could not be made", "service", p.Service, "err", opMessage(err))
		return failf("the new volume could not be made; see ServerDock's log")
	}
	made = true
	// The agent checks every entry again, reads the volume back and compares.
	var source error
	out, err := d.ops(ctx).VolumeIn(ctx, agentops.VolumeInArgs{Service: p.Service, Volume: name, Bytes: sum.Bytes, Entries: sum.Entries}, func(w io.Writer) error {
		_, source = rewriteFile(path, w, opts)
		return source
	})
	var oe *agent.OpError
	switch {
	case errors.As(err, &oe) && oe.Code != agent.CodeDocker:
		return failf("%s", agent.CleanText(oe.Msg, 300))
	case source != nil:
		return source
	case err != nil:
		d.Log.Warn("files could not be written into a volume", "service", p.Service, "err", agent.CleanText(err.Error(), 300))
		return failf("Docker failed while the files were written; see ServerDock's log")
	case out.Entries != sum.Entries || out.Bytes != sum.Bytes:
		return failf("the volume that was written is not what the archive holds")
	}
	return settle(`UPDATE spare_volumes SET state = 'ready', error = NULL, since = ? WHERE id = ? AND state = 'filling'`, d.Now().UTC().Format(timeLayout), spare)
}

func rewriteFile(path string, w io.Writer, o loadfile.Options) (loadfile.Sum, error) {
	s, err := loadfile.Open(path)
	if err != nil {
		return loadfile.Sum{}, err
	}
	defer s.Close()
	return loadfile.Rewrite(s.Reader, w, o)
}

func sameFile(ctx context.Context, path, want string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 256<<10)
	for ctx.Err() == nil {
		n, err := f.Read(buf)
		h.Write(buf[:n])
		if errors.Is(err, io.EOF) {
			return hex.EncodeToString(h.Sum(nil)) == want
		}
		if err != nil {
			return false
		}
	}
	return false
}

// ---- the first reading ----

// The owner of a volume's files is looked for in so many entries and bytes at most: a volume
// can be far larger than the archive, and this is only the default of a choice.
const (
	ownerEntries = 10_000
	ownerBytes   = 1 << 30
	ownerTime    = 2 * time.Minute
)

var errEnough = errors.New("volumes: enough was read")

// Analyze is the first reading of an archive for a volume: what it holds, and who owns the
// files of the volume now.
func (d *Deps) Analyze(ctx context.Context, l loads.Load, path string) (string, loadfile.Findings, error) {
	f, err := loadfile.Volume(ctx, path)
	if err != nil {
		var refused *loadfile.Refused
		if errors.As(err, &refused) {
			err = loads.Refuse("%s", refused.Msg)
		}
		return "", f, err
	}
	f.Volume.Owner = d.volumeOwner(ctx, l.Service, l.Volume)
	return loadfile.TarArchive, f, nil
}

// volumeOwner is "uid:gid" when the files looked at have one owner, else "".
func (d *Deps) volumeOwner(ctx context.Context, service int64, name string) string {
	ctx, done, err := d.on(ctx, service)
	if err != nil {
		return ""
	}
	defer done()
	v, err := d.load(ctx, d.DB.R, service, name)
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, ownerTime)
	defer cancel()
	owner, mixed := "", false
	_, err = d.ops(ctx).VolumeOut(ctx, agentops.VolumeOutArgs{Service: service, Volume: v.docker, Live: true, MaxS: int(ownerTime.Seconds())}, func(r io.Reader) error {
		vt := agentops.NewVolumeTar(r, agentops.TarOptions{SkipDevices: true})
		for n := 0; n < ownerEntries && vt.Bytes() < ownerBytes; n++ {
			h, err := vt.Next()
			if errors.Is(err, io.EOF) {
				_, err = io.Copy(io.Discard, r)
				return err
			}
			if err != nil {
				return err
			}
			o := fmt.Sprintf("%d:%d", h.Uid, h.Gid)
			if owner != "" && o != owner {
				mixed = true
				return errEnough
			}
			owner = o
		}
		return errEnough
	})
	// An error of its own after enough was read says nothing.
	if mixed || err != nil && owner == "" {
		return ""
	}
	return owner
}
