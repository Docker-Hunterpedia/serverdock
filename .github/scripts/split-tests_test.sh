#!/bin/bash
# Tests for split-tests.sh, on a small module. Run: .github/scripts/split-tests_test.sh
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export RUNNER_TEMP=$tmp GOFLAGS=-mod=mod GOWORK=off MARK=$tmp/mark
fails=0
bad() { echo "FAIL: $1"; cat "$tmp/out"; fails=$((fails + 1)); }

mkdir "$tmp/m" && cd "$tmp/m"
printf 'module m\n\ngo 1.22\n' >go.mod
cat >a_test.go <<'G'
package m

import (
	"fmt"
	"os"
	"testing"
	"time"
)

func TestA(t *testing.T) {
	for range 10 {
		if _, err := os.Stat(os.Getenv("MARK")); err == nil {
			t.Fatal("runs beside a tagged test")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
func TestAB(t *testing.T)   { t.Run("sub", func(*testing.T) {}) }
func TestSkip(t *testing.T) { t.Skip("no") }
func TestNoNewline(t *testing.T) { fmt.Print("x") }
func FuzzF(f *testing.F)    { f.Add(1); f.Fuzz(func(*testing.T, int) {}) }
func TestEnv(t *testing.T) {
	switch os.Getenv("DO") {
	case "fail":
		t.Error("this one is red")
	case "exit":
		os.Exit(0)
	case "norace":
		if raceOn {
			t.Error("built with -race")
		}
	}
}
G
cat >b_test.go <<'G'
//go:build docker

package m

import (
	"os"
	"testing"
	"time"
)

func TestDockerOne(t *testing.T) {
	os.WriteFile(os.Getenv("MARK"), nil, 0o600)
	time.Sleep(time.Second)
}
func TestDockerTwo(t *testing.T) { os.Remove(os.Getenv("MARK")) }
G
printf '//go:build race\n\npackage m\n\nconst raceOn = true\n' >race_test.go
printf '//go:build !race\n\npackage m\n\nconst raceOn = false\n' >norace_test.go
cat >c_test.go <<'G'
//go:build !docker

package m

import "testing"

func TestWithout(t *testing.T) {}
G

run() { bash "$here/split-tests.sh" "$@" >"$tmp/out" 2>&1; }
run . 3 || bad "a green package must pass"
[ "$(grep -c '^== part' "$tmp/out")" = 3 ] || bad "three parts"
[ "$(sed -nE 's/^== part .: ([0-9]+) of .*/\1/p' "$tmp/out" | paste -sd+ | bc)" = 7 ] || bad "all seven tests ran"
run . 3 docker || bad "a green package with the tag must pass"
grep -q '^== part 0: 2 of 2 tests' "$tmp/out" || bad "the tagged tests are one part, which runs alone"
[ "$(sed -nE 's/^== part .: ([0-9]+) of .*/\1/p' "$tmp/out" | paste -sd+ | bc)" = 8 ] || bad "all eight tests ran"
run . 0 docker || bad "the tagged tests alone must pass"
[ "$(grep '^== part' "$tmp/out")" = "== part 0: 2 of 2 tests, 0 skipped, exit 0" ] || bad "only the tagged tests run"
if run . 0; then bad "no parts and no tag must fail"; fi
if run . 0 nosuchtag; then bad "no parts and a tag no file has must fail"; fi
if DO=fail run . 3; then bad "a red test must fail the run"; fi
grep -q 'this one is red' "$tmp/out" || bad "the red test's output is shown"
if DO=exit run . 3; then bad "a part that ends early must fail the run"; fi
if DO=norace run . 3; then bad "the race detector is on by default"; fi
DO=norace run --no-race . 3 || bad "--no-race must build without the race detector"
DO=norace run --no-race . 3 docker || bad "--no-race with a tag must build without the race detector"
grep -q '^== part 0: 2 of 2 tests' "$tmp/out" || bad "--no-race with a tag runs the tagged tests"
if run ./missing 2; then bad "a missing package must fail"; fi
if run .; then bad "no number of parts must fail"; fi

if [ "$fails" -ne 0 ]; then echo "$fails failure(s)"; exit 1; fi
echo "split-tests: ok"
