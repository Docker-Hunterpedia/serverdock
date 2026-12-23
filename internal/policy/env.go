package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Environment variable rules (plan 0005, "Environment variables and secrets").
const (
	// MaxEnvVars is the most variables a service may set itself. The four
	// context variables come on top.
	MaxEnvVars = 100
	// MaxEnvNameLen is the longest variable name.
	MaxEnvNameLen = 128
	// MinSecretLen is the shortest secret value: shorter ones cannot be
	// redacted reliably, so they are refused at input.
	MinSecretLen = 8
	// MaxEnvBytes is the env cap: the byte length of the Env array exactly as
	// json.Marshal encodes it in the container_create request line (HTML
	// escaping on, so "<" costs 6 bytes). It includes the context variables.
	MaxEnvBytes = 24 << 10
)

// The four context variables ServerDock appends after the user's. SD_ is
// reserved: a user variable may not start with it, in any case.
const (
	EnvDeployID = "SD_DEPLOY_ID"
	EnvEnv      = "SD_ENV"
	EnvFQDN     = "SD_FQDN"
	EnvCommit   = "SD_COMMIT"
)

// EnvProduction is SD_ENV of a project that is no other environment (plan 0039).
const EnvProduction = "production"

// MaxEnvironmentName bounds the name of an environment (plan 0039).
const MaxEnvironmentName = 20

// ValidateEnvironmentName checks a name that SD_ENV may hold: the rules of a project name, at
// most MaxEnvironmentName characters.
func ValidateEnvironmentName(s string) error {
	if len(s) > MaxEnvironmentName {
		return fmt.Errorf("an environment name is at most %d characters", MaxEnvironmentName)
	}
	return ValidateName(s)
}

// Longest values the context variables can take, used to measure the cap
// before the deploy id and the commit are known.
const (
	maxDeployIDDigits = 18
	maxFQDNLen        = 253
	maxCommitLen      = 64
)

// ContextEnvNames lists the context variables in the order they are appended.
func ContextEnvNames() []string { return []string{EnvDeployID, EnvEnv, EnvFQDN, EnvCommit} }

// EnvVar is one variable. Secret says whether its value is a secret; policy
// only needs it for the minimum length.
type EnvVar struct {
	Name   string
	Value  string
	Secret bool
}

// ValidateEnvName checks ^[A-Za-z_][A-Za-z0-9_]{0,127}$ and the SD_ reservation
// (in any case).
func ValidateEnvName(s string) error {
	if err := validEnvNameShape(s); err != nil {
		return err
	}
	if len(s) >= 3 && strings.EqualFold(s[:3], "SD_") {
		return errors.New("names starting with SD_ are reserved")
	}
	return nil
}

func validEnvNameShape(s string) error {
	if s == "" || len(s) > MaxEnvNameLen {
		return fmt.Errorf("a variable name is 1 to %d characters", MaxEnvNameLen)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		alpha := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'
		if !alpha && !(i > 0 && c >= '0' && c <= '9') {
			return errors.New("a variable name starts with a letter or _ and holds only letters, digits and _")
		}
	}
	return nil
}

// ValidateEnvValue checks a value: valid UTF-8, no NUL, and no C0 control
// except tab, newline and carriage return.
func ValidateEnvValue(v string) error {
	if !utf8.ValidString(v) {
		return errors.New("a value must be valid UTF-8")
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c == 0 {
			return errors.New("a value may not contain NUL")
		}
		if c < 0x20 && c != '\t' && c != '\n' && c != '\r' {
			return errors.New("a value may not contain control characters other than tab and line breaks")
		}
	}
	return nil
}

// ValidateEnvVar checks one user variable. Errors name the problem and never
// echo the value.
func ValidateEnvVar(v EnvVar) error {
	if err := ValidateEnvName(v.Name); err != nil {
		return err
	}
	if err := ValidateEnvValue(v.Value); err != nil {
		return err
	}
	if v.Secret && len(v.Value) < MinSecretLen {
		return fmt.Errorf("a secret value is at least %d bytes", MinSecretLen)
	}
	return nil
}

