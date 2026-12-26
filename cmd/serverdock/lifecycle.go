package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/datadir"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// DATA/lifecycle.json (plan 0009 D19): what an install, upgrade, repair or
// downgrade did, written by the installer before it places the binary. The server
// records the events that are about its own version as audit rows at its next
// start, then removes them. Nothing here is read after start.
//
// The file is read, changed and written back without a lock. That is safe only
// because the installers (install.sh, `serverdock upgrade`) stop the service first
// and write the file before they start it again (D16, D5a): the server is the only
// other writer, it runs at start, and the two never run at once.

const (
	lifecycleFileName   = "lifecycle.json"
	lifecycleMaxBytes   = 4096
	lifecycleMaxEvents  = 8
	lifecycleFormat     = 1
	lifecycleAction     = "system.lifecycle_recorded"
	lifecycleMetaRecent = "lifecycle_recorded_ids" // the last recorded event ids, so a re-read of the same events adds no second outcome
	// lifecycleRecentKeep must stay at least twice lifecycleMaxEvents: a file that is
	// never rewritten (a newer format) is re-read at every start, and every event it can
	// still yield must be in the remembered ids.
	lifecycleRecentKeep = 2 * lifecycleMaxEvents
)

var (
	eventIDRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[0-9a-f]{32}$`)
	})
	eventVerRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+-]{0,63}$`)
	})
	eventCheckRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	})
	eventKinds = map[string]bool{"install": true, "upgrade": true, "repair": true, "downgrade": true, "install-over-data": true}
)

// lifecycleEvent is one entry of lifecycle.json.
type lifecycleEvent struct {
	ID              string   `json:"id"`
	Kind            string   `json:"kind"`
	From            string   `json:"from"` // a version or "unknown"
	To              string   `json:"to"`
	Schema          int      `json:"schema"`
	Time            string   `json:"time"`
	SkipChecks      []string `json:"skip_checks,omitempty"`
	AllowBelowFloor bool     `json:"allow_below_floor,omitempty"`
}

// validate refuses an event with a field outside its shape. It runs on every event
// read from the file, so a damaged or hostile file cannot put free text into the audit log.
func (e lifecycleEvent) validate() error {
	switch {
	case !eventIDRe().MatchString(e.ID):
		return errors.New("bad event id")
	case !eventKinds[e.Kind]:
		return errors.New("unknown event kind")
	case e.From != "unknown" && !eventVerRe().MatchString(e.From):
		return errors.New("bad from version")
	case !eventVerRe().MatchString(e.To):
		return errors.New("bad to version")
	case e.Schema < 0 || e.Schema > 1<<20:
		return errors.New("bad schema")
	case len(e.SkipChecks) > 8:
		return errors.New("too many skipped checks")
	}
	if _, err := time.Parse(time.RFC3339, e.Time); err != nil {
		return errors.New("bad time")
	}
	for _, c := range e.SkipChecks {
		if !eventCheckRe().MatchString(c) {
			return errors.New("bad skipped check name")
		}
	}
	return nil
}

// lifecycleDoc is the file.
type lifecycleDoc struct {
	Format  int              `json:"format"`
	Events  []lifecycleEvent `json:"events"`
	Dropped int              `json:"dropped"`
}

