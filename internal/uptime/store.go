package uptime

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/Docker-Hunterpedia/serverdock/internal/probe"
)

// Settings are what a person chooses for a check.
type Settings struct {
	Name, Kind, Address, Word string
	StatusMin, StatusMax      int
	IntervalS, FailAfter      int
	Server                    string // "" is the panel's own
	AllowPrivate, Paused      bool
}

// How much of an address is shown (plan 0063 D6). A token may sit in the path or in the
// query.
type Show int

const (
	ShowHost Show = iota // scheme, host and port: alerts, tokens and the public page
	ShowPath             // and the path: members
	ShowAll              // an administrator's own session
)

// Display is the only way an address leaves this package.
func Display(kind, address string, show Show) string {
	if address == "" {
		return ""
	}
	u, err := probe.ParseAddress(kind, address)
	switch {
	case err != nil:
		return ""
	case show == ShowAll:
		return address
	case kind == probe.KindTCP:
		return u.Host
	case show == ShowPath:
		return u.Scheme + "://" + u.Host + u.EscapedPath()
	}
	return u.Scheme + "://" + u.Host
}

// hostName is the name an address asks, lower case, without a port.
func hostName(kind, address string) string {
	u, err := probe.ParseAddress(kind, address)
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSuffix((&url.URL{Host: u.Host}).Hostname(), "."))
}

var nameRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} ._-]{0,59}$`)
})

// ValidName reports whether s names a check.
func ValidName(s string) bool { return nameRe().MatchString(s) && s == strings.TrimSpace(s) }

// parseStatus reads "200" or "200-399".
func parseStatus(s string) (lo, hi int, err error) {
	if s == "" {
		return 200, 399, nil
	}
	a, b, isRange := strings.Cut(s, "-")
	lo, err = strconv.Atoi(strings.TrimSpace(a))
	hi = lo
	if err == nil && isRange {
		hi, err = strconv.Atoi(strings.TrimSpace(b))
	}
	if err != nil || lo < 100 || hi > 599 || lo > hi {
		return 0, 0, errors.New(`the expected status is a number such as 200, or a range such as 200-399`)
	}
	return lo, hi, nil
}

func statusText(lo, hi int) string {
	if lo == hi {
		return strconv.Itoa(lo)
	}
	return strconv.Itoa(lo) + "-" + strconv.Itoa(hi)
}

func addressAAD(id int64) string { return "uptime_checks/" + strconv.FormatInt(id, 10) + "/address" }
func wordAAD(id int64) string    { return "uptime_checks/" + strconv.FormatInt(id, 10) + "/word" }

// Load reads the checks. A gap since the last completed round is kept as unknown: what
// happened while ServerDock was stopped is not known.
func (k *Checker) Load(ctx context.Context) error {
	now := k.cfg.Now().Unix()
	db := k.cfg.DB.R
	meta := map[string]string{}
	rows, err := db.QueryContext(ctx, `SELECT key, value FROM uptime_meta`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key, v string
		if err := rows.Scan(&key, &v); err != nil {
			return err
		}
		meta[key] = v
	}
	if err := rows.Err(); err != nil {
		return err
	}
	cs, err := k.read(ctx, 0)
	if err != nil {
		return err
	}
	lastRound, _ := strconv.ParseInt(meta["last_round"], 10, 64)
	k.mu.Lock()
	clear(k.checks)
	gap := false
	for _, c := range cs {
		k.add(c, now)
		seen := max(lastRound, c.LastAt)
		if c.Paused || seen == 0 || now-seen <= maxGap(c) {
			continue
		}
		byDay(max(seen, now-keepDays*daySecs), now, func(day string, secs int64) {
			c.day(day).Unknown += int(secs) / c.IntervalS
		})
		// LastAt first: the stopped time is not time down.
		c.LastAt = 0
		c.apply(unknown, ReasonStopped, now, c.FailAfter, 0)
		c.Since, c.dirty, gap = seen, true, true
	}
	for key := range meta {
		if server, ok := strings.CutPrefix(key, "checker:"); ok {
			k.down[server] = true
		}
	}
	k.mu.Unlock()
	if gap {
		k.flush(ctx, true)
	}
	return nil
}

// add puts a check among those that are asked. The first question is spread over the
// interval by the id. The caller holds mu.
func (k *Checker) add(c *check, now int64) {
	step := int64(Tick.Seconds())
	c.nextDue = now + (c.ID%int64(ticks(c.IntervalS)))*step
	c.lastAsked = now
	k.checks[c.ID] = c
}

// read reads one check (id 0: all), its address opened.
func (k *Checker) read(ctx context.Context, id int64) ([]*check, error) {
	rows, err := k.cfg.DB.R.QueryContext(ctx, `SELECT c.id, c.name, c.kind, c.address, c.word, c.status_min, c.status_max, c.interval_s, c.fail_after,
		ifnull(c.server_name, ''), c.allow_private, c.paused, c.state, c.state_since, c.reason, c.fails, c.goods, c.first_fail, c.alerted,
		c.cert_level, c.cert_end, c.last_ms, c.last_at, ifnull(c.project_id, 0), ifnull(p.name, ''),
		ifnull((SELECT d.service_id FROM domains d WHERE d.name = c.linked_domain AND d.kind = 'app'), 0),
		ifnull((SELECT o.started FROM uptime_outages o WHERE o.check_id = c.id AND o.ended IS NULL ORDER BY o.id DESC LIMIT 1), 0)
		FROM uptime_checks c LEFT JOIN projects p ON p.id = c.project_id WHERE ? IN (0, c.id) ORDER BY c.id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*check
	for rows.Next() {
		c := &check{}
		var address, word []byte
		if err := rows.Scan(&c.ID, &c.Name, &c.Kind, &address, &word, &c.StatusMin, &c.StatusMax, &c.IntervalS, &c.FailAfter,
			&c.Server, &c.AllowPrivate, &c.Paused, &c.State, &c.Since, &c.Reason, &c.Fails, &c.Goods, &c.FirstFail, &c.Alerted,
			&c.certLevel, &c.certEnd, &c.lastMS, &c.LastAt, &c.projectID, &c.project, &c.service, &c.OutageStart); err != nil {
			return nil, err
		}
		if address != nil {
			b, err := k.cfg.Box.Open(addressAAD(c.ID), address)
			if err != nil {
				return nil, fmt.Errorf("opening the address of the check %s: %w", c.Name, err)
			}
			c.Address = string(b)
		}
		if word != nil {
			b, err := k.cfg.Box.Open(wordAAD(c.ID), word)
			if err != nil {
				return nil, fmt.Errorf("opening the word of the check %s: %w", c.Name, err)
			}
			c.Word = string(b)
		}
		if address == nil {
			c.Paused = true
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

var (
	errNotFound  = errors.New("no such check")
	errNameTaken = errors.New("a check with this name exists")
	errTooMany   = fmt.Errorf("there may be at most %d checks", MaxChecks)
	errTooBusy   = fmt.Errorf("this would be more than %d checks every 15 seconds for one server: choose a longer interval, or ask from another server", maxPerTick)
)

// room refuses a check that would put too much on its asking server.
func (k *Checker) room(id int64, s Settings) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if id == 0 && len(k.checks) >= MaxChecks {
		return errTooMany
	}
	if s.Paused {
		return nil
	}
	iv := []int{s.IntervalS}
	for _, c := range k.checks {
		if c.ID != id && c.Server == s.Server && !c.Paused {
			iv = append(iv, c.IntervalS)
		}
	}
	if !fits(iv) {
		return errTooBusy
	}
	return nil
}

func (k *Checker) find(name string) (check, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, c := range k.checks {
		if strings.EqualFold(c.Name, name) {
			return *c, true
		}
	}
	return check{}, false
}

// all is a copy of the checks, by name.
func (k *Checker) all() []check {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := make([]check, 0, len(k.checks))
	for _, c := range k.checks {
		x := *c
		x.slots, x.days = nil, nil
		out = append(out, x)
	}
	slices.SortFunc(out, func(a, b check) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return out
}

// save writes the settings of a new check (id 0) or of an existing one and takes them into
// the schedule. A change of what is asked starts the state again.
func (k *Checker) save(ctx context.Context, id int64, s Settings, project string) (int64, error) {
	defer k.changed() // the status pages show it
	if err := k.room(id, s); err != nil {
		return 0, err
	}
	if other, ok := k.find(s.Name); ok && other.ID != id {
		return 0, errNameTaken
	}
	old, changedAsk := check{}, true
	if id != 0 {
		k.mu.Lock()
		c := k.checks[id]
		if c != nil {
			old = *c
		}
		k.mu.Unlock()
		if c == nil {
			return 0, errNotFound
		}
		changedAsk = old.Kind != s.Kind || old.Address != s.Address || old.Server != s.Server || old.Word != s.Word ||
			old.StatusMin != s.StatusMin || old.StatusMax != s.StatusMax || old.AllowPrivate != s.AllowPrivate
		// What is waiting in memory belongs to the old settings' history: write it first.
		k.flush(ctx, false)
	}
	now := k.cfg.Now().Unix()
	err := k.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var pid any
		if project != "" {
			var p int64
			if err := tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE name = ?`, project).Scan(&p); errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: project %s", errNotFound, project)
			} else if err != nil {
				return err
			}
			pid = p
		}
		var linked any
		if s.Address != "" {
			var name string
			switch err := tx.QueryRowContext(ctx, `SELECT name FROM domains WHERE name = ? AND kind = 'app'`, hostName(s.Kind, s.Address)).Scan(&name); {
			case err == nil:
				linked = name
			case !errors.Is(err, sql.ErrNoRows):
				return err
			}
		}
		var server any
		if s.Server != "" {
			server = s.Server
		}
		if id == 0 {
			r, err := tx.ExecContext(ctx, `INSERT INTO uptime_checks (name, project_id, kind, status_min, status_max, interval_s, fail_after, server_name, allow_private, paused, state_since, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, s.Name, pid, s.Kind, s.StatusMin, s.StatusMax, s.IntervalS, s.FailAfter, server, s.AllowPrivate, s.Paused, now, now)
			if err != nil {
				return err
			}
			if id, err = r.LastInsertId(); err != nil {
				return err
			}
		} else if _, err := tx.ExecContext(ctx, `UPDATE uptime_checks SET name = ?, project_id = ?, kind = ?, status_min = ?, status_max = ?, interval_s = ?, server_name = ?, allow_private = ?, paused = ? WHERE id = ?`,
			s.Name, pid, s.Kind, s.StatusMin, s.StatusMax, s.IntervalS, server, s.AllowPrivate, s.Paused, id); err != nil {
			return err
		}
		// The domain link stays when the address did not change: a removed domain is still
		// said to be removed.
		if id != 0 && (old.ID == 0 || old.Address != s.Address) {
			if _, err := tx.ExecContext(ctx, `UPDATE uptime_checks SET linked_domain = ? WHERE id = ?`, linked, id); err != nil {
				return err
			}
		}
		var address, word []byte
		var err error
		if s.Address != "" {
			if address, err = k.cfg.Box.Seal(addressAAD(id), []byte(s.Address)); err != nil {
				return err
			}
		}
		if s.Word != "" {
			if word, err = k.cfg.Box.Seal(wordAAD(id), []byte(s.Word)); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE uptime_checks SET address = ?, word = ? WHERE id = ?`, address, word, id); err != nil {
			return err
		}
		if old.ID != 0 && (changedAsk || old.Paused != s.Paused) {
			reason := ""
			if _, err := tx.ExecContext(ctx, `UPDATE uptime_checks SET state = 'unknown', state_since = ?, reason = ?, fails = 0, goods = 0, first_fail = 0, last_at = 0 WHERE id = ?`, now, reason, id); err != nil {
				return err
			}
			// Another question: the open outage ends, and nothing is said about it.
			if changedAsk {
				if _, err := tx.ExecContext(ctx, `UPDATE uptime_outages SET ended = ? WHERE check_id = ? AND ended IS NULL`, now, id); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `UPDATE uptime_checks SET alerted = 0, cert_level = 0, cert_end = 0, last_ms = 0 WHERE id = ?`, id); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	cs, err := k.read(ctx, id)
	if err != nil || len(cs) != 1 {
		return 0, errors.Join(err, errNotFound)
	}
	k.mu.Lock()
	c := cs[0]
	if prev := k.checks[id]; prev != nil {
		c.gen = prev.gen + 1
	}
	k.add(c, now)
	k.mu.Unlock()
	if old.ID != 0 && changedAsk && old.Alerted {
		k.resolveCheck(id)
	}
	k.changed()
	return id, nil
}

func (k *Checker) resolveCheck(id int64) {
	s := strconv.FormatInt(id, 10)
	for _, key := range []string{"uptime_down:" + s, "uptime_certificate:" + s + ":14", "uptime_certificate:" + s + ":3"} {
		k.cfg.Alerts.Resolve(key)
	}
}

// remove deletes a check and its history.
func (k *Checker) remove(ctx context.Context, id int64) error {
	defer k.changed() // the status pages show it
	k.mu.Lock()
	delete(k.checks, id)
	k.mu.Unlock()
	err := k.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM uptime_checks WHERE id = ?`, id)
		return err
	})
	if err != nil {
		return err
	}
	k.resolveCheck(id)
	k.changed()
	return nil
}
