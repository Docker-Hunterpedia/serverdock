package push

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// Plan 0047 E4: a person's own devices. A subscription belongs to a person and to the
// session that last confirmed it; signing out, a revocation, a change of role and a reset
// delete it (internal/auth).

const (
	perPerson = 10
	inAll     = 50
	maxLabel  = 60
)

// SubscribeIn is push.subscribe's input.
type SubscribeIn struct {
	Subscription Subscription `json:"subscription"`
	Label        string       `json:"label" doc:"what you call this device"`
	ShowNames    bool         `json:"show_names,omitempty" doc:"messages name the app"`
}

// Validate implements actions.Validator.
func (in SubscribeIn) Validate() error {
	if _, err := in.Subscription.Check(); err != nil {
		return err
	}
	return checkLabel(in.Label)
}

func checkLabel(label string) error {
	if strings.TrimSpace(label) == "" || utf8.RuneCountInString(label) > maxLabel || strings.ContainsFunc(label, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return errors.New("label: 1 to 60 characters")
	}
	return nil
}

// DeviceRef names one of the person's devices.
type DeviceRef struct {
	ID string `json:"id"`
}

// Validate implements actions.Validator.
func (in DeviceRef) Validate() error {
	if len(in.ID) != 24 {
		return errors.New("that is not a device's id")
	}
	return nil
}

// DevicesIn is push.devices' input.
type DevicesIn struct{}

// Validate implements actions.Validator.
func (DevicesIn) Validate() error { return nil }

// ConfirmIn is what the browser holds: the address of its subscription.
type ConfirmIn struct {
	Endpoint string `json:"endpoint" sd:"secret"`
}

// Validate implements actions.Validator.
func (in ConfirmIn) Validate() error {
	_, _, err := CheckEndpoint(in.Endpoint)
	return err
}

// UpdateIn changes a device; what is left out stays.
type UpdateIn struct {
	ID        string  `json:"id"`
	Label     *string `json:"label,omitempty"`
	ShowNames *bool   `json:"show_names,omitempty"`
}

// Validate implements actions.Validator.
func (in UpdateIn) Validate() error {
	if in.Label != nil {
		if err := checkLabel(*in.Label); err != nil {
			return err
		}
	}
	return DeviceRef{in.ID}.Validate()
}

// What push.confirm answers.
const (
	StateOn    = "on"    // this browser gets messages
	StateMoved = "moved" // made on another address of the panel: switch on again
	StateOff   = "off"   // ServerDock does not know this browser
)

// ConfirmOut is push.confirm's answer.
type ConfirmOut struct {
	State string `json:"state" doc:"on, moved (made on another address of the panel) or off (not known here)"`
	ID    string `json:"id,omitempty"`
}

// Device is one of a person's devices. Its address and keys are never answered.
type Device struct {
	ID          string     `json:"id"`
	Label       string     `json:"label"`
	Provider    string     `json:"provider" doc:"google, apple, mozilla or microsoft"`
	ShowNames   bool       `json:"show_names"`
	CreatedAt   time.Time  `json:"created_at"`
	LastOKAt    *time.Time `json:"last_ok_at,omitempty"`
	LastError   string     `json:"last_error,omitempty" doc:"unreachable, refused, busy or rejected_key"`
	LastErrorAt *time.Time `json:"last_error_at,omitempty"`
	Moved       bool       `json:"moved,omitempty" doc:"made on another address of the panel"`
}

// DevicesOut is push.devices' answer.
type DevicesOut struct {
	PublicKey  string   `json:"public_key,omitempty" doc:"what a browser subscribes with"`
	KeyProblem string   `json:"key_problem,omitempty" doc:"why messages cannot be sent at all"`
	Devices    []Device `json:"devices"`
}

// DeviceOut names a device.
type DeviceOut struct {
	ID string `json:"id"`
}

// TestOut is what became of a test message.
type TestOut struct {
	Outcome string `json:"outcome" doc:"accepted, gone (the device was removed), unreachable, refused, busy or rejected_key"`
}

// person is the signed-in user and the session; only a session has them.
func person(c actions.Call) (int64, string, error) {
	id, err := strconv.ParseInt(c.Actor.ID(), 10, 64)
	if err != nil || c.Actor.SessionID() == "" {
		return 0, "", actions.InvalidInput("this needs a signed-in person")
	}
	return id, c.Actor.SessionID(), nil
}

// origin is the address of the panel the request came to; the panel is served over HTTPS.
func origin(c actions.Call) string {
	if h := c.Actor.RequestHost(); h != "" {
		return "https://" + strings.ToLower(h)
	}
	return ""
}

func noDevice() error { return actions.NotFound("you have no such device") }

