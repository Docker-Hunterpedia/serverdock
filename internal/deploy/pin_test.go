package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

var testDigest = "sha256:" + strings.Repeat("ab", 32)

type pinRig struct {
	*cfgRig
	image string
}

func newPinRig(t *testing.T) *pinRig {
	t.Helper()
	c := newCfgRig(t)
	p := &pinRig{cfgRig: c}
	if err := c.st.R.QueryRow(`SELECT image_ref FROM services WHERE id = ?`, c.svc).Scan(&p.image); err != nil {
		t.Fatal(err)
	}
	return p
}

// queued queues a deploy with ctx and returns what its snapshot froze.
func (p *pinRig) queued(ctx context.Context, in m) (Snapshot, DeployOut) {
	p.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		p.t.Fatal(err)
	}
	res, err := p.svcRig().reg.Invoke(ctx, adminTok, "services.deploy", raw, actions.Options{})
	if err != nil {
		p.t.Fatal(err)
	}
	out := res.Out.(DeployOut)
	s, _, _ := p.snapOf(p.deployID(out.Job))
	return s, out
}

func (p *pinRig) pin(change func(*Pin)) context.Context {
	pin := Pin{Service: "p/web", Image: p.image, Digest: testDigest, MajorOK: true}
	if change != nil {
		change(&pin)
	}
	return WithPins(context.Background(), pin)
}

// A pin counts only for the service and the image it was made for, and only from code of
// this process (plan 0044 E).
func TestAPinIsForOneServiceAndOneImage(t *testing.T) {
	p := newPinRig(t)
	web := m{"service": "p/web"}

	s, _ := p.queued(p.pin(nil), web)
	if s.PinDigest != testDigest || s.FromRef != p.image || !s.MajorOK {
		t.Fatalf("not pinned: %+v", s)
	}
	for name, change := range map[string]func(*Pin){
		"another service": func(x *Pin) { x.Service = "p/db" },
		"another tag":     func(x *Pin) { x.Image += "-other" },
	} {
		if s, _ := p.queued(p.pin(change), web); s.PinDigest != "" || s.FromRef != "" || s.MajorOK {
			t.Fatalf("%s: %+v", name, s)
		}
	}
	// The service's image differs from the pin's at that moment: the pin is ignored.
	mustExec(t, p.st, `UPDATE services SET image_ref = 'nginx:9' WHERE id = ?`, p.svc)
	if s, _ := p.queued(p.pin(nil), web); s.PinDigest != "" || s.ImageRef != "nginx:9" {
		t.Fatalf("another image: %+v", s)
	}
	// A service that runs another repository keeps what it has.
	other := Snapshot{ImageRef: p.image}
	if err := (&svcDeps{ServiceDeps: ServiceDeps{DB: p.st}}).pinFrom(p.pin(nil), p.svc, "p/web", "ghcr.io/acme/other:1", &other); err != nil || other.PinDigest != "" {
		t.Fatalf("another repository: %v %+v", err, other)
	}
	// No action input can say it.
	for _, field := range []string{"pin_digest", "pins", "major_ok"} {
		raw, _ := json.Marshal(m{"service": "p/web", field: testDigest})
		if _, err := p.svcRig().reg.Invoke(context.Background(), adminTok, "services.deploy", raw, actions.Options{}); err == nil {
			t.Fatalf("services.deploy took %s", field)
		}
	}
}

// A database never gets major_ok, whether the template or the registry says it is one.
func TestAPinNeverAllowsADatabaseAMajorVersion(t *testing.T) {
	p := newPinRig(t)
	web := m{"service": "p/web"}

	s, _ := p.queued(p.pin(func(x *Pin) { x.Database = true }), web)
	if s.PinDigest != testDigest || s.MajorOK {
		t.Fatalf("named in [[database]]: %+v", s)
	}
	s, _ = p.queued(p.pin(func(x *Pin) { x.MajorOK = false }), web)
	if s.MajorOK {
		t.Fatalf("not asked for: %+v", s)
	}
	// A registered database: asked of the registry where the snapshot is made.
	mustExec(t, p.st, `INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'mongodb', 'app', 'app', 'x')`, p.svc)
	snap := Snapshot{ImageRef: p.image}
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: p.st}}
	if err := d.pinFrom(p.pin(nil), p.svc, "p/web", p.image, &snap); err != nil || snap.PinDigest != testDigest || snap.MajorOK {
		t.Fatalf("registered: %v %+v", err, snap)
	}
}

// The pin is in the deploy's snapshot, so a deploy that waits for another keeps it, also
// over a restart. No later deploy takes it over.
func TestAWaitingDeployKeepsItsPinAndNoOtherDeployGetsIt(t *testing.T) {
	p := newPinRig(t)
	other := p.service("web2")
	mustExec(t, p.st, `UPDATE services SET container_port = 8080 WHERE id = ?`, other)
	_, first := p.queued(context.Background(), m{"service": "p/web2"})

	_, out := p.queued(WithAfter(p.pin(nil), first.Job), m{"service": "p/web"})
	if _, err := ResolveInterrupted(context.Background(), p.st, "after-restart", time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	var after int64
	if err := p.st.R.QueryRow(`SELECT after_job_id FROM job_waits WHERE job_id = ?`, out.Job).Scan(&after); err != nil || after != first.Job {
		t.Fatal("not waiting:", after, err)
	}
	s, _, _ := p.snapOf(p.deployID(out.Job))
	if s.PinDigest != testDigest || !s.MajorOK {
		t.Fatalf("the waiting deploy lost its pin: %+v", s)
	}

	// An ordinary deploy, and a copy of the pinned snapshot (redeploy, rollback,
	// promotion), take none of it.
	if s, _ := p.queued(context.Background(), m{"service": "p/web"}); s.PinDigest != "" || s.FromRef != "" || s.MajorOK {
		t.Fatalf("an ordinary deploy: %+v", s)
	}
	s.ImageID = ""
	raw, err := s.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	c, err := pinned(string(raw), sql.NullString{String: testImageID, Valid: true}, sql.NullString{})
	if err != nil || c.PinDigest != "" || c.FromRef != "" || c.MajorOK {
		t.Fatalf("a copy: %v %+v", err, c)
	}
}
