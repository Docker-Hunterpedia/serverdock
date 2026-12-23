package auth

import "github.com/Docker-Hunterpedia/serverdock/internal/actions"

// users.scope is the role (plan 0039): 'admin' is an administrator, 'write' a member. Anything
// else is no role, which authorize refuses. A person "can sign in" with a password and a confirmed
// authenticator; that says nothing about the role.

// RoleOf is the role a users.scope stands for.
func RoleOf(userScope string) actions.Role {
	switch userScope {
	case "admin":
		return actions.RoleAdmin
	case "write":
		return actions.RoleMember
	}
	return 0
}

// tokenScope is what a token of this owner may do: a member's never more than write.
func tokenScope(scope string, role actions.Role) string {
	if role != actions.RoleAdmin && scope == "admin" {
		return "write"
	}
	return scope
}
