package notify

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/shield"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The channel actions: notify.list, notify.set, notify.delete and notify.test. The
// secret part of a channel is sealed with the master key (AAD "notify_channels/<name>")
// and is never returned, logged or audited (sd:"secret" inputs are redacted by the
// registry from the audit row and from every error).

// MaxChannels bounds the channels (every alert is sent to each enabled one).
const MaxChannels = 10

var nameRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}[a-z0-9]$|^[a-z]$`) })

// Store reads and writes channels.
type Store struct {
	DB  *store.Store
	Box *secretbox.Box
	// Sender delivers the test message (and the alert engine's messages).
	Sender *Sender
	// Lookup resolves a host name; nil means the system resolver (tests set it).
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	Now    func() time.Time
	Log    *slog.Logger
	// Announce sends a loud alert to every enabled channel and waits for the result. A
	// change that weakens alert delivery (removing, disabling or retargeting a channel)
	// calls it BEFORE it applies, so the channel being changed still gets the message at
	// its old target (plan 0018 E18). The server sets it to the alert engine's Announce.
	// Nil: no announcement (tests). Its result is advisory: a failed send never blocks a
	// change, because a broken channel must stay removable.
	Announce func(ctx context.Context, title, detail string) bool

	// beforeWrite is a test hook: it runs after the stored row was read and the verdict
	// was announced, and before the write.
	beforeWrite func()
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func aad(name string) string { return "notify_channels/" + name }

// Channel is a stored channel with its secret opened.
type Channel struct {
	ID      int64
	Name    string
	Kind    string
	Enabled bool
	Public  Public
	Secret  Secret
	// Sealed is false when no secret is stored (it cannot send).
	Sealed bool
}

// Enabled returns the enabled channels with their secrets opened. A channel whose
// secret cannot be opened is returned with Sealed false (the caller records why).
func (s *Store) Enabled(ctx context.Context) ([]Channel, error) {
	rows, err := s.DB.R.QueryContext(ctx, `SELECT id, name, kind, config_json, secret FROM notify_channels WHERE enabled = 1 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Channel
	for rows.Next() {
		var c Channel
		var cfg string
		var ct []byte
		if err := rows.Scan(&c.ID, &c.Name, &c.Kind, &cfg, &ct); err != nil {
			return nil, err
		}
		c.Enabled = true
		_ = json.Unmarshal([]byte(cfg), &c.Public)
		if ct != nil && s.Box != nil {
			if pt, err := s.Box.Open(aad(c.Name), ct); err == nil {
				if json.Unmarshal(pt, &c.Secret) == nil {
					c.Sealed = true
				}
			}
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Record stores the outcome of a send on a channel: the time it was tried, the time on
// success, the fixed error text on failure.
func (s *Store) Record(ctx context.Context, id int64, sendErr error) {
	now := s.now().Unix()
	err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var e error
		if sendErr == nil {
			_, e = tx.ExecContext(ctx, `UPDATE notify_channels SET last_attempt_at = ?, last_sent_at = ?, last_error = NULL WHERE id = ?`, now, now, id)
		} else {
			_, e = tx.ExecContext(ctx, `UPDATE notify_channels SET last_attempt_at = ?, last_error = ? WHERE id = ?`, now, clip(sendErr.Error(), 300), id)
		}
		return e
	})
	if err != nil && s.Log != nil && ctx.Err() == nil {
		s.Log.Warn("notify: the outcome of a send was not recorded", "err", err.Error())
	}
}

// SendTo delivers m on c and records the outcome. A channel without an opened secret
// fails with a fixed text.
func (s *Store) SendTo(ctx context.Context, c Channel, m Message) error {
	var err error
	if !c.Sealed {
		err = sendErr("the channel's secret cannot be read (the master key, or it was cleared by admin reset): save the channel again")
	} else {
		err = s.Sender.Send(ctx, c.Kind, c.Public, c.Secret, m)
	}
	s.Record(ctx, c.ID, err)
	return err
}

// ---- actions ----

