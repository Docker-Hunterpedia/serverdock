package deploy

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
)

func instanceIPs(t *testing.T, g interface {
	Helper()
}, q queryer, deploy int64) string {
	g.Helper()
	var s string
	if err := q.QueryRowContext(context.Background(), `SELECT COALESCE(group_concat(k || ':' || process || '/' || replica || '=' || ip || '/' || live, ' '), '')
		FROM (SELECT * FROM deploy_instances WHERE deploy_id = ? ORDER BY k)`, deploy).Scan(&s); err != nil {
		s = err.Error()
	}
	return s
}

func TestInstancesAreTheMainCopiesThenEachProcess(t *testing.T) {
	got := []string{}
	for _, i := range slotsOf(3, []Process{{Name: "worker", Replicas: 2}, {Name: "cron", Replicas: 1}}) {
		got = append(got, i.label())
	}
	if strings.Join(got, " ") != "web.1 web.2 web.3 worker.1 worker.2 cron.1" {
		t.Fatal(got)
	}
	if one := slotsOf(0, nil); len(one) != 1 || one[0].k != 1 || one[0].label() != "web.1" {
		t.Fatal(one)
	}
}

func TestFurtherContainersEndInTheirNumber(t *testing.T) {
	for k, want := range map[int]string{0: "sd-p-web-d7-a2", 1: "sd-p-web-d7-a2", 2: "sd-p-web-d7-a2-i2", 20: "sd-p-web-d7-a2-i20"} {
		if got := instanceContainerName("p", "web", 7, 2, k); got != want {
			t.Errorf("k=%d: %s", k, got)
		}
	}
}

func TestAllocatorTakesAllAddressesOrNone(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	svc := addService(t, st, "web")
	a := newAlloc(t, st, &fakeDocker{})
	slots := slotsOf(2, []Process{{Name: "worker", Replicas: 1}})

	d1 := running(t, st, svc, 1)
	ips, err := a.AllocateAll(ctx, d1, slots)
	if err != nil || len(ips) != 3 || ips[0].String() != "10.250.0.2" || ips[2].String() != "10.250.0.4" {
		t.Fatal(ips, err)
	}
	var first string
	st.R.QueryRow(`SELECT ip FROM deploys WHERE id = ?`, d1).Scan(&first)
	if got, want := instanceIPs(t, t, st.R, d1), "1:/1=10.250.0.2/1 2:/2=10.250.0.3/1 3:worker/1=10.250.0.4/1"; got != want || first != "10.250.0.2" {
		t.Fatal(got, first)
	}

	// Another live deploy takes none of them, and a retry writes its own rows again.
	d2 := running(t, st, addService(t, st, "other"), 1)
	for range 2 {
		ips, err = a.AllocateAll(ctx, d2, slots)
		if err != nil || ips[0].String() != "10.250.0.5" || ips[2].String() != "10.250.0.7" {
			t.Fatal(ips, err)
		}
	}

	// The version that serves keeps all of them held after it ended.
	mustExec(t, st, `UPDATE deploys SET status = 'succeeded' WHERE id = ?`, d1)
	mustExec(t, st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d1, svc)
	d3 := running(t, st, addService(t, st, "third"), 1)
	if ips, err = a.AllocateAll(ctx, d3, slotsOf(1, nil)); err != nil || ips[0].String() != "10.250.0.8" {
		t.Fatal(ips, err)
	}

	// Too few free addresses: nothing is kept, not even the ones there were.
	small := NewAllocator(st, &fakeDocker{subnet: "10.250.9.0/29"}, fixedSubnet{netip.MustParsePrefix("10.250.9.0/29")})
	d4 := running(t, st, addService(t, st, "fourth"), 1)
	_, err = small.AllocateAll(ctx, d4, slotsOf(10, nil))
	var de *Error
	if !errors.As(err, &de) || de.Code != CodeIPPoolExhausted {
		t.Fatal(err)
	}
	var ip *string
	st.R.QueryRow(`SELECT ip FROM deploys WHERE id = ?`, d4).Scan(&ip)
	if instanceIPs(t, t, st.R, d4) != "" || ip != nil {
		t.Fatal("addresses of a refused allocation stayed", instanceIPs(t, t, st.R, d4), ip)
	}
}

func TestAllocatorPassesOverAnAddressAnotherDeployTookMeanwhile(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	sa, sb := addService(t, st, "a"), addService(t, st, "b")
	ia, ib := running(t, st, sa, 1), running(t, st, sb, 1)
	a1, a2 := newAlloc(t, st, &fakeDocker{}), newAlloc(t, st, &fakeDocker{})
	a1.beforeWrite = func(netip.Addr) {
		a1.beforeWrite = nil
		// On its own goroutine, as another deploy is: the lock checker is per goroutine.
		done := make(chan error)
		go func() {
			_, err := a2.AllocateAll(ctx, ib, slotsOf(2, nil))
			done <- err
		}()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	got, err := a1.AllocateAll(ctx, ia, slotsOf(2, nil))
	if err != nil || got[0].String() != "10.250.0.4" || got[1].String() != "10.250.0.5" {
		t.Fatal(got, err, instanceIPs(t, t, st.R, ib))
	}
}
