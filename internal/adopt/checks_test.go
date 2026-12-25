package adopt

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

type fakeHost struct{}

func (fakeHost) Facts(context.Context) (dockerapi.HostFacts, error) {
	return dockerapi.HostFacts{MemTotal: 1 << 30, NCPU: 1}, nil
}

// Whatever a deploy would refuse, the dry run refuses, while the old app still runs: one case
// for each rule. Each text names the rule and holds no value and no content.
func TestAdoptPlanRefusesWhatADeployWould(t *testing.T) {
	const marker = "MARKERcontent77"
	web := func(f func(*agentops.AdoptContainer)) func(*world) {
		return func(w *world) { w.edit("a", f) }
	}
	file := func(data []byte, size int64) func(*world) {
		return func(w *world) {
			w.files["/etc/web.conf"] = data
			w.edit("a", func(c *agentops.AdoptContainer) { c.Mounts[1].FileBytes = size })
		}
	}
	long := strings.Repeat(marker, 6000) // over 64 KiB
	for name, c := range map[string]struct {
		set  func(*world)
		want []string
	}{
		"a file inside a mount": {web(func(c *agentops.AdoptContainer) {
			c.Mounts[1].Target = "/srv/web.conf"
		}), []string{"/srv/web.conf is mounted inside the mount at /srv", "put the file into", "check again"}},
		"a file that is too large": {file(nil, policy.MaxFileBytes+1), []string{"at most 32 KiB"}},
		"a file that is not text":  {file([]byte{0xff, 'x'}, 2), []string{"UTF-8 text"}},
		"a file with a NUL":        {file([]byte(marker+"\x00"), 16), []string{"without NUL"}},
		"files over 48 KiB together": {func(w *world) {
			w.files["/etc/web.conf"] = []byte(strings.Repeat("a", 30<<10))
			w.files["/etc/two.conf"] = []byte(strings.Repeat("b", 30<<10))
			w.edit("a", func(c *agentops.AdoptContainer) {
				c.Mounts[1].FileBytes = 30 << 10
				c.Mounts = append(c.Mounts, agentops.AdoptMount{Target: "/etc/two.conf", Kind: agentops.AdoptFile, Source: "/opt/shop/two.conf", FileBytes: 30 << 10})
			})
		}, []string{"48 KiB"}},
		"a variable that is too large": {func(w *world) {
			r := w.raw[id("a")]
			r.Env = []agentops.AdoptValue{{Name: "API_KEY", Value: long}, {Name: "DEBUG", Value: mDbg}}
			w.raw[id("a")] = r
		}, []string{"the variables are over"}},
		"a command that is too long": {func(w *world) {
			r := w.raw[id("a")]
			r.Command = []string{long}
			w.raw[id("a")] = r
		}, []string{"command argument 1"}},
		"a $ before a value": {func(w *world) {
			r := w.raw[id("a")]
			r.Command = []string{"serve", "x$" + mKey}
			w.raw[id("a")] = r
		}, []string{"a $ right before"}},
		"a shell line that cannot be rewritten": {func(w *world) {
			r := w.raw[id("a")]
			r.Health = []string{"CMD-SHELL", "check '" + mKey + "'"}
			w.raw[id("a")] = r
			w.edit("a", func(c *agentops.AdoptContainer) {
				c.Health = &agentops.AdoptHealth{Shell: "check", IntervalNS: 30e9, TimeoutNS: 10e9, Retries: 3}
			})
		}, []string{"health check"}},
		"more memory than the server has": {web(func(c *agentops.AdoptContainer) { c.MemoryB = 8 << 30 }), []string{"memory"}},
		"more CPUs than the server has":   {web(func(c *agentops.AdoptContainer) { c.NanoCPUs = 4_000_000_000 }), []string{"CPU"}},
		"too many mounts": {web(func(c *agentops.AdoptContainer) {
			for i := range policy.MaxMounts {
				c.Mounts = append(c.Mounts, agentops.AdoptMount{Target: "/m" + string(rune('a'+i)), Kind: agentops.AdoptVolume, Source: "v" + string(rune('a'+i))})
			}
		}), []string{"at most 10 mounts"}},
	} {
		g := newStarter(t)
		c.set(g.w)
		p, err := g.invoke(admin(), PlanIn{Containers: []string{id("a")}, Project: "shop"})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		got := reasons(p)
		if p.Ready {
			t.Errorf("%s: ready", name)
		}
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q is not in %q", name, w, got)
			}
		}
		for _, secret := range []string{marker, mKey} {
			if strings.Contains(got, secret) {
				t.Errorf("%s: a value or content is in a reason: %.200s", name, got)
			}
		}
	}
}

// A file that changed after the dry run is judged again on what is read at the start: nothing
// is queued and nothing stops.
func TestAdoptStartJudgesWhatItReadsThen(t *testing.T) {
	g := newStarter(t)
	in := g.input()
	reads := 0
	g.w.on = func(_ context.Context, call string) error {
		if call == "read" {
			if reads++; reads == 2 { // between the start's own dry run and what it stores
				g.w.files["/etc/web.conf"] = []byte{0xff, 0xfe, 'x'}
			}
		}
		return nil
	}
	_, err := g.start(fresh(), in, "shop")
	if err == nil || !strings.Contains(err.Error(), "UTF-8 text") {
		t.Fatalf("err = %v", err)
	}
	if g.count("adoptions") != 0 || g.count("projects") != 0 || len(g.w.calls) != 0 {
		t.Fatalf("something was made: %v", g.w.calls)
	}
}

// The dry run says at each command that it stays readable.
func TestAdoptPlanSaysThatCommandsStayReadable(t *testing.T) {
	g := newStarter(t)
	p, err := g.invoke(admin(), PlanIn{Containers: []string{id("a")}, Project: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	said := 0
	for _, s := range p.Services {
		for _, c := range s.Commands {
			said++
			if !slices.Contains(s.Notes, Finding{c.Field, commandReadable}) {
				t.Errorf("%s: nothing is said at the %s: %+v", s.Name, c.Field, s.Notes)
			}
		}
	}
	if said == 0 || !strings.Contains(commandReadable, "readable") {
		t.Fatal("no command to say it at")
	}
}
