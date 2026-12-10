package github

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"sync"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// The panel's side of the app (plan 0007): github.status, github.manifest,
// github.complete and github.disconnect.

// ManifestIn is the input of github.manifest.
type ManifestIn struct {
	Organization string `json:"organization,omitempty" doc:"create the app under this GitHub organization instead of your account"`
}

var orgRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`) })

// Validate implements actions.Validator.
func (in ManifestIn) Validate() error {
	if in.Organization != "" && !orgRe().MatchString(in.Organization) {
		return errors.New("organization: not a GitHub organization name")
	}
	return nil
}

// ManifestOut is what the panel posts to GitHub (a form with one field, manifest).
type ManifestOut struct {
	PostURL  string `json:"post_url" doc:"submit a form with the field manifest to this URL (it carries the one-time state)"`
	Manifest string `json:"manifest" doc:"the app manifest (JSON)"`
}

// CompleteIn is the input of github.complete.
type CompleteIn struct {
	Code  string `json:"code" sd:"secret" doc:"the code GitHub added to the address it sent you back to"`
	State string `json:"state" doc:"the state GitHub sent back"`
}

// Validate implements actions.Validator. It never echoes the code.
func (in CompleteIn) Validate() error {
	if len(in.Code) < 8 || len(in.Code) > 128 || len(in.State) != 48 {
		return errors.New("the code or state is not valid")
	}
	return nil
}

// RegisterActions registers the GitHub App actions.
func RegisterActions(r *actions.Registry, a *App) {
	actions.Register(r, actions.Def[actions.None, Status]{
		Name: "github.status", Summary: "Whether a GitHub App is connected for push-to-deploy, with its page and the link to install it on repositories.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (Status, error) { return a.Status(ctx) },
	})
	actions.Register(r, actions.Def[ManifestIn, ManifestOut]{
		Name: "github.manifest", Summary: "Start creating this server's GitHub App: returns the manifest and the GitHub address to post it to. Needs the panel on its own domain over HTTPS (GitHub sends pushes there). Only a signed-in session can run it.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true, Target: func(ManifestIn) string { return "github_app" },
		Execute: func(ctx context.Context, c actions.Call, in ManifestIn) (ManifestOut, error) {
			host := c.Actor.Host()
			if _, err := netip.ParseAddr(strings.Trim(host, "[]")); host == "" || err == nil || !strings.Contains(host, ".") {
				return ManifestOut{}, actions.Conflict("open the panel on its domain name (not an IP address) first: GitHub sends pushes to that address")
			}
			if a.Connected(ctx) {
				return ManifestOut{}, actions.Conflict("a GitHub App is already connected: disconnect it first")
			}
			state, err := a.BeginManifest(ctx)
			if err != nil {
				return ManifestOut{}, err
			}
			var b [3]byte
			_, _ = rand.Read(b[:])
			m, _ := json.Marshal(NewManifest(host, hex.EncodeToString(b[:])))
			post := a.web() + "/settings/apps/new?state=" + url.QueryEscape(state)
			if in.Organization != "" {
				post = a.web() + "/organizations/" + url.PathEscape(in.Organization) + "/settings/apps/new?state=" + url.QueryEscape(state)
			}
			return ManifestOut{PostURL: post, Manifest: string(m)}, nil
		},
	})
	actions.Register(r, actions.Def[CompleteIn, Status]{
		Name: "github.complete", Summary: "Finish creating the GitHub App with the code GitHub sent back: its key and secrets are sealed with the master key. Only a signed-in session can run it.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true, Target: func(CompleteIn) string { return "github_app" },
		Execute: func(ctx context.Context, _ actions.Call, in CompleteIn) (Status, error) {
			s, err := a.Complete(ctx, in.Code, in.State)
			if err != nil {
				return Status{}, actions.Conflict("%v", err)
			}
			return s, nil
		},
	})
	actions.Register(r, actions.Def[actions.None, Status]{
		Name: "github.disconnect", Summary: "Forget the GitHub App's key and secrets: pushes stop building and GitHub builds fail until an app is connected again. Delete the app on GitHub too. Needs fresh two-factor confirmation.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(actions.None) string { return "github_app" },
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (Status, error) {
			if err := a.Disconnect(ctx); err != nil {
				return Status{}, err
			}
			return Status{}, nil
		},
	})
}
