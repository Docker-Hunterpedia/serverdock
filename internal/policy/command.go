package policy

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// The service command (plan 0008 D8a): an argv list, never a shell string. An
// argument may hold $(NAME) references to the service's own variables; they are
// expanded at container create, so the stored command never holds a secret value.
const (
	MaxCommandArgs   = 64
	MaxCommandArg    = 4096
	MaxCommandTotal  = 32 << 10
	commandRefOpen   = "$("
	commandRefEscape = "$$("
)

// ValidateCommand checks a stored (unexpanded) command: 1..64 arguments, each
// 1..4096 bytes of valid UTF-8 with no NUL or control character, 32 KiB in all,
// and every $(NAME) reference well formed. An empty list means "the image's own
// command" and is valid.
func ValidateCommand(cmd []string) error {
	if len(cmd) > MaxCommandArgs {
		return fmt.Errorf("the command has more than %d arguments", MaxCommandArgs)
	}
	total := 0
	for i, a := range cmd {
		if err := checkArg(a); err != nil {
			return fmt.Errorf("command argument %d: %w", i+1, err)
		}
		total += len(a)
		if _, err := commandRefs(a); err != nil {
			return fmt.Errorf("command argument %d: %w", i+1, err)
		}
	}
	if total > MaxCommandTotal {
		return fmt.Errorf("the command is over %d bytes", MaxCommandTotal)
	}
	return nil
}

func checkArg(a string) error {
	if a == "" {
		return errors.New("an argument cannot be empty")
	}
	if len(a) > MaxCommandArg {
		return fmt.Errorf("an argument is over %d bytes", MaxCommandArg)
	}
	if !utf8.ValidString(a) {
		return errors.New("an argument must be valid UTF-8")
	}
	for _, r := range a {
		if r < 0x20 || r == 0x7f {
			return errors.New("an argument cannot hold a control character")
		}
	}
	return nil
}

// CommandRefs returns the variable names a command references, in order, once each.
func CommandRefs(cmd []string) ([]string, error) {
	var out []string
	for _, a := range cmd {
		names, err := commandRefs(a)
		if err != nil {
			return nil, err
		}
		for _, n := range names {
			if !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	return out, nil
}

func commandRefs(a string) ([]string, error) {
	var names []string
	for i := 0; i < len(a); {
		switch {
		case strings.HasPrefix(a[i:], commandRefEscape):
			i += len(commandRefEscape)
		case strings.HasPrefix(a[i:], commandRefOpen):
			end := strings.IndexByte(a[i:], ')')
			if end < 0 {
				return nil, errors.New("a $( reference is not closed")
			}
			name := a[i+2 : i+end]
			if err := ValidateEnvName(name); err != nil {
				return nil, fmt.Errorf("the reference $(%s) does not name a variable", shortName(name))
			}
			names = append(names, name)
			i += end + 1
		default:
			i++
		}
	}
	return names, nil
}

// ExpandCommand replaces each $(NAME) with the value of the variable NAME and each
// $$( with $(. A reference to a name that is not in vars is an error that names the
// variable but never a value. The result is what goes into the create body.
func ExpandCommand(cmd []string, vars []EnvVar) ([]string, error) {
	if len(cmd) == 0 {
		return nil, nil
	}
	val := make(map[string]string, len(vars))
	for _, v := range vars {
		val[v.Name] = v.Value
	}
	out := make([]string, len(cmd))
	for i, a := range cmd {
		var b strings.Builder
		for j := 0; j < len(a); {
			switch {
			case strings.HasPrefix(a[j:], commandRefEscape):
				b.WriteString(commandRefOpen)
				j += len(commandRefEscape)
			case strings.HasPrefix(a[j:], commandRefOpen):
				end := strings.IndexByte(a[j:], ')')
				if end < 0 {
					return nil, errors.New("a $( reference is not closed")
				}
				name := a[j+2 : j+end]
				v, ok := val[name]
				if !ok {
					return nil, fmt.Errorf("the command references $(%s), which is not a variable of the service", shortName(name))
				}
				b.WriteString(v)
				j += end + 1
			default:
				b.WriteByte(a[j])
				j++
			}
		}
		out[i] = b.String()
	}
	return out, nil
}

func shortName(s string) string {
	if len(s) > 64 {
		s = s[:64]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

// checkCmd judges the optional Cmd array of a create body. Absent is allowed
// unless the control plane expects one.
func checkCmd(root map[string]any, ex *ExactCreate) error {
	var want []string
	if ex != nil {
		want = ex.Cmd
	}
	return checkArgv(root, "Cmd", want, ex != nil)
}

// argvItem bounds one argument as it is sent: an expanded one holds a variable's value,
// which may be longer than a stored argument; the variable limits bound it.
func argvItem(s string) bool {
	return s != "" && len(s) <= MaxCommandArg+MaxEnvBytes && strings.IndexByte(s, 0) < 0
}

// checkArgv judges an optional argv of a create body; exact: it must be want, and absent
// when want is empty. Values are never echoed: an expanded argument can hold a secret.
func checkArgv(root map[string]any, key string, want []string, exact bool) error {
	raw, present := root[key]
	if !present {
		if exact && len(want) > 0 {
			return errors.New(key + " is missing")
		}
		return nil
	}
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 || len(arr) > MaxCommandArgs {
		return fmt.Errorf("%s must be a list of 1 to %d strings", key, MaxCommandArgs)
	}
	got := make([]string, len(arr))
	total := 0
	for i, v := range arr {
		s, ok := v.(string)
		if !ok {
			return errors.New(key + " must be a list of strings")
		}
		if !argvItem(s) {
			return fmt.Errorf("%s argument %d is not allowed", key, i+1)
		}
		total += len(s)
		got[i] = s
	}
	if total > maxCreateBody {
		return errors.New(key + " is too long")
	}
	if exact && !slices.Equal(got, want) {
		return errors.New(key + " is not the one the deploy built")
	}
	return nil
}

// ValidateTaskCommand checks the argv of a task (a scheduled job, or a command before or
// after a deploy): the rules of a stored command, but at least one argument, and "$(" is
// ordinary text. Nothing is expanded: the program reads its variables from the environment.
func ValidateTaskCommand(cmd []string) error {
	if len(cmd) == 0 {
		return errors.New("the command is empty")
	}
	if len(cmd) > MaxCommandArgs {
		return fmt.Errorf("the command has more than %d arguments", MaxCommandArgs)
	}
	total := 0
	for i, a := range cmd {
		if err := checkArg(a); err != nil {
			return fmt.Errorf("argument %d: %w", i+1, err)
		}
		total += len(a)
	}
	if total > MaxCommandTotal {
		return fmt.Errorf("the command is over %d bytes", MaxCommandTotal)
	}
	return nil
}

// checkEntrypoint judges a task container's argv.
func checkEntrypoint(root map[string]any, ex *ExactCreate) error {
	arr, ok := root["Entrypoint"].([]any)
	if !ok {
		return errors.New("Entrypoint must be the task's command")
	}
	got := make([]string, len(arr))
	for i, v := range arr {
		if got[i], ok = v.(string); !ok {
			return errors.New("Entrypoint must be a list of strings")
		}
	}
	if err := ValidateTaskCommand(got); err != nil {
		return fmt.Errorf("Entrypoint: %w", err)
	}
	if ex != nil && !slices.Equal(got, ex.Entrypoint) {
		return errors.New("Entrypoint is not the task's command")
	}
	return nil
}
