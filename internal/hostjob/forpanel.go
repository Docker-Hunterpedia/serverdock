package hostjob

import "slices"

// What the panel's side (internal/hostpanel) takes from here besides the protocol.

// Cut shortens s to at most n bytes, on a character's boundary.
func Cut(s string, n int) string { return cut(s, n) }

// NamedParts are the parts of the install with these ids; an id that is not known is left out.
func NamedParts(ids []string) []Part { return namedParts(ids) }

// AfterUpdate says a part that an update from the dashboard cannot write.
func AfterUpdate(id string) bool { return afterUpdate(id) }

// AllParts are all the parts of the install.
func AllParts() []Part { return slices.Clone(parts) }
