package hostpanel

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/connproof"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostfw"
	. "github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// waits lays down a change that waits for Keep, loaded at load.
func (r *rig) waits(session string, load int64) {
	defer func() {
		for rel, mode := range map[string]os.FileMode{hostfw.Dir: 0o750, hostfw.PendingDir: 0o750, hostfw.PendingDir + "/" + hostfw.ChangeFile: 0o640, hostfw.PendingDir + "/" + hostfw.SettingsFile: 0o640} {
			if err := os.Chmod(filepath.Join(r.root, rel), mode); err != nil {
				r.t.Fatal(err)
			}
		}
	}()
	r.file(hostfw.PendingDir+"/"+hostfw.ChangeFile, `{"format":1,"id":"`+testID+`","boot_id":"`+bootA+`","load_ns":`+strconv.FormatInt(load, 10)+`,"deadline_ns":`+strconv.FormatInt(load+60e9, 10)+`,"session":"`+session+`"}`)
	r.file(hostfw.PendingDir+"/"+hostfw.SettingsFile, `{"format":1,"on":true,"ssh":"everybody","addresses":[],"keep":[],"found":{"ssh":[22],"own":["tcp/443"]},"change_id":"`+testID+`"}`)
}

// quicks answers the helper's quick changes with state and keeps what was asked.
func (r *rig) quicks(state, reason string) *[]Request {
	var got []Request
	r.helper(func(req Request, c net.Conn) {
		got = append(got, req)
		b, _ := json.Marshal(map[string]any{"result": map[string]any{"state": state, "reason": reason}})
		_, _ = io.WriteString(c, string(b)+"\n")
	})
	return &got
}

func admin(session string) actions.Actor {
	return actions.UserSessionActor("1", session, actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour)).WithCode(time.Now().Add(time.Hour))
}

// Keep is only for the session that made the change, over a connection accepted after the
// new rules (plan 0050 D5). Root is not asked otherwise.
func TestFirewallKeep(t *testing.T) {
	r := newRig(t)
	r.d.Mono = func() int64 { return 2000 }
	reg := registry(t, r.d)
	defer r.d.StopFirewall()
	r.waits("sess-a", 1000)
	got := r.quicks(StateSucceeded, "")
	in := json.RawMessage(`{"id":"` + testID + `"}`)
	keep := func(session string, accepted int64) (*connproof.Conn, error) {
		c := &connproof.Conn{Accepted: accepted}
		_, err := reg.Invoke(connproof.With(context.Background(), c), admin(session), ActionFirewallKeep, in, actions.Options{})
		return c, err
	}
	if _, err := keep("sess-b", 1500); err == nil || !strings.Contains(err.Error(), TextKeepSession) {
		t.Errorf("another session: %v", err)
	}
	for _, at := range []int64{0, 999, 1000} {
		c, err := keep("sess-a", at)
		var ae *actions.UserError
		if !errors.As(err, &ae) || ae.Code != CodeKeepRetry || !c.Reconnect {
			t.Errorf("accepted at %d: %v (reconnect %v)", at, err, c.Reconnect)
		}
	}
	if len(*got) != 0 {
		t.Fatalf("root was asked: %v", *got)
	}
	if _, err := keep("sess-a", 1001); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 1 || (*got)[0].Job != QuickKeep {
		t.Fatalf("%v", *got)
	}
}

// Go back is for any signed-in administrator, over any connection.
func TestFirewallBack(t *testing.T) {
	r := newRig(t)
	reg := registry(t, r.d)
	defer r.d.StopFirewall()
	r.waits("sess-a", 1000)
	got := r.quicks(StateSucceeded, "")
	if _, err := reg.Invoke(context.Background(), admin("sess-b"), ActionFirewallBack, json.RawMessage(`{"id":"`+testID+`"}`), actions.Options{}); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 1 || (*got)[0].Job != QuickBack {
		t.Fatalf("%v", *got)
	}
}

func TestFirewallSet(t *testing.T) {
	r := newRig(t)
	r.d.LocalNets = func() []netip.Prefix { return []netip.Prefix{netip.MustParsePrefix("172.18.0.0/16")} }
	reg := registry(t, r.d)
	set := func(client string, accepted int64, in string) error {
		ctx := connproof.With(context.Background(), &connproof.Conn{Client: client, Accepted: accepted})
		_, err := reg.Invoke(ctx, admin("sess-a"), ActionFirewallSet, json.RawMessage(in), actions.Options{})
		return err
	}
	on := `{"on":true,"ssh":"these","addresses":["203.0.113.0/24"],"keep":[]}`
	if err := set("203.0.113.7", 0, on); err == nil || !strings.Contains(err.Error(), TextNoProxy) {
		t.Errorf("without the proxy's time: %v", err)
	}
	if err := set("198.51.100.7", 5, on); err == nil || !strings.Contains(err.Error(), TextNotOwn) {
		t.Errorf("a list without the own address: %v", err)
	}
	for _, bad := range []string{
		`{"on":true,"ssh":"these","addresses":[],"keep":[]}`,
		`{"on":true,"ssh":"these","addresses":["0.0.0.0/0"],"keep":[]}`,
		`{"on":true,"ssh":"everybody","addresses":[],"keep":["tcp/0"]}`,
		`{"on":true,"ssh":"everybody","addresses":[],"keep":["tcp/22; flush ruleset"]}`,
		`{"on":true,"ssh":"nobody","addresses":[],"keep":[]}`,
	} {
		if err := set("203.0.113.7", 5, bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if len(r.q.payloads) != 0 {
		t.Fatalf("queued %s", r.q.payloads)
	}
	// A container's and Cloudflare's address are nobody's own.
	for i, client := range []string{"203.0.113.7", "172.18.0.4", "104.16.0.1"} {
		if err := set(client, 5, on); err != nil {
			t.Fatalf("%s: %v", client, err)
		}
		p, err := decodePayload(r.q.payloads[i])
		if err != nil || p.Job != JobFirewallSet || p.Values["session"] != "sess-a" || p.Values["addresses"] != "203.0.113.0/24" {
			t.Fatalf("%s %v", r.q.payloads[i], err)
		}
	}
	// Turning off needs no connection time.
	if err := set("", 0, `{"on":false,"ssh":"everybody","addresses":[],"keep":[]}`); err != nil {
		t.Fatal(err)
	}
}

// While a change waits the page is answered from the files: root is not asked.
func TestFirewallReadWaiting(t *testing.T) {
	r := newRig(t)
	r.d.Mono = func() int64 { return 1000 + 15e9 }
	reg := registry(t, r.d)
	defer r.d.StopFirewall()
	r.waits("sess-a", 1000)
	got := r.quicks(StateSucceeded, "")
	for session, can := range map[string]bool{"sess-a": true, "sess-b": false} {
		res, err := reg.Invoke(context.Background(), admin(session), ActionFirewall, json.RawMessage(`{}`), actions.Options{})
		if err != nil {
			t.Fatal(err)
		}
		var out FirewallOut
		if b, err := json.Marshal(res.Out); err != nil || json.Unmarshal(b, &out) != nil {
			t.Fatal(err)
		}
		if out.State != hostfw.StateWaiting || out.ChangeID != testID || out.SecondsLeft != 45 || out.CanKeep != can || len(out.Ports) != 2 || out.SSH != hostfw.SSHEverybody {
			t.Errorf("%s: %+v", session, out)
		}
	}
	if len(*got) != 0 {
		t.Fatalf("root was asked: %v", *got)
	}
}
