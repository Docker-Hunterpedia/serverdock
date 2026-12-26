package build

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// What is free less the margin of the disk's size; without the size the largest margin, and
// without the free space nothing.
func TestUnpackRoom(t *testing.T) {
	const gb = int64(1) << 30
	for _, c := range []struct {
		free, total, want int64
		err               error
	}{
		{free: 10 * gb, total: 20 * gb, want: 9 * gb},
		{free: 10 * gb, total: 40 * gb, want: 8 * gb},
		{free: 10 * gb, total: 500 * gb, want: 5 * gb},
		{free: 10 * gb, total: 0, want: 5 * gb},
		{free: 1 << 60, total: 1 << 60, want: 40 * gb},
		{free: -1, total: 20 * gb, err: ErrNoRoomKnown},
		{free: gb, total: 20 * gb, err: ErrLoadDiskFull},
		{free: 5 * gb, total: 0, err: ErrLoadDiskFull},
	} {
		got, err := UnpackRoom(c.free, c.total)
		if got != c.want || !errors.Is(err, c.err) {
			t.Errorf("UnpackRoom(%d, %d) = %d, %v", c.free, c.total, got, err)
		}
	}
}

// A builder takes the panel's time limit, inside the settings' own bounds, and no upload.
func TestRemoteRequest(t *testing.T) {
	r := req(t)
	r.TimeoutS = 1200
	a, err := Remote(r)
	if err != nil {
		t.Fatal(err)
	}
	back, err := a.Request()
	if err != nil || back.TimeoutS != 1200 || back.Tag != r.Tag || back.Repo.URL != r.Repo.URL {
		t.Fatalf("%+v %v", back, err)
	}
	for _, s := range []int{-1, 1, 299, 7201} {
		a.TimeoutS = s
		if _, err := a.Request(); err == nil {
			t.Errorf("time limit %d is taken", s)
		}
	}
	up := req(t)
	up.Repo, up.Ref, up.Commit, up.Source = Repo{}, "", "", tarSource{}
	if _, err := Remote(up); err == nil {
		t.Error("an uploaded folder went to a builder")
	}
}

type tarSource struct{ Source }

// A preview built on a builder server is held to the same rules there.
func TestRemotePreview(t *testing.T) {
	r := req(t)
	r.Commit = strings.Repeat("a", 40)
	r.Preview = &Preview{Project: 3, Ref: "refs/pull/7/head", Fork: true}
	a, err := Remote(r)
	if err != nil {
		t.Fatal(err)
	}
	back, err := a.Request()
	if err != nil || back.Preview == nil || *back.Preview != *r.Preview {
		t.Fatalf("%+v %v", back.Preview, err)
	}
	a.Token, a.Username = "ghs_secretsecretsecret", "x-access-token"
	if _, err := a.Request(); err == nil {
		t.Error("a fork's preview was given a credential")
	}
}

// `builder off` in another process, between the settings read and the container made: what
// was made goes again.
func TestBuilderTurnedOffWhileItStarts(t *testing.T) {
	f := &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", tar: imageTar("serverdock.invalid/s7:b3")}
	b := newTestBuilder(f, netpolicy.Policy{})
	b.cfg.Settings = func(context.Context) (Settings, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.creates > 0 {
			return Settings{}, &Failure{Code: CodeBuilder, Msg: "this server is not a builder any more"}
		}
		return Defaults(), nil
	}
	_, err := b.Run(context.Background(), req(t), NewLogBuffer(nil), nil)
	if err == nil || !strings.Contains(err.Error(), "not a builder") || f.exists || f.volExists || f.starts != 0 {
		t.Fatalf("%v: container %v, cache %v, starts %d", err, f.exists, f.volExists, f.starts)
	}
}
