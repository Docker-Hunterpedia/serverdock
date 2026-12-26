package localops

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strconv"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// Docker has no call that ends an exec, and closing its stream leaves the program running
// (plan 0047). So a program that must be endable is started with MarkerEnv set to a random
// id, which its children inherit, and EndMarked ends whatever carries it. The terminal and
// the explorer's client programs use this.

// MarkerEnv is the variable that marks an exec and everything it starts.
const MarkerEnv = "SERVERDOCK_TERMINAL"

// EndMarkedWait bounds EndMarked.
const EndMarkedWait = 8 * time.Second

// markerScript is constant; the id and the terminal's age in seconds are its arguments. It
// ends what carries the marker and, while that names them, everything else in the same
// sessions (a program started with su or gosu keeps its session): HUP and TERM and, after 2
// seconds, KILL. TERM because a program may have been started with HUP ignored, which a shell
// cannot undo: its script would then see the program end well and go on. HUP comes first,
// since an interactive bash ignores TERM and would go on with a typed line. It runs as the container's own user, who cannot read the environment of another
// user's process, so one that cannot be read and is younger than the terminal may be the
// terminal's. Not, where process 1 is postgres, those that are its children, have its name and its
// user, lead a session of their own and have a title that begins "postgres: ": its process for
// each client is one (review S2), a second server started by hand is not. Exit 0: none is left; 3: the image has no grep; 4: one is left; 5: none is
// left that can be seen, but such a process runs.
const markerScript = `command -v grep >/dev/null 2>&1 || exit 3
id=$1 age=$2 sids=" "
read -r up _ </proc/uptime || exit 4
up=${up%%.*}
# stat of $p: $name, $state, $ppid, $sid and $start (in 1/100 s after the boot). False: the
# process is gone.
stat_of() {
  { read -r st <"$p/stat"; } 2>/dev/null || return 1
  name=${st#*"("}
  name=${name%") "*}
  set -f
  set -- ${st##*") "}
  set +f
  state=$1 ppid=$2 sid=$4 start=${20}
}
# The real user of $p, which everybody may read.
uid_of() {
  uid=
  { while read -r k u _; do [ "$k" = Uid: ] && uid=$u && break; done <"$p/status"; } 2>/dev/null
  [ -n "$uid" ]
}
# PostgreSQL gives each of its own processes this title; a second server has its command line.
titled() {
  cmd=
  { IFS= read -r cmd <"$p/cmdline"; } 2>/dev/null
  case $cmd in "postgres: "*) return 0 ;; esac
  return 1
}
sessions() {
  for p in /proc/[0-9]*; do
    grep -q "SERVERDOCK_TERMINAL=$id" "$p/environ" 2>/dev/null && stat_of && case $sid in 0 | 1) ;; *) sids="$sids$sid " ;; esac
  done
}
look() {
  list= unseen=
  for p in /proc/[0-9]*; do
    grep -q "SERVERDOCK_TERMINAL=$id" "$p/environ" 2>/dev/null
    rc=$?
    stat_of || continue
    [ "$state" = Z ] && continue
    if [ $rc = 0 ]; then
      list="$list ${p#/proc/}"
      continue
    fi
    case $sids in *" $sid "*) list="$list ${p#/proc/}"; continue ;; esac
    if [ $rc -gt 1 ] && [ $((up - start / 100)) -le "$age" ]; then
      [ "$init" = postgres ] && [ "$ppid" = 1 ] && [ "$name" = "$init" ] && [ "$sid" = "${p#/proc/}" ] && uid_of && [ "$uid" = "$inituid" ] && titled || unseen=1
    fi
  done
}
done_() { [ -z "$unseen" ] && exit 0; exit 5; }
p=/proc/1 init= inituid=
stat_of && uid_of && init=$name inituid=$uid
sessions
look
[ -z "$list" ] && done_
kill -HUP $list 2>/dev/null
kill -TERM $list 2>/dev/null
sleep 2
sessions
look
[ -z "$list" ] && done_
kill -KILL $list 2>/dev/null
sleep 1
look
[ -z "$list" ] || exit 4
done_
`

// EndMarked ends what carries the marker id in the container, and reports whether that is
// confirmed: no marked process is left, no process that cannot be looked into has started
// since the terminal did (age ago; 0: not known), and Docker says that the exec no longer
// runs. A stopped or missing container counts as ended. False means that it may still run,
// also when execID is empty, because Docker then cannot be asked. It runs on a context of
// its own (EndMarkedWait), since it is called when the stream's is cancelled. The caller has
// already checked that the container is the app's own.
func EndMarked(ctx context.Context, d Docker, container, id, execID string, age time.Duration) bool {
	if !agentops.ValidMarkerID(id) {
		return false
	}
	// Whole seconds, rounded up: the kernel's start times and uptime are cut to them.
	seconds := int64(age/time.Second) + 2
	if age <= 0 {
		seconds = math.MaxInt32
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), EndMarkedWait)
	defer cancel()
	gone := func() bool {
		info, err := d.ContainerInspect(ctx, container)
		if err != nil {
			return errors.Is(err, dockerapi.ErrNotFound)
		}
		return !info.State.Running
	}
	if gone() {
		return true
	}
	ex, err := d.ExecCreate(ctx, container, []string{"/bin/sh", "-c", markerScript, "sh", id, strconv.FormatInt(seconds, 10)}, nil)
	if err != nil {
		return gone()
	}
	if code, err := d.ExecStart(ctx, ex, io.Discard, io.Discard); err != nil || code != 0 {
		return gone()
	}
	if execID == "" {
		return false
	}
	if _, err := d.ExecExitCode(ctx, execID); err != nil { // waits until it has stopped
		// Docker forgets an exec some minutes after it ended (systems S1); the script
		// has just found no process left.
		return errors.Is(err, dockerapi.ErrNotFound) || gone()
	}
	return true
}

// execEnd serves exec_end.
func (h *handlers) execEnd(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a agentops.ExecEndArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := a.Check(); err != nil {
		return nil, opErr(agent.CodeInvalid, "%s", err.Error())
	}
	info, err := h.Docker.ContainerInspect(ctx, a.Container)
	switch {
	case errors.Is(err, dockerapi.ErrNotFound):
		return agentops.ExecEndResult{Ended: true}, nil
	case err != nil:
		return nil, dockerErr(ctx, err)
	}
	if !h.ours(info, a.Container, a.Service) {
		return nil, opErr(agent.CodeRefusedUnowned, "the container is not this service's ServerDock container")
	}
	return agentops.ExecEndResult{Ended: EndMarked(ctx, h.Docker, a.Container, a.ID, a.ExecID, time.Duration(a.AgeSeconds)*time.Second)}, nil
}