// RegisterActions adds push.subscribe, devices, confirm, update, remove and test.
func RegisterActions(r *actions.Registry, n *Notifier) {
	actions.Register(r, actions.Def[SubscribeIn, DeviceOut]{
		Name: "push.subscribe", Summary: "Send your alerts to this browser. Needs a fresh code: the subscription outlives the session.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target:  func(in SubscribeIn) string { return in.Label },
		Execute: n.subscribe,
	})
	actions.Register(r, actions.Def[DevicesIn, DevicesOut]{
		Name: "push.devices", Summary: "List your own devices that get alerts, and the key a browser subscribes with.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: n.list,
	})
	actions.Register(r, actions.Def[ConfirmIn, ConfirmOut]{
		Name: "push.confirm", Summary: "Say which subscription this browser holds, after signing in. One that is another person's is deleted.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target:    func(ConfirmIn) string { return "this browser" },
		Unchanged: n.confirmed,
		Execute:   n.confirm,
	})
	actions.Register(r, actions.Def[UpdateIn, DeviceOut]{
		Name: "push.update", Summary: "Rename one of your devices, or choose whether its messages name the app.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target:  func(in UpdateIn) string { return in.ID },
		Execute: n.update,
	})
	actions.Register(r, actions.Def[DeviceRef, DeviceOut]{
		Name: "push.remove", Summary: "Stop sending to one of your devices.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true, RemovesAccess: true,
		Target:  func(in DeviceRef) string { return in.ID },
		Execute: n.remove,
	})
	actions.Register(r, actions.Def[DeviceRef, TestOut]{
		Name: "push.test", Summary: "Send a test message to one of your devices.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in DeviceRef) string { return in.ID },
		Execute: func(ctx context.Context, c actions.Call, in DeviceRef) (TestOut, error) {
			user, _, err := person(c)
			if err != nil {
				return TestOut{}, err
			}
			if !n.mayTest(user) {
				return TestOut{}, actions.RateLimited("you can send %d tests a minute: wait a moment", testsPerMinute)
			}
			o, found, err := n.Test(ctx, user, in.ID)
			switch {
			case errors.Is(err, ErrNoKey), errors.Is(err, ErrKeyUnreadable):
				return TestOut{}, actions.Unavailable("%s", n.keyProblem(err))
			case err != nil:
				return TestOut{}, err
			case !found:
				return TestOut{}, noDevice()
			case o == Accepted:
				return TestOut{Outcome: "accepted"}, nil
			}
			return TestOut{Outcome: string(o)}, nil
		},
	})
}

func (n *Notifier) subscribe(ctx context.Context, c actions.Call, in SubscribeIn) (DeviceOut, error) {
	user, session, err := person(c)
	if err != nil {
		return DeviceOut{}, err
	}
	from := origin(c)
	if from == "" {
		return DeviceOut{}, actions.InvalidInput("the panel's address is not known")
	}
	provider, err := in.Subscription.Check()
	if err != nil {
		return DeviceOut{}, actions.InvalidInput("%s", err.Error())
	}
	if n.Box == nil {
		return DeviceOut{}, actions.Unavailable("the master key is not available")
	}
	if _, err := n.Keys.Ensure(ctx, n.now()); err != nil {
		return DeviceOut{}, actions.Unavailable("%s", n.keyProblem(err))
	}
	b := make([]byte, 18)
	_, _ = rand.Read(b) // never fails
	id := base64.RawURLEncoding.EncodeToString(b)
	hash := sha256.Sum256([]byte(in.Subscription.Endpoint))
	err = n.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := sessionLives(ctx, tx, user, session); err != nil {
			return err
		}
		// The same browser again, this person's or the one before: it is replaced.
		if _, err := tx.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE endpoint_hash = ?`, hash[:]); err != nil {
			return err
		}
		var mine, all int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE user_id = ?), count(*) FROM push_subscriptions`, user).Scan(&mine, &all); err != nil {
			return err
		}
		switch {
		case mine >= perPerson:
			return actions.Conflict("you have %d devices: remove one first", mine)
		case all >= inAll:
			return actions.Conflict("this server sends to %d devices, the most it can: somebody has to remove one first, or an administrator signs a person out in People, which removes that person's devices", all)
		}
		sealed, err := n.Box.Seal(SubAAD(id), in.Subscription.Marshal())
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO push_subscriptions(public_id, user_id, session_ref, endpoint_hash, sub_enc, provider, origin, label, show_names, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, user, session, hash[:], sealed, provider, from, strings.TrimSpace(in.Label), in.ShowNames, n.now().Unix())
		return err
	})
	return DeviceOut{ID: id}, err
}

