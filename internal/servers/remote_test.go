package servers

import (
	"strings"
	"testing"
)

func enrolled(t *testing.T, f *fixture, name string) {
	t.Helper()
	a, err := f.reg.Add(ctx, name, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.reg.Enroll(ctx, a.Token, csr(t), "10.0.0.1"); err != nil {
		t.Fatal(err)
	}
}

func TestRecordInstanceSubnetInfoAndSeen(t *testing.T) {
	f := newFixture(t)
	enrolled(t, f, "Web-1")
	const inst, other = "0123456789abcdef0123456789abcdef", "ffffffffffffffffffffffffffffffff"
	// Names are found in any case and written in their stored spelling.
	got, err := f.reg.RecordInstance(ctx, "web-1", inst)
	if err != nil || got != inst {
		t.Fatalf("first: %q %v", got, err)
	}
	// A different report does not replace it: the caller sees the recorded id and refuses.
	if got, err := f.reg.RecordInstance(ctx, "WEB-1", other); err != nil || got != inst {
		t.Fatalf("second: %q %v", got, err)
	}
	if _, err := f.reg.RecordInstance(ctx, "web-1", "short"); err == nil {
		t.Error("a bad instance id was recorded")
	}
	if got, err := f.reg.RecordSubnet(ctx, "web-1", "172.30.4.0/24"); err != nil || got != "172.30.4.0/24" {
		t.Fatalf("subnet: %q %v", got, err)
	}
	if got, _ := f.reg.RecordSubnet(ctx, "web-1", "172.30.9.0/24"); got != "172.30.4.0/24" {
		t.Errorf("the subnet was replaced: %q", got)
	}
	for _, bad := range []string{"172.30.4.5/24", "fd00::/64", "x", "172.30.4.0/24 "} {
		if _, err := f.reg.RecordSubnet(ctx, "web-1", bad); err == nil {
			t.Errorf("bad subnet %q recorded", bad)
		}
	}
	if err := f.reg.RecordInfo(ctx, "web-1", `{"instance":"`+inst+`"}`); err != nil {
		t.Fatal(err)
	}
	if err := f.reg.RecordInfo(ctx, "web-1", strings.Repeat("x", MaxInfoJSON+1)); err == nil {
		t.Error("an oversize server_info was stored")
	}
	if err := f.reg.RecordInfo(ctx, "web-1", "bad\xff"); err == nil {
		t.Error("non-UTF-8 text was stored")
	}
	if err := f.reg.Seen(ctx, "web-1"); err != nil {
		t.Fatal(err)
	}
	s, err := f.reg.Get(ctx, "WEB-1")
	if err != nil || s.Name != "Web-1" || s.InstanceID != inst || s.AppSubnet != "172.30.4.0/24" || s.LastSeenAt == "" {
		t.Fatalf("get: %+v %v", s, err)
	}
	if js, _ := f.reg.InfoJSON(ctx, "web-1"); !strings.Contains(js, inst) {
		t.Errorf("info: %q", js)
	}
	if _, err := f.reg.RecordInstance(ctx, "nosuch", inst); err == nil {
		t.Error("unknown server")
	}
	// A revoked server records nothing.
	if _, err := f.reg.Revoke(ctx, "web-1"); err != nil {
		t.Fatal(err)
	}
	if err := f.reg.Seen(ctx, "web-1"); err != nil {
		t.Fatal(err) // no row changes, no error
	}
}

func addRegistry(t *testing.T, f *fixture, host string) {
	t.Helper()
	if _, err := f.st.W.Exec(`INSERT INTO registries(host, allow_private, created_at, updated_at) VALUES (?, 0, 'x', 'x')`, host); err != nil {
		t.Fatal(err)
	}
}

func TestReenrollClearsInstanceAndSubnets(t *testing.T) {
	f := newFixture(t)
	enrolled(t, f, "web1")
	if _, err := f.reg.RecordInstance(ctx, "web1", "0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.reg.RecordSubnet(ctx, "web1", "172.30.4.0/24"); err != nil {
		t.Fatal(err)
	}
	_ = f.reg.RecordInfo(ctx, "web1", `{}`)
	mustExec := func(q string, a ...any) {
		t.Helper()
		if _, err := f.st.W.Exec(q, a...); err != nil {
			t.Fatal(err)
		}
	}
	mustExec(`INSERT INTO projects(name, created_at, server_name, subnet) VALUES ('shop', 'x', 'web1', '10.250.0.0/25')`)
	mustExec(`INSERT INTO projects(name, created_at, subnet) VALUES ('here', 'x', '10.250.0.0/25')`)
	// A token alone changes nothing: the old certificate works and nothing is cleared yet.
	b, err := f.reg.Add(ctx, "web1", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := f.reg.Get(ctx, "web1"); s.InstanceID == "" || s.AppSubnet == "" {
		t.Fatal("issuing a token cleared the recorded values")
	}
	if _, err := f.reg.Enroll(ctx, b.Token, csr(t), "10.0.0.2"); err != nil {
		t.Fatal(err)
	}
	s, _ := f.reg.Get(ctx, "web1")
	if s.InstanceID != "" || s.AppSubnet != "" {
		t.Errorf("not cleared: %+v", s)
	}
	if js, _ := f.reg.InfoJSON(ctx, "web1"); js != "" {
		t.Errorf("info kept: %q", js)
	}
	var remote, local string
	if err := f.st.R.QueryRow(`SELECT coalesce(subnet,'-') FROM projects WHERE name = 'shop'`).Scan(&remote); err != nil || remote != "-" {
		t.Errorf("the remote project's subnet: %q %v", remote, err)
	}
	if err := f.st.R.QueryRow(`SELECT coalesce(subnet,'-') FROM projects WHERE name = 'here'`).Scan(&local); err != nil || local != "10.250.0.0/25" {
		t.Errorf("a local project's subnet was touched: %q %v", local, err)
	}
}

func TestReenrollClearsRegistryServers(t *testing.T) {
	f := newFixture(t)
	enrolled(t, f, "web1")
	enrolled(t, f, "web2")
	addRegistry(t, f, "ghcr.io")
	addRegistry(t, f, "quay.io")
	if _, err := f.reg.SetRegistryServers(ctx, "ghcr.io", []string{"WEB1", "web2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.reg.SetRegistryServers(ctx, "quay.io", []string{"web1"}); err != nil {
		t.Fatal(err)
	}
	b, _ := f.reg.Add(ctx, "web1", 0, true)
	if _, err := f.reg.Enroll(ctx, b.Token, csr(t), "x"); err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]string{"ghcr.io": "web2", "quay.io": ""} {
		got, err := RegistryServers(ctx, f.st.R, host)
		if err != nil || strings.Join(got, ",") != want {
			t.Errorf("%s: %v %v, want %q", host, got, err, want)
		}
	}
}

func TestRegistryCredentialsLocalOnlyByDefault(t *testing.T) {
	f := newFixture(t)
	enrolled(t, f, "Web1")
	addRegistry(t, f, "ghcr.io")
	// No row: this server only.
	if ok, err := RegistryAllowedOn(ctx, f.st.R, "ghcr.io", ""); err != nil || !ok {
		t.Errorf("this server: %v %v", ok, err)
	}
	if ok, err := RegistryAllowedOn(ctx, f.st.R, "ghcr.io", "Web1"); err != nil || ok {
		t.Errorf("a remote server without permission: %v %v", ok, err)
	}
	stored, err := f.reg.SetRegistryServers(ctx, "ghcr.io", []string{"web1", "WEB1"})
	if err != nil || len(stored) != 1 || stored[0] != "Web1" {
		t.Fatalf("set: %v %v (the stored spelling must be the registry's, once)", stored, err)
	}
	if ok, _ := RegistryAllowedOn(ctx, f.st.R, "ghcr.io", "Web1"); !ok {
		t.Error("the permission does not apply")
	}
	if ok, _ := RegistryAllowedOn(ctx, f.st.R, "quay.io", "Web1"); ok {
		t.Error("a permission leaked to another registry")
	}
	// Unknown server, unknown registry, a pending server and too many names are refused whole.
	if _, err := f.reg.SetRegistryServers(ctx, "ghcr.io", []string{"nosuch"}); err == nil {
		t.Error("unknown server")
	}
	if _, err := f.reg.SetRegistryServers(ctx, "nosuch.io", []string{"web1"}); err == nil {
		t.Error("unknown registry")
	}
	if _, err := f.reg.Add(ctx, "pend", 0, false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.reg.SetRegistryServers(ctx, "ghcr.io", []string{"pend"}); err == nil {
		t.Error("a pending server")
	}
	if got, _ := RegistryServers(ctx, f.st.R, "ghcr.io"); len(got) != 1 {
		t.Errorf("a refused set changed the list: %v", got)
	}
	if _, err := f.reg.SetRegistryServers(ctx, "ghcr.io", make([]string, 17)); err == nil {
		t.Error("17 names")
	}
	// Clearing is an empty list.
	if _, err := f.reg.SetRegistryServers(ctx, "ghcr.io", nil); err != nil {
		t.Fatal(err)
	}
	if ok, _ := RegistryAllowedOn(ctx, f.st.R, "ghcr.io", "Web1"); ok {
		t.Error("the permission survived an empty list")
	}
}
