package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
)

// The other half of the pause after a returned restore (plan 0054): an update started now
// would add its starts to those of the restore, and systemd may give up.
func TestNoUpdateShortlyAfterAReturnedRestore(t *testing.T) {
	data := t.TempDir()
	if err := statebackup.WriteJournal(data, &statebackup.Journal{Format: statebackup.JournalFormat, ID: "0123456789abcdef", Kind: statebackup.KindRestore,
		Phase: statebackup.PhaseReturned, Source: "server", Kept: "pre-restore-20260101T000000.000Z", Error: "it did not start",
		Started: time.Now().Add(-10 * time.Minute), Ended: time.Now().Add(-9 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	m := &maintenance{data: data}
	if _, err := m.startUpdate(context.Background(), "0.3.0"); err == nil || !strings.Contains(err.Error(), "try again at") {
		t.Fatalf("an update right after a returned restore: %v", err)
	}
}
