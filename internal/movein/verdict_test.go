package movein

import (
	"slices"
	"testing"
)

const host = "app.example.com"

var answered = map[string]Answer{host: {Answered: true, Status: 200}}

func report(hosts ...Host) Report { return Report{Kind: "dokploy", ProxyRead: true, Hosts: hosts} }

func rule(source string, locks ...string) Host {
	return Host{Name: host, App: "a", Source: source, Locks: locks}
}

func TestSignIns(t *testing.T) {
	cases := []struct {
		name    string
		report  Report
		records []Host
		answers map[string]Answer
		want    SignIn
	}{
		{"nothing anywhere and 200", report(rule(SourceFiles)), nil, answered, SignInNone},
		{"records agree", report(rule(SourceFiles)), []Host{rule("")}, answered, SignInNone},
		{"basic auth in a file only", report(rule(SourceFiles, LockBasicAuth)), []Host{rule("")}, answered, SignInRequired},
		{"basic auth in a label only", report(rule(SourceLabels, LockBasicAuth)), nil, answered, SignInRequired},
		{"basic auth in the records only", report(rule(SourceFiles)), []Host{rule("", LockBasicAuth)}, answered, SignInRequired},
		{"forward auth", report(rule(SourceFiles, LockForwardAuth)), nil, answered, SignInRequired},
		{"a redirect to https is no lock", report(rule(SourceFiles, LockRedirect)), nil, answered, SignInNone},
		{"another middleware", report(rule(SourceFiles, LockOther)), nil, answered, SignInUnknown},
		{"an address list", report(rule(SourceFiles, LockIPAllowList)), nil, answered, SignInUnknown},
		{"another lock", report(Host{Name: host, Source: SourceFiles, OtherLock: true}), nil, answered, SignInUnknown},
		{"a proxy file not read", Report{Hosts: []Host{rule(SourceFiles)}}, nil, answered, SignInUnknown},
		{"in the records only", report(), []Host{rule("")}, answered, SignInUnknown},
		{"not in the records", report(rule(SourceFiles)), []Host{}, answered, SignInUnknown},
		{"401 and no rule", report(rule(SourceFiles)), nil, map[string]Answer{host: {Answered: true, Status: 401}}, SignInUnknown},
		{"403 and no rule", report(rule(SourceFiles)), nil, map[string]Answer{host: {Answered: true, Status: 403}}, SignInUnknown},
		{"sent to another host", report(rule(SourceFiles)), nil, map[string]Answer{host: {Answered: true, Status: 302, RedirectHost: "login.example.com"}}, SignInUnknown},
		{"a failed handshake", report(rule(SourceFiles)), nil, map[string]Answer{host: {}}, SignInUnknown},
		{"not asked", report(rule(SourceFiles)), nil, nil, SignInUnknown},
		{"200 does not undo a rule", report(rule(SourceFiles, LockBasicAuth)), nil, answered, SignInRequired},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := SignIns(c.report, HostFacts{Records: c.records, Answers: c.answers})
			if len(got) != 1 || got[0].SignIn != c.want {
				t.Errorf("%+v", got)
			}
		})
	}
}

// image is an app from a registry, which moves by itself.
func image(id string, mounts ...Mount) App {
	return App{ID: id, Name: id, Image: id + ":1", FromRegistry: Yes, Copies: 1, Running: 1, Mounts: mounts}
}

