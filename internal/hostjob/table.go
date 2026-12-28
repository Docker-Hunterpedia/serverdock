package hostjob

import (
	"encoding/json"
	"time"
)

// The list of jobs (D4). A job is added only with a security review, and a test pins the list.

// The job and the unit it may name today. The other units and the rules of D5 come later.
const (
	JobUnitRestart = "unit.restart"
	UnitServerDock = "serverdock.service"
	// ReadPing is the one read job so far: it says which user read the request.
	ReadPing = "ping"
)

// Job is one entry of the table.
type Job struct {
	Name string
	// Timeout bounds the job's program.
	Timeout time.Duration
	// WithoutRecord lets the job run when the record cannot be written (only disk.clean will,
	// for a full disk).
	WithoutRecord bool
	// values checks what the request holds and returns it as fixed text.
	values func(map[string]json.RawMessage) (map[string]string, bool)
}

var jobTable = []Job{
	{Name: JobUnitRestart, Timeout: 5 * time.Minute, values: oneOf("unit", UnitServerDock)},
}

var readTable = []Job{
	{Name: ReadPing, Timeout: 10 * time.Second, values: noValues},
}

// Jobs and Reads are the names of the two tables.
func Jobs() []string  { return names(jobTable) }
func Reads() []string { return names(readTable) }

func names(t []Job) []string {
	var out []string
	for _, j := range t {
		out = append(out, j.Name)
	}
	return out
}

func noValues(v map[string]json.RawMessage) (map[string]string, bool) {
	return map[string]string{}, len(v) == 0
}

// oneOf takes exactly one value, key, that is one of allowed.
func oneOf(key string, allowed ...string) func(map[string]json.RawMessage) (map[string]string, bool) {
	return func(v map[string]json.RawMessage) (map[string]string, bool) {
		var s string
		if len(v) != 1 || json.Unmarshal(v[key], &s) != nil {
			return nil, false
		}
		for _, a := range allowed {
			if s == a {
				return map[string]string{key: a}, true
			}
		}
		return nil, false
	}
}

func check(t []Job, r Request) (Job, map[string]string, error) {
	for _, j := range t {
		if j.Name != r.Job {
			continue
		}
		v, ok := j.values(r.Values)
		if !ok {
			return Job{}, nil, &Refusal{ReasonBadValue}
		}
		return j, v, nil
	}
	return Job{}, nil, &Refusal{ReasonUnknownJob}
}

// CheckJob and CheckRead are the root side's decision about a request.
func CheckJob(r Request) (Job, map[string]string, error)  { return check(jobTable, r) }
func CheckRead(r Request) (Job, map[string]string, error) { return check(readTable, r) }

// Values puts text values into a request.
func Values(v map[string]string) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for k, s := range v {
		b, _ := json.Marshal(s)
		out[k] = b
	}
	return out
}