// ChannelOut is one channel as notify.list shows it. Never a secret.
type ChannelOut struct {
	Name          string `json:"name"`
	Kind          string `json:"kind" doc:"webhook, telegram or email"`
	Enabled       bool   `json:"enabled"`
	Public        Public `json:"settings" doc:"the public settings: the webhook's host (its URL is secret), the Telegram chat, the SMTP server, sender and recipients"`
	HasSecret     bool   `json:"has_secret" doc:"whether the secret part is stored (the URL and signing key, the bot token, or the SMTP password); it is never returned"`
	LastAttemptAt string `json:"last_attempt_at,omitempty" doc:"when a send (an alert or a test) was last tried, whatever the outcome"`
	LastSentAt    string `json:"last_sent_at,omitempty" doc:"when a send last succeeded"`
	LastError     string `json:"last_error,omitempty" doc:"why the last send failed (a fixed text); absent when the last send succeeded"`
	UpdatedAt     string `json:"updated_at"`
}

// ListOut is the output of notify.list.
type ListOut struct {
	Channels []ChannelOut `json:"channels"`
}

// SetIn is the input of notify.set.
type SetIn struct {
	Name     string `json:"name" doc:"a short name: lowercase letters, digits and -, 1 to 32 characters"`
	Kind     string `json:"kind" doc:"webhook, telegram or email"`
	Disabled bool   `json:"disabled,omitempty" doc:"keep the channel but send nothing to it"`
	// Webhook.
	URL        string `json:"url,omitempty" sd:"secret" doc:"webhook: the https:// URL to POST to; it is sealed (many services put a token in it) and never returned"`
	SigningKey string `json:"signing_key,omitempty" sd:"secret" doc:"webhook: 16 to 256 characters; each request carries X-ServerDock-Signature: sha256=<hex HMAC-SHA256 of \"<X-ServerDock-Timestamp>.<body>\">"`
	// Telegram.
	BotToken string `json:"bot_token,omitempty" sd:"secret" doc:"telegram: the bot token from BotFather; sealed, never returned"`
	ChatID   string `json:"chat_id,omitempty" doc:"telegram: the chat id (negative for a group) or @channel"`
	// E-mail.
	SMTPHost string   `json:"smtp_host,omitempty" doc:"email: the SMTP server"`
	SMTPPort int      `json:"smtp_port,omitempty" doc:"email: 587 (STARTTLS, required) or 465 (TLS from the start)"`
	Username string   `json:"username,omitempty" doc:"email: the SMTP user name (optional)"`
	Password string   `json:"password,omitempty" sd:"secret" doc:"email: the SMTP password; sealed, never returned"`
	From     string   `json:"from,omitempty" doc:"email: the sender address"`
	To       []string `json:"to,omitempty" doc:"email: 1 to 5 recipient addresses"`
	// KeepSecret keeps the stored secret part (to change only the public settings).
	KeepSecret bool `json:"keep_secret,omitempty" doc:"keep the stored URL and signing key, bot token or password unchanged"`
}

func (in SetIn) public() Public {
	switch in.Kind {
	case KindTelegram:
		return Public{ChatID: in.ChatID}
	case KindEmail:
		return Public{SMTPHost: in.SMTPHost, SMTPPort: in.SMTPPort, Username: in.Username, From: in.From, To: in.To}
	}
	return Public{}
}

func (in SetIn) secret() Secret {
	return Secret{URL: in.URL, SigningKey: in.SigningKey, BotToken: in.BotToken, Password: in.Password}
}

func (in SetIn) hasSecret() bool {
	return in.URL != "" || in.SigningKey != "" || in.BotToken != "" || in.Password != ""
}

// Validate implements actions.Validator. It never echoes a secret.
func (in SetIn) Validate() error {
	if !nameRe().MatchString(in.Name) {
		return errors.New("name must be 1 to 32 lowercase letters, digits or -, starting with a letter")
	}
	if in.KeepSecret && in.hasSecret() {
		return errors.New("keep_secret and a new secret together: choose one")
	}
	// Fields of another kind are refused, so nothing is silently dropped.
	switch in.Kind {
	case KindWebhook:
		if in.BotToken != "" || in.ChatID != "" || in.SMTPHost != "" || in.SMTPPort != 0 || in.Username != "" || in.Password != "" || in.From != "" || len(in.To) > 0 {
			return errors.New("a webhook takes url and signing_key only")
		}
	case KindTelegram:
		if in.URL != "" || in.SigningKey != "" || in.SMTPHost != "" || in.SMTPPort != 0 || in.Username != "" || in.Password != "" || in.From != "" || len(in.To) > 0 {
			return errors.New("a Telegram channel takes bot_token and chat_id only")
		}
	case KindEmail:
		if in.URL != "" || in.SigningKey != "" || in.BotToken != "" || in.ChatID != "" {
			return errors.New("an e-mail channel takes the SMTP settings only")
		}
	}
	secretSet := !in.KeepSecret
	if in.Kind == KindEmail && !in.KeepSecret && in.Password == "" {
		secretSet = true // no password: a server that needs no sign-in
	}
	return Validate(in.Kind, in.public(), in.secret(), secretSet)
}

