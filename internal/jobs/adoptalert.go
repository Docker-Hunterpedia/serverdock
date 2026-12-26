package jobs

import (
	"context"
	"database/sql"
	"strconv"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
)

// AdoptionAlertKey is the one alert of an adoption that needs a person.
func AdoptionAlertKey(adoption int64) string {
	return alerts.KindAdoption + ":" + strconv.FormatInt(adoption, 10)
}

// RecordAttentionTx records the alert of adoption in the transaction that makes it need a
// person, however that came about: a return that failed or panicked, a cancel, a state
// restore. An adoption has one such alert: a later time changes and sends nothing. The server
// sends what was recorded (alerts.Engine.SendRecorded).
func RecordAttentionTx(ctx context.Context, tx *sql.Tx, adoption int64, now time.Time) error {
	key := AdoptionAlertKey(adoption)
	var source, project, reason string
	var there bool
	err := tx.QueryRowContext(ctx, `SELECT source_name, project_name, coalesce(reason, ''), EXISTS (SELECT 1 FROM alerts WHERE key = ?)
		FROM adoptions WHERE id = ?`, key, adoption).Scan(&source, &project, &reason, &there)
	if err != nil || there {
		return err
	}
	if reason != "" {
		reason = " Reason: " + reason + "."
	}
	return alerts.Record(ctx, tx, alerts.Alert{Key: key, Kind: alerts.KindAdoption, Title: "Adoption needs attention: " + project,
		Detail: agent.CleanText("The adoption of "+source+" waits for a person, and the old app may be stopped."+reason+
			" Open the adoption; the commands that start the old app by hand are in adoptions/ in ServerDock's data directory.", 700)}, now)
}

// AdoptionGoneKey is the alert of an old app that was given back without some of its
// containers. It ends when an adoption of the same app reaches its end with everything, or
// when a person closes the case (adopt.close).
func AdoptionGoneKey(adoption int64) string { return AdoptionAlertKey(adoption) + ":gone" }

// RecordGoneTx records that the old app of adoption was given back without some of its
// containers; the adoption's reason names them.
func RecordGoneTx(ctx context.Context, tx *sql.Tx, adoption int64, now time.Time) error {
	var project, reason string
	if err := tx.QueryRowContext(ctx, `SELECT project_name, coalesce(reason, '') FROM adoptions WHERE id = ?`, adoption).Scan(&project, &reason); err != nil {
		return err
	}
	return alerts.Record(ctx, tx, alerts.Alert{Key: AdoptionGoneKey(adoption), Kind: alerts.KindAdoption,
		Title: "The old app is not fully back: " + project, Detail: agent.CleanText(reason, 700)}, now)
}
