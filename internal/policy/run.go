package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"
)

// What a container may be started with besides its command (plan 0044, "New keys"):
// entrypoint, user, working directory, an init process, shared memory and Docker's own health
// check. Nothing here gives a container more than it had: privileged, capabilities, devices
// and host namespaces stay off the list of allowed keys.

// Bounds of the run options. The health check's interval has a floor, so that a check cannot
// keep a small server busy.
const (
	MaxShmMB           = 8192
	MaxWorkingDir      = 255
	MinHealthIntervalS = 10
	MaxHealthIntervalS = 3600
	MaxHealthTimeoutS  = 600
	MaxHealthRetries   = 20
	MaxHealthStartS    = 600
)

// HealthCheck is Docker's health check as ServerDock sets it: an argv with no shell, or one
// line for the container's shell.
type HealthCheck struct {
	Command      []string `json:"command,omitempty" doc:"the check as an argv, run without a shell; $(NAME) is filled in as in the command"`
	Shell        string   `json:"shell,omitempty" doc:"the check as one line for the container's shell; nothing is filled in here"`
	IntervalS    int      `json:"interval_s,omitempty" doc:"10 to 3600, default 30"`
	TimeoutS     int      `json:"timeout_s,omitempty" doc:"1 to 600, default 30"`
	Retries      int      `json:"retries,omitempty" doc:"1 to 20, default 3"`
	StartPeriodS int      `json:"start_period_s,omitempty" doc:"0 to 600"`
}

// Filled is h with the defaults written out: an interval left to Docker could be the image's,
// which may be far shorter.
func (h HealthCheck) Filled() HealthCheck {
	if h.IntervalS == 0 {
		h.IntervalS = 30
	}
	if h.TimeoutS == 0 {
		h.TimeoutS = 30
	}
	if h.Retries == 0 {
		h.Retries = 3
	}
	return h
}

// Test is Docker's form of the check.
func (h HealthCheck) Test() []string {
	if h.Shell != "" {
		return []string{"CMD-SHELL", h.Shell}
	}
	return append([]string{"CMD"}, h.Command...)
}

// healthGateSlackS is what a gate waits beyond one interval and one run of a check.
const healthGateSlackS = 5

// GateS is the least time a gate that waits for this check lasts: without a start period
// Docker runs the first check one interval after the start.
func (h HealthCheck) GateS() int {
	f := h.Filled()
	return f.IntervalS + f.TimeoutS + healthGateSlackS
}

// WaitS is how long a deploy waits for this check: the time Docker may take to give up (the
// start period and every retry), at least GateS, at most the longest gate.
func (h HealthCheck) WaitS() int {
	f := h.Filled()
	return min(MaxHealthTimeoutS, max(h.GateS(), f.StartPeriodS+f.IntervalS*(f.Retries+1)))
}

// Validate checks a stored or requested check.
func (h HealthCheck) Validate() error {
	switch {
	case (h.Shell == "") == (len(h.Command) == 0):
		return errors.New("a health check is either a command or a shell line")
	case h.Shell != "":
		if err := checkArg(h.Shell); err != nil {
			return fmt.Errorf("shell: %w", err)
		}
	default:
		if err := ValidateCommand(h.Command); err != nil {
			return err
		}
	}
	for _, n := range []struct {
		name            string
		value, min, max int
	}{
		{"interval_s", h.IntervalS, MinHealthIntervalS, MaxHealthIntervalS},
		{"timeout_s", h.TimeoutS, 1, MaxHealthTimeoutS},
		{"retries", h.Retries, 1, MaxHealthRetries},
		{"start_period_s", h.StartPeriodS, 0, MaxHealthStartS},
	} {
		if n.value != 0 && (n.value < n.min || n.value > n.max) {
			return fmt.Errorf("%s must be between %d and %d", n.name, n.min, n.max)
		}
	}
	return nil
}

var userRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,31}(:[A-Za-z0-9_][A-Za-z0-9_.-]{0,31})?$`)
})

// ValidateUser checks "user[:group]", names or numbers.
func ValidateUser(u string) error {
	if !userRe().MatchString(u) {
		return errors.New("a user is a name or number, optionally followed by :group")
	}
	return nil
}

// ValidateWorkingDir checks a directory inside the container.
func ValidateWorkingDir(d string) error {
	if len(d) > MaxWorkingDir || !path.IsAbs(d) || path.Clean(d) != d || checkArg(d) != nil {
		return fmt.Errorf("a working directory is an absolute, clean path of at most %d bytes", MaxWorkingDir)
	}
	return nil
}

// ValidateShmMB checks the size of /dev/shm.
func ValidateShmMB(mb int) error {
	if mb < 1 || mb > MaxShmMB {
		return fmt.Errorf("shared memory must be 1 to %d MB", MaxShmMB)
	}
	return nil
}

// runHostKeys are the run options that are in HostConfig; a task has none of them.
func runHostKeys(task bool) []string {
	if task {
		return nil
	}
	return []string{"Init", "ShmSize"}
}

// checkRunOptions judges the run options of a create body. A task may carry the user and the
// working directory only (its entrypoint is its own command, judged by checkEntrypoint). With
// ex, each must be what was built, presence included. Errors never echo a value.
func checkRunOptions(root map[string]any, ex *ExactCreate, task bool) error {
	want := ExactCreate{}
	if ex != nil {
		want = *ex
	}
	for _, f := range []struct {
		key, want string
		valid     func(string) error
	}{{"User", want.User, ValidateUser}, {"WorkingDir", want.WorkingDir, ValidateWorkingDir}} {
		got := ""
		if v, present := root[f.key]; present {
			s, ok := v.(string)
			if !ok || f.valid(s) != nil {
				return errors.New(f.key + " is not allowed")
			}
			got = s
		}
		if ex != nil && got != f.want {
			return errors.New(f.key + " is not what the deploy built")
		}
	}
	if task {
		return nil
	}
	if err := checkArgv(root, "Entrypoint", want.Entrypoint, ex != nil); err != nil {
		return err
	}
	hc, _ := root["HostConfig"].(map[string]any)
	init, present := hc["Init"]
	if present && init != true {
		return errors.New("HostConfig.Init may only be true")
	}
	if ex != nil && present != want.Init {
		return errors.New("HostConfig.Init is not what the deploy built")
	}
	shm, present, err := intField(hc, "ShmSize")
	if err != nil {
		return err
	}
	if present && (shm%mib != 0 || ValidateShmMB(int(shm/mib)) != nil) {
		return errors.New("HostConfig.ShmSize is not allowed")
	}
	if ex != nil && shm != int64(want.ShmMB)*mib {
		return errors.New("HostConfig.ShmSize is not what the deploy built")
	}
	return checkHealthcheck(root, want.Health, ex != nil)
}

func checkHealthcheck(root map[string]any, want *HealthCheck, exact bool) error {
	raw, present := root["Healthcheck"]
	if !present {
		if exact && want != nil {
			return errors.New("Healthcheck is missing")
		}
		return nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return errors.New("Healthcheck must be an object")
	}
	if err := keysOf(m, "Healthcheck", []string{"Test", "Interval", "Timeout", "Retries"}, []string{"StartPeriod"}); err != nil {
		return err
	}
	var got HealthCheck
	arr, _ := m["Test"].([]any)
	test := make([]string, len(arr))
	for i, v := range arr {
		s, ok := v.(string)
		// An expanded argument holds a variable's value: the bounds of Cmd.
		if !ok || !argvItem(s) {
			return errors.New("Healthcheck.Test is not allowed")
		}
		test[i] = s
	}
	switch {
	case len(test) >= 2 && len(test) <= MaxCommandArgs+1 && test[0] == "CMD":
	case len(test) == 2 && test[0] == "CMD-SHELL":
	default:
		return errors.New("Healthcheck.Test must be CMD with a command, or CMD-SHELL with one line")
	}
	for _, f := range []struct {
		key      string
		min, max int
		into     *int
	}{
		{"Interval", MinHealthIntervalS, MaxHealthIntervalS, &got.IntervalS},
		{"Timeout", 1, MaxHealthTimeoutS, &got.TimeoutS},
		{"StartPeriod", 0, MaxHealthStartS, &got.StartPeriodS},
	} {
		v, present := m[f.key]
		if !present {
			continue
		}
		num, _ := v.(json.Number)
		n, err := strconv.ParseInt(num.String(), 10, 64)
		if err != nil || n%int64(time.Second) != 0 || n < int64(f.min)*int64(time.Second) || n > int64(f.max)*int64(time.Second) {
			return errors.New("Healthcheck." + f.key + " is not allowed")
		}
		*f.into = int(n / int64(time.Second))
	}
	num, _ := m["Retries"].(json.Number)
	retries, err := strconv.Atoi(num.String())
	if err != nil || retries < 1 || retries > MaxHealthRetries {
		return errors.New("Healthcheck.Retries is not allowed")
	}
	got.Retries = retries
	if !exact {
		return nil
	}
	if want == nil || !slices.Equal(test, want.Test()) || got.IntervalS != want.IntervalS || got.TimeoutS != want.TimeoutS ||
		got.Retries != want.Retries || got.StartPeriodS != want.StartPeriodS {
		return errors.New("Healthcheck is not what the deploy built")
	}
	return nil
}