// EnvEncodedSize is the cap's measure: the length of env as json.Marshal
// encodes it (what the hub's request encoder writes for the Env array).
func EnvEncodedSize(env []string) int {
	if len(env) == 0 {
		return 0
	}
	b, err := json.Marshal(env)
	if err != nil {
		return MaxEnvBytes + 1 // cannot happen for strings; fail closed
	}
	return len(b)
}

// ContextEnvMax is the context variables at their longest possible values: the
// size they can add to the cap before the real values are known.
func ContextEnvMax() []string {
	return []string{
		EnvDeployID + "=" + strings.Repeat("9", maxDeployIDDigits),
		EnvEnv + "=" + EnvProduction,
		EnvFQDN + "=" + strings.Repeat("a", maxFQDNLen),
		EnvCommit + "=" + strings.Repeat("f", maxCommitLen),
	}
}

// ValidateEnvSet checks a whole user variable set: each variable, no duplicate
// name, at most MaxEnvVars, and the env cap with the context variables at their
// maximum length. It is what env_set and services.create run. Errors never echo
// a value.
func ValidateEnvSet(vars []EnvVar) error {
	if len(vars) > MaxEnvVars {
		return fmt.Errorf("at most %d variables", MaxEnvVars)
	}
	seen := make(map[string]bool, len(vars))
	env := make([]string, 0, len(vars)+4)
	for _, v := range vars {
		if err := ValidateEnvVar(v); err != nil {
			return fmt.Errorf("variable %q: %w", shown(v.Name), err)
		}
		if seen[v.Name] {
			return fmt.Errorf("variable %q is set twice", shown(v.Name))
		}
		seen[v.Name] = true
		env = append(env, v.Name+"="+v.Value)
	}
	if EnvEncodedSize(append(env, ContextEnvMax()...)) > MaxEnvBytes {
		return fmt.Errorf("the variables are over the %d KiB limit", MaxEnvBytes>>10)
	}
	return nil
}

// checkEnvList judges the Env array of a create body (the agent's shape rules):
// strings NAME=value; valid names; each name once; the four context variables
// exactly once and no other SD_ name; valid values; SD_DEPLOY_ID equal to the
// deploy label and SD_ENV an environment's name; at most MaxEnvVars user
// variables; and the encoded size within MaxEnvBytes. It returns the list.
func checkEnvList(v any, deployLabel string) ([]string, error) {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return nil, errors.New("Env must be a non-empty array of strings")
	}
	out := make([]string, 0, len(arr))
	seen := make(map[string]bool, len(arr))
	user := 0
	for _, e := range arr {
		s, ok := e.(string)
		if !ok {
			return nil, errors.New("an Env entry must be a string")
		}
		name, val, ok := strings.Cut(s, "=")
		if !ok {
			return nil, errors.New("an Env entry must be NAME=value")
		}
		if err := validEnvNameShape(name); err != nil {
			return nil, fmt.Errorf("Env: %w", err)
		}
		if err := ValidateEnvValue(val); err != nil {
			return nil, fmt.Errorf("Env %q: %w", shown(name), err)
		}
		if seen[name] {
			return nil, fmt.Errorf("Env: %q appears twice", shown(name))
		}
		seen[name] = true
		switch {
		case isContextEnv(name):
			if name == EnvEnv && ValidateEnvironmentName(val) != nil {
				return nil, errors.New("Env: SD_ENV must be an environment's name")
			}
			if name == EnvDeployID && deployLabel != "" && val != deployLabel {
				return nil, errors.New("Env: SD_DEPLOY_ID must be the deploy id")
			}
		case len(name) >= 3 && strings.EqualFold(name[:3], "SD_"):
			return nil, fmt.Errorf("Env: %q is a reserved name", shown(name))
		default:
			user++
		}
		out = append(out, s)
	}
	for _, n := range ContextEnvNames() {
		if !seen[n] {
			return nil, fmt.Errorf("Env: %s is missing", n)
		}
	}
	if user > MaxEnvVars {
		return nil, fmt.Errorf("Env: at most %d variables", MaxEnvVars)
	}
	if EnvEncodedSize(out) > MaxEnvBytes {
		return nil, fmt.Errorf("Env is over the %d KiB limit", MaxEnvBytes>>10)
	}
	return out, nil
}

func isContextEnv(name string) bool {
	switch name {
	case EnvDeployID, EnvEnv, EnvFQDN, EnvCommit:
		return true
	}
	return false
}
