package movein

import (
	"fmt"
	"slices"
	"testing"
)

func TestRecordsStandBesideTheReport(t *testing.T) {
	r := Report{ProxyRead: true, Apps: []App{
		{ID: "a", Name: "web-1a2b"},
		{ID: "b", Name: "shop-api-1", Stack: "shop", Labels: map[string]string{"com.docker.compose.service": "api"}},
		{ID: "c", Name: "db-3c4d"},
	}}
	rec := Records{
		Apps: []RecordApp{{AppName: "web-1a2b", Kind: "application", Source: "github", BuildType: "dockerfile"},
			{AppName: "shop", Kind: "compose", Source: "raw"}, {AppName: "db-3c4d", Kind: "database", Engine: "postgres"}},
		Logins: []RecordLogin{{AppName: "web-1a2b", User: "u", Hash: "planted-hash"}},
		Domains: []RecordDomain{{AppName: "web-1a2b", Host: "web.example.com", StripPath: true},
			{AppName: "shop", Service: "api", Host: "api.example.com", ForwardAuth: true, Middlewares: true, EntryPoint: true},
			{AppName: "gone", Host: "old.example.com", Off: true}},
	}
	byApp, hosts, of := Attach(r, rec)
	if byApp["a"].Source != "git" || byApp["c"].Source != "image" || len(byApp) != 2 || of["b"].AppName != "shop" {
		t.Errorf("%+v %+v", byApp, of)
	}
	want := []Host{
		{Name: "web.example.com", App: "a", Source: SourceRecords, Locks: []string{LockBasicAuth, LockStripPrefix}},
		{Name: "api.example.com", App: "b", Source: SourceRecords, Locks: []string{LockForwardAuth, LockOther}, OtherLock: true},
		{Name: "old.example.com", Source: SourceRecords, OtherLock: true},
	}
	if !slices.EqualFunc(hosts, want, func(a, b Host) bool { return fmt.Sprint(a) == fmt.Sprint(b) }) {
		t.Errorf("%+v", hosts)
	}
	if s := fmt.Sprintf("%v %+v %#v %s", rec, rec, rec, &rec); s != "[records] [records] [records] [records]" {
		t.Errorf("%s", s)
	}
}