// SetOut is the output of notify.set.
type SetOut struct {
	Channel ChannelOut `json:"channel"`
	Notice  string     `json:"notice,omitempty"`
}

// NameIn names one channel.
type NameIn struct {
	Name string `json:"name"`
}

// Validate implements actions.Validator.
func (in NameIn) Validate() error {
	if !nameRe().MatchString(in.Name) {
		return errors.New("name must be 1 to 32 lowercase letters, digits or -, starting with a letter")
	}
	return nil
}

// TestOut is the output of notify.test.
type TestOut struct {
	Name      string `json:"name"`
	Delivered bool   `json:"delivered" doc:"true only when the channel's server accepted the message"`
	Error     string `json:"error,omitempty" doc:"why it was not delivered (a fixed text)"`
}

// Register adds the channel actions to r.
func Register(r *actions.Registry, s *Store) {
	if s == nil || s.DB == nil || s.Sender == nil {
		panic("notify: Register needs a store with a database and a sender")
	}
	actions.Register(r, actions.Def[actions.None, ListOut]{
		Name: "notify.list", Summary: "The notification channels (webhook, Telegram, e-mail) with their public settings and the outcome of their last send. Secrets are never returned.",
		Risk: actions.RiskRead, Scope: actions.ScopeWrite,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (ListOut, error) { return s.list(ctx) },
	})
	actions.Register(r, actions.Def[SetIn, SetOut]{
		Name: "notify.set", Summary: "Add or change a notification channel (needs a fresh two-factor code from a signed-in session; tokens and MCP clients cannot): a webhook (https, signed with HMAC-SHA256), a Telegram bot or e-mail over SMTP with TLS required. The host is checked against the network policy first. Secrets are sealed with the master key and never returned.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true,
		Target:  func(in SetIn) string { return in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in SetIn) (SetOut, error) { return s.set(ctx, in) },
	})
	actions.Register(r, actions.Def[NameIn, NameIn]{
		Name: "notify.delete", Summary: "Remove a notification channel and its sealed secret (needs a fresh two-factor code from a signed-in session; tokens and MCP clients cannot).",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true,
		Target:  func(in NameIn) string { return in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in NameIn) (NameIn, error) { return s.delete(ctx, in) },
	})
	actions.Register(r, actions.Def[NameIn, TestOut]{
		Name: "notify.test", Summary: "Send a test notification on one channel now and report whether its server accepted it.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin,
		Target:  func(in NameIn) string { return in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in NameIn) (TestOut, error) { return s.test(ctx, in) },
	})
}

func fmtUnix(v sql.NullInt64) string {
	if !v.Valid {
		return ""
	}
	return time.Unix(v.Int64, 0).UTC().Format(time.RFC3339)
}

func (s *Store) list(ctx context.Context) (ListOut, error) {
	rows, err := s.DB.R.QueryContext(ctx, `SELECT name, kind, enabled, config_json, secret IS NOT NULL, last_attempt_at, last_sent_at, last_error, updated_at FROM notify_channels ORDER BY name`)
	if err != nil {
		return ListOut{}, err
	}
	defer rows.Close()
	out := ListOut{Channels: []ChannelOut{}}
	for rows.Next() {
		var c ChannelOut
		var cfg string
		var enabled, has int
		var tried, sent, upd sql.NullInt64
		var lastErr sql.NullString
		if err := rows.Scan(&c.Name, &c.Kind, &enabled, &cfg, &has, &tried, &sent, &lastErr, &upd); err != nil {
			return ListOut{}, err
		}
		_ = json.Unmarshal([]byte(cfg), &c.Public)
		c.Enabled, c.HasSecret, c.LastAttemptAt, c.LastSentAt, c.LastError, c.UpdatedAt = enabled == 1, has == 1, fmtUnix(tried), fmtUnix(sent), lastErr.String, fmtUnix(upd)
		out.Channels = append(out.Channels, c)
	}
	return out, rows.Err()
}

