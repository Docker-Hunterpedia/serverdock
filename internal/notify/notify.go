// Package notify sends ServerDock's notifications (plan 0011 step 2, M8): a signed
// webhook, a Telegram bot message, an e-mail over SMTP with TLS required, and Discord,
// Slack, ntfy, Gotify and Pushover messages (plan 0038 C). Every
// connection is dialled through netpolicy (rule 10): only public addresses, never this
// host or a network it reaches directly, checked again by the dialer at connect time.
//
// Nothing here runs in the background: a send is one short connection (10 s at most,
// no keep-alive), made by the caller's goroutine. The secret parts of a channel (the
// webhook URL and signing key, the tokens, the SMTP password) never appear in an
// error, a log line or a returned value: every failure is mapped to a fixed text.
package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/netip"
	"net/smtp"
	"net/textproto"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// Channel kinds.
const (
	KindWebhook  = "webhook"
	KindTelegram = "telegram"
	KindEmail    = "email"
	KindDiscord  = "discord"
	KindSlack    = "slack"
	KindNtfy     = "ntfy"
	KindGotify   = "gotify"
	KindPushover = "pushover"
)

// Limits.
const (
	// SendTimeout bounds one delivery: connect, TLS, request and reply.
	SendTimeout = 10 * time.Second
	dialTimeout = 5 * time.Second
	maxURL      = 512
	maxReply    = 4 << 10
	// MinSigningKey and MaxSigningKey bound the webhook signing key.
	MinSigningKey = 16
	MaxSigningKey = 256
	maxRecipients = 5
	maxText       = 2000
)

// Message is one notification. Every field is text ServerDock wrote (fixed words and
// names), never app output or a secret.
type Message struct {
	Kind    string    // the alert kind ("deploy_failed", "test", ...)
	Title   string    // one line
	Text    string    // a few lines
	Service string    // "<project>/<service>", or ""
	At      time.Time // when it happened
	Test    bool
	// Quiet marks a message known not to need action at once: Telegram sends it
	// silently, the webhook body says needs_action false, and an e-mail subject has no
	// "action needed" marker. The zero value is loud (plan 0018 E5).
	Quiet bool
	// Thread groups the messages of one problem (ThreadID of the alert key); Repeat marks
	// a reminder of a problem still open. Both are empty/false for a test message.
	Thread string
	Repeat bool
}

// ThreadID is the first 24 hex characters of the SHA-256 of an alert key: a stable id
// for one problem that carries no names.
func ThreadID(key string) string {
	h := sha256.Sum256([]byte(key))
	return hex.EncodeToString(h[:])[:24]
}

// Public is the part of a channel that may be shown and recorded.
type Public struct {
	// Webhook: the URL's host (the URL itself is secret: many services put a token in it).
	Host string `json:"host,omitempty"`
	// Telegram: the chat id (a number, or @channel).
	ChatID string `json:"chat_id,omitempty"`
	// E-mail.
	SMTPHost string   `json:"smtp_host,omitempty"`
	SMTPPort int      `json:"smtp_port,omitempty"`
	Username string   `json:"username,omitempty"`
	From     string   `json:"from,omitempty"`
	To       []string `json:"to,omitempty"`
	// ntfy and Gotify: the server's address.
	Server string `json:"server,omitempty"`
}

// Secret is the sealed part of a channel.
type Secret struct {
	URL        string `json:"url,omitempty"`
	SigningKey string `json:"signing_key,omitempty"`
	BotToken   string `json:"bot_token,omitempty"`
	Password   string `json:"password,omitempty"`
	Token      string `json:"token,omitempty"`    // ntfy, Gotify, Pushover
	UserKey    string `json:"user_key,omitempty"` // Pushover
	// Topic is ntfy's. It is secret: without an access token, whoever knows it can read
	// and send.
	Topic string `json:"topic,omitempty"`
}

// Values lists the secret values (for a redactor).
func (s Secret) Values() []string {
	var out []string
	for _, v := range []string{s.URL, s.SigningKey, s.BotToken, s.Password, s.Token, s.UserKey, s.Topic} {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

var (
	chatIDRe   = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^(-?[0-9]{1,20}|@[A-Za-z][A-Za-z0-9_]{4,31})$`) })
	botTokenRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9]{1,20}:[A-Za-z0-9_-]{30,64}$`) })
	hostRe     = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)
	})
)

