package deploy

import (
	"context"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/sources/commitstatus"
)

// A preview's status token is sent only to the host it is stored for.
func TestSendPreviewStatusKeepsTheTokenOnItsHost(t *testing.T) {
	r := newBuildRig(t)
	f := &fakeStatuses{}
	r.e.Statuses = f
	out, err := r.e.gitTokenSet(context.Background(), GitTokenSetIn{Name: "st", Host: "git.example.com", Username: "u", Token: "status-token-value"})
	if err != nil {
		t.Fatal(out, err)
	}
	var id int64
	if err := r.e.DB.R.QueryRow(`SELECT id FROM git_credentials WHERE name = 'st'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	st := commitstatus.Status{Provider: "gitea", Host: "other.example.com", Repo: "a/b"}
	if err := r.e.SendPreviewStatus(context.Background(), id, 0, st); err == nil || len(f.sent) != 0 {
		t.Fatal("sent to another host: ", err)
	}
	st.Host = "git.example.com"
	if err := r.e.SendPreviewStatus(context.Background(), id, 0, st); err != nil || len(f.sent) != 1 || f.sent[0].Token != "status-token-value" {
		t.Fatal(err, len(f.sent))
	}
}
