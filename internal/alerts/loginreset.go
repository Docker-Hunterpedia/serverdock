package alerts

import "fmt"

// A login reset on the server (plan 0055 D12). Both alerts are loud and are written with
// Record in the transaction of what they report, so a stop never loses one; SendRecorded
// sends them at the next start. Every reset has its own key.

// LoginReset says that a person's login was reset. at identifies the reset.
func LoginReset(user int64, name string, at int64) Alert {
	return Alert{Key: fmt.Sprintf("%s:%d:%d", KindLoginReset, user, at), Kind: KindLoginReset, Event: true,
		Title:  "A login was reset on the server",
		Detail: "The login of " + name + " was reset on the server. If nobody here did this, somebody else has access to the server. Check Activity."}
}

// NewLogin says that the new login of a reset was made. at identifies it.
func NewLogin(user int64, name string, at int64) Alert {
	return Alert{Key: fmt.Sprintf("%s:%d:new:%d", KindLoginReset, user, at), Kind: KindLoginReset, Event: true,
		Title:  "A new login was made after a reset",
		Detail: "A new login of " + name + " was made with a reset code. If nobody here did this, somebody else has access to the server. Check Activity."}
}