func (n *Notifier) list(ctx context.Context, c actions.Call, _ DevicesIn) (DevicesOut, error) {
	out := DevicesOut{Devices: []Device{}}
	user, _, err := person(c)
	if err != nil {
		return out, err
	}
	// The key is made when a person first looks here: the browser needs it before it can
	// subscribe, and asking for it then keeps the person's click.
	if n.Box == nil {
		out.KeyProblem = "the master key is not available"
	} else if key, err := n.Keys.Ensure(ctx, n.now()); err != nil {
		out.KeyProblem = n.keyProblem(err)
	} else {
		out.PublicKey = key.Public()
	}
	rows, err := n.DB.R.QueryContext(ctx, `SELECT public_id, label, provider, show_names, origin, created_at, last_ok_at, ifnull(last_error, ''), last_error_at
		FROM push_subscriptions WHERE user_id = ? ORDER BY id`, user)
	if err != nil {
		return out, err
	}
	defer func() { _ = rows.Close() }()
	when := func(v sql.NullInt64) *time.Time {
		if !v.Valid {
			return nil
		}
		t := time.Unix(v.Int64, 0).UTC()
		return &t
	}
	for rows.Next() {
		var d Device
		var from string
		var created int64
		var ok, failed sql.NullInt64
		if err := rows.Scan(&d.ID, &d.Label, &d.Provider, &d.ShowNames, &from, &created, &ok, &d.LastError, &failed); err != nil {
			return out, err
		}
		d.CreatedAt, d.LastOKAt, d.LastErrorAt = time.Unix(created, 0).UTC(), when(ok), when(failed)
		d.Moved = origin(c) != "" && from != origin(c)
		out.Devices = append(out.Devices, d)
	}
	return out, rows.Err()
}

// keyProblem is why there is no key, in one of the fixed sentences; anything else is logged.
func (n *Notifier) keyProblem(err error) string {
	for _, known := range []error{ErrNoKey, ErrKeyUnreadable} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	n.log().Warn("push: the key could not be read or made", "err", err.Error())
	return "the push key could not be read"
}

// sessionLives refuses a request whose session ended after it was let in: what it would store
// could never be taken away by signing out.
func sessionLives(ctx context.Context, tx *sql.Tx, user int64, session string) error {
	var one int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM sessions WHERE public_id = ? AND user_id = ?`, session, user).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return actions.Conflict("your session has ended: sign in again")
	}
	return err
}

// confirmed answers for a subscription that is already this person's and this session's.
func (n *Notifier) confirmed(ctx context.Context, c actions.Call, in ConfirmIn) (ConfirmOut, bool) {
	user, session, err := person(c)
	if err != nil {
		return ConfirmOut{}, false
	}
	hash := sha256.Sum256([]byte(in.Endpoint))
	var id, from string
	if err := n.DB.R.QueryRowContext(ctx, `SELECT public_id, origin FROM push_subscriptions WHERE endpoint_hash = ? AND user_id = ? AND session_ref = ?`,
		hash[:], user, session).Scan(&id, &from); err != nil {
		return ConfirmOut{}, false
	}
	return confirmedState(c, id, from), true
}

func confirmedState(c actions.Call, id, from string) ConfirmOut {
	out := ConfirmOut{State: StateOn, ID: id}
	if here := origin(c); here != "" && from != here {
		out.State = StateMoved
	}
	return out
}

// confirm looks the browser's subscription up by its address, whoever's it is and whether
// or not its session still exists.
func (n *Notifier) confirm(ctx context.Context, c actions.Call, in ConfirmIn) (ConfirmOut, error) {
	out := ConfirmOut{State: StateOff}
	user, session, err := person(c)
	if err != nil {
		return out, err
	}
	hash := sha256.Sum256([]byte(in.Endpoint))
	err = n.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if err := sessionLives(ctx, tx, user, session); err != nil {
			return err
		}
		var id, from string
		var owner int64
		err := tx.QueryRowContext(ctx, `SELECT public_id, user_id, origin FROM push_subscriptions WHERE endpoint_hash = ?`, hash[:]).Scan(&id, &owner, &from)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return nil
		case err != nil:
			return err
		case owner != user:
			// Another person in this browser now: the one before gets no more messages here.
			_, err = tx.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE endpoint_hash = ?`, hash[:])
			return err
		}
		out = confirmedState(c, id, from)
		_, err = tx.ExecContext(ctx, `UPDATE push_subscriptions SET session_ref = ? WHERE endpoint_hash = ?`, session, hash[:])
		return err
	})
	return out, err
}

// own runs one statement on a device of the signed-in person.
func (n *Notifier) own(ctx context.Context, c actions.Call, id, query string, args ...any) (DeviceOut, error) {
	user, _, err := person(c)
	if err != nil {
		return DeviceOut{}, err
	}
	err = n.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, query, append(args, id, user)...)
		if err != nil {
			return err
		}
		if rows, err := res.RowsAffected(); err != nil || rows == 0 {
			return errors.Join(err, noDevice())
		}
		return nil
	})
	return DeviceOut{ID: id}, err
}

func (n *Notifier) update(ctx context.Context, c actions.Call, in UpdateIn) (DeviceOut, error) {
	var label any
	if in.Label != nil {
		label = strings.TrimSpace(*in.Label)
	}
	return n.own(ctx, c, in.ID, `UPDATE push_subscriptions SET label = ifnull(?, label), show_names = ifnull(?, show_names) WHERE public_id = ? AND user_id = ?`, label, in.ShowNames)
}

func (n *Notifier) remove(ctx context.Context, c actions.Call, in DeviceRef) (DeviceOut, error) {
	return n.own(ctx, c, in.ID, `DELETE FROM push_subscriptions WHERE public_id = ? AND user_id = ?`)
}
