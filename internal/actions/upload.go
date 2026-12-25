package actions

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
)

// A token that may only upload to one app (plan 0044, C). authorize allows it the actions
// below; then the service that the input names must be the token's, and what it is shown
// names no other app. An action outside the list, a new one too, is refused.
var uploadOnlyActions = map[string]bool{
	"builds.upload_info": true, "builds.upload_begin": true, "builds.start_upload": true,
	"builds.list": true, "builds.get": true, "builds.log": true,
	"deploys.list": true, "deploys.get": true, "deploys.log": true,
	// The runs of the build and of the deploy that it queued.
	"jobs.run_build": true, "jobs.run_deploy": true,
}

// UploadLimit answers what a one-app token is held to.
type UploadLimit interface {
	// Service is the id of the service that an action's input names or works on, 0 for
	// none. It is not the audit target.
	Service(ctx context.Context, in any) (int64, error)
	// Others are the "project/service" names of every other service.
	Others(ctx context.Context, own int64) ([]string, error)
}

// SetUploadLimit installs the check of one-app tokens; without it they are refused.
func (r *Registry) SetUploadLimit(l UploadLimit) { r.uploadLimit.Store(&l) }

// checkUploadOnly refuses a one-app token an input that is not about its app.
func (r *Registry) checkUploadOnly(ctx context.Context, a Actor, in any) error {
	l := r.uploadLimit.Load()
	if l == nil {
		return denied("this token may only upload to one app")
	}
	service, err := (*l).Service(ctx, in)
	if err != nil {
		return Unavailable("the request could not be checked")
	}
	if service == 0 || service != a.uploadService {
		return denied("this token may only upload to its own app")
	}
	return nil
}

// hideOthers takes the names of other apps out of what a one-app token is shown: a reason
// such as "not started: p/other did not succeed" loses the name. It fails closed.
func (r *Registry) hideOthers(ctx context.Context, a Actor, res Result, err error) (Result, error) {
	hidden := func() (Result, error) { return Result{}, Unavailable("the answer could not be prepared") }
	l := r.uploadLimit.Load()
	if l == nil {
		// Then every such call was refused, in words that name nothing.
		if err != nil && res.Out == nil {
			return Result{}, err
		}
		return hidden()
	}
	names, lerr := (*l).Others(ctx, a.uploadService)
	if lerr != nil {
		return hidden()
	}
	// The longest first, so that "p/web" does not cut "p/web-2" in two.
	slices.SortFunc(names, func(x, y string) int { return len(y) - len(x) })
	if res.Out != nil {
		b, jerr := json.Marshal(res.Out)
		if jerr != nil {
			return hidden()
		}
		out := reflect.New(reflect.TypeOf(res.Out))
		if json.Unmarshal([]byte(hideNames(string(b), names)), out.Interface()) != nil {
			return hidden()
		}
		res.Out = out.Elem().Interface()
	}
	var ue *UserError
	var de *DeniedError
	switch {
	case errors.As(err, &ue):
		clean := *ue
		clean.Msg, clean.Names = hideNames(ue.Msg, names), nil
		err = &clean
	case errors.As(err, &de):
		err = &DeniedError{Reason: hideNames(de.Reason, names), Code: de.Code}
	}
	return res, err
}

func nameByte(b byte) bool {
	return b == '-' || b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// hideNames replaces whole occurrences of the names in text, which may be JSON: there a
// name can follow the two bytes of an escaped line end or tab.
func hideNames(text string, names []string) string {
	for _, n := range names {
		var b strings.Builder
		rest := text
		for {
			i := strings.Index(rest, n)
			if i < 0 {
				break
			}
			at, end := len(text)-len(rest)+i, len(text)-len(rest)+i+len(n)
			escaped := at >= 2 && text[at-2] == '\\' && strings.IndexByte("ntr", text[at-1]) >= 0
			b.WriteString(rest[:i])
			if (at == 0 || !nameByte(text[at-1]) || escaped) && (end == len(text) || !nameByte(text[end])) {
				b.WriteString("another app")
			} else {
				b.WriteString(n)
			}
			rest = rest[i+len(n):]
		}
		b.WriteString(rest)
		text = b.String()
	}
	return text
}
