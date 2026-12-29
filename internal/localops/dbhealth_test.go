package localops

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

// The questions are constants and nothing from a person reaches them (plan 0064 A2). A change
// of one is a change to what runs as a database's superuser: review it (A3), then set the sum.
func TestHealthQuestionsArePinned(t *testing.T) {
	all := pgBounds + pgReadOnly + pgLibs + pgNumbers + pgSlowRead(false) + pgSlowRead(true) + pgSetup + pgReset +
		myBounds + myNumbers + mySlowRead(false) + mySlowRead(true) + redisSlowScript + mongoScript
	sum := sha256.Sum256([]byte(all))
	if got := hex.EncodeToString(sum[:]); got != "5043742e7a6624616bc8d7a95e9c30772e1d443e5524ac9c1c147e7f647d7d72" {
		t.Errorf("the questions of database health changed: %s", got)
	}
}
