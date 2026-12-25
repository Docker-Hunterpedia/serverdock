package previews

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// readRig is a preview from a Compose file whose read is queued.
func readRig(t *testing.T) (*settleRig, *[]deploy.PreviewRead) {
	t.Helper()
	s := newSettleRig(t, nil)
	s.exec(`UPDATE preview_settings SET compose_path = 'compose.yaml'`)
	asked := &[]deploy.PreviewRead{}
	s.p.ReadFile = func(_ context.Context, in deploy.PreviewRead) ([]byte, bool, error) {
		*asked = append(*asked, in)
		return []byte("services: {}\n"), true, nil
	}
	s.open()
	if got := s.pending(); got != "preview_read" {
		t.Fatal(got, s.state())
	}
	return s, asked
}

func (s *settleRig) read(commit string) error {
	s.t.Helper()
	return s.p.read(context.Background(), actions.Call{}, jobs.Job{Payload: []byte(`{"preview":1,"commit":"` + commit + `"}`)})
}

// The file is kept sealed with its commit, fetched from the branch's ref.
func TestReadKeepsTheFileSealed(t *testing.T) {
	s, asked := readRig(t)
	if err := s.read(shaA); err != nil {
		t.Fatal(err)
	}
	a := *asked
	if len(a) != 1 || a[0].Ref == "" || !strings.HasPrefix(a[0].Ref, "refs/heads/") || a[0].Commit != shaA || a[0].Path != "compose.yaml" || a[0].Fork {
		t.Fatalf("%+v", a)
	}
	var sealed []byte
	if err := s.st.R.QueryRow(`SELECT compose_file FROM previews WHERE read_sha = ?`, shaA).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if got, err := s.p.Box.Open(composeAAD(1), sealed); err != nil || string(got) != "services: {}\n" {
		t.Fatal(string(got), err)
	}
	// Until the rest of B8, the preview says that it cannot be made from the file.
	s.end("preview_read", ok)
	s.settle()
	if got := s.state(); got != "failed: the Compose file was read, and previews cannot be made from it yet: empty the Compose path in the preview settings" || s.pending() != "" {
		t.Fatal(got, s.pending())
	}
}

// Crash point 3: a read a restart cut is queued again, with no project yet.
func TestReadInterrupted(t *testing.T) {
	s, _ := readRig(t)
	s.end("preview_read", interrupted)
	s.boot()
	if got := s.pending(); got != "preview_read" || s.count("previews WHERE project_id IS NOT NULL") != "0" {
		t.Fatal(got, s.state())
	}
}

// Another commit is wanted by now, or the preview is being removed: nothing is kept.
func TestReadKeepsNothingLate(t *testing.T) {
	for what, during := range map[string]string{
		"a push":    `UPDATE previews SET head_sha = '` + shaB + `'`,
		"a removal": `UPDATE previews SET state = 'removing'`,
	} {
		s, _ := readRig(t)
		s.p.ReadFile = func(context.Context, deploy.PreviewRead) ([]byte, bool, error) {
			s.exec(during)
			return []byte("x"), true, nil
		}
		if err := s.read(shaA); err != nil || s.count("previews WHERE read_sha IS NOT NULL") != "0" {
			t.Error(what, err)
		}
	}
	s, asked := readRig(t)
	s.exec(`UPDATE previews SET head_sha = ?`, shaB)
	if err := s.read(shaA); err != nil || len(*asked) != 0 {
		t.Error("an old commit: ", err, len(*asked))
	}
}

// Nothing of a fork is fetched before its commit is approved.
func TestReadNeverAForkUnapproved(t *testing.T) {
	s, asked := readRig(t)
	s.server("other", "D2")
	s.exec(`PRAGMA ignore_check_constraints = ON`)
	// The settings' token is for the repository's own branches only.
	s.exec(`INSERT INTO git_credentials(id, name, host, username, token, created_at, updated_at) VALUES (5, 'ci', 'git.example.net', 'u', x'00', 'x', 'x')`)
	s.exec(`UPDATE preview_settings SET credential_id = 5`)
	s.exec(`UPDATE preview_settings SET forks = 1, server_name = 'other'`)
	s.exec(`UPDATE previews SET fork = 1`)
	for _, set := range []string{`UPDATE previews SET approved_sha = NULL`, `UPDATE previews SET approved_sha = '` + shaB + `'`} {
		s.exec(set)
		if err := s.read(shaA); err == nil || len(*asked) != 0 {
			t.Fatal(set, err, len(*asked))
		}
	}
	s.exec(`UPDATE previews SET approved_sha = head_sha, approved_by = 1, approved_at = 'x'`)
	if err := s.read(shaA); err != nil || len(*asked) != 1 {
		t.Fatal(err, len(*asked))
	}
	a := (*asked)[0]
	if !a.Fork || a.Credential != 0 || a.Installation != 0 || a.Server != "other" || a.Ref != "refs/pull/1/head" {
		t.Fatalf("%+v", a)
	}
}

// The builder's words never reach the job: they can quote the repository.
func TestReadFailuresAreFixedSentences(t *testing.T) {
	s, _ := readRig(t)
	s.p.ReadFile = func(context.Context, deploy.PreviewRead) ([]byte, bool, error) {
		return nil, false, errors.New("fatal: SENTINEL")
	}
	if err := s.read(shaA); err == nil || err.Error() != "it could not be fetched from the repository: see the log of ServerDock, then press Rebuild" {
		t.Fatal(err)
	}
	s.p.ReadFile = func(context.Context, deploy.PreviewRead) ([]byte, bool, error) { return nil, false, nil }
	if err := s.read(shaA); err == nil || err.Error() != "the commit has no file at the Compose path of the preview settings: then press Rebuild" {
		t.Fatal(err)
	}
}

