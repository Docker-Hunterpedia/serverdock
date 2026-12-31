package hostjob

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostfw"
)

// The values of the firewall's jobs (plan 0050 D7). Lists are separated by commas.

// split reads a list of a value; "" is none.
func split(s string) []string {
	if s == "" {
		return []string{}
	}
	return strings.Split(s, ",")
}

// FirewallInput turns the checked values of firewall.set into what root applies.
func FirewallInput(id string, v map[string]string) (hostfw.ApplyInput, bool) {
	rule, err := hostfw.CheckRule(v["state"] == On, v["ssh"], split(v["addresses"]), split(v["keep"]))
	if err != nil || v["state"] != On && v["state"] != Off {
		return hostfw.ApplyInput{}, false
	}
	in := hostfw.ApplyInput{Rule: rule, ID: id, Session: v["session"]}
	if v["state"] == On && !validSession(in.Session) {
		return hostfw.ApplyInput{}, false
	}
	switch v["ufw"] {
	case "":
		if v["ufw_seen"] != "" || v["ufw_wider"] != "" || v["ufw_lost"] != "" {
			return hostfw.ApplyInput{}, false
		}
		return in, true
	case Yes:
	default:
		return hostfw.ApplyInput{}, false
	}
	in.ReplaceUFW, in.UFWSeen, in.UFWWider = true, v["ufw_seen"], split(v["ufw_wider"])
	n, err := strconv.Atoi(v["ufw_lost"])
	if err != nil || n < 0 || n > 1000 || len(in.UFWSeen) != 64 || !isHex(in.UFWSeen) || len(in.UFWWider) > 100 {
		return hostfw.ApplyInput{}, false
	}
	in.UFWLost = n
	for _, p := range in.UFWWider {
		if _, _, ok := hostfw.ParsePort(p); !ok {
			return hostfw.ApplyInput{}, false
		}
	}
	return in, true
}

func isHex(s string) bool {
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// validSession says s has the shape of a session's public id.
func validSession(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// addressAlphabet keeps the list to what addresses are written with.
func addressAlphabet(s string) bool {
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' || c == '.' || c == ':' || c == '/' || c == ',') {
			return false
		}
	}
	return true
}

func firewallValues(v map[string]json.RawMessage) (map[string]string, bool) {
	out, ok := strs(v, "state", "ssh", "addresses", "keep", "session", "ufw", "ufw_seen", "ufw_wider", "ufw_lost")
	if !ok || !addressAlphabet(out["addresses"]) {
		return nil, false
	}
	if _, ok := FirewallInput("", out); !ok {
		return nil, false
	}
	// An empty value says nothing.
	for k, s := range out {
		if s == "" {
			delete(out, k)
		}
	}
	return out, true
}

func keepValues(v map[string]json.RawMessage) (map[string]string, bool) {
	out, ok := strs(v, "id", "session")
	if !ok || len(out) != 2 || !ValidID(out["id"]) || !validSession(out["session"]) {
		return nil, false
	}
	return out, true
}

func backValues(v map[string]json.RawMessage) (map[string]string, bool) {
	out, ok := strs(v, "id")
	if !ok || !ValidID(out["id"]) {
		return nil, false
	}
	return out, true
}
