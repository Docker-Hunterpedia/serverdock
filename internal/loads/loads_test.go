package loads

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/auth"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

var ann = Owner{User: "1", Session: "s1"}

type rig struct {
	*Store
	st      *store.Store
	dir     string
	free    uint64
	refuse  error
	service int64
}

func newRig(t *testing.T, ttl time.Duration) *rig {
	t.Helper()
	r := &rig{st: storetest.Open(t), dir: filepath.Join(t.TempDir(), "loads"), free: 100 << 30}
	res, err := r.st.W.Exec(`INSERT INTO projects(name, created_at) VALUES ('p', '2026-01-01T00:00:00.000Z')`)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := res.LastInsertId()
	res, err = r.st.W.Exec(`INSERT INTO services(project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		VALUES (?, 'db', 'postgres:17', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, pid)
	if err != nil {
		t.Fatal(err)
	}
	r.service, _ = res.LastInsertId()
	r.Store = New(Config{DB: r.st, Dir: r.dir, TTL: ttl, Free: func(string) (uint64, error) { return r.free, nil },
		Analyze: func(context.Context, Load, string) (string, any, error) {
			return "postgres_sql", map[string]int{"tables": 1}, r.refuse
		}})
	return r
}

func (r *rig) begin(t *testing.T, size int64) string {
	t.Helper()
	id, err := r.Begin(context.Background(), ann, r.service, Database, "", "../x/du\x00mp.sql", size)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (r *rig) files(t *testing.T) int {
	t.Helper()
	f, err := os.ReadDir(r.dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return len(f)
}

func (r *rig) state(t *testing.T, id string) Load {
	t.Helper()
	l, err := r.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestReceiveKeepsTheFileAsDescribed(t *testing.T) {
	r := newRig(t, 0)
	ctx := context.Background()
	id := r.begin(t, 5)
	if r.Armed() != true {
		t.Error("an unused id has no timer")
	}
	got, err := r.Receive(ctx, ann, id, strings.NewReader("hello"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Bytes != 5 || got.SHA256 != "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824" {
		t.Errorf("got %+v", got)
	}
	l := r.state(t, id)
	if l.State != Ready || l.Name != "dump.sql" || l.Format != "postgres_sql" {
		t.Errorf("row %+v", l)
	}
	p, _ := r.Path(id)
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("file %v %v", st, err)
	}
	if st, _ := os.Stat(r.dir); st.Mode().Perm() != 0o700 {
		t.Errorf("folder %v", st.Mode())
	}
	if _, err := r.Receive(ctx, ann, id, strings.NewReader("hello")); !errors.Is(err, ErrState) {
		t.Errorf("twice: %v", err)
	}
}

func TestReceiveRefusesAndDeletes(t *testing.T) {
	for name, tc := range map[string]struct {
		body    io.Reader
		free    uint64
		analyze error
		want    string
	}{
		"short":    {body: strings.NewReader("hel"), want: "stopped at 60%"},
		"long":     {body: strings.NewReader("hello, world"), want: "more arrived"},
		"stall":    {body: io.MultiReader(strings.NewReader("he"), errReader{os.ErrDeadlineExceeded}), want: "stopped at 40%"},
		"refused":  {body: strings.NewReader("hello"), analyze: Refuse("this is pg_dumpall"), want: "pg_dumpall"},
		"analysis": {body: strings.NewReader("hello"), analyze: errors.New("boom"), want: "boom"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, 0)
			r.refuse = tc.analyze
			id := r.begin(t, 5)
			_, err := r.Receive(context.Background(), ann, id, tc.body)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v", err)
			}
			if r.files(t) != 0 || r.state(t, id).State != Failed || r.Armed() {
				t.Errorf("files %d, state %s, armed %v", r.files(t), r.state(t, id).State, r.Armed())
			}
			// The slot is free again.
			r.begin(t, 5)
		})
	}
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func TestBeginLimits(t *testing.T) {
	r := newRig(t, 0)
	ctx := context.Background()
	for _, size := range []int64{0, -1, MaxBytes + 1} {
		if _, err := r.Begin(ctx, ann, r.service, Database, "", "a", size); err == nil {
			t.Errorf("%d taken", size)
		}
	}
	r.free = 1 << 30
	if _, err := r.Begin(ctx, ann, r.service, Database, "", "a", 5); !errors.Is(err, ErrNoSpace) {
		t.Errorf("full disk: %v", err)
	}
	r.free = 100 << 30
	id := r.begin(t, 5)
	if _, err := r.Begin(ctx, ann, r.service, Database, "", "a", 5); !errors.Is(err, ErrBusy) {
		t.Errorf("second: %v", err)
	}
	// Another person, and the same person in another session, do not have it.
	for _, o := range []Owner{{User: "2", Session: "s1"}, {User: "1", Session: "s2"}, {}} {
		if err := r.Check(ctx, o, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("%+v: %v", o, err)
		}
		if err := r.Cancel(ctx, o, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("%+v cancels: %v", o, err)
		}
		if _, err := r.Receive(ctx, o, id, strings.NewReader("hello")); !errors.Is(err, ErrNotFound) {
			t.Errorf("%+v sends: %v", o, err)
		}
	}
}

func TestDeletes(t *testing.T) {
	ctx := context.Background()
	received := func(t *testing.T, ttl time.Duration) (*rig, string) {
		r := newRig(t, ttl)
		id := r.begin(t, 5)
		if _, err := r.Receive(ctx, ann, id, strings.NewReader("hello")); err != nil {
			t.Fatal(err)
		}
		return r, id
	}
	gone := func(t *testing.T, r *rig, id, why string) {
		t.Helper()
		l := r.state(t, id)
		if r.files(t) != 0 || l.State != Failed || !strings.Contains(l.Error, why) {
			t.Errorf("files %d, %s %q", r.files(t), l.State, l.Error)
		}
	}
	t.Run("cancel", func(t *testing.T) {
		r, id := received(t, 0)
		if err := r.Cancel(ctx, ann, id); err != nil {
			t.Fatal(err)
		}
		gone(t, r, id, "cancelled")
	})
	t.Run("an hour without use, with no further call", func(t *testing.T) {
		r, id := received(t, 30*time.Millisecond)
		for range 200 {
			if r.files(t) == 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		gone(t, r, id, "within an hour")
	})
	for name, rv := range map[string]auth.Revoked{"session": {Session: "s1"}, "all of the user": {User: 1, Except: "s9"}} {
		t.Run("revoked "+name, func(t *testing.T) {
			r, id := received(t, 0)
			r.revoked(ctx, rv)
			gone(t, r, id, "session")
		})
	}
	t.Run("another's revocation", func(t *testing.T) {
		r, _ := received(t, 0)
		r.revoked(ctx, auth.Revoked{Session: "s2"})
		r.revoked(ctx, auth.Revoked{User: 1, Except: "s1"})
		r.revoked(ctx, auth.Revoked{User: 2})
		if r.files(t) != 1 {
			t.Error("deleted")
		}
	})
	t.Run("restart", func(t *testing.T) {
		r, id := received(t, 0)
		if err := os.WriteFile(filepath.Join(r.dir, "0123456789abcdef0123456789abcdef"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := r.Boot(ctx); err != nil {
			t.Fatal(err)
		}
		gone(t, r, id, "restarted")
	})
	t.Run("claimed, then finished", func(t *testing.T) {
		r, id := received(t, 0)
		if err := r.Claim(ctx, ann, id, true, false); err != nil {
			t.Fatal(err)
		}
		if r.Armed() {
			t.Error("a claimed file still has its timer")
		}
		if err := r.Cancel(ctx, ann, id); !errors.Is(err, ErrState) {
			t.Errorf("cancel: %v", err)
		}
		if err := r.Finish(ctx, id, Done, "", map[string]string{"a": "b"}); err != nil {
			t.Fatal(err)
		}
		if r.files(t) != 0 || r.state(t, id).State != Done {
			t.Error("not ended")
		}
	})
	t.Run("claimed and never queued, then a restart", func(t *testing.T) {
		r, id := received(t, 0)
		if err := r.Claim(ctx, ann, id, false, true); err != nil {
			t.Fatal(err)
		}
		if err := r.Boot(ctx); err != nil {
			t.Fatal(err)
		}
		gone(t, r, id, "restarted")
	})
}

// A first reading that takes long does not hold the upload's request: a proxy ends a silent
// one. The row says how it went, and a cancel still ends the reading.
func TestALongFirstReadingGoesOnWithoutTheRequest(t *testing.T) {
	for _, cancelIt := range []bool{false, true} {
		r := newRig(t, 0)
		release, ended := make(chan struct{}), make(chan error, 1)
		r.Store = New(Config{DB: r.st, Dir: r.dir, Wait: time.Millisecond, Free: func(string) (uint64, error) { return r.free, nil },
			Analyze: func(ctx context.Context, _ Load, _ string) (string, any, error) {
				select {
				case <-release:
				case <-ctx.Done():
				}
				ended <- ctx.Err()
				return "postgres_sql", map[string]int{}, ctx.Err()
			}})
		id := r.begin(t, 5)
		ctx, gone := context.WithCancel(context.Background())
		if _, err := r.Receive(ctx, ann, id, strings.NewReader("hello")); err != nil {
			t.Fatal(err)
		}
		gone() // the request is over
		if l := r.state(t, id); l.State != Arriving {
			t.Fatal(l.State, l.Error)
		}
		want := Ready
		if cancelIt {
			if err := r.Cancel(context.Background(), ann, id); err != nil {
				t.Fatal(err)
			}
			want = Failed
		} else {
			close(release)
		}
		if err := <-ended; (err != nil) != cancelIt {
			t.Fatal("the reading ended with", err)
		}
		for i := 0; r.state(t, id).State != want; i++ {
			if i > 500 {
				t.Fatal(r.state(t, id).State)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// Before a byte is written, a file that does not fit is refused with what is needed and what
// is free: for the upload, and for the least its load needs on Docker's disk, added up only
// when both are one disk.
func TestBeginRefusesWithBothNumbers(t *testing.T) {
	const size = 100 << 20
	for _, c := range []struct {
		name, kind   string
		upload       uint64
		docker       uint64
		same         bool
		refused      []string
		noDockerDisk bool
	}{
		{name: "one disk", kind: Database, upload: 1400 << 20, docker: 1400 << 20, same: true,
			refused: []string{"1424 MB are needed", "100 MB for the upload", "at least 300 MB to load it", "1400 MB are free", "one disk"}},
		{name: "one disk, enough", kind: Database, upload: 1424 << 20, docker: 1424 << 20, same: true},
		{name: "two disks, the upload folder", kind: Database, upload: 1100 << 20, docker: 100 << 30,
			refused: []string{"for the upload", "1124 MB free", "1100 MB are"}},
		{name: "two disks, Docker's", kind: Database, upload: 100 << 30, docker: 1300 << 20,
			refused: []string{"Docker's disk needs at least 1324 MB", "1300 MB are", "not known yet"}},
		{name: "two disks, each enough", kind: Database, upload: 1124 << 20, docker: 1324 << 20},
		{name: "an archive needs its size", kind: Volume, upload: 1224 << 20, docker: 1224 << 20, same: true},
		{name: "Docker's disk unknown", kind: Database, upload: 1124 << 20, noDockerDisk: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, 0)
			r.Store = New(Config{DB: r.st, Dir: r.dir, Free: func(string) (uint64, error) { return c.upload, nil },
				Docker: func(context.Context) (uint64, bool, error) {
					if c.noDockerDisk {
						return 0, false, errors.New("no Docker")
					}
					return c.docker, c.same, nil
				}})
			volume := ""
			if c.kind == Volume {
				volume = "data"
			}
			_, err := r.Begin(context.Background(), ann, r.service, c.kind, volume, "a", size)
			if c.refused == nil {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, ErrNoSpace) {
				t.Fatal(err)
			}
			for _, want := range c.refused {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%q does not say %q", err, want)
				}
			}
			if _, err := os.Stat(r.dir); err == nil {
				if files, _ := os.ReadDir(r.dir); len(files) != 0 {
					t.Error("something was written")
				}
			}
		})
	}
}

// Deleting the app removes the load's row with it. The file must not outlive that: a file
// that waits goes with the timer or the next sweep, one that arrives when its upload ends,
// and one that a job has when the job is over.
func TestTheFileGoesWithADeletedApp(t *testing.T) {
	ctx := context.Background()
	gone := func(t *testing.T, r *rig, id string) {
		t.Helper()
		p, _ := r.Path(id)
		for i := 0; ; i++ {
			if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
				return
			}
			if i > 200 {
				t.Fatal("the file stayed")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	remove := func(t *testing.T, r *rig) {
		t.Helper()
		if _, err := r.st.W.Exec(`DELETE FROM services WHERE id = ?`, r.service); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"waiting, the timer", "waiting, a sweep", "queued"} {
		t.Run(name, func(t *testing.T) {
			ttl := time.Hour
			if name == "waiting, the timer" {
				ttl = 200 * time.Millisecond
			}
			r := newRig(t, ttl)
			id := r.begin(t, 5)
			if _, err := r.Receive(ctx, ann, id, strings.NewReader("hello")); err != nil {
				t.Fatal(err)
			}
			if name == "queued" {
				if err := r.Claim(ctx, ann, id, false, false); err != nil {
					t.Fatal(err)
				}
			}
			remove(t, r)
			if name != "waiting, the timer" {
				r.Unclaim(ctx, id)
				if err := r.Sweep(ctx); err != nil {
					t.Fatal(err)
				}
			}
			gone(t, r, id)
		})
	}
	t.Run("arriving", func(t *testing.T) {
		r := newRig(t, 0)
		id := r.begin(t, 5)
		in, out := io.Pipe()
		done := make(chan error, 1)
		go func() {
			_, err := r.Receive(ctx, ann, id, in)
			done <- err
		}()
		_, _ = out.Write([]byte("hel"))
		remove(t, r)
		_ = out.CloseWithError(os.ErrDeadlineExceeded)
		if err := <-done; err == nil {
			t.Fatal("received")
		}
		gone(t, r, id)
	})
}

// The end of a deleted app's upload leaves the hour of the next person's file running.
func TestTheEndOfADeletedAppsUploadKeepsTheNextTimer(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, time.Hour)
	first := r.begin(t, 5)
	in, out := io.Pipe()
	done := make(chan error, 1)
	go func() {
		_, err := r.Receive(ctx, ann, first, in)
		done <- err
	}()
	_, _ = out.Write([]byte("hel"))
	if _, err := r.st.W.Exec(`DELETE FROM loads WHERE id = ?`, first); err != nil { // as the delete of its app does
		t.Fatal(err)
	}
	next := r.begin(t, 5)
	if _, err := r.Receive(ctx, ann, next, strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	_ = out.CloseWithError(os.ErrDeadlineExceeded)
	if err := <-done; err == nil {
		t.Fatal("received")
	}
	if p, _ := r.Path(first); !errors.Is(statErr(p), os.ErrNotExist) {
		t.Error("the deleted app's file stayed")
	}
	if !r.Armed() {
		t.Error("the next file has no timer")
	}
	if p, _ := r.Path(next); statErr(p) != nil {
		t.Error("the next file is gone")
	}
}

func statErr(path string) error {
	_, err := os.Stat(path)
	return err
}
