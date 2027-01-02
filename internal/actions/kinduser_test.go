package actions

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Plan 0039: "is it a signed-in user?" no longer means "is it the admin?". Every comparison with
// KindUser is counted here; a new one has to decide whether it also needs Actor.Admin(), and then
// be added.
func TestEveryKindUserComparisonIsKnown(t *testing.T) {
	compare := regexp.MustCompile(`(==|!=)\s*(string\()?(actions\.)?KindUser\b|\b(actions\.)?KindUser\)?\s*(==|!=)`)
	got := map[string]int{}
	root := os.DirFS("../..")
	for _, dir := range []string{"internal", "cmd"} {
		if err := fs.WalkDir(root, dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
				return err
			}
			b, err := fs.ReadFile(root, path)
			if n := len(compare.FindAll(b, -1)); n > 0 {
				got[path] = n
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]int{
		"internal/actions/jobactor.go":         1, // the two-factor time travels only with a user
		"internal/actions/policy.go":           5, // Admin, WithCode, session-only, the own-account list, the two-factor gates
		"internal/api/uploads.go":              1, // the state backup upload: asks the admin role too
		"internal/auth/authactions.go":         1, // own-account actions act on the person's own rows
		"internal/deploy/accessgate.go":        1, // while a database is open: asks Admin too
		"internal/deps/actions.go":             1, // shown: asks Admin and a session too
		"internal/deploy/deployactions.go":     1, // cancel of a data deploy: asks Admin too
		"internal/deploy/delete.go":            1, // a person says which volumes they saw; not about admin
		"internal/deploy/promote.go":           1, // a person says which live deploy they saw; not about admin
		"internal/deploy/autoupdate_record.go": 1, // the approver; it asks for scope 'admin' in SQL
		"internal/deploy/dnsrecords.go":        1, // proxiedGate: domains.add is not in the member list
		"internal/deploy/domaincheckaction.go": 1, // a token's check never looks at a move; the action is admin-only
		"internal/deploy/domainactions.go":     2, // uploadGate and wildcardGate: their actions are not in the member list
		"internal/deploy/guardactions.go":      1, // the rules for all apps: asks Admin too
		"internal/deploy/mayrun.go":            1, // RestoreRefusal: a held app asks Admin too (a token or MCP is never enough)
		"internal/deploy/deploylock.go":        1, // nameLocker: who set a lock is said to a signed-in person only
		"internal/deploy/deployreads.go":       2, // names only for a signed-in session, a member\'s too
		"internal/deploy/portactions.go":       1, // ports.set: a notice when a token opens a port; the action is admin-only
		"internal/deploy/requests.go":          1, // visitor addresses: asks for the admin role too
		"internal/deploy/sharedresolve.go":     1, // signedInAdmin: asks Admin and a session too
		"internal/deploy/stopped.go":           1, // mayStart: asks Admin too (an administrator's Stop is for an administrator)
		"internal/deploy/services.go":          1, // KeepVersions: asks for admin scope too
		"internal/deploy/tunnelvia.go":         1, // viaGate: domains.add and set_via are not in the member list
		"internal/deploy/volumes.go":           2, // bindPerson and bindBuild: both ask Admin too
		"internal/explorer/explorer.go":        1, // enable: only records who did it; registration pins admin and a session
		"internal/terminal/host.go":            1, // openHost: asks Admin and a session too (registration pins the same)
		"internal/terminal/sessions.go":        1, // open: asks Admin and a session too (registration pins the same)
		"internal/volumes/views.go":            1, // hideNames: asks Admin too (a token is never enough here)
	}
	if !maps.Equal(got, want) {
		t.Errorf("comparisons with KindUser:\n got %v\nwant %v", got, want)
	}
}