func (s *Store) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if s.Lookup != nil {
		return s.Lookup(ctx, host)
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// checkHost resolves host and checks every address against the policy (rule 10). The
// dialer checks again at every send.
func (s *Store) checkHost(ctx context.Context, host string) error {
	addrs, err := s.lookup(ctx, host)
	if err != nil || len(addrs) == 0 {
		return actions.Unavailable("the host %s could not be looked up (is the name right, and is DNS reachable?)", host)
	}
	var pol netpolicy.Policy
	if s.Sender.Policy != nil {
		pol = s.Sender.Policy(ctx)
	}
	for _, a := range addrs {
		if err := pol.Check(a); err != nil {
			return actions.InvalidInput("the host %s is not at a public address: ServerDock never sends notifications to this server or a private network", host)
		}
	}
	return nil
}

func (s *Store) set(ctx context.Context, in SetIn) (SetOut, error) {
	if s.Box == nil && (in.hasSecret() || in.KeepSecret) {
		return SetOut{}, actions.Unavailable("notification secrets cannot be stored right now (the master key)")
	}
	pub := in.public()
	switch in.Kind {
	case KindWebhook:
		if !in.KeepSecret {
			host, _ := ParseWebhookURL(in.URL)
			pub.Host = host
		}
	case KindEmail:
		if err := s.checkHost(ctx, in.SMTPHost); err != nil {
			return SetOut{}, err
		}
	}
	if in.Kind == KindWebhook && !in.KeepSecret {
		if err := s.checkHost(ctx, pub.Host); err != nil {
			return SetOut{}, err
		}
	}
	now := s.now().Unix()
	// The stored channel is classified against the new one before anything is written
	// (plan 0018 E18). A weakening change (the channel was delivering and now is not, or
	// goes elsewhere) is announced loudly to every enabled channel first, then applied in
	// a transaction that checks the row is unchanged and classifies again.
	before, err := s.readChannel(ctx, s.DB.R, in.Name)
	if err != nil {
		return SetOut{}, s.dbFail("set", err)
	}
	if before.exists && before.kind != in.Kind {
		return SetOut{}, actions.Conflict("channel %s is a %s channel: delete it to make it a %s one", in.Name, before.kind, in.Kind)
	}
	next := storedChannel{exists: true, kind: in.Kind, enabled: !in.Disabled, public: pub}
	sec := in.secret()
	if in.KeepSecret {
		sec = before.secret // kept: the same secret
		if before.target == unreadableTarget {
			next.target = unreadableTarget
		}
	}
	if next.target == "" {
		if in.Kind == KindWebhook && in.KeepSecret {
			next.public.Host = before.public.Host
		}
		next.target = targetHash(in.Kind, pub, sec)
	}
	verdict := shield.Classify(delivery(in.Name, before), delivery(in.Name, next))
	announced := s.announceBefore(ctx, in.Name, verdict)
	if s.beforeWrite != nil {
		s.beforeWrite()
	}
	var out ChannelOut
	err = s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		cur, err := s.readChannel(ctx, tx, in.Name)
		if err != nil {
			return err
		}
		if cur.exists != before.exists || cur.updatedAt != before.updatedAt {
			return errChangedMeanwhile()
		}
		if v := shield.Classify(delivery(in.Name, cur), delivery(in.Name, next)); v.Weakens && !announced {
			return errChangedMeanwhile() // a weakening nobody was told about is never applied
		}
		var id int64
		var kind, cfg string
		var curSecret []byte
		err = tx.QueryRowContext(ctx, `SELECT id, kind, config_json, secret FROM notify_channels WHERE name = ?`, in.Name).Scan(&id, &kind, &cfg, &curSecret)
		exists := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if exists && kind != in.Kind {
			return actions.Conflict("channel %s is a %s channel: delete it to make it a %s one", in.Name, kind, in.Kind)
		}
		if !exists {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM notify_channels`).Scan(&n); err != nil {
				return err
			}
			if n >= MaxChannels {
				return actions.Conflict("at most %d channels", MaxChannels)
			}
		}
		var secret []byte
		if in.KeepSecret {
			if !exists || curSecret == nil {
				return actions.InvalidInput("keep_secret: no secret is stored for channel %s", in.Name)
			}
			secret = curSecret
			if in.Kind == KindWebhook {
				var old Public
				_ = json.Unmarshal([]byte(cfg), &old)
				pub.Host = old.Host
			}
		} else {
			pt, err := json.Marshal(in.secret())
			if err != nil {
				return err
			}
			if secret, err = s.Box.Seal(aad(in.Name), pt); err != nil {
				return actions.Unavailable("notification secrets cannot be stored right now (the master key)")
			}
		}
		pj, err := json.Marshal(pub)
		if err != nil {
			return err
		}
		enabled := 1
		if in.Disabled {
			enabled = 0
		}
		if exists {
			_, err = tx.ExecContext(ctx, `UPDATE notify_channels SET enabled = ?, config_json = ?, secret = ?, updated_at = ?, last_error = NULL WHERE id = ?`, enabled, string(pj), secret, now, id)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO notify_channels(name, kind, enabled, config_json, secret, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
				in.Name, in.Kind, enabled, string(pj), secret, now, now)
		}
		if err != nil {
			return err
		}
		out = ChannelOut{Name: in.Name, Kind: in.Kind, Enabled: enabled == 1, Public: pub, HasSecret: true, UpdatedAt: time.Unix(now, 0).UTC().Format(time.RFC3339)}
		return nil
	})
	if err != nil {
		var ue *actions.UserError
		if errors.As(err, &ue) {
			return SetOut{}, err
		}
		return SetOut{}, s.dbFail("set", err)
	}
	return SetOut{Channel: out, Notice: "Saved. Use Send test to check it."}, nil
}

// dbFail logs a database error (no secret is in it) and returns the fixed user text.
func (s *Store) dbFail(what string, err error) error {
	if s.Log != nil {
		s.Log.Error("notify: "+what+" failed", "err", err.Error())
	}
	if what == "delete" {
		return errors.New("the channel could not be deleted")
	}
	return errors.New("the channel could not be saved")
}

func (s *Store) delete(ctx context.Context, in NameIn) (NameIn, error) {
	before, err := s.readChannel(ctx, s.DB.R, in.Name)
	if err != nil {
		return NameIn{}, s.dbFail("delete", err)
	}
	if !before.exists {
		return NameIn{}, actions.NotFound("no channel %s", in.Name)
	}
	verdict := shield.Classify(delivery(in.Name, before), delivery(in.Name, storedChannel{}))
	announced := s.announceBefore(ctx, in.Name, verdict)
	if s.beforeWrite != nil {
		s.beforeWrite()
	}
	err = s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		cur, err := s.readChannel(ctx, tx, in.Name)
		if err != nil {
			return err
		}
		if !cur.exists {
			return actions.NotFound("no channel %s", in.Name)
		}
		if cur.updatedAt != before.updatedAt {
			return errChangedMeanwhile()
		}
		if v := shield.Classify(delivery(in.Name, cur), delivery(in.Name, storedChannel{})); v.Weakens && !announced {
			return errChangedMeanwhile()
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM notify_channels WHERE name = ?`, in.Name)
		return err
	})
	var ue *actions.UserError
	switch {
	case errors.As(err, &ue):
		return NameIn{}, err
	case err != nil:
		return NameIn{}, s.dbFail("delete", err)
	}
	return in, nil
}

