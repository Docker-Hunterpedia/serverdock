package checks

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// statFields returns the fields of /proc/<pid>/stat text after the command name.
func statFields(t *testing.T, s string) []string {
	t.Helper()
	i := strings.LastIndex(s, ")")
	if i < 0 {
		t.Fatalf("not a stat line: %q", s)
	}
	return strings.Fields(s[i+1:]) // state ppid pgrp session tty_nr ...
}

func TestExecRunnerNewSessionHasNoControllingTerminal(t *testing.T) {
	// `exec cat /proc/self/stat` prints the stat of the started program itself.
	run := func(r ExecRunner) []string {
		out, err := r.Run(context.Background(), "sh", "-c", "exec cat /proc/self/stat")
		if err != nil {
			t.Skipf("sh or cat is not usable here: %v", err)
		}
		pidText := strings.Fields(string(out))[0]
		pid, _ := strconv.Atoi(pidText)
		f := statFields(t, string(out))
		return append([]string{strconv.Itoa(pid)}, f...)
	}
	f := run(ExecRunner{Timeout: 5 * time.Second, NewSession: true})
	// f: pid state ppid pgrp session tty_nr
	if f[4] != f[0] || f[3] != f[0] {
		t.Fatalf("the program is not the leader of its own session and group: %v", f)
	}
	if f[5] != "0" {
		t.Fatalf("the program has a controlling terminal (tty_nr %s)", f[5])
	}
	// Without the option it stays in the caller's session.
	g := run(ExecRunner{Timeout: 5 * time.Second})
	if g[4] == g[0] {
		t.Fatalf("a plain runner must not start a new session: %v", g)
	}
}

func TestExecRunnerNewSessionKillsTheWholeGroupAtTheTimeout(t *testing.T) {
	r := ExecRunner{Timeout: 700 * time.Millisecond, NewSession: true}
	start := time.Now()
	out, err := r.Run(context.Background(), "sh", "-c", "sleep 60 & echo $!; wait")
	if err == nil {
		t.Fatal("the program should have been stopped at the timeout")
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
	pid, perr := strconv.Atoi(strings.TrimSpace(string(out)))
	if perr != nil {
		t.Fatalf("no child pid in %q", out)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		b, rerr := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if rerr != nil || statFields(t, string(b))[0] == "Z" {
			return // gone (or a zombie waiting to be reaped)
		}
		if time.Now().After(deadline) {
			t.Fatalf("the child %d of the program is still running after the timeout", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestExecRunnerOwnGroupLeadsItsGroupButKeepsTheSession(t *testing.T) {
	run := func(r ExecRunner) []string {
		out, err := r.Run(context.Background(), "sh", "-c", "exec cat /proc/self/stat")
		if err != nil {
			t.Skipf("sh or cat is not usable here: %v", err)
		}
		pid, _ := strconv.Atoi(strings.Fields(string(out))[0])
		return append([]string{strconv.Itoa(pid)}, statFields(t, string(out))...)
	}
	// f: pid state ppid pgrp session tty_nr
	own := run(ExecRunner{Timeout: 5 * time.Second, OwnGroup: true})
	if own[3] != own[0] {
		t.Fatalf("the program is not the leader of its own process group: %v", own)
	}
	plain := run(ExecRunner{Timeout: 5 * time.Second})
	if plain[3] == plain[0] {
		t.Fatalf("a plain runner must not start a new group: %v", plain)
	}
	// The session is the caller's: the same as a plain run's, and not the program's own pid.
	if own[4] != plain[4] || own[4] == own[0] {
		t.Fatalf("OwnGroup must keep the caller's session: own %v plain %v", own, plain)
	}
}

func TestExecRunnerOwnGroupKillsTheWholeGroupAtTheTimeout(t *testing.T) {
	r := ExecRunner{Timeout: 700 * time.Millisecond, OwnGroup: true}
	out, err := r.Run(context.Background(), "sh", "-c", "sleep 60 & echo $!; wait")
	if err == nil {
		t.Fatal("the program should have been stopped at the timeout")
	}
	pid, perr := strconv.Atoi(strings.TrimSpace(string(out)))
	if perr != nil {
		t.Fatalf("no child pid in %q", out)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		b, rerr := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if rerr != nil || statFields(t, string(b))[0] == "Z" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the child %d is still running after the timeout", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
