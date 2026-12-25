package build

// Plan 0045 C5: which commit a preview may be built from, and the disk it may fill.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

const testCommit = "0123456789abcdef0123456789abcdef01234567"

// asPreview makes r a preview's build as ServerDock asks for one.
func asPreview(r *Request, project int64, fork bool) {
	r.Commit, r.Preview = testCommit, &Preview{Project: project, Fork: fork, Ref: "refs/heads/main"}
	if fork {
		r.Preview.Ref = "refs/pull/7/head"
	}
}

func TestPreviewNeedsItsCommitAndRef(t *testing.T) {
	ok := func(commit, ref string, fork bool) bool {
		r := req(t)
		r.Commit, r.Preview = commit, &Preview{Project: 7, Fork: fork, Ref: ref}
		_, err := r.Argv()
		return err == nil
	}
	for _, ref := range []string{"refs/heads/main", "refs/heads/feature/x-1"} {
		if !ok(testCommit, ref, false) {
			t.Errorf("own branch %q was refused", ref)
		}
	}
	for _, ref := range []string{"refs/pull/7/head", "refs/merge-requests/12/head"} {
		if !ok(testCommit, ref, true) {
			t.Errorf("fork %q was refused", ref)
		}
	}
	for _, commit := range []string{"", testCommit[:12], testCommit[:39]} {
		if ok(commit, "refs/heads/main", false) {
			t.Errorf("the commit %q was accepted", commit)
		}
	}
	for _, ref := range []string{"", "main", "refs/heads/", "refs/heads/a..b", "refs/tags/v1", "refs/pull/7/head", "refs/heads/x&fetch-by-commit=true"} {
		if ok(testCommit, ref, false) {
			t.Errorf("own branch %q was accepted", ref)
		}
	}
	for _, ref := range []string{"", "refs/heads/main", "refs/pull/7/merge", "refs/pull/0/head", "refs/pull/x/head", "refs/pull/7/head/x", "xrefs/pull/7/head"} {
		if ok(testCommit, ref, true) {
			t.Errorf("fork %q was accepted", ref)
		}
	}
}

// The build and the read of serverdock.toml name the same thing.
func TestPreviewAddress(t *testing.T) {
	r := req(t)
	asPreview(&r, 7, false)
	r.Preview.Ref, r.ContextDir = "refs/heads/feature/x-1", "web/app"
	at := "https://github.com/acme/app.git?ref=refs%2Fheads%2Ffeature%2Fx-1&checksum=" + testCommit
	if got := r.gitContext(); got != at+"&subdir=web%2Fapp" {
		t.Error(got)
	}
	if got := strings.Join(configArgv(r, "serverdock.toml"), " "); !strings.Contains(got, "context:src="+at+" ") {
		t.Error(got)
	}
	asPreview(&r, 7, true)
	at = "https://github.com/acme/app.git?ref=refs%2Fpull%2F7%2Fhead&checksum=" + testCommit
	if got := r.gitContext(); got != at+"&subdir=web%2Fapp&submodules=false" {
		t.Error(got)
	}
	if got := strings.Join(configArgv(r, "serverdock.toml"), " "); !strings.Contains(got, "context:src="+at+"&submodules=false ") {
		t.Error(got)
	}
}

func TestForkLogSaysSubmodulesAreNotFetched(t *testing.T) {
	b, _ := previewRig(t)
	for _, fork := range []bool{true, false} {
		log := NewLogBuffer(nil)
		if _, err := b.Run(context.Background(), preview(t, 7, fork), log, nil); err != nil {
			t.Fatal(err)
		}
		if text, _ := log.Text(); strings.Contains(text, "Submodules are not fetched for a pull request from a fork.") != fork {
			t.Errorf("fork %v: %s", fork, text)
		}
	}
}

func TestPreviewIsNotStartedOnAFullDisk(t *testing.T) {
	for name, set := range map[string]func(*Builder){
		"GB were free": func(b *Builder) {
			b.cfg.freeDisk = func(string) (uint64, uint64, error) { return 5 << 30, 100 << 30, nil }
		},
		"free inodes": func(b *Builder) { b.cfg.freeInodes = func(string) (uint64, bool) { return 99_999, true } },
		"cannot be read": func(b *Builder) {
			b.cfg.freeDisk = func(string) (uint64, uint64, error) { return 0, 0, errors.New("no") }
		},
	} {
		b, f := previewRig(t)
		set(b)
		got := failureOf(t, runReq(t, b, preview(t, 7, false)))
		if !strings.Contains(got.Msg, name) || f.creates != 0 {
			t.Errorf("%s: %q, %d containers", name, got.Msg, f.creates)
		}
		// An app's own build is not this rule's.
		if err := runReq(t, b, req(t)); err != nil {
			t.Errorf("%s: a production build: %v", name, err)
		}
	}
}