func TestVerdicts(t *testing.T) {
	vol := func(name string) Mount { return Mount{Type: "volume", Source: name, Target: "/data"} }
	cases := []struct {
		name  string
		app   func(*App)
		rec   *Record
		hosts []Host
		want  Verdict
		codes []string
	}{
		{name: "an image from a registry", want: Moves},
		{name: "a second copy", app: func(a *App) { a.Copies = 3 }, want: Moves, codes: []string{"one_copy"}},
		{name: "built here, no records", app: func(a *App) { a.FromRegistry = No }, want: NeedsYou, codes: []string{"source_unknown"}},
		{name: "not known where from", app: func(a *App) { a.FromRegistry = Unknown }, want: NeedsYou, codes: []string{"source_unknown"}},
		{name: "git with a Dockerfile", rec: &Record{Source: "git", BuildType: "dockerfile"}, want: NeedsYou, codes: []string{"connect_git"}},
		{name: "git with nixpacks", rec: &Record{Source: "git", BuildType: "nixpacks"}, want: NeedsYou, codes: []string{"build"}},
		{name: "another source", rec: &Record{Source: "other"}, want: NeedsYou, codes: []string{"build"}},
		{name: "a private image", rec: &Record{Source: "image", NeedsLogin: true}, want: NeedsYou, codes: []string{"registry_login"}},
		{name: "privileged", app: func(a *App) { a.Privileged = true }, want: Stays, codes: []string{"privileged"}},
		{name: "a device", app: func(a *App) { a.Devices = true }, want: Stays, codes: []string{"devices"}},
		{name: "a capability", app: func(a *App) { a.CapAdd = true }, want: Stays, codes: []string{"capabilities"}},
		{name: "the host's network", app: func(a *App) { a.HostNetwork = true }, want: Stays, codes: []string{"host_network"}},
		{name: "the Docker socket", app: func(a *App) {
			a.DockerSocket = true
			a.Mounts = []Mount{{Type: "bind", Source: dockerSocket, Target: dockerSocket}}
		}, want: Stays, codes: []string{"docker_socket"}},
		{name: "a folder of the server", app: func(a *App) { a.Mounts = []Mount{{Type: "bind", Source: "/srv/data"}} }, want: NeedsYou, codes: []string{"bind"}},
		{name: "a file mount of the panel", app: func(a *App) {
			a.Mounts = []Mount{{Type: "bind", Source: "/etc/dokploy/applications/web-1a2b/files/app.conf"}}
		}, want: Moves},
		{name: "a path that only starts like one", app: func(a *App) {
			a.Mounts = []Mount{{Type: "bind", Source: "/etc/dokploy/applications/web/files/../../../shadow"}}
		}, want: NeedsYou, codes: []string{"bind"}},
		{name: "basic auth", hosts: []Host{rule(SourceFiles, LockBasicAuth)}, want: NeedsYou, codes: []string{"set_login"}},
		{name: "forward auth", hosts: []Host{rule(SourceFiles, LockForwardAuth)}, want: NeedsYou, codes: []string{"forward_auth"}},
		{name: "strip prefix", hosts: []Host{rule(SourceFiles, LockStripPrefix)}, want: NeedsYou, codes: []string{"proxy_rule"}},
		{name: "stays wins over needs you", app: func(a *App) { a.Privileged = true; a.FromRegistry = No }, want: Stays, codes: []string{"privileged", "source_unknown"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := image("a")
			if c.app != nil {
				c.app(&a)
			}
			r := report(c.hosts...)
			r.Apps = []App{a}
			records := map[string]Record{}
			if c.rec != nil {
				records["a"] = *c.rec
			}
			got := Verdicts(r, records, HostFacts{Answers: answered})[0]
			var codes []string
			for _, x := range got.Reasons {
				codes = append(codes, x.Code)
				if x.Text == "" {
					t.Error("a reason without words")
				}
			}
			if got.Verdict != c.want || !slices.Equal(codes, c.codes) {
				t.Errorf("%s %v", got.Verdict, codes)
			}
		})
	}

	t.Run("two apps write one volume", func(t *testing.T) {
		r := report()
		r.Apps = []App{image("a", vol("v")), image("b", vol("v"))}
		for _, v := range Verdicts(r, nil, HostFacts{}) {
			if v.Verdict != Stays {
				t.Errorf("%+v", v)
			}
		}
		r.Apps[1].Mounts[0].ReadOnly = true
		if v := Verdicts(r, nil, HostFacts{})[0]; v.Verdict != Moves {
			t.Errorf("one writer: %+v", v)
		}
	})
}

