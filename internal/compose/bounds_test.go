package compose

import (
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"
)

// bounded loads a file a stranger wrote, and fails when that costs much. The bounds are
// generous: a refused file takes milliseconds and a few MB.
func costOf(t *testing.T, file string, vars ...Var) error {
	t.Helper()
	if len(file) > 64<<10 {
		t.Fatalf("the file is %d bytes: compose.check would not take it", len(file))
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	_, err := Load(Inline(file), "shop", vars)
	took := time.Since(start)
	runtime.ReadMemStats(&after)
	if mb := (after.TotalAlloc - before.TotalAlloc) >> 20; mb > 150 || took > 5*time.Second {
		t.Errorf("loading took %v and allocated %d MB", took, mb)
	}
	return err
}

func refusedFor(t *testing.T, err error, want string) {
	t.Helper()
	var ce *Error
	if !errors.As(err, &ce) || !strings.Contains(ce.Error(), want) {
		t.Errorf("want a refusal with %q, got %v", want, err)
	}
}

func list(entry string, n int) string { return "[" + strings.Repeat(entry+",", n-1) + entry + "]" }

func TestOneLongTextUsedThousandsOfTimes(t *testing.T) {
	file := "x-s: &s \"" + strings.Repeat("$$", 15500) + "\"\nx-l: &l " + list("*s", 8000) +
		"\nservices:\n  a: {image: nginx, command: *l, entrypoint: *l, expose: *l, depends_on: *l}\n"
	refusedFor(t, costOf(t, file), "too much text")
}

func TestDeeplyNestedDefaults(t *testing.T) {
	file := "x-s: &s \"" + strings.Repeat("${A:-", 5000) + strings.Repeat("}", 5000) + "\"\nservices:\n  a: {image: nginx, command: " + list("*s", 30) + "}\n"
	refusedFor(t, costOf(t, file), "nested")
	nest := func(n int) string {
		return "services:\n  a: {image: \"" + strings.Repeat("${A:-", n) + "nginx" + strings.Repeat("}", n) + "\"}\n"
	}
	if err := costOf(t, nest(maxNesting)); err != nil {
		t.Error(err)
	}
	refusedFor(t, costOf(t, nest(maxNesting+1)), "nested")
}

func TestAListThatHoldsItselfManyTimes(t *testing.T) {
	// Wherever it stands: each of these ended the process or was walked without end.
	for _, f := range []string{
		"services: {a: {image: nginx, env_file: &a [*a, *a]}}\n",
		"services: {a: {image: nginx, extends: &a {path: *a}}}\n",
		"services: {a: &a {image: nginx, <<: *a}}\n",
		"services: {a: {image: nginx, command: &a [*a]}}\n",
		"services: {a: {image: nginx, volumes: &a [*a]}}\n",
		"services: &a {a: *a}\n",
	} {
		refusedFor(t, costOf(t, f), "contains itself")
	}
	refusedFor(t, costOf(t, "include: &a "+list("*a", 2)+"\nservices: {a: {image: nginx}}\n"), "contains itself")
	refusedFor(t, costOf(t, "include: &a "+list("*a", 60)+"\nservices: {a: {image: nginx}}\n"), "contains itself")
}

func TestTheOtherWaysToGrow(t *testing.T) {
	// A short reference to a long variable, many times.
	file := "x-s: &s \"${V}\"\nservices:\n  a: {image: nginx, command: " + list("*s", 8000) + "}\n"
	refusedFor(t, costOf(t, file, Var{Name: "V", Value: strings.Repeat("v", 60000)}), "too much text")
	// Lists of lists, each ten times the one before.
	bomb := "x-0: &a0 [a, a, a, a, a, a, a, a, a, a]\n"
	for i := 1; i < 8; i++ {
		bomb += "x-" + string(rune('0'+i)) + ": &a" + string(rune('0'+i)) + " " + list("*a"+string(rune('0'+i-1)), 10) + "\n"
	}
	refusedFor(t, costOf(t, bomb+"services: {a: {image: nginx}}\n"), "too many values")
	deep := "x-d: " + strings.Repeat("[", maxDepth+1) + strings.Repeat("]", maxDepth+1) + "\nservices: {a: {image: nginx}}\n"
	refusedFor(t, costOf(t, deep), "nests deeper")
	// A long key is in the path of everything under it.
	long := "include:\n  ? " + strings.Repeat("k", 30000) + "\n  : " + list("a", 9000) + "\nservices: {a: {image: nginx}}\n"
	refusedFor(t, costOf(t, long), "a key is longer")
	aliased := "x-k: &k " + strings.Repeat("k", 30000) + "\ninclude:\n  ? *k\n  : " + list("a", 9000) + "\nservices: {a: {image: nginx}}\n"
	refusedFor(t, costOf(t, aliased), "a key is longer")
}

// The check that keeps a secret out of a command cannot be passed over by making the file
// large first.
func TestSecretStaysOutOfACommandInALargeFile(t *testing.T) {
	for _, key := range []string{"command", "entrypoint"} {
		// An alias counts twice where nodes are read, so these pass the limit of the reader
		// while they are within the limit of the tree.
		file := "x-f: &f a\nservices:\n  a:\n    image: nginx\n    labels: " + list("*f", 10500) + "\n    " + key + ": [run, \"--pw=${PW}\"]\n"
		st, err := Load(Inline(file), "shop", []Var{{Name: "PW", Value: "hunter2-hunter2", Secret: true}})
		if err == nil {
			t.Errorf("%s: accepted: %+v", key, st.Services[0])
		}
	}
}
