package moving

// movein.choose (plan 0056 D10, D12): what a person decided for one group of apps, and the
// values they typed. The values are secrets: they are sealed with the group's row, login
// passwords as their hashes, and no answer, log row or plain column holds them. Only their
// names come back. Nothing is made and nothing of the old panel is touched.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/movein"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// Bounds on one choice.
const (
	maxValue       = 8 << 10
	maxChosenBytes = 256 << 10
	maxChosenApps  = 50
)

// ChosenValue is one variable a person typed.
type ChosenValue struct {
	Name  string `json:"name"`
	Value string `json:"value" sd:"secret"`
}

// ChosenLogin is a new sign-in in front of an app.
type ChosenLogin struct {
	User     string `json:"user"`
	Password string `json:"password" sd:"secret"`
}

// ChosenApp is the choice for one old app.
type ChosenApp struct {
	ID         string        `json:"id" doc:"the app's id in the saved look"`
	Name       string        `json:"name,omitempty" doc:"the new service's name"`
	Leave      bool          `json:"leave,omitempty" doc:"the app stays with the old panel"`
	Values     []ChosenValue `json:"values,omitempty" doc:"values ServerDock cannot read, or new ones"`
	TestValues []ChosenValue `json:"test_values,omitempty" doc:"values for the test copy only"`
	Login      *ChosenLogin  `json:"login,omitempty"`
}

// ChooseIn is the input of movein.choose: one group with all of its apps.
type ChooseIn struct {
	Project     string      `json:"project"`
	Environment string      `json:"environment,omitempty" doc:"empty: the project's production"`
	Apps        []ChosenApp `json:"apps" doc:"every app of the group, those that stay included; all values of the choice, an earlier choice of these apps is replaced"`
}

// Validate implements actions.Validator. No error of it holds a value.
func (in ChooseIn) Validate() error {
	if err := policy.ValidateName(in.Project); err != nil {
		return fmt.Errorf("project: %w", err)
	}
	if in.Environment != "" {
		if err := policy.ValidateEnvironmentName(in.Environment); err != nil {
			return fmt.Errorf("environment: %w", err)
		}
	}
	if len(in.Apps) < 1 || len(in.Apps) > maxChosenApps {
		return fmt.Errorf("apps: 1 to %d", maxChosenApps)
	}
	ids, names := map[string]bool{}, map[string]bool{}
	bytes, moving := 0, 0
	for _, a := range in.Apps {
		if a.ID == "" || len(a.ID) > 128 || ids[a.ID] {
			return errors.New("apps: each app once, by its id")
		}
		ids[a.ID] = true
		if a.Leave {
			if a.Name != "" || len(a.Values)+len(a.TestValues) > 0 || a.Login != nil {
				return errors.New("apps: an app that stays takes no name, value or login")
			}
			continue
		}
		moving++
		if err := policy.ValidateName(a.Name); err != nil {
			return fmt.Errorf("name: %w", err)
		}
		if names[a.Name] {
			return errors.New("name: two apps cannot have one name")
		}
		names[a.Name] = true
		for _, list := range [][]ChosenValue{a.Values, a.TestValues} {
			if len(list) > policy.MaxEnvVars {
				return fmt.Errorf("%s: at most %d values", a.Name, policy.MaxEnvVars)
			}
			seen := map[string]bool{}
			for _, v := range list {
				if err := policy.ValidateEnvName(v.Name); err != nil {
					return fmt.Errorf("%s: %w", a.Name, err)
				}
				if seen[v.Name] {
					return fmt.Errorf("%s: %s is given twice", a.Name, v.Name)
				}
				seen[v.Name] = true
				switch {
				case len(v.Value) > maxValue || strings.ContainsRune(v.Value, 0):
					return fmt.Errorf("%s: the value of %s is too long or holds a zero byte", a.Name, v.Name)
				case strings.HasPrefix(v.Value, "enc:v1:") || v.Value == "[redacted]":
					return fmt.Errorf("%s: the value of %s is what the old panel shows in place of it: give the value itself", a.Name, v.Name)
				}
				bytes += len(v.Value)
			}
		}
		if a.Login != nil {
			if err := proxyspec.ValidateLoginUser(a.Login.User); err != nil {
				return fmt.Errorf("%s: %w", a.Name, err)
			}
			if err := proxyspec.ValidatePassword(a.Login.Password); err != nil {
				return fmt.Errorf("%s: %w", a.Name, err)
			}
		}
	}
	if moving == 0 {
		return errors.New("apps: nothing is chosen to move")
	}
	if bytes > maxChosenBytes {
		return errors.New("apps: the values are too long together")
	}
	return nil
}

// plainChoices is movein_groups.choices_json: names only.
type plainChoices struct {
	Project     string     `json:"project"`
	Environment string     `json:"environment,omitempty"`
	Apps        []PlainApp `json:"apps"`
}

// PlainApp is what was chosen for one app, without any value.
type PlainApp struct {
	ID         string   `json:"id"`
	Name       string   `json:"name,omitempty"`
	Leave      bool     `json:"leave,omitempty"`
	Values     []string `json:"values,omitempty" doc:"the names of the values that were typed"`
	TestValues []string `json:"test_values,omitempty"`
	LoginUser  string   `json:"login_user,omitempty"`
}

// GroupView is a group a person chose.
type GroupView struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	State       string     `json:"state"`
	Project     string     `json:"project"`
	Environment string     `json:"environment,omitempty"`
	Apps        []PlainApp `json:"apps"`
}

// secretChoices is movein_groups.sealed_choices, by the old app's id.
type secretChoices struct {
	Apps map[string]secretApp `json:"apps"`
}

