package child

import (
	"context"
	"errors"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

type testTask struct {
	Do string `json:"do"`
}

type testAnswer struct {
	Env  []string `json:"env,omitempty"`
	Dir  string   `json:"dir,omitempty"`
	Text string   `json:"text,omitempty"`
}

// The test program is its own child.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "child-test" {
		os.Exit(Serve(os.Stdin, os.Stdout, serveTest))
	}
	os.Exit(m.Run())
}

func serveTest(t testTask) any {
	switch t.Do {
	case "env":
		dir, _ := os.Getwd()
		return testAnswer{Env: os.Environ(), Dir: dir}
	case "eat":
		var keep [][]byte
		for range 400 {
			b := make([]byte, 1<<20)
			for i := 0; i < len(b); i += 4096 {
				b[i] = 1
			}
			keep = append(keep, b)
			time.Sleep(time.Millisecond)
		}
		runtime.KeepAlive(keep)
		return testAnswer{}
	case "large":
		return testAnswer{Text: strings.Repeat("x", 4096)}
	case "extra":
		return map[string]string{"text": "a", "other": "b"}
	case "sleep":
		time.Sleep(time.Minute)
	}
	return testAnswer{Text: t.Do}
}

func TestChild(t *testing.T) {
	ctx := context.Background()
	t.Setenv("SERVERDOCK_TEST_SECRET", "hunter2")
	var a testAnswer
	if err := Run(ctx, "child-test", testTask{Do: "env"}, &a, 1<<20); err != nil {
		t.Fatal(err)
	}
	if a.Dir != "/" || !slices.Equal(a.Env, []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin"}) {
		t.Fatalf("%q %q", a.Dir, a.Env)
	}
	for do, c := range map[string]struct {
		max  int
		want error
	}{"eat": {1 << 20, ErrMemory}, "large": {100, ErrEnded}, "extra": {1 << 20, ErrEnded}} {
		if err := Run(ctx, "child-test", testTask{Do: do}, &a, c.max); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", do, err)
		}
	}
	// A task with a field the child does not know is refused.
	if err := Run(ctx, "child-test", map[string]string{"nope": "1"}, &a, 1<<20); !errors.Is(err, ErrEnded) {
		t.Error("unknown field:", err)
	}
	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if err := Run(short, "child-test", testTask{Do: "sleep"}, &a, 1<<20); !errors.Is(err, ErrTime) {
		t.Error("time:", err)
	}
}