func (s *Store) test(ctx context.Context, in NameIn) (TestOut, error) {
	var c Channel
	var cfg string
	var ct []byte
	err := s.DB.R.QueryRowContext(ctx, `SELECT id, name, kind, config_json, secret FROM notify_channels WHERE name = ?`, in.Name).Scan(&c.ID, &c.Name, &c.Kind, &cfg, &ct)
	if errors.Is(err, sql.ErrNoRows) {
		return TestOut{}, actions.NotFound("no channel %s", in.Name)
	}
	if err != nil {
		return TestOut{}, err
	}
	_ = json.Unmarshal([]byte(cfg), &c.Public)
	if ct != nil && s.Box != nil {
		if pt, err := s.Box.Open(aad(c.Name), ct); err == nil && json.Unmarshal(pt, &c.Secret) == nil {
			c.Sealed = true
		}
	}
	m := Message{Kind: "test", Test: true, Title: "ServerDock test notification", At: s.now(),
		Text: "This is a test from ServerDock. If you can read it, alerts will reach you on this channel."}
	out := TestOut{Name: in.Name}
	if err := s.SendTo(ctx, c, m); err != nil {
		out.Error = err.Error()
		return out, nil
	}
	out.Delivered = true
	return out, nil
}

// ---- delivery is a protected setting (plan 0018 E18) ----

