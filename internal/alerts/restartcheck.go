package alerts

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// The alert of the restart check (plan 0023 D8). Its text is fixed words, times, counts,
// validated "<project>/<service>" names and an HTTP status number: never app output, an
// error text, a path or a secret.

// RestartPoint is one detected restart.
type RestartPoint struct {
	What string // docker, server or docker_connection
	At   time.Time
	// Unknown is set when the time of the restart was not known: At is when it was noticed.
	Unknown bool
}

// ServiceWhy is a service and the fixed words that say why it is listed.
type ServiceWhy struct {
	Service string // "<project>/<service>"
	Why     string
}

// RestartCheck is what one finished check found.
type RestartCheck struct {
	First, Latest RestartPoint
	Events        int
	StartedAt     time.Time // when the check really began (not when it was meant to)
	Checked       int
	Healthy       int
	DockerDown    bool // Docker was not answering, so nothing could be checked
	Bad           []ServiceWhy
	NotChecked    []ServiceWhy
	Stopped       int // services that are stopped on purpose (plan 0052): not looked at
}

const maxListed = 10

// RestartChecked raises the alert of a finished restart check, once per key: the key stays
// on the first restart, so a retried job sends nothing new. It is loud when a service is
// not healthy, Docker did not answer, or more services were not checked than were checked;
// it is quiet otherwise.
func (e *Engine) RestartChecked(rc RestartCheck) {
	if e == nil || rc.First.What == "" {
		return
	}
	key := fmt.Sprintf("%s:%s:%d", KindHostRestart, rc.First.What, rc.First.At.Unix())
	title, detail, quiet := restartText(rc)
	if n := rc.Stopped; n > 0 && !rc.DockerDown {
		verb := "is stopped and was"
		if n > 1 {
			verb = "are stopped and were"
		}
		detail += " " + serviceWord(n) + " " + verb + " left out."
	}
	e.enqueue(func(ctx context.Context) {
		var n int
		if err := e.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM alerts WHERE key = ?`, key).Scan(&n); err == nil && n > 0 {
			return
		}
		if note := e.mongoKernelNote(ctx); note != "" {
			detail, quiet = detail+" "+note, false
		}
		e.raise(ctx, Alert{Key: key, Kind: KindHostRestart, Title: title, Detail: detail, Quiet: quiet})
	})
}

func restartSubject(what string) string {
	switch what {
	case "server":
		return "Server restarted"
	case "docker_connection":
		return "Docker connection restored"
	}
	return "Docker restarted"
}

func utcClock(t time.Time) string { return t.UTC().Format("15:04") + " UTC" }

// since is the measured time between the latest restart and the check's own start, rounded
// down to 10 s ("2 min 10 s"). It is never the fixed words "2 minutes later".
func since(from, to time.Time) string {
	d := to.Sub(from)
	if d < 0 {
		d = 0
	}
	secs := int(d/time.Second) / 10 * 10
	m, s := secs/60, secs%60
	switch {
	case m > 0 && s > 0:
		return fmt.Sprintf("%d min %d s", m, s)
	case m > 0:
		return fmt.Sprintf("%d min", m)
	}
	return fmt.Sprintf("%d s", s)
}

func serviceWord(n int) string {
	if n == 1 {
		return "1 service"
	}
	return strconv.Itoa(n) + " services"
}

// plainService keeps a validated name and replaces anything else, so nothing odd reaches
// a notification.
func plainService(s string) string {
	if s == "" || len(s) > 130 {
		return "?"
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '/' || c == '-' || c == '_' || c == '.') {
			return "?"
		}
	}
	return s
}

func listWhy(l []ServiceWhy) string {
	var parts []string
	for i, x := range l {
		if i == maxListed {
			parts = append(parts, fmt.Sprintf("and %d more", len(l)-maxListed))
			break
		}
		parts = append(parts, fmt.Sprintf("%s (%s)", plainService(x.Service), x.Why))
	}
	return strings.Join(parts, ", ")
}

func restartText(rc RestartCheck) (title, detail string, quiet bool) {
	subj := restartSubject(rc.Latest.What)
	var when string
	switch {
	case rc.Latest.What == "docker_connection" && rc.Events > 1 && !rc.First.Unknown:
		when = fmt.Sprintf("The Docker connection was lost and restored %d times between %s and %s.", rc.Events, utcClock(rc.First.At), utcClock(rc.Latest.At))
	case rc.Latest.What == "docker_connection":
		when = fmt.Sprintf("The Docker connection was lost and restored at %s, and ServerDock could not tell whether Docker restarted.", utcClock(rc.Latest.At))
	case rc.Events > 1 && !rc.First.Unknown:
		when = fmt.Sprintf("%s %d times between %s and %s UTC.", subj, rc.Events, rc.First.At.UTC().Format("15:04"), rc.Latest.At.UTC().Format("15:04"))
	default:
		when = fmt.Sprintf("%s at %s.", subj, utcClock(rc.Latest.At))
	}
	elapsed := since(rc.Latest.At, rc.StartedAt)
	after := "that restart"
	if rc.Latest.What == "docker_connection" {
		after = "the connection came back"
	}
	if rc.Latest.Unknown {
		// The time of the restart was not read; the measured time starts when it was noticed.
		when = fmt.Sprintf("%s. The time of the restart is not known; ServerDock noticed it at %s.", subj, utcClock(rc.Latest.At))
		if rc.Latest.What == "docker_connection" {
			when = fmt.Sprintf("The Docker connection was lost and restored (the time is not known; ServerDock noticed it at %s), and ServerDock could not tell whether Docker restarted.", utcClock(rc.Latest.At))
		}
		after = "it was noticed"
	}
	notChecked := ""
	if n := len(rc.NotChecked); n > 0 {
		notChecked = fmt.Sprintf("; %d not checked", n)
		first := rc.NotChecked[0].Why
		same := true
		for _, x := range rc.NotChecked {
			same = same && x.Why == first
		}
		if same {
			notChecked += " (" + first + ")"
		}
	}
	switch {
	case rc.DockerDown:
		return subj + ": Docker is not answering, so the services could not be checked",
			when + " Docker did not answer " + elapsed + " after " + after + ", so the services could not be checked. Check Docker on the server.", false
	case len(rc.Bad) > 0 || len(rc.NotChecked) > rc.Checked:
		if len(rc.Bad) == 0 {
			// More services were not looked at than were: the alert cannot say they are well.
			title = fmt.Sprintf("%s: %s not checked", subj, serviceWord(len(rc.NotChecked)))
			return title, when + " " + serviceWord(len(rc.NotChecked)) + " could not be checked " + elapsed + " after " + after + ": " + listWhy(rc.NotChecked) + ". Look at them in the panel.", false
		}
		title = fmt.Sprintf("%s: %s did not come back", subj, serviceWord(len(rc.Bad)))
		detail = when + " Not healthy " + elapsed + " after " + after + ": " + listWhy(rc.Bad) + "."
		if len(rc.NotChecked) > 0 {
			detail += " Not checked: " + listWhy(rc.NotChecked) + "."
		}
		return title, detail + " Their logs are in the panel.", false
	}
	switch {
	case rc.Checked == 0 && len(rc.NotChecked) == 0:
		title = subj + ": no services to check"
		detail = when + " There were no running services to check."
	default:
		title = fmt.Sprintf("%s: all %s came back%s", subj, serviceWord(rc.Healthy), notChecked)
		who := "All " + serviceWord(rc.Healthy) + " were"
		if rc.Healthy == 1 {
			who = "The service was"
		}
		detail = fmt.Sprintf("%s %s healthy %s after %s.", when, who, elapsed, after)
		if len(rc.NotChecked) > 0 {
			detail += " Not checked: " + listWhy(rc.NotChecked) + "."
		}
	}
	return title, detail, true
}