// parseLifecycle decodes the file's bytes. Events that do not validate are left out
// and counted in skipped. A format above 1 is read as far as it is understood
// (unknown fields are ignored); the caller never rewrites it.
func parseLifecycle(b []byte) (doc lifecycleDoc, skipped int, err error) {
	if len(b) > lifecycleMaxBytes {
		return doc, 0, fmt.Errorf("larger than %d bytes", lifecycleMaxBytes)
	}
	var raw struct {
		Format  int               `json:"format"`
		Events  []json.RawMessage `json:"events"`
		Dropped int               `json:"dropped"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return doc, 0, errors.New("not valid JSON of the expected shape")
	}
	if raw.Format < 1 {
		return doc, 0, errors.New("no format number")
	}
	doc.Format, doc.Dropped = raw.Format, raw.Dropped
	if doc.Dropped < 0 {
		doc.Dropped = 0
	}
	for _, r := range raw.Events {
		var ev lifecycleEvent
		if json.Unmarshal(r, &ev) != nil || ev.validate() != nil {
			skipped++
			continue
		}
		doc.Events = append(doc.Events, ev)
	}
	// At most lifecycleMaxEvents are used, the newest (the installer drops the oldest
	// the same way): a file with more, a hostile one or a newer format, cannot make the
	// server record more than the remembered ids can tell apart.
	if over := len(doc.Events) - lifecycleMaxEvents; over > 0 {
		doc.Events = doc.Events[over:]
		skipped += over
	}
	return doc, skipped, nil
}

// readLifecycle reads DATA/lifecycle.json. A missing file is an empty document. A
// malformed one (not JSON, too large, no format) is renamed to lifecycle.json.bad and
// reported as empty: it never blocks a start.
func readLifecycle(dir string, log *slog.Logger) (lifecycleDoc, bool) {
	path := filepath.Join(dir, lifecycleFileName)
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return lifecycleDoc{Format: lifecycleFormat}, true
	}
	var b []byte
	if err == nil {
		defer f.Close()
		var st os.FileInfo
		if st, err = f.Stat(); err == nil && !st.Mode().IsRegular() {
			err = errors.New("not a regular file")
		}
		if err == nil {
			b, err = io.ReadAll(io.LimitReader(f, lifecycleMaxBytes+1))
		}
	}
	var doc lifecycleDoc
	if err == nil {
		var skipped int
		if doc, skipped, err = parseLifecycle(b); err == nil {
			if skipped > 0 {
				log.Warn("lifecycle.json holds entries that were not understood and were ignored", "count", skipped)
			}
			if doc.Format > lifecycleFormat {
				log.Warn("lifecycle.json has a newer format than this ServerDock knows; it is read as far as understood and not rewritten", "format", doc.Format)
			}
			return doc, true
		}
	}
	log.Warn("lifecycle.json could not be used; it was renamed to lifecycle.json.bad and the start continues", "err", err.Error())
	if rerr := os.Rename(path, path+".bad"); rerr != nil {
		log.Warn("lifecycle.json could not be renamed", "err", rerr.Error())
	}
	return lifecycleDoc{Format: lifecycleFormat}, false
}

// lifecycleIn is the input of system.lifecycle_recorded. Every field is a validated, bounded value.
type lifecycleIn struct {
	ID              string   `json:"id"`
	Kind            string   `json:"kind"`
	From            string   `json:"from"`
	To              string   `json:"to"`
	Schema          int      `json:"schema"`
	At              string   `json:"at"`
	SkipChecks      []string `json:"skip_checks,omitempty"`
	AllowBelowFloor bool     `json:"allow_below_floor,omitempty"`
}

func (in lifecycleIn) Validate() error {
	return lifecycleEvent{ID: in.ID, Kind: in.Kind, From: in.From, To: in.To, Schema: in.Schema, Time: in.At, SkipChecks: in.SkipChecks}.validate()
}

type lifecycleOut struct {
	Recorded bool `json:"recorded"`
}

// registerLifecycleAction adds system.lifecycle_recorded. ConsoleOnly with a System
// reason makes it system-only: every actor except the SystemInvoker is denied (a
// console admin, a token, MCP, a webhook), and REST and OpenAPI do not show it.
// Its effect marks the event id as recorded. The audit log writes an intent row
// before the action and an outcome row after it, and the id is committed with the
// effect: a crash between the intent row and the commit can leave a second intent
// row at the next start, but the outcome is recorded once.
func registerLifecycleAction(reg *actions.Registry, st *store.Store) {
	actions.Register(reg, actions.Def[lifecycleIn, lifecycleOut]{
		Name: lifecycleAction, Summary: "Record an install, upgrade, repair or downgrade that the installer noted in lifecycle.json.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true,
		System: "record at start what the installer did to this install (plan 0009, D19)",
		Target: func(in lifecycleIn) string { return in.Kind + " " + in.To },
		Execute: func(ctx context.Context, _ actions.Call, in lifecycleIn) (lifecycleOut, error) {
			err := st.WriteTx(ctx, func(tx *sql.Tx) error {
				ids, err := recentLifecycleIDs(ctx, tx)
				if err != nil {
					return err
				}
				ids = append(ids, in.ID)
				if len(ids) > lifecycleRecentKeep {
					ids = ids[len(ids)-lifecycleRecentKeep:]
				}
				_, err = tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
					lifecycleMetaRecent, strings.Join(ids, ","))
				return err
			})
			return lifecycleOut{Recorded: err == nil}, err
		},
	})
}

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func recentLifecycleIDs(ctx context.Context, q rowQuerier) ([]string, error) {
	var v sql.NullString
	if err := q.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, lifecycleMetaRecent).Scan(&v); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if v.String == "" {
		return nil, nil
	}
	return strings.Split(v.String, ","), nil
}

// recordLifecycle writes one audit row for each event whose `to` is this binary's version, then
// removes those events from the file. Events for other versions stay (a failed
// upgrade's event is kept until a matching binary starts). An event already recorded
// (its id is in the database) writes no second row; at most lifecycleMaxEvents are read. A failure leaves the event in the
// file for the next start and never stops this one.
func recordLifecycle(ctx context.Context, dir, ver string, st *store.Store, inv *actions.SystemInvoker, log *slog.Logger) {
	doc, ok := readLifecycle(dir, log)
	if !ok || len(doc.Events) == 0 {
		return
	}
	recent, err := recentLifecycleIDs(ctx, st.R)
	if err != nil {
		log.Warn("lifecycle events could not be checked against the database; they are kept for the next start", "err", err.Error())
		return
	}
	done := map[string]bool{}
	for _, id := range recent {
		done[id] = true
	}
	var keep []lifecycleEvent
	changed := false
	for _, ev := range doc.Events {
		if ev.To != ver {
			keep = append(keep, ev)
			continue
		}
		if !done[ev.ID] {
			raw, _ := json.Marshal(lifecycleIn{ID: ev.ID, Kind: ev.Kind, From: ev.From, To: ev.To, Schema: ev.Schema, At: ev.Time, SkipChecks: ev.SkipChecks, AllowBelowFloor: ev.AllowBelowFloor})
			if _, err := inv.Invoke(ctx, lifecycleAction, raw, actions.Options{}); err != nil {
				log.Warn("a lifecycle event could not be recorded; it is kept for the next start", "id", ev.ID, "err", err.Error())
				keep = append(keep, ev)
				continue
			}
			log.Info("recorded in the audit log", "event", ev.Kind, "from", ev.From, "to", ev.To)
		}
		changed = true
	}
	if !changed || doc.Format > lifecycleFormat {
		return // a newer format is never rewritten
	}
	if len(keep) == 0 {
		if err := os.Remove(filepath.Join(dir, lifecycleFileName)); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Warn("lifecycle.json could not be removed", "err", err.Error())
		}
		return
	}
	out, _ := json.Marshal(lifecycleDoc{Format: lifecycleFormat, Events: keep, Dropped: doc.Dropped})
	if err := datadir.WriteAtomic(filepath.Join(dir, lifecycleFileName), append(out, '\n'), 0o600); err != nil {
		log.Warn("lifecycle.json could not be rewritten", "err", err.Error())
	}
}
