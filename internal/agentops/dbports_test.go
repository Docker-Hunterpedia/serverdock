package agentops

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

var startedAt = time.Date(2026, 12, 24, 10, 0, 0, 5, time.UTC).Format(time.RFC3339Nano)

// dbRig is portsRigOps whose containers were made without raw sockets and have started.
func dbRig(t *testing.T) (*rig, *fakeForwards, PortForward) {
	r, fw := portsRigOps(t)
	for _, c := range r.fd.containers {
		c.CapDrop, c.Started = []string{"NET_RAW"}, startedAt
	}
	db := r.fd.containers[0]
	return r, fw, PortForward{Proto: "tcp", Port: 5432, Service: 7, Target: db.IP + ":5432", Allow: []string{"192.0.2.0/24"},
		Mode: PortModePostgres, Names: []string{"db.example.com"}, Container: db.ID, StartedAt: startedAt}
}

// A database port goes only to the start of the container that was checked, asked at the
// apply and again for each connection.
func TestADatabasePortGoesOnlyToTheCheckedStart(t *testing.T) {
	r, fw, f := dbRig(t)
	got, err := r.cl.PortsApply(context.Background(), []PortForward{f}, false)
	if err != nil || got[0].State != PortOpen || fw.got[0].Verify == nil {
		t.Fatal(got, err, fw.got)
	}
	verify := fw.got[0].Verify
	if err := verify(context.Background()); err != nil {
		t.Fatal(err)
	}
	c := r.fd.containers[0]
	for name, change := range map[string]func(){
		"started again":   func() { c.Started = time.Date(2026, 12, 24, 10, 0, 1, 0, time.UTC).Format(time.RFC3339Nano) },
		"stopped":         func() { c.State = "exited" },
		"another address": func() { c.IP = "10.250.7.200" },
		"gone":            func() { c.ID = strings.Repeat("9", 64) },
	} {
		was := *c
		r.fd.mu.Lock()
		change()
		r.fd.mu.Unlock()
		if err := verify(context.Background()); err == nil {
			t.Error(name, "was accepted")
		}
		r.fd.mu.Lock()
		*c = was
		r.fd.mu.Unlock()
	}
	// An older start than the one that runs keeps the port closed at the apply.
	f.StartedAt = time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	if got, err := r.cl.PortsApply(context.Background(), []PortForward{f}, false); err != nil || got[0].State != PortRefused || fw.got[0].Target != "" {
		t.Fatal(got, err, fw.got)
	}
}

// A container with raw sockets, in any state, keeps a database port closed and is named;
// an app port is not held back by it.
func TestRawSocketsKeepADatabasePortClosed(t *testing.T) {
	r, fw, f := dbRig(t)
	other := r.fd.containers[1]
	other.CapDrop, other.State = nil, "exited"
	got, err := r.cl.PortsApply(context.Background(), []PortForward{f, forward(5000, 7, r.fd.containers[0].IP+":80")}, false)
	if err != nil || got[0].State != PortRefused || len(got[0].RawServices) != 1 || got[0].RawServices[0] != 8 || fw.got[0].Target != "" || got[1].State != PortOpen {
		t.Fatal(got, err, fw.got)
	}
}

func TestADatabaseEntryIsChecked(t *testing.T) {
	r, fw, ok := dbRig(t)
	for name, change := range map[string]func(*PortForward){
		"public":          func(f *PortForward) { f.Public, f.Allow = true, nil },
		"udp":             func(f *PortForward) { f.Proto = "udp" },
		"a wide range":    func(f *PortForward) { f.Allow = []string{"10.0.0.0/15"} },
		"a wide v6 range": func(f *PortForward) { f.Allow = []string{"2001::/31"} },
		"no name":         func(f *PortForward) { f.Names = nil },
		"an unknown mode": func(f *PortForward) { f.Mode = "mariadb" },
		"no container":    func(f *PortForward) { f.Container = "" },
	} {
		f := ok
		change(&f)
		got, err := r.cl.PortsApply(context.Background(), []PortForward{f}, false)
		if err != nil || got[0].State != PortRefused || len(fw.got) != 0 {
			t.Error(name, got, err, fw.got)
		}
	}
}

func TestDBCaRead(t *testing.T) {
	var pem []byte
	r, _ := portsRigOps(t, func(d *Deps) { d.DatabaseCA = func() ([]byte, error) { return pem, nil } })
	if _, err := r.cl.DBCaRead(context.Background(), ""); !IsCode(err, agent.CodeNotFound) {
		t.Fatal(err)
	}
	pem = []byte("-----BEGIN CERTIFICATE-----\nAA==\n-----END CERTIFICATE-----\n")
	if got, err := r.cl.DBCaRead(context.Background(), ""); err != nil || got != string(pem) {
		t.Fatal(got, err)
	}
	pem = append(pem, "-----BEGIN PRIVATE KEY-----\n"...)
	if _, err := r.cl.DBCaRead(context.Background(), ""); err == nil {
		t.Error("a key was passed on")
	}
}
