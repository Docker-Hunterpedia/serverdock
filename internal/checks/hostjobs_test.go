package checks

import (
	"context"
	"testing"
)

func TestHostJobsAvailabilityAndCheck(t *testing.T) {
	rel := func() *memFS {
		return newMemFS().file("/etc/os-release", "ID=ubuntu\nVERSION_ID=\"24.04\"\n", 0o644, 0, 0)
	}
	on := func(m *memFS) *memFS {
		for _, s := range HostJobsSockets {
			m.file(HostJobsUnitPath(s), UnitHeader+"\n[Socket]\n", 0o644, 0, 0)
			m.file(HostJobsWantsPath(s), UnitHeader, 0o644, 0, 0)
		}
		return m.file("/etc/passwd", "root:x:0:0::/root:/bin/sh\n"+JournalUser+":x:989:190::/nonexistent:/usr/sbin/nologin\n", 0o644, 0, 0)
	}
	foreign := on(rel())
	foreign.file(HostJobsUnitPath(HostJobSocketName), "[Socket]\n", 0o644, 0, 0)
	unlinked := on(rel())
	delete(unlinked.nodes, HostJobsWantsPath(HostReadSocketName))
	noUser := on(rel())
	noUser.file("/etc/passwd", "root:x:0:0::/root:/bin/sh\n", 0o644, 0, 0)
	for name, c := range map[string]struct {
		fs    *memFS
		want  string
		state State
	}{
		"on":             {on(rel()), HostJobsOn, Ok},
		"not set up":     {rel(), HostJobsNotSetUp, Ok},
		"off":            {on(rel()).file(HostJobsOffMarker, "x", 0o644, 0, 0), HostJobsOff, Ok},
		"a foreign file": {foreign, HostJobsNotSetUp, Ok},
		"a missing link": {unlinked, HostJobsNotSetUp, Ok},
		"no user":        {noUser, HostJobsOn, Warn},
		"container":      {on(rel()).file("/.dockerenv", "", 0o644, 0, 0), HostJobsUnavailable, Ok},
	} {
		if got := HostJobsAvailability(c.fs); got != c.want {
			t.Errorf("%s: %s", name, got)
		}
		res := (&runner{ctx: context.Background(), env: Env{FS: c.fs}}).checkHostJobs()
		if len(res) != 1 || res[0].State != c.state {
			t.Errorf("%s: %+v", name, res)
		}
	}
}
