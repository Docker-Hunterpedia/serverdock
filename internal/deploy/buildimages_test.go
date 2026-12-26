package deploy

import (
	"context"
	"database/sql"
	"slices"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

type untagBuilder struct {
	*fakeBuilder
	untagged []string
}

func (u *untagBuilder) Untag(_ context.Context, ref string) error {
	u.untagged = append(u.untagged, ref)
	return nil
}

// The daily job takes away the names that late loads of failed builds left, and no other.
func TestUntagLateImages(t *testing.T) {
	b := newBuildRig(t)
	b.createGit("app", nil)
	u := &untagBuilder{fakeBuilder: b.fb}
	b.e.Builder = u
	var service int64
	if err := b.e.DB.R.QueryRow(`SELECT id FROM services WHERE name = 'app'`).Scan(&service); err != nil {
		t.Fatal(err)
	}
	add := func(number int, status string, image any, ago time.Duration) {
		t.Helper()
		if err := b.e.DB.WriteTx(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`INSERT INTO builds(service_id, number, status, ref, source, trigger, actor_kind, actor_id, created_at, finished_at, image_id) VALUES (?, ?, ?, 'main', 'git', 'user', 'user', '1', ?, ?, ?)`,
				service, number, status, jobs.FormatTime(time.Now()), jobs.FormatTime(time.Now().Add(-ago)), image)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	add(1, "failed", nil, time.Hour)
	add(2, "cancelled", nil, 47*time.Hour)
	add(3, "failed", nil, 49*time.Hour)
	add(4, "succeeded", "sha256:x", time.Hour)
	add(5, "failed", "sha256:y", time.Hour) // an image that is recorded: the clean-up's
	b.e.UntagLateImages(context.Background())
	slices.Sort(u.untagged)
	if want := []string{build.ImageTag(service, 1), build.ImageTag(service, 2)}; !slices.Equal(u.untagged, want) {
		t.Fatalf("%q, want %q", u.untagged, want)
	}
}
