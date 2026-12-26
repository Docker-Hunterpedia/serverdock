package notify

// Discord, Slack, ntfy, Gotify and Pushover (plan 0038 C). Each is one HTTPS POST
// through the webhook's client: the same network policy, no redirect, no environment
// proxy. The secret part is in a URL, a header or the body; no error says which.

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"sync"
)

const (
	discordHost  = "discord.com"
	slackHost    = "hooks.slack.com"
	pushoverURL  = "https://api.pushover.net/1/messages.json"
	maxToken     = 256
	discordQuiet = 4096 // the SUPPRESS_NOTIFICATIONS message flag
)

var (
	topicRe    = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`) })
	pushoverRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9]{30}$`) })
)

// urlKind says whether the channel is one secret URL (its host is the public part).
func urlKind(kind string) bool {
	return kind == KindWebhook || kind == KindDiscord || kind == KindSlack
}

// serverKind says whether the channel has a server of its own that a token is sent to.
func serverKind(kind string) bool { return kind == KindNtfy || kind == KindGotify }

// checkHookURL checks a Discord or Slack webhook URL: the parsed host must be exactly
// the service's, on the default port. Its errors never echo the URL.
func checkHookURL(kind, raw string) (string, error) {
	want, name := discordHost, "Discord"
	if kind == KindSlack {
		want, name = slackHost, "Slack"
	}
	host, err := ParseWebhookURL(raw)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(raw)
	if err != nil || host != want || (u.Port() != "" && u.Port() != "443") {
		return "", errors.New("the " + name + " webhook URL must start with https://" + want + "/")
	}
	return host, nil
}

// parseServerURL checks the address of an ntfy or Gotify server and returns it without
// a trailing slash, and its host. It is shown in the panel, so it may carry nothing
// secret: no user info, no query, no fragment. ntfy takes the server's root only.
func parseServerURL(kind, raw string) (server, host string, err error) {
	host, err = ParseWebhookURL(raw)
	u, perr := url.Parse(raw)
	if err != nil || perr != nil || u.RawQuery != "" || u.ForceQuery {
		return "", "", errors.New("the server must be an https:// address without a user name, ?query or #fragment")
	}
	if kind == KindNtfy && u.Path != "" && u.Path != "/" {
		return "", "", errors.New("the ntfy server is its root address, such as https://ntfy.sh (the topic is its own field)")
	}
	return strings.TrimRight(raw, "/"), host, nil
}

func validToken(t string) bool { return printable(t, maxToken) && !strings.ContainsAny(t, " \t") }

func validateProvider(kind string, pub Public, sec Secret, secretSet bool) error {
	switch kind {
	case KindDiscord, KindSlack:
		if secretSet {
			if _, err := checkHookURL(kind, sec.URL); err != nil {
				return err
			}
		}
	case KindNtfy:
		if _, _, err := parseServerURL(kind, pub.Server); err != nil {
			return err
		}
		if secretSet && !topicRe().MatchString(sec.Topic) {
			return errors.New("the topic must be 1 to 64 letters, digits, - or _")
		}
		if secretSet && sec.Token != "" && !validToken(sec.Token) {
			return errors.New("the access token must be printable, without spaces, at most 256 characters")
		}
	case KindGotify:
		if _, _, err := parseServerURL(kind, pub.Server); err != nil {
			return err
		}
		if secretSet && !validToken(sec.Token) {
			return errors.New("give the Gotify application token (printable, without spaces)")
		}
	case KindPushover:
		if secretSet && (!pushoverRe().MatchString(sec.Token) || !pushoverRe().MatchString(sec.UserKey)) {
			return errors.New("the Pushover application token and user key are 30 letters and digits each")
		}
	}
	return nil
}

// slackEscape escapes what Slack reads as markup for links and mentions.
var slackEscape = sync.OnceValue(func() *strings.Replacer { return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;") })

func (s *Sender) provider(ctx context.Context, kind string, pub Public, sec Secret, m Message) error {
	if err := validateProvider(kind, pub, sec, true); err != nil {
		return sendErr("the stored channel settings are not valid: save the channel again")
	}
	title := clip(m.Title, 200)
	text := clip(m.Text, maxText)
	if text == "" {
		text = title
	}
	both := title + "\n\n" + clip(m.Text, maxText)
	var (
		name, u string
		payload map[string]any
		hdr     map[string]string
	)
	switch kind {
	case KindDiscord:
		p, err := url.Parse(sec.URL)
		if err != nil {
			return sendErr("the stored webhook URL is not valid")
		}
		q := p.Query()
		q.Set("wait", "true") // without it a message that was not saved gives no error
		p.RawQuery = q.Encode()
		name, u = "Discord", p.String()
		// allowed_mentions: a name in an alert never pings anyone.
		payload = map[string]any{"content": clip(both, 2000), "allowed_mentions": map[string]any{"parse": []string{}}}
		if m.Quiet {
			payload["flags"] = discordQuiet
		}
	case KindSlack:
		name, u = "Slack", sec.URL
		payload = map[string]any{"text": slackEscape().Replace(clip(both, 3000))}
	case KindNtfy:
		name, u = "ntfy", pub.Server+"/"
		priority := 3
		if m.Quiet {
			priority = 2
		}
		payload = map[string]any{"topic": sec.Topic, "title": title, "message": text, "priority": priority}
		if sec.Token != "" {
			hdr = map[string]string{"Authorization": "Bearer " + sec.Token}
		}
	case KindGotify:
		name, u = "Gotify", pub.Server+"/message"
		priority := 5 // 4 and up makes a sound on the Gotify app
		if m.Quiet {
			priority = 1
		}
		payload = map[string]any{"title": title, "message": text, "priority": priority}
		hdr = map[string]string{"X-Gotify-Key": sec.Token}
	case KindPushover:
		name, u = "Pushover", s.pushoverBase
		if u == "" {
			u = pushoverURL
		}
		priority := 0
		if m.Quiet {
			priority = -1
		}
		payload = map[string]any{"token": sec.Token, "user": sec.UserKey, "title": title, "message": clip(text, 1024), "priority": priority}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return sendErr("the message could not be encoded")
	}
	st, err := s.post(ctx, u, body, hdr)
	if err != nil {
		return err
	}
	switch {
	case st >= 200 && st <= 299:
		return nil
	case st == 429:
		return sendErr("%s asked to slow down (HTTP 429)", name)
	case st >= 400 && st <= 499:
		return sendErr("%s refused the message (HTTP %d): check the saved address, token and settings", name, st)
	}
	return sendErr("%s answered HTTP %d", name, st)
}
