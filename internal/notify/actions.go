package notify

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"regexp"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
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
		Name: "notify.set", Summary: "Add or change a notification channel: a webhook (https, signed with HMAC-SHA256), a Telegram bot or e-mail over SMTP with TLS required. The host is checked against the network policy first. Secrets are sealed with the master key and never returned.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin,
		Target:  func(in SetIn) string { return in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in SetIn) (SetOut, error) { return s.set(ctx, in) },
	})
	actions.Register(r, actions.Def[NameIn, NameIn]{
		Name: "notify.delete", Summary: "Remove a notification channel and its sealed secret.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin,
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
	var out ChannelOut
	err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var id int64
		var kind, cfg string
		var cur []byte
		err := tx.QueryRowContext(ctx, `SELECT id, kind, config_json, secret FROM notify_channels WHERE name = ?`, in.Name).Scan(&id, &kind, &cfg, &cur)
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
			if !exists || cur == nil {
				return actions.InvalidInput("keep_secret: no secret is stored for channel %s", in.Name)
			}
			secret = cur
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
		if s.Log != nil {
			s.Log.Error("notify: set failed", "err", err.Error()) // a database error: no secret in it
		}
		return SetOut{}, errors.New("the channel could not be saved")
	}
	return SetOut{Channel: out, Notice: "Saved. Use Send test to check it."}, nil
}

func (s *Store) delete(ctx context.Context, in NameIn) (NameIn, error) {
	err := s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM notify_channels WHERE name = ?`, in.Name)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return actions.NotFound("no channel %s", in.Name)
		}
		return nil
	})
	var ue *actions.UserError
	switch {
	case errors.As(err, &ue):
		return NameIn{}, err
	case err != nil:
		return NameIn{}, errors.New("the channel could not be deleted")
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