// Rebuild, and a change of the path, drop the file and read it again: also after a read
// that failed.
func TestReadAgain(t *testing.T) {
	s, _ := readRig(t)
	rebuild := func() {
		t.Helper()
		if _, err := (Deps{DB: s.st, Now: s.p.Now, Settle: s.p.Settle}).rebuild(context.Background(), NumberIn{Project: "shop", Number: 1}); err != nil {
			t.Fatal(err)
		}
	}
	for _, end := range []string{"ok", "failed"} {
		if err := s.read(shaA); err != nil {
			t.Fatal(err)
		}
		if end == "ok" {
			s.end("preview_read", ok)
		} else {
			s.end("preview_read", failed)
		}
		s.settle()
		if s.pending() != "" {
			t.Fatal(end, s.pending())
		}
		rebuild()
		if got := s.pending(); got != "preview_read" || s.count("previews WHERE read_sha IS NOT NULL OR compose_file IS NOT NULL") != "0" {
			t.Fatal(end, got, s.state())
		}
	}
}

// A file that arrives after the path or the repository was changed is not kept, and is read
// again.
func TestReadOfAnOldPath(t *testing.T) {
	for _, change := range []string{`compose_path = 'other.yaml'`, `repo_url = repo_url || '.git'`} {
		s, _ := readRig(t)
		s.p.ReadFile = func(context.Context, deploy.PreviewRead) ([]byte, bool, error) {
			s.exec(`UPDATE preview_settings SET ` + change)
			return []byte("x"), true, nil
		}
		if err := s.read(shaA); err != nil || s.count("previews WHERE read_sha IS NOT NULL") != "0" {
			t.Fatal(change, err)
		}
		s.end("preview_read", ok)
		s.settle()
		if got := s.pending(); got != "preview_read" {
			t.Fatal(change, got, s.state())
		}
	}
}

func TestReadSaysWhatIsWrongWithTheFile(t *testing.T) {
	s, _ := readRig(t)
	for said, want := range map[string]string{
		"the file is over 64 KiB":                                  "the Compose file is over 64 KiB: then press Rebuild",
		"the file is not a plain file (a folder, or a link)":       "the Compose path is not a plain file (a folder or a link): then press Rebuild",
		"the path of the file has a link or a file where a folder": "the Compose path is not a plain file (a folder or a link): then press Rebuild",
	} {
		s.p.ReadFile = func(context.Context, deploy.PreviewRead) ([]byte, bool, error) { return nil, false, errors.New(said) }
		if err := s.read(shaA); err == nil || err.Error() != want {
			t.Error(said, err)
		}
	}
}

// Closed and reopened while its file was read: the cancelled read is not this round's.
func TestReadAfterCloseAndReopen(t *testing.T) {
	s, _ := readRig(t)
	s.exec(`UPDATE jobs SET state = 'running' WHERE kind = 'preview_read'`)
	s.close(2)
	s.reopen(3)
	s.exec(`UPDATE previews SET updated_at = '2000-01-01T00:00:00.000Z'`)
	s.end("preview_read", cancelled)
	s.settle()
	if got := s.pending(); got != "preview_read" {
		t.Fatal(got, s.state())
	}
}

// A corrected path brings a failed preview back.
func TestReadCorrectedPath(t *testing.T) {
	s, _ := readRig(t)
	s.end("preview_read", failed)
	s.settle()
	if !strings.HasPrefix(s.state(), "failed") {
		t.Fatal(s.state())
	}
	s.exec(`UPDATE previews SET updated_at = '2000-01-01T00:00:00.000Z'`)
	s.exec(`UPDATE jobs SET finished_at = '2001-01-01T00:00:00.000Z'`)
	s.save(m{"compose_path": "other.yaml"})
	s.settle()
	if got := s.pending(); got != "preview_read" {
		t.Fatal(got, s.state())
	}
}

// The path is corrected while the old read runs, which then fails: the new path is read.
func TestReadCorrectedWhileItRuns(t *testing.T) {
	s, _ := readRig(t)
	s.now = s.now.Add(time.Second)
	s.save(m{"compose_path": "other.yaml"})
	s.end("preview_read", failed)
	s.settle()
	if got := s.pending(); got != "preview_read" {
		t.Fatal(got, s.state())
	}
}

// A clock set back does not queue a failed read at every settle.
func TestReadClockSetBack(t *testing.T) {
	s, _ := readRig(t)
	s.exec(`UPDATE previews SET updated_at = '2999-01-01T00:00:00.000Z'`)
	s.end("preview_read", failed)
	s.settle()
	if s.pending() == "preview_read" {
		s.end("preview_read", failed)
		s.settle()
	}
	if got := s.pending(); got != "" {
		t.Fatal(got, s.state())
	}
}

// Closed while its read is still queued: the row closes at once, not at the next settle.
func TestCloseWithAQueuedRead(t *testing.T) {
	s, _ := readRig(t)
	s.close(2)
	if got := s.state(); !strings.HasPrefix(got, "closed") || s.pending() != "" {
		t.Fatal(got, s.pending())
	}
}