func TestPreviewIsStoppedWhenTheDiskFills(t *testing.T) {
	for want, after := range map[string]func() (uint64, uint64, error){
		"GB were free":   func() (uint64, uint64, error) { return 1 << 30, 100 << 30, nil },
		"cannot be read": func() (uint64, uint64, error) { return 0, 0, errors.New("no") },
	} {
		b, f := previewRig(t)
		f.blockBuild = make(chan struct{})
		b.cfg.diskEach = 10 * time.Millisecond
		looks := 0
		b.cfg.freeDisk = func(string) (uint64, uint64, error) {
			if looks++; looks > 1 {
				return after()
			}
			return 50 << 30, 100 << 30, nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := b.Run(ctx, preview(t, 7, false), NewLogBuffer(nil), nil)
		cancel()
		got := failureOf(t, err)
		if got.Code != CodeBuild || !strings.Contains(got.Msg, want) || f.exists {
			t.Errorf("%s: %q %q, container left %v", want, got.Code, got.Msg, f.exists)
		}
	}
}

func TestPreviewInAContainerSaysItIsNotWatched(t *testing.T) {
	b, _ := previewRig(t)
	b.cfg.InContainer = true
	b.cfg.freeDisk = func(string) (uint64, uint64, error) { return 0, 0, errors.New("no") }
	log := NewLogBuffer(nil)
	if _, err := b.Run(context.Background(), preview(t, 7, false), log, nil); err != nil {
		t.Fatal(err)
	}
	if text, _ := log.Text(); !strings.Contains(text, "is not watched") {
		t.Error(text)
	}
}

// A preview stopped for a full disk takes its project's cache with it, and no other.
func TestCacheOfAPreviewThatFilledTheDiskIsRemoved(t *testing.T) {
	base := CacheVolumeName("inst")
	for name, c := range map[string]struct {
		fork, inUse bool
		unread      bool
		removed     bool
		note        string
	}{
		"own branch": {removed: true, note: "was removed, to give the disk back"},
		"kept":       {inUse: true, note: "could not be removed"},
		"unreadable": {unread: true},
		"fork":       {fork: true},
	} {
		b, f := previewRig(t)
		f.volExists, f.volLabeled = true, true // production's
		f.others = map[string]bool{base + "-p8": true}
		if c.inUse {
			f.inUse = map[string]bool{base + "-p7": true}
		}
		f.blockBuild = make(chan struct{})
		b.cfg.diskEach = 10 * time.Millisecond
		looks := 0
		b.cfg.freeDisk = func(string) (uint64, uint64, error) {
			if looks++; looks == 1 {
				return 50 << 30, 100 << 30, nil
			}
			if c.unread {
				return 0, 0, errors.New("no")
			}
			return 1 << 30, 100 << 30, nil
		}
		log := NewLogBuffer(nil)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := b.Run(ctx, preview(t, 7, c.fork), log, nil)
		cancel()
		if err == nil {
			t.Fatalf("%s: not stopped", name)
		}
		kept := f.others[base+"-p7"]
		if !c.fork && kept == c.removed {
			t.Errorf("%s: the project's cache is there: %v", name, kept)
		}
		if !f.volExists || !f.others[base+"-p8"] {
			t.Errorf("%s: another cache was removed: %v %v", name, f.volExists, f.others)
		}
		text, _ := log.Text()
		if c.note != "" && !strings.Contains(text, c.note) || c.note == "" && strings.Contains(text, "cache of this project's previews") {
			t.Errorf("%s: %s", name, text)
		}
	}
}

// After a disk stop the next thing in the builder is the end of its buildctl: anything else
// first lets the build write on.
func TestNothingRunsBetweenADiskStopAndKillall(t *testing.T) {
	b, f := previewRig(t)
	f.blockBuild = make(chan struct{})
	b.cfg.diskEach = 10 * time.Millisecond
	looks := 0
	b.cfg.freeDisk = func(string) (uint64, uint64, error) {
		if looks++; looks == 1 {
			return 50 << 30, 100 << 30, nil
		}
		return 1 << 30, 100 << 30, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := b.Run(ctx, preview(t, 7, false), NewLogBuffer(nil), nil); err == nil {
		t.Fatal("not stopped")
	}
	_, images := builds(f)
	if len(images) != 1 || len(f.execs) <= images[0]+1 || f.execs[images[0]+1][0] != "killall" {
		t.Fatalf("after the build: %q", f.execs)
	}
}