func printable(s string, max int) bool {
	if s == "" || len(s) > max || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}

// ValidHost reports whether h is a DNS name or an IP literal.
func ValidHost(h string) bool {
	if len(h) == 0 || len(h) > 253 {
		return false
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return true
	}
	return hostRe().MatchString(h)
}

// ParseWebhookURL checks a webhook URL: https only, a host, no user info, at most 512
// bytes. It returns the host (lowercase). Its errors never echo the URL.
func ParseWebhookURL(raw string) (string, error) {
	if !printable(raw, maxURL) || strings.ContainsAny(raw, " \t") {
		return "", errors.New("the webhook URL must be an https:// URL of at most 512 printable characters")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Opaque != "" {
		return "", errors.New("the webhook URL must start with https:// and name a host")
	}
	if u.User != nil {
		return "", errors.New("the webhook URL must not carry a user name or password before the host")
	}
	if u.Fragment != "" {
		return "", errors.New("the webhook URL must not have a #fragment")
	}
	// Checked before lowercasing: a few non-ASCII letters lowercase to ASCII ones, and the
	// request would go to another host than the one that was checked.
	host := strings.ToLower(u.Hostname())
	if !ValidHost(u.Hostname()) {
		return "", errors.New("the webhook URL's host is not valid")
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return "", errors.New("the webhook URL's port is not valid")
		}
	}
	return host, nil
}

// ValidChatID reports whether id is a Telegram chat id or @channel name.
func ValidChatID(id string) bool { return chatIDRe().MatchString(id) }

// ValidBotToken reports whether t looks like a Telegram bot token.
func ValidBotToken(t string) bool { return botTokenRe().MatchString(t) }

// ValidAddress reports whether a is one plain e-mail address (no display name).
func ValidAddress(a string) bool {
	if !printable(a, 254) {
		return false
	}
	p, err := mail.ParseAddress(a)
	return err == nil && p.Address == a && p.Name == ""
}

// Validate checks a channel's public and secret parts for its kind. secretSet says the
// secret part is given (false when the stored secret is kept). Errors never echo a
// secret.
func Validate(kind string, pub Public, sec Secret, secretSet bool) error {
	switch kind {
	case KindWebhook:
		if secretSet {
			if _, err := ParseWebhookURL(sec.URL); err != nil {
				return err
			}
			if len(sec.SigningKey) < MinSigningKey || !printable(sec.SigningKey, MaxSigningKey) {
				return fmt.Errorf("the signing key must be %d to %d printable characters (the receiver checks X-ServerDock-Signature with it)", MinSigningKey, MaxSigningKey)
			}
		}
	case KindTelegram:
		if !ValidChatID(pub.ChatID) {
			return errors.New("the chat id must be a number (a negative one for a group) or an @channel name")
		}
		if secretSet && !ValidBotToken(sec.BotToken) {
			return errors.New("the bot token must look like 123456789:ABC... (as BotFather gives it)")
		}
	case KindEmail:
		if !ValidHost(pub.SMTPHost) {
			return errors.New("the SMTP server must be a host name or an IP address")
		}
		if pub.SMTPPort < 1 || pub.SMTPPort > 65535 {
			return errors.New("the SMTP port must be 1 to 65535 (587 with STARTTLS, or 465 with TLS)")
		}
		if pub.Username != "" && !printable(pub.Username, 254) {
			return errors.New("the SMTP user name must be printable, at most 254 characters")
		}
		if secretSet && sec.Password != "" && !printable(sec.Password, 512) {
			return errors.New("the SMTP password must be printable, at most 512 characters")
		}
		if secretSet && sec.Password != "" && pub.Username == "" {
			return errors.New("a password needs a user name")
		}
		if !ValidAddress(pub.From) {
			return errors.New("the sender must be one plain e-mail address")
		}
		if len(pub.To) < 1 || len(pub.To) > maxRecipients {
			return fmt.Errorf("give 1 to %d recipients", maxRecipients)
		}
		for _, a := range pub.To {
			if !ValidAddress(a) {
				return errors.New("every recipient must be one plain e-mail address")
			}
		}
	case KindDiscord, KindSlack, KindNtfy, KindGotify, KindPushover:
		return validateProvider(kind, pub, sec, secretSet)
	default:
		return errors.New("kind must be webhook, telegram, email, discord, slack, ntfy, gotify or pushover")
	}
	return nil
}