type secretApp struct {
	Values     map[string]string `json:"values,omitempty"`
	TestValues map[string]string `json:"test_values,omitempty"`
	LoginHash  string            `json:"login_hash,omitempty"`
}

func choicesAAD(group int64) string {
	return "movein_groups/" + strconv.FormatInt(group, 10) + "/sealed_choices"
}

// wholeGroups refuses a choice that names an app the look did not show, splits a found
// group, or moves an app that cannot move.
func wholeGroups(v View, in ChooseIn) error {
	chosen := map[string]ChosenApp{}
	for _, a := range in.Apps {
		chosen[a.ID] = a
	}
	verdicts := map[string]movein.Verdict{}
	for _, a := range v.Apps {
		verdicts[a.ID] = a.Verdict
	}
	for id, a := range chosen {
		word, known := verdicts[id]
		switch {
		case !known:
			return actions.Conflict("an app of the choice is not in the last look: look again")
		case word == movein.Stays && !a.Leave:
			return actions.Conflict("%s cannot move: leave it with the old panel", a.Name)
		}
	}
	for _, g := range v.Groups {
		n := 0
		for _, id := range g {
			if _, ok := chosen[id]; ok {
				n++
			}
		}
		if n > 0 && n < len(g) {
			return actions.Conflict("apps that move together cannot be split: name all of them, and mark those that stay")
		}
	}
	return nil
}

func choose(ctx context.Context, d Deps, in ChooseIn) (View, error) {
	v, err := read(ctx, d)
	if err != nil {
		return View{}, err
	}
	if !v.Open {
		return View{}, actions.Conflict("look at the server first")
	}
	if err := wholeGroups(v, in); err != nil {
		return View{}, err
	}
	plain := plainChoices{Project: in.Project, Environment: in.Environment}
	secret := secretChoices{Apps: map[string]secretApp{}}
	for _, a := range in.Apps {
		p, s := PlainApp{ID: a.ID, Name: a.Name, Leave: a.Leave}, secretApp{}
		p.Values, s.Values = split(a.Values)
		p.TestValues, s.TestValues = split(a.TestValues)
		if a.Login != nil {
			p.LoginUser = a.Login.User
			if s.LoginHash, err = proxyspec.HashPassword(a.Login.Password); err != nil {
				return View{}, errors.New("movein: the password could not be stored")
			}
		}
		plain.Apps = append(plain.Apps, p)
		if len(s.Values)+len(s.TestValues) > 0 || s.LoginHash != "" {
			secret.Apps[a.ID] = s
		}
	}
	name := in.Project
	if in.Environment != "" {
		name += " / " + in.Environment
	}
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, a := range plain.Apps {
			if a.Leave {
				continue
			}
			var taken bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?)`,
				in.Project, a.Name).Scan(&taken); err != nil {
				return err
			}
			if taken {
				return actions.Conflict("%s/%s exists already: choose another name", in.Project, a.Name)
			}
		}
		// An earlier choice of one of these apps is replaced, as long as nothing was made of it.
		groups, err := groupsOf(ctx, tx, v.ID)
		if err != nil {
			return err
		}
		position := 0
		for _, g := range groups {
			position = max(position, g.position+1)
			same := g.Name == name || slices.ContainsFunc(g.Apps, func(a PlainApp) bool {
				return slices.ContainsFunc(plain.Apps, func(b PlainApp) bool { return a.ID == b.ID })
			})
			if !same {
				for _, a := range g.Apps {
					if !a.Leave && g.Project == in.Project && slices.ContainsFunc(plain.Apps, func(b PlainApp) bool { return b.Name == a.Name }) {
						return actions.Conflict("another group takes the name %s in %s", a.Name, in.Project)
					}
				}
				continue
			}
			if g.State != "found" && g.State != "chosen" {
				return actions.Conflict("%s was started already: delete its copy before you change it", g.Name)
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM movein_groups WHERE id = ?`, g.ID); err != nil {
				return err
			}
		}
		body, err := json.Marshal(plain)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO movein_groups(movein_id, name, position, state, choices_json, updated_at) VALUES (?, ?, ?, 'chosen', ?, ?)`,
			v.ID, name, position, string(body), d.Now().UTC().Format(time.RFC3339))
		if err != nil {
			return err
		}
		if len(secret.Apps) == 0 {
			return nil
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		clear, err := json.Marshal(secret)
		if err != nil {
			return errors.New("movein: the values could not be kept")
		}
		sealed, err := d.Box.Seal(choicesAAD(id), clear)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE movein_groups SET sealed_choices = ? WHERE id = ?`, sealed, id)
		return err
	})
	if err != nil {
		return View{}, err
	}
	return read(ctx, d)
}

func split(list []ChosenValue) (names []string, values map[string]string) {
	for _, v := range list {
		if values == nil {
			values = map[string]string{}
		}
		values[v.Name] = v.Value
		names = append(names, v.Name)
	}
	slices.Sort(names)
	return names, values
}

type group struct {
	GroupView
	position int
}

// groupsOf are the groups of a move that hold a choice.
func groupsOf(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, move int64) ([]group, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, name, state, position, choices_json FROM movein_groups WHERE movein_id = ? AND choices_json IS NOT NULL ORDER BY position, id`, move)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []group
	for rows.Next() {
		var g group
		var body string
		if err := rows.Scan(&g.ID, &g.Name, &g.State, &g.position, &body); err != nil {
			return nil, err
		}
		var p plainChoices
		if err := json.Unmarshal([]byte(body), &p); err != nil {
			return nil, errors.New("movein: a saved choice cannot be read")
		}
		g.Project, g.Environment, g.Apps = p.Project, p.Environment, p.Apps
		out = append(out, g)
	}
	return out, rows.Err()
}
