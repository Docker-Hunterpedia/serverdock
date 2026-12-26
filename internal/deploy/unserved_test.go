package deploy

import "testing"

// A held forward is never one to open, and an unreadable table is an error, not "none".
func TestForwardsToOpenFailsClosed(t *testing.T) {
	st := openStore(t)
	app := addService(t, st, "web")
	mustExec(t, st, `INSERT INTO port_forwards(service_id, proto, public_port, container_port, mode, allow_json, held, created_at, updated_at)
		VALUES (?, 'tcp', 5000, 4000, 'plain', '["192.0.2.0/24"]', 0, 1, 1), (?, 'tcp', 5001, 4001, 'plain', '["192.0.2.0/24"]', 1, 1, 1)`, app, app)
	list, err := forwardsToOpen(t.Context(), st.R)
	if err != nil || len(list) != 1 || list[0].database {
		t.Fatalf("%+v %v", list, err)
	}
	st.Close()
	if _, err := DatabaseAccessOpen(t.Context(), st.R); err == nil {
		t.Error("an unreadable database was read as closed")
	}
}