// Sender delivers messages. The zero value is not usable: set Policy.
type Sender struct {
	// Policy returns the network policy for one send (this host's addresses and the
	// networks it reaches), read just before the send.
	Policy func(ctx context.Context) netpolicy.Policy
	// UserAgent is sent on HTTP requests.
	UserAgent string
	Now       func() time.Time

	// Test hooks (zero in production).
	dial         func(ctx context.Context, network, addr string) (net.Conn, error)
	roots        *x509.CertPool
	telegramBase string
	pushoverBase string
}

// SendError is a failed delivery. Msg is a fixed text, safe to store and show.
type SendError struct{ Msg string }

func (e *SendError) Error() string { return e.Msg }

func sendErr(format string, a ...any) error { return &SendError{Msg: fmt.Sprintf(format, a...)} }

func (s *Sender) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Sender) dialer(ctx context.Context) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if s.dial != nil {
		return s.dial
	}
	pol := netpolicy.Policy{}
	if s.Policy != nil {
		pol = s.Policy(ctx)
	}
	d := pol.Dialer(dialTimeout)
	return d.DialContext
}

func (s *Sender) tlsConfig(host string) *tls.Config {
	return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, RootCAs: s.roots}
}

// Send delivers m on one channel. A failure is a *SendError with a fixed text.
func (s *Sender) Send(ctx context.Context, kind string, pub Public, sec Secret, m Message) error {
	ctx, cancel := context.WithTimeout(ctx, SendTimeout)
	defer cancel()
	var err error
	switch kind {
	case KindWebhook:
		err = s.webhook(ctx, sec, m)
	case KindTelegram:
		err = s.telegram(ctx, pub, sec, m)
	case KindEmail:
		err = s.email(ctx, pub, sec, m)
	case KindDiscord, KindSlack, KindNtfy, KindGotify, KindPushover:
		err = s.provider(ctx, kind, pub, sec, m)
	default:
		return sendErr("unknown channel kind")
	}
	if err == nil {
		return nil
	}
	return describe(err)
}

// describe maps any error to a fixed text: an error from net/http or net/smtp can
// carry the URL (and with it a token) or the server's reply.
func describe(err error) error {
	var se *SendError
	switch {
	case errors.As(err, &se):
		return se
	case errors.Is(err, netpolicy.ErrNotPublic):
		return sendErr("refused: the host is not at a public address (ServerDock never sends to this server or a private network)")
	case errors.Is(err, context.DeadlineExceeded), isTimeout(err):
		return sendErr("timed out")
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return sendErr("the host name could not be looked up")
	}
	var certErr *tls.CertificateVerificationError
	var unk x509.UnknownAuthorityError
	var host x509.HostnameError
	if errors.As(err, &certErr) || errors.As(err, &unk) || errors.As(err, &host) {
		return sendErr("the server's TLS certificate was not accepted")
	}
	var tp *textproto.Error
	if errors.As(err, &tp) {
		return sendErr("the mail server refused the message (code %d)", tp.Code)
	}
	var op *net.OpError
	if errors.As(err, &op) {
		return sendErr("the connection failed")
	}
	return sendErr("the message could not be delivered")
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func (s *Sender) httpClient(ctx context.Context) *http.Client {
	tr := &http.Transport{
		Proxy:                  nil, // never an environment proxy: the policy judges the real destination
		DialContext:            s.dialer(ctx),
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: s.roots},
		TLSHandshakeTimeout:    dialTimeout,
		DisableKeepAlives:      true, // one request, nothing left open
		MaxResponseHeaderBytes: 16 << 10,
	}
	return &http.Client{Transport: tr, Timeout: SendTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (s *Sender) post(ctx context.Context, u string, body []byte, hdr map[string]string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return 0, sendErr("the request could not be built")
	}
	req.Header.Set("Content-Type", "application/json")
	ua := s.UserAgent
	if ua == "" {
		ua = "ServerDock"
	}
	req.Header.Set("User-Agent", ua)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	c := s.httpClient(ctx)
	resp, err := c.Do(req)
	if err != nil {
		return 0, unwrapURL(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxReply))
	return resp.StatusCode, nil
}

// unwrapURL drops the *url.Error layer, whose text holds the URL.
func unwrapURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		if ue.Timeout() {
			return context.DeadlineExceeded
		}
		return ue.Err
	}
	return err
}