// Routes by path are normal: each app of a name gets that name's verdict, and a locked
// name that cannot be matched keeps every app from moving by itself (security review R2).
func TestEveryAppOfANameGetsItsVerdict(t *testing.T) {
	at := func(app, path string, locks ...string) Host {
		return Host{Name: host, Path: path, App: app, Source: SourceFiles, Locks: locks}
	}
	apps := []App{image("a"), image("b"), image("c")}
	check := func(name string, r Report, f HostFacts, want map[string][]string) {
		t.Helper()
		r.Apps, r.ProxyRead, f.Answers = apps, true, answered
		for _, v := range Verdicts(r, nil, f) {
			var codes []string
			for _, x := range v.Reasons {
				codes = append(codes, x.Code)
			}
			if !slices.Equal(codes, want[v.ID]) {
				t.Errorf("%s, app %s: %v", name, v.ID, codes)
			}
		}
	}
	check("a lock on one path", Report{Hosts: []Host{at("a", "/"), at("b", "/admin", LockForwardAuth)}}, HostFacts{},
		map[string][]string{"a": {"forward_auth"}, "b": {"forward_auth"}})
	all := []string{"unmatched_host"}
	for _, app := range []string{"", "a-service-nobody-has"} {
		check("a locked name of no app", Report{Hosts: []Host{at(app, "", LockBasicAuth)}}, HostFacts{},
			map[string][]string{"a": all, "b": all, "c": all})
	}
	check("an open name of no app", Report{Hosts: []Host{at("", "")}}, HostFacts{}, nil)
	check("the records count too", Report{}, HostFacts{Records: []Host{at("c", "", LockStripPrefix)}},
		map[string][]string{"c": {"set_login", "proxy_rule"}})
	got := SignIns(Report{Apps: apps, ProxyRead: true, Hosts: []Host{at("a", "/"), at("b", "/x"), at("", "/y")}}, HostFacts{Answers: answered})
	if len(got) != 1 || !slices.Equal(got[0].Apps, []string{"a", "b"}) || !got[0].Unmatched {
		t.Errorf("%+v", got)
	}
	for _, status := range []int{407, 500, 502} {
		got = SignIns(Report{ProxyRead: true, Hosts: []Host{at("a", "")}}, HostFacts{Answers: map[string]Answer{host: {Answered: true, Status: status}}})
		if got[0].SignIn != SignInUnknown {
			t.Errorf("%d: %+v", status, got)
		}
	}
}

func TestGroups(t *testing.T) {
	apps := []App{
		{ID: "1", Name: "web", Uses: []string{"db"}},
		{ID: "2", Name: "db"},
		{ID: "3", Name: "files", Mounts: []Mount{{Type: "volume", Source: "v"}}},
		{ID: "4", Name: "backup", Mounts: []Mount{{Type: "volume", Source: "v", ReadOnly: true}}},
		{ID: "5", Name: "s-a", Stack: "shop"},
		{ID: "6", Name: "s-b", Stack: "shop"},
		{ID: "7", Name: "alone", Uses: []string{"not-here"}, Mounts: []Mount{{Type: "bind", Source: "v"}}},
	}
	got := Groups(apps)
	want := [][]string{{"1", "2"}, {"3", "4"}, {"5", "6"}, {"7"}}
	if !slices.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Errorf("%v", got)
	}
}

func TestLinksMatchWholeNamesOnly(t *testing.T) {
	names := []string{"db", "my-db", "cache", "web"}
	values := []string{
		"postgres://u:invented@my-db:5432/x",
		"db.example.com mydb db_1 webhook",
		"redis://cache",
	}
	if got := Links(values, names); !slices.Equal(got, []string{"cache", "my-db"}) {
		t.Errorf("%v", got)
	}
}

func TestRoom(t *testing.T) {
	vol := Mount{Type: "volume", Source: "v", Bytes: 2 << 30}
	a := App{ID: "a", Image: "x", ImageBytes: 1 << 30, Running: 1, MemoryUse: 100 << 20, Mounts: []Mount{vol}}
	b := App{ID: "b", Image: "x", ImageBytes: 1 << 30, Running: 1, MemoryLimit: 64 << 20, Mounts: []Mount{vol}}
	r := RoomFor([]App{a, b}, 10<<30, 1<<30)
	// One volume and one image once, plus what stays free; 200 MB, the limit of 64 MB and 100 MB.
	if r.DiskNeed != 4<<30 || r.MemoryNeed != (200+64+100)<<20 || r.Disk != Yes || r.Memory != Yes {
		t.Errorf("%+v", r)
	}
	if r := RoomFor([]App{a}, 1<<30, 1<<20); r.Disk != No || r.Memory != No {
		t.Errorf("%+v", r)
	}
	if r := RoomFor([]App{a}, -1, -1); r.Disk != Unknown || r.Memory != Unknown {
		t.Errorf("%+v", r)
	}
	a.MemoryUse, a.Mounts = 0, []Mount{{Type: "volume", Source: "w", Bytes: -1}}
	if r := RoomFor([]App{a}, 10<<30, 1<<30); r.Disk != Unknown || r.Memory != Unknown || r.MemoryNeed != MinCopyMemory+MemoryKept {
		t.Errorf("%+v", r)
	}
}