// targetHash is a hash of where a channel sends and how it signs in: the webhook URL and
// signing key, the Telegram chat id and bot token, the SMTP host, port, user name,
// sender, password and recipients. A change to any of them can break or redirect the
// channel, so it counts as retargeting; a label, or the same values saved again, gives
// the same hash. It is never shown; it only lets two states be compared.
func targetHash(kind string, pub Public, sec Secret) string {
	var b strings.Builder
	w := func(v string) { b.WriteString(v); b.WriteByte(0) }
	w(kind)
	switch kind {
	case KindWebhook:
		w(sec.URL)
		w(sec.SigningKey)
	case KindTelegram:
		w(pub.ChatID)
		w(sec.BotToken)
	case KindEmail:
		w(strings.ToLower(pub.SMTPHost))
		w(strconv.Itoa(pub.SMTPPort))
		w(pub.Username)
		w(pub.From)
		w(sec.Password)
		to := make([]string, len(pub.To))
		for i, a := range pub.To {
			to[i] = strings.ToLower(a)
		}
		slices.Sort(to)
		for _, a := range to {
			w(a)
		}
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:16])
}

// unreadableTarget stands for a webhook URL that cannot be opened (the master key
// changed): it equals no real target, so saving a new URL counts as retargeting.
const unreadableTarget = "unreadable"

// storedChannel is one channel row as the classifier needs it.
type storedChannel struct {
	exists    bool
	kind      string
	enabled   bool
	public    Public
	target    string
	secret    Secret // opened; empty when none is stored or it cannot be opened
	updatedAt int64
}

type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// readChannel reads one channel row from q (the read pool, or the write transaction).
func (s *Store) readChannel(ctx context.Context, q queryer, name string) (storedChannel, error) {
	var c storedChannel
	var enabled int
	var cfg string
	var ct []byte
	err := q.QueryRowContext(ctx, `SELECT kind, enabled, config_json, secret, updated_at FROM notify_channels WHERE name = ?`, name).Scan(&c.kind, &enabled, &cfg, &ct, &c.updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return storedChannel{}, nil
	}
	if err != nil {
		return storedChannel{}, err
	}
	c.exists, c.enabled = true, enabled == 1
	_ = json.Unmarshal([]byte(cfg), &c.public)
	var sec Secret
	readable := true
	if ct != nil {
		readable = false
		if s.Box != nil {
			if pt, err := s.Box.Open(aad(name), ct); err == nil && json.Unmarshal(pt, &sec) == nil {
				readable = true
			}
		}
	}
	c.secret = sec
	c.target = targetHash(c.kind, c.public, sec)
	if !readable {
		c.target = unreadableTarget // equals no real target: saving a secret counts as retargeting
	}
	return c, nil
}

// delivery turns one channel's state into the classifier's view (one channel: the
// others are the same on both sides of a change). The digest switch is not touched by a
// channel write, so it is on in both.
func delivery(name string, c storedChannel) shield.Settings {
	st := shield.DeliveryState{DigestOn: true}
	if c.exists {
		st.Channels = []shield.DeliveryChannel{{Name: name, Kind: c.kind, Enabled: c.enabled, Target: c.target}}
	}
	return shield.Settings{Delivery: st}
}

// announceText names what is about to happen, in fixed words (no target, no secret).
func announceText(name string, v shield.Verdict) (title, detail string) {
	what := "changed"
	switch {
	case slices.Contains(v.Reasons, shield.ReasonChannelRemoved):
		what = "removed"
	case slices.Contains(v.Reasons, shield.ReasonChannelDisabled):
		what = "disabled"
	case slices.Contains(v.Reasons, shield.ReasonChannelRetargeted):
		what = "pointed at another destination"
	}
	return "Alert channel '" + name + "' is being " + what,
		"A signed-in admin is changing where ServerDock alerts go: the channel '" + name + "' is being " + what +
			". This message goes to every enabled channel, including that one at its old destination, before the change applies. If this was not you, sign in, review Settings > Notifications and the audit log, and change your password."
}

// announceBefore sends the loud pre-change alert when the verdict weakens. It reports
// whether it announced. A failed send is not an error.
func (s *Store) announceBefore(ctx context.Context, name string, v shield.Verdict) bool {
	if !v.Weakens {
		return false
	}
	if s.Announce != nil {
		title, detail := announceText(name, v)
		if !s.Announce(ctx, title, detail) && s.Log != nil {
			s.Log.Warn("notify: the alert about a channel change was not delivered; the change goes ahead")
		}
	}
	return true
}

// errChangedMeanwhile is the refusal when the stored channel moved between the check
// and the write.
func errChangedMeanwhile() error {
	return actions.Conflict("the channel was changed meanwhile: reload the page and try again")
}
