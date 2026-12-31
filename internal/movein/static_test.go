package movein

import "testing"

func TestStaticSettingsFromArguments(t *testing.T) {
	static := StaticFromArgs([]string{"--ping=true", "--api.dashboard=true", "--api.insecure=false",
		"--entrypoints.http.address=:80", "--entrypoints.https.address=:443", "--entrypoints.https.http3",
		"--providers.docker=true", "--providers.docker.exposedbydefault=false",
		"--providers.file.directory=/traefik/dynamic/", "--providers.file.watch=true", "traefik"})
	r := ReadRules(Proxy{Static: static, Files: map[string][]byte{"a.yml": []byte("http:\n  routers:\n    r:\n      rule: Host(`app.example.com`)\n      entryPoints: [https]\n")}})
	if !r.Complete || r.APIOpen != No || len(r.Hosts) != 1 || r.Hosts[0].OtherLock {
		t.Fatalf("%s\n%+v", static, r)
	}
	if got := FileFolder(static); got != "/traefik/dynamic" {
		t.Errorf("%q", got)
	}
	// A sign-in on an entry point counts.
	static = StaticFromArgs([]string{"--entrypoints.https.address=:443", "--entrypoints.https.http.middlewares=gone@file"})
	r = ReadRules(Proxy{Static: static, Files: map[string][]byte{"a.yml": []byte("http:\n  routers:\n    r:\n      rule: Host(`app.example.com`)\n")}})
	if len(r.Hosts) != 1 || len(r.Hosts[0].Locks) != 1 {
		t.Fatalf("%+v", r)
	}
}
