package agentops

import (
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// While a database helper of a service exists, none of its containers is started or
// restarted: two servers on one volume can destroy it.
func TestStartAndRestartRefusedWhileAHelperExists(t *testing.T) {
	r := newRig(t)
	made, err := r.create(goodCreate())
	if err != nil {
		t.Fatal(err)
	}
	helper := func(service string) {
		r.fd.mu.Lock()
		defer r.fd.mu.Unlock()
		r.fd.containers = append(r.fd.containers, &fakeContainer{ID: "f000000000000000000000000000000000000000000000000000000000000000",
			Labels: map[string]string{LabelInstance: testInstance, LabelConvert: "4", LabelConvertService: service}})
	}
	helper("8") // another service's helper is no reason
	if err := r.cl.ContainerStart(ctx5(t), made.ID); err != nil {
		t.Fatal(err)
	}
	helper("7")
	wantCode(t, r.cl.ContainerStart(ctx5(t), made.ID), agent.CodeConflict)
	wantCode(t, r.cl.ContainerRestart(ctx5(t), made.ID, 1), agent.CodeConflict)
}

// A volume name with a part is only ever checked or made new, never ensured, and is removed
// like any other of the service.
func TestVolumeNamesWithAPart(t *testing.T) {
	r := newRig(t)
	name := volName7 + ".0a1b2c3d"
	_, err := r.cl.VolumeEnsure(ctx5(t), name, 7)
	wantCode(t, err, agent.CodeInvalid)
	wantCode(t, r.cl.VolumeMustExist(ctx5(t), name, 7), agent.CodeNotFound)
	if err := r.cl.VolumeCreateNew(ctx5(t), name, 7); err != nil {
		t.Fatal(err)
	}
	if err := r.cl.VolumeMustExist(ctx5(t), name, 7); err != nil {
		t.Fatal(err)
	}
	wantCode(t, r.cl.VolumeRemove(ctx5(t), volName7+".zz", 7), agent.CodePolicy)
	if err := r.cl.VolumeRemove(ctx5(t), name, 7); err != nil {
		t.Fatal(err)
	}
}
