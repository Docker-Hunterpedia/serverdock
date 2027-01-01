package deploy

import (
	"strings"
	"testing"
)

// While a load fills the database nothing opens it to the outside: the port would open as the
// dump left the accounts, when the load ends (plan 0057).
func TestNoAccessFromOutsideWhileDataIsLoaded(t *testing.T) {
	a := newAccessRig(t)
	if _, err := a.st.W.Exec(`INSERT INTO loads(id, service_id, kind, state, name, bytes, created_by, session_id, created_at)
		SELECT 'a', id, 'database', 'running', 'f', 1, '1', 's', 'x' FROM services LIMIT 1`); err != nil {
		t.Fatal(err)
	}
	_, err := callAs[PortChangeOut](a.svcRig, adminActor(), "databases.open_access", openIn)
	if err == nil || !strings.Contains(err.Error(), "being loaded") {
		t.Errorf("open_access during a load: %v", err)
	}
	if a.rows() != 0 {
		t.Error("a port was saved")
	}
}
