package deploy

import (
	"context"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// The title and the description of a project (plan 0051 D13): labels of the production row.
// Nothing is identified by them; the name stays what addresses use.

const (
	maxTitle       = 60
	maxDescription = 500
)

// AboutSetIn is the input of projects.about_set.
type AboutSetIn struct {
	Project string `json:"project" doc:"the production project"`
	Title   string `json:"title,omitempty" doc:"a label of at most 60 characters; empty: the name alone"`
	// Not for the audit log: it is free text, returned only by projects.links.
	Description string `json:"description,omitempty" sd:"secret" doc:"at most 500 characters; empty: none"`
}

// Validate implements actions.Validator.
func (in AboutSetIn) Validate() error {
	if err := policy.ValidateName(in.Project); err != nil {
		return err
	}
	if err := plainText(in.Title, maxTitle); err != nil {
		return errors.New("title: " + err.Error())
	}
	if err := plainText(in.Description, maxDescription); err != nil {
		return errors.New("description: " + err.Error())
	}
	return nil
}

// plainText refuses what could make a label read as something else.
func plainText(s string, limit int) error {
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > limit {
		return errors.New("too long, or not text")
	}
	if strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || unicode.In(r, unicode.Bidi_Control, unicode.Zl, unicode.Zp)
	}) {
		return errors.New("no line breaks, control characters or text direction marks")
	}
	return nil
}

// AboutSetOut is the output of projects.about_set.
type AboutSetOut struct {
	Project string `json:"project"`
	Title   string `json:"title"`
}

func (e *envActions) aboutSet(ctx context.Context, in AboutSetIn) (AboutSetOut, error) {
	out := AboutSetOut{Project: in.Project, Title: strings.TrimSpace(in.Title)}
	res, err := e.DB.W.ExecContext(ctx, `UPDATE projects SET title = ?, description = ? WHERE name = ? AND environment_of IS NULL`,
		out.Title, strings.TrimSpace(in.Description), in.Project)
	if err != nil {
		return AboutSetOut{}, e.fail(err, "about_set")
	}
	n, err := res.RowsAffected()
	if err != nil {
		return AboutSetOut{}, e.fail(err, "about_set")
	}
	if n == 0 {
		return AboutSetOut{}, actions.NotFound("no project %s, or it is an environment: set them on its production", in.Project)
	}
	return out, nil
}

func registerAboutActions(r *actions.Registry, e *envActions) {
	actions.Register(r, actions.Def[AboutSetIn, AboutSetOut]{
		Name: "projects.about_set", Summary: "Set the title and the description of a project. Both are labels: the name in addresses does not change.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin,
		Target: func(in AboutSetIn) string { return in.Project },
		Execute: func(ctx context.Context, _ actions.Call, in AboutSetIn) (AboutSetOut, error) {
			return e.aboutSet(ctx, in)
		},
	})
}
