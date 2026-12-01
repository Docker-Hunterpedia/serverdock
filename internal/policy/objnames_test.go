package policy

import "testing"

const objInst = "0123456789abcdef0123456789abcdef"

func TestObjectNames(t *testing.T) {
	if got := ProjectNetworkName(objInst, 3); got != "serverdock-01234567-p3" {
		t.Fatal(got)
	}
	for _, n := range []string{"serverdock-01234567-p3", "serverdock-01234567-p999999999999999999"} {
		if _, ok := ParseProjectNetworkName(objInst, n); !ok {
			t.Errorf("%s refused", n)
		}
	}
	for _, n := range []string{"serverdock-01234567", "serverdock-01234567-p", "serverdock-01234567-p0", "serverdock-01234567-p03",
		"serverdock-01234567-p-1", "serverdock-01234567-p+1", "serverdock-01234567-p3 ", "serverdock-ffffffff-p3", "serverdock-01234567-p1000000000000000000"} {
		if _, ok := ParseProjectNetworkName(objInst, n); ok {
			t.Errorf("%q accepted", n)
		}
	}
	if err := CheckVolumeDockerName(objInst, 7, VolumeDockerName(objInst, 7, "data")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		svc  int64
		name string
	}{
		{7, VolumeDockerName(objInst, 8, "data")}, {7, VolumeDockerName(objInst, 70, "data")}, {7, VolumeDockerName(objInst, 7, "")},
		{7, VolumeDockerName(objInst, 7, "Data")}, {7, VolumeDockerName(objInst, 7, "a/b")}, {0, VolumeDockerName(objInst, 0, "data")},
		{7, "data"}, {7, VolumeDockerName("ffffffffffffffffffffffffffffffff", 7, "data")},
	} {
		if CheckVolumeDockerName(objInst, c.svc, c.name) == nil {
			t.Errorf("%d %q accepted", c.svc, c.name)
		}
	}
}
