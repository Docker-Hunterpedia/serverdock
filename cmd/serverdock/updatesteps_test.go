package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
	"github.com/Docker-Hunterpedia/serverdock/internal/update"
)

// The news file of a release (plan 0054 D10): shown only when it is signed by a release key, is for
// that version and is plain text. Whatever is wrong with it, the check itself still works.
func TestUpdateNews(t *testing.T) {
	f := newRelFixture(t, suNew, newBinary, nil)
	good := release.NewsHeaderLine + "\n" + suNew + "\nServer tasks have buttons.\n"
	other := releasetest.NewKey(t)
	for _, c := range []struct {
		name  string
		news  string
		sig   func([]byte) []byte
		wants []string
	}{
		{"good", good, func(b []byte) []byte { return f.key.Sign(t, b) }, []string{"Server tasks have buttons."}},
		{"none", "", nil, nil},
		{"no signature", good, nil, nil},
		{"another key", good, func(b []byte) []byte { return other.Sign(t, b) }, nil},
		{"another version", strings.Replace(good, suNew, "0.1.9", 1), func(b []byte) []byte { return f.key.Sign(t, b) }, nil},
		{"too large", good + strings.Repeat("x", release.MaxNewsSize), func(b []byte) []byte { return f.key.Sign(t, b) }, nil},
		{"control characters", good + "a\x1b[2J\n", func(b []byte) []byte { return f.key.Sign(t, b) }, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			release0 := f.srv.Config.Handler
			mux := http.NewServeMux()
			mux.Handle("/", release0)
			if c.news != "" {
				mux.HandleFunc("/download/v"+suNew+"/"+release.NewsName, func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(c.news)) })
			}
			if c.sig != nil {
				sig := c.sig([]byte(c.news))
				mux.HandleFunc("/download/v"+suNew+"/"+release.NewsSigName, func(w http.ResponseWriter, _ *http.Request) { w.Write(sig) })
			}
			srv := httptest.NewServer(mux)
			defer srv.Close()
			data := newData(t)
			st, err := store.Open(context.Background(), data)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			m := &maintenance{data: data, version: suOld, st: st, jobs: jobs.NewStore(st, time.Now), log: quietLog(), now: time.Now,
				upd: &updater{BaseURL: srv.URL, HTTP: srv.Client(), Keys: func() (*release.KeySet, error) { return f.keys, nil }}}
			a, err := m.checkUpdate(context.Background())
			if err != nil || !a.Newer || !slices.Equal(a.News, c.wants) {
				t.Fatalf("%+v %v, want news %v", a, err, c.wants)
			}
			v, ok, err := m.getMeta(context.Background(), metaUpdateAvail)
			var kept availableUpdate
			if err != nil || !ok || json.Unmarshal([]byte(v), &kept) != nil || !slices.Equal(kept.News, c.wants) {
				t.Fatalf("kept %q %v", v, err)
			}
		})
	}
}

// Each step is told while the update job runs, and a failed job keeps the one it stopped at.
func TestUpdateSteps(t *testing.T) {
	f := newRelFixture(t, suNew, newBinary, nil)
	data := installedData(t)
	withVersion(t, suOld)
	var u *updater
	var seen []string
	check := func(context.Context, string) (versionInfo, error) {
		seen = append(seen, u.stepOf(7))
		return versionInfo{}, errors.New("no")
	}
	st, err := store.Open(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	u = &updater{Data: data, Version: suOld, BaseURL: f.srv.URL, HTTP: f.srv.Client(), RootKeys: f.rootKeys, GOOS: "linux", GOARCH: "amd64",
		Keys: func() (*release.KeySet, error) { return f.keys, nil }, SelfCheck: check}
	if err := u.run(context.Background(), jobs.Job{ID: 7}); err == nil {
		t.Fatal("a failed self-check did not fail the job")
	}
	if !slices.Equal(seen, []string{stepDownload}) || u.stepOf(7) != stepDownload || u.stepOf(8) != "" {
		t.Fatalf("seen %v, kept %q", seen, u.stepOf(7))
	}
}

// A trial whose "done" cannot be written opens nothing and ends as a failed try: else a later,
// ordinary restart would count against it and put back the state from before the update.
func TestTrialThatCannotRecordDoneDoesNotOpen(t *testing.T) {
	f := newRelFixture(t, suNew, newBinary, nil)
	data := installedData(t)
	withVersion(t, suOld)
	ready, done, _ := runUntilExit(t, suConfig(t, data, f, selfCheckOK(suNew)))
	a := waitReady(t, ready, done)
	queueUpdate(t, a)
	if err := waitExit(t, done); err != nil {
		t.Fatal(err)
	}
	withVersion(t, suNew)
	cfg := suConfig(t, data, f, selfCheckOK(suNew))
	cfg.hooks.MarkDone = func(string, *update.State) error { return errors.New("no space left on device") }
	cfg.hooks.Trial = func(e string) {
		if e == "scheduler-start" || e == "reconciler-start" {
			t.Errorf("%s happened in a trial that was not recorded as done", e)
		}
	}
	ready, done, _ = runUntilExit(t, cfg)
	select {
	case <-ready:
		t.Fatal("the server said it was ready for use")
	case err := <-done:
		if err == nil || serverExitCode(err) == exitConfig {
			t.Fatalf("%v (exit %d)", err, serverExitCode(err))
		}
	case <-time.After(startWait):
		t.Fatal("the server did not exit")
	}
	if s, err := update.Read(data); err != nil || s == nil || s.Phase != update.PhaseTrial || s.Attempts != 1 {
		t.Fatalf("%+v %v", s, err)
	}
}
