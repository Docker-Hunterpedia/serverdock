package restore

// Restore tests of plan 0054: a damaged or incomplete archive never touches the live data, and
// a download or an upload that failed or was cut off is never told as a success.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
)

// liveSums is a checksum of every file of the live state: the database with its log, the keys
// and the certificates.
func liveSums(t *testing.T, data string) string {
	t.Helper()
	var out []string
	for _, item := range []string{statebackup.ItemDB, statebackup.ItemWAL, statebackup.ItemKeys, statebackup.ItemPKI} {
		err := filepath.WalkDir(filepath.Join(data, item), func(p string, d fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			b, err := os.ReadFile(p)
			sum := sha256.Sum256(b)
			out = append(out, p+" "+hex.EncodeToString(sum[:]))
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(out)
	if len(out) < 2 {
		t.Fatal("nothing was summed:", out)
	}
	return strings.Join(out, "\n")
}

func flipped(b []byte, at int) []byte {
	c := bytes.Clone(b)
	c[at] ^= 0x40
	return c
}

func damaged(orig []byte) map[string][]byte {
	return map[string][]byte{
		"a byte at the start":  flipped(orig, 3),
		"a byte in the middle": flipped(orig, len(orig)/2),
		"a byte at the end":    flipped(orig, len(orig)-1),
		"cut short":            bytes.Clone(orig[:len(orig)-30]),
		"cut in half":          bytes.Clone(orig[:len(orig)/2]),
		"empty":                {},
		"a web page":           []byte("<!doctype html><title>Sign in to the network</title>"),
		"with something after": append(bytes.Clone(orig), "more"...),
	}
}

// notRestored is what every failed practice run must be: said to have failed, with a reason,
// nothing to confirm, and the live data as it was.
func notRestored(t *testing.T, g *webRig, v TryView, before string) {
	t.Helper()
	if v.State != "failed" || v.Error == "" || v.Comparison != nil {
		t.Errorf("the practice run says %+v", v)
	}
	if _, err := g.confirm(RestoreIn{Try: v.ID, Name: "panel.example.com", Code: "123456", Passphrase: pass, OpenApps: true}); err == nil {
		t.Error("it can be confirmed")
	}
	if after := liveSums(t, g.data); after != before {
		t.Errorf("the live data changed:\n%s\n%s", before, after)
	}
	if j, err := statebackup.ReadJournal(g.data); err != nil || j != nil {
		t.Error("a journal was written", j, err)
	}
}

func TestADamagedArchiveNeverTouchesTheLiveData(t *testing.T) {
	g := newWebRig(t)
	path := filepath.Join(g.data, statebackup.StateDir, g.archive)
	orig, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	before := liveSums(t, g.data)
	stage := statebackup.RestoreConfig{Data: g.data, Archive: path, Passphrase: pass, KnownSchema: g.web.cfg.KnownSchema}
	for name, b := range damaged(orig) {
		t.Run(name, func(t *testing.T) {
			g.t = t
			g.web.fails = nil
			if err := os.WriteFile(path, b, 0o600); err != nil {
				t.Fatal(err)
			}
			notRestored(t, g, g.tried("s1", TryIn{Source: SourceServer, Name: g.archive, Passphrase: pass}), before)
			// The same for the console's path.
			if _, err := statebackup.Stage(context.Background(), stage); err == nil {
				t.Error("prepared")
			}
			_ = os.RemoveAll(statebackup.NewDir(g.data))
			if liveSums(t, g.data) != before {
				t.Error("preparing changed the live data")
			}
		})
	}
	g.t = t
	g.web.fails = nil
	if err := os.WriteFile(path, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	notRestored(t, g, g.tried("s1", TryIn{Source: SourceServer, Name: g.archive, Passphrase: "wrong wrong wrong wrong"}), before)

	// Damaged between the practice run and the job: the job says so and changes nothing.
	g.web.fails = nil
	g.queued()
	for name, b := range damaged(orig) {
		if err := os.WriteFile(path, orig, 0o600); err != nil {
			t.Fatal(err)
		}
		job, err := g.confirm(g.ready())
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		before := liveSums(t, g.data)
		g.web.cfg.Exit = func() { t.Error(name, ": it restarted") }
		if err := g.web.Run(limited(t), jobs.Job{ID: job}); err == nil || !strings.Contains(err.Error(), "Nothing was changed") {
			t.Errorf("%s: the job says %v", name, err)
		}
		if liveSums(t, g.data) != before {
			t.Error(name, ": the live data changed")
		}
		exec(t, g.st, `DELETE FROM jobs WHERE id = ?`, job)
		before = liveSums(t, g.data)
	}
}

// A copy that does not arrive from the storage as it was recorded.
func TestADownloadThatFailsIsNotASuccess(t *testing.T) {
	g := newWebRig(t)
	raw, err := os.ReadFile(filepath.Join(g.data, statebackup.StateDir, g.archive))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	var fetch func(w io.Writer) error
	g.web.cfg.Storage = func(context.Context) (*Storage, error) {
		return &Storage{Label: "a bucket", Copies: []Copy{{Name: g.archive, Size: int64(len(raw))}}, SHA256: map[string]string{g.archive: hex.EncodeToString(sum[:])},
			Fetch: func(_ context.Context, _ string, w io.Writer) error { return fetch(w) }}, nil
	}
	write := func(b []byte, then error) func(io.Writer) error {
		return func(w io.Writer) error {
			if _, err := w.Write(b); err != nil {
				return err
			}
			return then
		}
	}
	page := []byte("<!doctype html><title>Service unavailable</title>")
	padded := append(bytes.Clone(page), make([]byte, len(raw)-len(page))...)
	before := liveSums(t, g.data)
	for name, f := range map[string]func(io.Writer) error{
		"ends early":                    write(raw[:len(raw)-100], nil),
		"an error in the middle":        write(raw[:len(raw)/2], io.ErrUnexpectedEOF),
		"an error after everything":     write(raw, errors.New("connection reset")),
		"longer":                        write(append(bytes.Clone(raw), "more"...), nil),
		"an error page with status 200": write(page, nil),
		"a page of the right length":    write(padded, nil),
		"nothing":                       write(nil, nil),
	} {
		t.Run(name, func(t *testing.T) {
			g.t = t
			fetch = f
			notRestored(t, g, g.tried("s1", TryIn{Source: SourceStorage, Name: g.archive, Passphrase: pass}), before)
			if left, _ := os.ReadDir(g.web.inDir()); len(left) != 0 {
				t.Errorf("%d files are left", len(left))
			}
		})
	}
}

// A file that does not arrive whole from the browser.
func TestAnUploadThatFailsIsNotASuccess(t *testing.T) {
	g := newWebRig(t)
	raw, err := os.ReadFile(filepath.Join(g.data, statebackup.StateDir, g.archive))
	if err != nil {
		t.Fatal(err)
	}
	before := liveSums(t, g.data)
	for name, body := range map[string]io.Reader{
		"ends early":             bytes.NewReader(raw[:len(raw)-100]),
		"an error in the middle": io.MultiReader(bytes.NewReader(raw[:len(raw)/2]), iotest.ErrReader(io.ErrUnexpectedEOF)),
		"longer":                 io.MultiReader(bytes.NewReader(raw), strings.NewReader("more")),
		"nothing":                strings.NewReader(""),
	} {
		id, err := g.web.UploadBegin("s1", int64(len(raw)))
		if err != nil {
			t.Fatal(err)
		}
		if err := g.web.Receive("s1", id, body); err == nil {
			t.Error(name, ": taken")
		}
		_, err = g.web.Try("s1", TryIn{Source: SourceUpload, Name: id, Passphrase: pass})
		if err == nil {
			t.Error(name, ": a practice run started")
		}
		if left, _ := os.ReadDir(g.web.inDir()); len(left) != 0 {
			t.Errorf("%s: %d files are left", name, len(left))
		}
	}
	// The right length and the wrong bytes: it arrives, and the practice run says it failed.
	for name, b := range damaged(raw) {
		if len(b) == 0 {
			continue
		}
		g.web.fails = nil
		id, err := g.web.UploadBegin("s1", int64(len(b)))
		if err != nil {
			t.Fatal(err)
		}
		if err := g.web.Receive("s1", id, bytes.NewReader(b)); err != nil {
			t.Fatal(name, err)
		}
		notRestored(t, g, g.tried("s1", TryIn{Source: SourceUpload, Name: id, Passphrase: pass}), before)
	}
	if liveSums(t, g.data) != before {
		t.Error("the live data changed")
	}
}

// The disk may have filled since the practice run: the job looks again and changes nothing.
func TestTheJobLooksAtTheFreeSpaceAgain(t *testing.T) {
	g := newWebRig(t)
	g.queued()
	job, err := g.confirm(g.ready())
	if err != nil {
		t.Fatal(err)
	}
	g.web.cfg.FreeSpace = func(string) (uint64, error) { return 1, nil }
	g.web.cfg.Exit = func() { t.Error("it restarted") }
	before := liveSums(t, g.data)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := g.web.Run(ctx, jobs.Job{ID: job}); err == nil || !strings.Contains(err.Error(), "free space") || !strings.Contains(err.Error(), "Nothing was changed") {
		t.Errorf("the job says %v", err)
	}
	if g.web.step != "check" {
		t.Error("it went on to wait for the other jobs:", g.web.step)
	}
	if liveSums(t, g.data) != before {
		t.Error("the live data changed")
	}
}

// A full disk and a folder on its own mount are named, and the second already at the practice
// run.
func TestReasonsThatAreNotTheBackup(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("writing: %w", syscall.ENOSPC), "not enough free space"},
		{fmt.Errorf("writing: %w", syscall.EDQUOT), "not enough free space"},
		{errors.New("database or disk is full (13)"), "not enough free space"},
		{fmt.Errorf("preparing: %w", &statebackup.MountError{Name: "pki"}), "DATA/pki is on its own disk or mount"},
	} {
		if got := reason(c.err); !strings.Contains(got, c.want) {
			t.Errorf("%v: %q", c.err, got)
		}
	}
	g := newWebRig(t)
	before := liveSums(t, g.data)
	g.web.cfg.Placeable = func(string) error { return &statebackup.MountError{Name: "backups"} }
	v := g.tried("s1", TryIn{Source: SourceServer, Name: g.archive, Passphrase: pass})
	if !strings.Contains(v.Error, "DATA/backups is on its own disk or mount") {
		t.Errorf("the practice run says %q", v.Error)
	}
	notRestored(t, g, v, before)
}

// Settle runs before a going back is called passed: the undone restore's job is not told that
// nothing was changed.
func TestInterruptedWhileGoingBackIsOnTrial(t *testing.T) {
	for _, phase := range []string{statebackup.PhaseTrial, statebackup.PhaseDone} {
		j := &statebackup.Journal{Kind: statebackup.KindBack, Phase: phase, Job: 12}
		if got := interrupted(j, 9); got != "ended by a restart" {
			t.Errorf("%s: %q", phase, got)
		}
	}
}
