//go:build linux

package main

import (
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostssh"
)

// D2: what is refused, from sshd's settings and the keys that are there.
func TestSSHRefusal(t *testing.T) {
	_, fp := accessKey(1)
	ops := sshAccount{shellAccount: shellAccount{Name: "ops"}, sudo: true}
	root := sshAccount{shellAccount: shellAccount{Name: "root"}, root: true}
	keys := func(names ...string) map[string][]keysFile {
		out := map[string][]keysFile{}
		for _, n := range names {
			out[n] = []keysFile{{Keys: []hostssh.KeyLine{{Type: "ssh-ed25519", Fingerprint: fp}}}}
		}
		return out
	}
	stock := hostjob.SSHDConfig{OK: true, PubkeyAuth: true, PasswordAuth: true, KbdInteractive: "no", PermitRootLogin: "yes", AuthMethods: []string{"any"}}
	own := hostjob.SSHSettings{Password: "own", Root: "own"}
	off := hostjob.SSHSettings{Password: "off", Root: "own"}
	rootOff := hostjob.SSHSettings{Password: "own", Root: "off"}
	rootKeys := hostjob.SSHSettings{Password: "own", Root: "keys"}
	noLogin := stock
	noLogin.PermitRootLogin = "no"
	twoSteps := stock
	twoSteps.AuthMethods = []string{"publickey,password"}
	for name, c := range map[string]struct {
		conf     hostjob.SSHDConfig
		unsure   []string
		accounts []sshAccount
		keys     map[string][]keysFile
		next     hostjob.SSHSettings
		want     string
	}{
		"no key":                    {stock, nil, []sshAccount{ops}, nil, off, hostjob.ReasonSSHNoKey},
		"unsure":                    {stock, []string{hostjob.UnsureMatch}, []sshAccount{ops}, keys("ops"), off, hostjob.ReasonSSHUnsure},
		"sshd does not answer":      {hostjob.SSHDConfig{}, nil, []sshAccount{ops}, keys("ops"), off, hostjob.ReasonSSHUnsure},
		"a key alone is not enough": {twoSteps, nil, []sshAccount{ops}, keys("ops"), off, hostjob.ReasonSSHMethods},
		"root is the only one":      {stock, nil, []sshAccount{root}, keys("root"), rootOff, hostjob.ReasonSSHRootOnly},
		"keys never loosens a no":   {noLogin, nil, []sshAccount{ops}, keys("ops"), rootKeys, hostjob.ReasonSSHLoosens},
	} {
		s := sshState{conf: c.conf, unsure: c.unsure}
		if got := sshRefusal(s, c.accounts, c.keys, own, c.next); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestSSHRanks(t *testing.T) {
	if rootRank("without-password") != rootRank("prohibit-password") {
		t.Error("the two words are one value")
	}
	before := hostjob.SSHDConfig{OK: true, PasswordAuth: true, KbdInteractive: "yes", PermitRootLogin: "yes"}
	if !stricter(before, wanted(before, hostjob.SSHSettings{Password: "off", Root: "own"})) ||
		stricter(before, before) {
		t.Error("stricter")
	}
	if !mixed(hostjob.SSHSettings{Password: "off", Root: "own"}, hostjob.SSHSettings{Password: "own", Root: "off"}) ||
		mixed(hostjob.SSHSettings{Password: "off", Root: "own"}, hostjob.SSHSettings{Password: "own", Root: "own"}) {
		t.Error("mixed")
	}
	for in, want := range map[string]string{"0.0.0.0:22": "*:22", "[::]:22": "*:22", "10.0.0.1:2222": "10.0.0.1:2222"} {
		if got, ok := place(in); !ok || got != want {
			t.Errorf("%s: %s %v", in, got, ok)
		}
	}
}
