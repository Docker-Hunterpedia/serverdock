package proxy

import (
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
)

// Why the last order of a name failed (plan 0041): kept in memory, so that the panel can ask
// a server that sends no events. A certificate clears it.

// maxFailures bounds both records; the oldest entry makes room.
const maxFailures = 200

type failure struct {
	code string // "" for a DNS record that was made
	at   time.Time
	used string // the name whose order it has explained: "x" and "*.x" share a record
}

var failures struct {
	mu sync.Mutex
	// names holds the last failed order per name; checks the last DNS record made or not,
	// per name of the record.
	names, checks map[string]failure
}

func keep(m *map[string]failure, name string, f failure) {
	if *m == nil {
		*m = map[string]failure{}
	}
	if _, ok := (*m)[name]; !ok && len(*m) >= maxFailures {
		oldest := ""
		for n, g := range *m {
			if oldest == "" || g.at.Before((*m)[oldest].at) {
				oldest = n
			}
		}
		delete(*m, oldest)
	}
	(*m)[name] = f
}

// notePresent keeps the outcome of the DNS record of a check.
func notePresent(record string, err error) {
	code := ""
	if err != nil {
		code = domains.CodeDNSAPIDown
		var ce *domains.CheckError
		if errors.As(err, &ce) && domains.IsDNSCheckCode(ce.Code) {
			code = ce.Code
		}
	}
	failures.mu.Lock()
	defer failures.mu.Unlock()
	keep(&failures.checks, record, failure{code: code, at: time.Now()})
}

// noteOrder keeps what an event says about a name. An order of a DNS-01 name that failed
// with no answer from Let's Encrypt gets the problem type of what its DNS check did: the
// record failed (its own code), was never asked for (dns_port53: the zone lookup or the CA
// did not answer), or was made and not seen (dns_not_seen).
func noteOrder(e *CertEvent, byDNS bool) {
	failures.mu.Lock()
	defer failures.mu.Unlock()
	name := strings.ToLower(e.Identifier)
	record := "_acme-challenge." + strings.TrimPrefix(name, "*.")
	check, asked := failures.checks[record]
	asked = asked && check.used != name // this name's earlier order had it
	if byDNS && asked {
		if check.used == "" {
			check.used = name
			failures.checks[record] = check
		} else {
			delete(failures.checks, record) // both names have had it
		}
	}
	if e.Kind == EventObtained {
		delete(failures.names, name)
		return
	}
	if byDNS && e.ProblemType == "" {
		code := domains.CodeDNSPort53
		switch {
		case asked && check.code != "":
			code = check.code
		case asked:
			code = domains.CodeDNSNotSeen
		}
		e.ProblemType = domains.CheckProblemType(code)
	}
	keep(&failures.names, name, failure{code: domains.ClassifyProblem(e.ProblemType, e.Detail).Code, at: e.At})
}

// lastFailure is the code and the time of the last failed order of a name, "" for none.
func lastFailure(name string) (string, time.Time) {
	failures.mu.Lock()
	defer failures.mu.Unlock()
	f := failures.names[strings.ToLower(name)]
	return f.code, f.at
}
