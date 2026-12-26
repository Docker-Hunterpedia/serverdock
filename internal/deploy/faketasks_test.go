package deploy

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// fakeTasks is an agent's task ops: each started task runs until its script says so.
type fakeTasks struct {
	tmu      sync.Mutex
	tasks    map[string]*fakeTask
	started  []agentops.TaskStartArgs
	ended    []string // ids that were stopped or removed
	graces   []int
	startErr error
	// slow holds a start until it is closed. As with Docker, a start whose caller has gone is
	// finished all the same.
	slow chan struct{}
	// script decides a started task's result; nil ends it at once with exit code 0. A result
	// that is not Done keeps running until finish is called.
	script func(a agentops.TaskStartArgs) agentops.TaskWaitResult
	// trace is told "task:start <argv>" and "task:end".
	trace func(string)
}

type fakeTask struct {
	args agentops.TaskStartArgs
	res  agentops.TaskWaitResult
	done chan struct{}
}

func (f *fakeTasks) TaskStart(ctx context.Context, a agentops.TaskStartArgs) (string, error) {
	f.tmu.Lock()
	slow := f.slow
	f.slow = nil
	f.tmu.Unlock()
	if slow != nil {
		type answer struct {
			id  string
			err error
		}
		got := make(chan answer, 1)
		go func() {
			<-slow
			id, err := f.TaskStart(context.WithoutCancel(ctx), a)
			got <- answer{id, err}
		}()
		select {
		case r := <-got:
			return r.id, r.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	f.tmu.Lock()
	defer f.tmu.Unlock()
	if f.trace != nil {
		f.trace("task:start " + strings.Join(a.Spec.Entrypoint, " "))
	}
	if f.startErr != nil {
		return "", f.startErr
	}
	if f.tasks == nil {
		f.tasks = map[string]*fakeTask{}
	}
	id := strings.Repeat("e", 58) + "000000"
	n := []byte(id)
	for i, v := len(n)-1, len(f.started)+1; v > 0; i, v = i-1, v/10 {
		n[i] = byte('0' + v%10)
	}
	id = string(n)
	f.started = append(f.started, a)
	t := &fakeTask{args: a, done: make(chan struct{}), res: agentops.TaskWaitResult{Done: true}}
	if f.script != nil {
		t.res = f.script(a)
	}
	if t.res.Done {
		close(t.done)
	}
	f.tasks[id] = t
	return id, nil
}

// handlers serves f as an enrolled agent's ops.
func (f *fakeTasks) handlers() map[string]agent.Handler {
	return map[string]agent.Handler{
		agent.OpTaskStart: func(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
			var a agentops.TaskStartArgs
			if err := json.Unmarshal(raw, &a); err != nil {
				return nil, err
			}
			id, err := f.TaskStart(ctx, a)
			return agentops.TaskStartResult{ID: id}, err
		},
		agent.OpTaskWait: func(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
			var a agentops.TaskWaitArgs
			if err := json.Unmarshal(raw, &a); err != nil {
				return nil, err
			}
			return f.TaskWait(ctx, a.ID, time.Duration(a.WaitS)*time.Second)
		},
		agent.OpTaskEnd: func(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
			var a agentops.GraceArgs
			if err := json.Unmarshal(raw, &a); err != nil {
				return nil, err
			}
			return f.TaskEnd(ctx, a.ID, a.Grace)
		},
		agent.OpTaskList: func(ctx context.Context, _ json.RawMessage, _ *agent.Out) (any, error) {
			l, err := f.TaskList(ctx)
			return agentops.TaskListResult{Tasks: l}, err
		},
	}
}

// finish ends a running task.
func (f *fakeTasks) finish(id string, code int, out string) {
	f.tmu.Lock()
	defer f.tmu.Unlock()
	t := f.tasks[id]
	t.res = agentops.TaskWaitResult{Done: true, ExitCode: code, Output: out}
	close(t.done)
}

func (f *fakeTasks) TaskWait(ctx context.Context, id string, wait time.Duration) (agentops.TaskWaitResult, error) {
	f.tmu.Lock()
	t := f.tasks[id]
	f.tmu.Unlock()
	if t == nil {
		return agentops.TaskWaitResult{}, &agent.OpError{Code: agent.CodeNotFound, Msg: "no such container"}
	}
	tm := time.NewTimer(wait)
	defer tm.Stop()
	select {
	case <-t.done:
		f.tmu.Lock()
		defer f.tmu.Unlock()
		return t.res, nil
	case <-tm.C:
		return agentops.TaskWaitResult{}, nil
	case <-ctx.Done():
		return agentops.TaskWaitResult{}, ctx.Err()
	}
}

func (f *fakeTasks) TaskEnd(_ context.Context, id string, grace int) (agentops.TaskWaitResult, error) {
	f.tmu.Lock()
	defer f.tmu.Unlock()
	t := f.tasks[id]
	if t == nil {
		return agentops.TaskWaitResult{}, &agent.OpError{Code: agent.CodeNotFound, Msg: "no such container"}
	}
	if f.trace != nil {
		f.trace("task:end")
	}
	delete(f.tasks, id)
	f.ended, f.graces = append(f.ended, id), append(f.graces, grace)
	return t.res, nil
}

func (f *fakeTasks) TaskList(context.Context) ([]agentops.ListedTask, error) {
	f.tmu.Lock()
	defer f.tmu.Unlock()
	var out []agentops.ListedTask
	for id, t := range f.tasks {
		out = append(out, agentops.ListedTask{ID: id, Task: t.args.Spec.Labels[policy.LabelTask], Service: t.args.Spec.Labels[policy.LabelService]})
	}
	return out, nil
}

func (f *fakeTasks) startedN() int {
	f.tmu.Lock()
	defer f.tmu.Unlock()
	return len(f.started)
}

func (f *fakeTasks) left() int {
	f.tmu.Lock()
	defer f.tmu.Unlock()
	return len(f.tasks)
}

func (f *fakeTasks) idOf(n int) string {
	f.tmu.Lock()
	defer f.tmu.Unlock()
	want := f.started[n].Name
	for id, t := range f.tasks {
		if t.args.Name == want {
			return id
		}
	}
	return ""
}