// WebhookBody is what a webhook receives.
type WebhookBody struct {
	Event   string `json:"event"` // "alert" or "test"
	Kind    string `json:"kind"`
	Title   string `json:"title"`
	Text    string `json:"text"`
	Service string `json:"service,omitempty"`
	At      string `json:"at"`
	// NeedsAction is false only for a message known not to need action at once (a quiet
	// alert, the daily digest). Receivers written before it existed ignore it.
	NeedsAction bool `json:"needs_action" doc:"false for a quiet alert and the daily digest"`
	// Thread is the same for every message about one problem; Repeat is true for a
	// reminder of a problem that is still open.
	Thread string `json:"thread,omitempty" doc:"the same for every message about one problem"`
	Repeat bool   `json:"repeat,omitempty" doc:"true for a reminder of a problem that is still open"`
}

// Sign returns the X-ServerDock-Signature value for a body sent at ts (unix seconds):
// "sha256=" and the hex HMAC-SHA256, keyed with the signing key, of "<ts>.<body>".
func Sign(key string, ts int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(key))
	fmt.Fprintf(mac, "%d.", ts)
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func (s *Sender) webhook(ctx context.Context, sec Secret, m Message) error {
	if _, err := ParseWebhookURL(sec.URL); err != nil {
		return sendErr("the stored webhook URL is not valid")
	}
	ev := "alert"
	if m.Test {
		ev = "test"
	}
	at := m.At
	if at.IsZero() {
		at = s.now()
	}
	body, err := json.Marshal(WebhookBody{Event: ev, Kind: m.Kind, Title: clip(m.Title, 200), Text: clip(m.Text, maxText), Service: m.Service, At: at.UTC().Format(time.RFC3339), NeedsAction: !m.Quiet, Thread: m.Thread, Repeat: m.Repeat})
	if err != nil {
		return sendErr("the message could not be encoded")
	}
	ts := s.now().Unix()
	st, err := s.post(ctx, sec.URL, body, map[string]string{
		"X-ServerDock-Timestamp": strconv.FormatInt(ts, 10),
		"X-ServerDock-Signature": Sign(sec.SigningKey, ts, body),
		"X-ServerDock-Event":     ev,
	})
	if err != nil {
		return err
	}
	if st < 200 || st > 299 {
		return sendErr("the webhook answered HTTP %d", st)
	}
	return nil
}

const telegramAPI = "https://api.telegram.org"

func (s *Sender) telegram(ctx context.Context, pub Public, sec Secret, m Message) error {
	if !ValidBotToken(sec.BotToken) || !ValidChatID(pub.ChatID) {
		return sendErr("the stored bot token or chat id is not valid")
	}
	base := s.telegramBase
	if base == "" {
		base = telegramAPI
	}
	text := m.Title
	if m.Text != "" {
		text += "\n\n" + m.Text
	}
	var chat any = pub.ChatID
	if n, err := strconv.ParseInt(pub.ChatID, 10, 64); err == nil {
		chat = n
	}
	payload := map[string]any{"chat_id": chat, "text": clip(text, 4000), "disable_web_page_preview": true}
	if m.Quiet {
		payload["disable_notification"] = true // delivered without a sound; loud is Telegram's default
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return sendErr("the message could not be encoded")
	}
	st, err := s.post(ctx, base+"/bot"+sec.BotToken+"/sendMessage", body, nil)
	if err != nil {
		return err
	}
	switch {
	case st >= 200 && st <= 299:
		return nil
	case st == http.StatusUnauthorized || st == http.StatusNotFound:
		return sendErr("Telegram refused the bot token (HTTP %d)", st)
	case st == http.StatusBadRequest || st == http.StatusForbidden:
		return sendErr("Telegram refused the message (HTTP %d): check the chat id and that the bot is in the chat", st)
	case st == http.StatusTooManyRequests:
		return sendErr("Telegram asked to slow down (HTTP 429)")
	}
	return sendErr("Telegram answered HTTP %d", st)
}

