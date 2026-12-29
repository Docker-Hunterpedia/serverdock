package hostroot

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestUnitTexts(t *testing.T) {
	units := Units()
	for name, want := range map[string][]string{
		"serverdock-host-read.socket":   {"ListenStream=/run/serverdock-host-read.sock", "SocketUser=root", "SocketGroup=serverdock-agent", "SocketMode=0660", "Accept=yes", "MaxConnections=4"},
		"serverdock-host-job.socket":    {"ListenStream=/run/serverdock-host-job.sock", "SocketGroup=serverdock-agent", "SocketMode=0660", "MaxConnections=8"},
		"serverdock-host-read@.service": {"ExecStart=" + ProgramPath + " read-helper", "StandardInput=socket", "RuntimeMaxSec=1min", "MemoryMax=128M", "NoNewPrivileges=yes", "ProtectSystem=strict"},
		"serverdock-host-job@.service":  {"ExecStart=" + ProgramPath + " job-helper", "StandardInput=socket", "RuntimeMaxSec=2h", "PrivateTmp=yes", "UMask=0077"},
	} {
		text := units[name]
		if !strings.HasPrefix(text, unitHeader) {
			t.Errorf("%s has no header", name)
		}
		for _, l := range want {
			if !strings.Contains(text, "\n"+l+"\n") {
				t.Errorf("%s: no %q", name, l)
			}
		}
	}
	if len(units) != 4 {
		t.Errorf("%d units", len(units))
	}
}

func TestUnitsOnAndOff(t *testing.T) {
	g, put := machine(t)
	var ran []string
	g.Run = func(_ context.Context, name string, args ...string) error {
		ran = append(ran, name+" "+strings.Join(args, " "))
		return nil
	}
	put(unitDir+"/other.service", "x", 0o644)
	ctx := context.Background()
	if err := g.WriteUnits(); err != nil {
		t.Fatal(err)
	}
	if err := g.StartSockets(ctx); err != nil {
		t.Fatal(err)
	}
	for name, text := range Units() {
		b, err := os.ReadFile(g.p(unitDir + "/" + name))
		if err != nil || string(b) != text {
			t.Errorf("%s: %v", name, err)
		}
	}
	if !slices.Contains(ran, "systemctl daemon-reload") || !slices.Contains(ran, "systemctl enable serverdock-host-read.socket serverdock-host-job.socket") {
		t.Errorf("%q", ran)
	}
	ran = nil
	if err := g.RemoveUnits(ctx); err != nil {
		t.Fatal(err)
	}
	for name := range Units() {
		if g.there(unitDir + "/" + name) {
			t.Errorf("%s stays", name)
		}
	}
	if !slices.Contains(ran, "systemctl disable --now serverdock-host-read.socket") || !g.there(unitDir+"/other.service") {
		t.Errorf("%q", ran)
	}
}

// A unit of that name that this program did not write is neither replaced, stopped nor
// removed: the panel's own server uses the same names.
func TestForeignUnitsAreLeftAlone(t *testing.T) {
	g, put := machine(t)
	var ran []string
	g.Run = func(_ context.Context, name string, args ...string) error {
		ran = append(ran, name+" "+strings.Join(args, " "))
		return nil
	}
	theirs := "# Written by the panel's installer.\n[Socket]\n"
	put(unitDir+"/serverdock-host-job.socket", theirs, 0o644)
	if err := g.WriteUnits(); err == nil {
		t.Error("written beside a foreign unit")
	}
	for name := range Units() {
		if name != "serverdock-host-job.socket" && g.there(unitDir+"/"+name) {
			t.Errorf("%s was written", name)
		}
	}
	if err := g.RemoveUnits(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(g.p(unitDir + "/serverdock-host-job.socket")); string(b) != theirs || len(ran) != 0 {
		t.Errorf("%q %q", b, ran)
	}
}