func headerSafe(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

func (s *Sender) email(ctx context.Context, pub Public, sec Secret, m Message) error {
	if err := Validate(KindEmail, pub, sec, true); err != nil {
		return sendErr("the stored e-mail settings are not valid")
	}
	addr := net.JoinHostPort(pub.SMTPHost, strconv.Itoa(pub.SMTPPort))
	conn, err := s.dialer(ctx)(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	dl, _ := ctx.Deadline()
	_ = conn.SetDeadline(dl)
	implicit := pub.SMTPPort == 465
	if implicit {
		tc := tls.Client(conn, s.tlsConfig(pub.SMTPHost))
		if err := tc.HandshakeContext(ctx); err != nil {
			return err
		}
		conn = tc
	}
	c, err := smtp.NewClient(conn, pub.SMTPHost)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.Hello("serverdock"); err != nil {
		return err
	}
	if !implicit {
		// STARTTLS is required: a password or an alert never crosses the network in clear.
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return sendErr("the mail server does not offer STARTTLS, and ServerDock never sends mail without TLS (use port 465 for TLS from the start)")
		}
		if err := c.StartTLS(s.tlsConfig(pub.SMTPHost)); err != nil {
			return err
		}
	}
	if pub.Username != "" {
		if ok, _ := c.Extension("AUTH"); !ok {
			return sendErr("the mail server does not offer sign-in (AUTH)")
		}
		if err := c.Auth(smtp.PlainAuth("", pub.Username, sec.Password, pub.SMTPHost)); err != nil {
			var tp *textproto.Error
			if errors.As(err, &tp) {
				return sendErr("the mail server refused the user name or password (code %d)", tp.Code)
			}
			return sendErr("the mail server refused the user name or password")
		}
	}
	if err := c.Mail(pub.From); err != nil {
		return err
	}
	for _, to := range pub.To {
		if err := c.Rcpt(to); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	at := m.At
	if at.IsZero() {
		at = s.now()
	}
	tag := "[ServerDock, action needed] "
	if m.Quiet {
		tag = "[ServerDock] "
	}
	subject := tag + headerSafe(clip(m.Title, 200))
	var b strings.Builder
	fmt.Fprintf(&b, "From: %s\r\n", pub.From)
	fmt.Fprintf(&b, "To: %s\r\n", strings.Join(pub.To, ", "))
	fmt.Fprintf(&b, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", subject))
	fmt.Fprintf(&b, "Date: %s\r\n", at.UTC().Format(time.RFC1123Z))
	if m.Thread != "" {
		dom := "serverdock.invalid"
		if i := strings.LastIndex(pub.From, "@"); i >= 0 {
			if d := strings.Trim(headerSafe(pub.From[i+1:]), "<> "); d != "" {
				dom = d
			}
		}
		// In-Reply-To names a root Message-ID that is never sent: the clients thread by
		// References, so every message of one problem shares the same root reference.
		root := "<sd-" + m.Thread + "@" + dom + ">"
		fmt.Fprintf(&b, "Message-ID: <sd-%s-%d@%s>\r\n", m.Thread, at.Unix(), dom)
		fmt.Fprintf(&b, "In-Reply-To: %s\r\nReferences: %s\r\n", root, root)
	}
	b.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\nAuto-Submitted: auto-generated\r\n\r\n")
	body := clip(m.Title, 200) + "\n\n" + clip(m.Text, maxText) + "\n"
	for _, line := range strings.Split(body, "\n") { // the DATA writer does the dot-stuffing
		b.WriteString(line + "\r\n")
	}
	if _, err := io.WriteString(w, b.String()); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	_ = c.Quit()
	return nil
}
