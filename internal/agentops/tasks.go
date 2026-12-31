package agentops

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Task containers (plan 0037): one short-lived container per scheduled run or per command
// before or after a deploy, from the app's own image, variables, mounts and limits. They
// carry serverdock.task where a version of the app carries serverdock.attempt, so no code
// that looks after the app's versions takes one for a version.

// MaxTaskOutput is how much of a task's output is kept: its end.
const MaxTaskOutput = 32 << 10

// LabelTask marks a task container.
const LabelTask = policy.LabelTask

// taskName is sd-<project>-<service>-t<task id>.
var taskName = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^sd-([a-z][a-z0-9]*(?:-[a-z0-9]+)*)-([a-z][a-z0-9]*(?:-[a-z0-9]+)*)-t([0-9]{1,18})$`)
})

// TaskStartArgs is the task_start request.
type TaskStartArgs struct {
	Name    string               `json:"name"`
	Spec    dockerapi.CreateSpec `json:"spec"`
	ImageID string               `json:"image_id"`
	// Files are the config files to write before the task starts. They are not part of the
	// request: Client.TaskStart sends each one with files_put.
	Files []FileMount `json:"-"`
	// Before, when set, runs between the create and the start: a task of a service with
	// networks of its own joins them there (plan 0053). Not part of the request.
	Before func(ctx context.Context, id string) error `json:"-"`
}

// TaskStartResult is the task_start result.
type TaskStartResult struct {
	ID string `json:"id"`
}

// TaskWaitArgs is the task_wait request: wait up to WaitS seconds for the task to end.
type TaskWaitArgs struct {
	ID    string `json:"id"`
	WaitS int    `json:"wait_s"`
}

// TaskWaitResult says how a task ended, or that it still runs (Done false).
type TaskWaitResult struct {
	Done      bool   `json:"done"`
	ExitCode  int    `json:"exit_code"`
	OOMKilled bool   `json:"oom_killed"`
	Output    string `json:"output"` // the end of stdout and stderr together, raw text (the control plane redacts it)
	Truncated bool   `json:"truncated"`
}

// ListedTask is one task container of this install.
type ListedTask struct {
	ID      string `json:"id"`
	Task    string `json:"task"`
	Service string `json:"service"`
}

// TaskListResult is the task_list result.
type TaskListResult struct {
	Tasks []ListedTask `json:"tasks"`
}

// taskLabels is the ownership rule of a task container: exactly our six labels.
func taskLabels(labels map[string]string, dropped bool, instance string) bool {
	if dropped || len(labels) != 6 || labels[LabelManaged] != "1" || labels[LabelInstance] != instance {
		return false
	}
	for _, k := range []string{LabelProject, LabelService, LabelDeploy, LabelTask} {
		if !labelValueRe().MatchString(labels[k]) {
			return false
		}
	}
	return true
}

// ownTask inspects a container by full id and returns it only if it is one of our tasks.
func (h *handlers) ownTask(ctx context.Context, op, id string) (dockerapi.ContainerInfo, error) {
	if !dockerapi.ValidFullID(id) {
		return dockerapi.ContainerInfo{}, opErr(agent.CodeInvalid, "id must be a full 64-character hex container id")
	}
	info, err := h.Docker.ContainerInspect(ctx, id)
	if err != nil {
		return info, h.fail(ctx, op, err)
	}
	if info.ID != id || !taskLabels(info.Labels, info.LabelsDropped, h.Instance) {
		return info, opErr(agent.CodeRefusedUnowned, "this container is not a task of this ServerDock install")
	}
	return info, nil
}

// taskStart creates and starts a task in one op.
func (h *handlers) taskStart(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	id, err := h.createTask(ctx, agent.OpTaskStart, raw)
	if err != nil {
		return nil, err
	}
	return h.beginTask(ctx, agent.OpTaskStart, id)
}

// taskCreate is the first half of taskStart, for a task that gets config files in between.
func (h *handlers) taskCreate(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	id, err := h.createTask(ctx, agent.OpTaskCreate, raw)
	if err != nil {
		return nil, err
	}
	return TaskStartResult{ID: id}, nil
}

// taskBegin starts a task that task_create made. A task runs once.
func (h *handlers) taskBegin(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a IDArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	info, err := h.fresh(ctx, agent.OpTaskBegin, a.ID)
	if err != nil {
		return nil, err
	}
	if !taskLabels(info.Labels, info.LabelsDropped, h.Instance) {
		return nil, opErr(agent.CodeRefusedUnowned, "this container is not a task of this ServerDock install")
	}
	return h.beginTask(ctx, agent.OpTaskBegin, info.ID)
}

func (h *handlers) beginTask(ctx context.Context, op, id string) (any, error) {
	info, err := h.Docker.ContainerInspect(ctx, id)
	if err != nil {
		return nil, h.fail(ctx, op, err)
	}
	if err := h.portsMayStart(ctx, info); err != nil {
		h.discard(context.WithoutCancel(ctx), id)
		return nil, err
	}
	if err := h.Docker.ContainerStart(ctx, id); err != nil {
		// Nothing ran (the program is not in the image, say): leave nothing behind.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		info, _ := h.Docker.ContainerInspect(cctx, id) // for the hint; a failed read gives none
		h.discard(cctx, id)
		return nil, h.startFail(ctx, op, info.CapDrop, err)
	}
	return TaskStartResult{ID: id}, nil
}

func (h *handlers) createTask(ctx context.Context, op string, raw json.RawMessage) (string, error) {
	var a TaskStartArgs
	if err := decode(raw, &a); err != nil {
		return "", err
	}
	nm := taskName().FindStringSubmatch(a.Name)
	if nm == nil || len(a.Name) > maxContainerName {
		return "", opErr(agent.CodeInvalid, "name must be sd-<project>-<service>-t<task>")
	}
	if nm[3] != a.Spec.Labels[LabelTask] {
		return "", opErr(agent.CodePolicy, "the name's task must equal the label")
	}
	if !imageIDRe().MatchString(a.ImageID) || a.Spec.Image != a.ImageID {
		return "", opErr(agent.CodeInvalid, "the image must be the expected sha256:<64 hex> image id")
	}
	if _, ok := a.Spec.Labels[LabelInstance]; ok {
		return "", opErr(agent.CodePolicy, "the caller may not set serverdock.instance")
	}
	if !h.mayRun(a.ImageID) {
		return "", opErr(agent.CodePolicy, "this agent did not pull that image: pull it first")
	}
	if h.Remote {
		if err := refuseRemoteBinds(a.Spec.HostConfig.Mounts); err != nil {
			return "", err
		}
	}
	if a.Spec.HostConfig.NetworkMode != h.network {
		return "", opErr(agent.CodePolicy, "the container must join the app network")
	}
	n, err := h.ourNetwork(ctx, op)
	if err != nil {
		return "", err
	}
	if _, err := h.checkProjectEndpoint(ctx, a.Spec); err != nil {
		return "", err
	}
	img, err := h.Docker.ImageInspect(ctx, a.ImageID)
	if err != nil {
		return "", h.fail(ctx, op, err)
	}
	if img.HasReservedLabel {
		return "", opErr(agent.CodePolicy, "the image carries serverdock.* labels")
	}
	spec := a.Spec
	mounts, err := h.resolveBinds(a.Spec.HostConfig.Mounts)
	if err != nil {
		return "", err
	}
	if len(mounts) > 0 {
		spec.HostConfig.Mounts = mounts
	}
	spec.Labels = make(map[string]string, len(a.Spec.Labels)+1)
	for k, v := range a.Spec.Labels {
		spec.Labels[k] = v
	}
	spec.Labels[LabelInstance] = h.Instance
	if err := h.checkVolumeMounts(ctx, spec); err != nil {
		return "", err
	}
	exp := CreateExpect{Instance: h.Instance, Network: h.network, ImageID: a.ImageID, Subnet: n.Subnet, Gateway: n.Gateway, IPRange: n.IPRange}
	var refused error
	id, err := h.Docker.ContainerCreate(ctx, a.Name, spec, func(body []byte) error {
		refused = h.CheckTask(body, exp)
		return refused
	})
	switch {
	case refused != nil:
		// The client's error is the check's text with every env value removed; never `refused` itself.
		return "", opErr(agent.CodePolicy, "create refused: %s", strings.TrimPrefix(err.Error(), "dockerapi: create refused: "))
	case err != nil:
		return "", h.fail(ctx, op, err)
	}
	return id, nil
}

// discard stops and removes a task container; a failure is logged and left to the sweep.
func (h *handlers) discard(ctx context.Context, id string) {
	_ = h.Docker.Stop(ctx, id, 0)
	if err := h.Docker.ContainerRemove(ctx, id); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
		h.Log.Warn("a task container could not be removed", "id", id[:12], "err", opLogText(ctx, err))
	}
}

func (h *handlers) taskWait(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a TaskWaitArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if a.WaitS < 1 || a.WaitS > int(agent.MaxTaskWait/time.Second) {
		return nil, opErr(agent.CodeInvalid, "wait_s must be 1..%d", int(agent.MaxTaskWait/time.Second))
	}
	info, err := h.ownTask(ctx, agent.OpTaskWait, a.ID)
	if err != nil {
		return nil, err
	}
	wctx, cancel := context.WithTimeout(ctx, time.Duration(a.WaitS)*time.Second)
	defer cancel()
	if _, err := h.Docker.ContainerWait(wctx, info.ID); err != nil {
		if wctx.Err() != nil && ctx.Err() == nil {
			return TaskWaitResult{}, nil // still running
		}
		return nil, h.fail(ctx, agent.OpTaskWait, err)
	}
	if info, err = h.ownTask(ctx, agent.OpTaskWait, a.ID); err != nil {
		return nil, err
	}
	res := TaskWaitResult{Done: true, ExitCode: info.State.ExitCode, OOMKilled: info.State.OOMKilled}
	res.Output, res.Truncated = h.taskTail(ctx, info.ID)
	return res, nil
}

// taskTail is the end of what a task printed.
func (h *handlers) taskTail(ctx context.Context, id string) (string, bool) {
	var tail tailBuffer
	if err := h.Docker.LogsFollow(ctx, id, agent.MaxTail, false, &tail); err != nil {
		h.Log.Warn("a task's output could not be read", "err", opLogText(ctx, err))
	}
	return tail.text()
}

func (h *handlers) taskEnd(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a GraceArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := checkGrace(a.Grace); err != nil {
		return nil, err
	}
	info, err := h.ownTask(ctx, agent.OpTaskEnd, a.ID)
	if err != nil {
		return nil, err
	}
	res := TaskWaitResult{Done: !info.State.Running, ExitCode: info.State.ExitCode, OOMKilled: info.State.OOMKilled}
	if info.State.Running {
		if err := h.Docker.Stop(ctx, info.ID, a.Grace); err != nil {
			return nil, h.fail(ctx, agent.OpTaskEnd, err)
		}
		res.ExitCode, res.OOMKilled = 0, false
	}
	res.Output, res.Truncated = h.taskTail(ctx, info.ID)
	if err := h.Docker.ContainerRemove(ctx, info.ID); err != nil {
		return nil, h.fail(ctx, agent.OpTaskEnd, err)
	}
	return res, nil
}

func (h *handlers) taskList(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	if err := decode(raw, &Empty{}); err != nil {
		return nil, err
	}
	all, err := h.Docker.ContainerList(ctx, dockerapi.ListOptions{All: true, Labels: append([]string{LabelTask}, h.labels...)})
	if err != nil {
		return nil, h.fail(ctx, agent.OpTaskList, err)
	}
	res := TaskListResult{Tasks: []ListedTask{}}
	for _, s := range all {
		if !taskLabels(s.Labels, s.LabelsDropped, h.Instance) {
			continue
		}
		if len(res.Tasks) == MaxList {
			break // the sweep asks again after it removed these
		}
		res.Tasks = append(res.Tasks, ListedTask{ID: s.ID, Task: s.Labels[LabelTask], Service: s.Labels[LabelService]})
	}
	return res, nil
}

// tailBuffer keeps the last MaxTaskOutput bytes written to it.
type tailBuffer struct {
	b   []byte
	cut bool
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) > MaxTaskOutput {
		p, t.cut = p[len(p)-MaxTaskOutput:], true
	}
	t.b = append(t.b, p...)
	if over := len(t.b) - MaxTaskOutput; over > 0 {
		t.b, t.cut = append(t.b[:0], t.b[over:]...), true
	}
	return n, nil
}

// text is what was kept, as valid UTF-8, starting at a line when the start was cut off.
func (t *tailBuffer) text() (string, bool) {
	s := string(t.b)
	if t.cut {
		if i := strings.IndexByte(s, '\n'); i >= 0 && i < len(s)-1 {
			s = s[i+1:]
		}
	}
	return strings.ToValidUTF8(s, "\uFFFD"), t.cut
}

// ---- the client side ----

// beforeCleanup bounds the removal of a task whose Before failed.
const beforeCleanup = 30 * time.Second

// TaskStart creates and starts a task container, with its config files in place before it
// starts. After an error of a task that has files its container may exist: the caller looks for
// it by its task id and ends it.
func (c *Client) TaskStart(ctx context.Context, a TaskStartArgs) (string, error) {
	op := agent.OpTaskStart
	// Files go in, and Before runs, between the create and the start.
	apart := len(a.Files) > 0 || a.Before != nil
	if apart {
		op = agent.OpTaskCreate
	}
	var r TaskStartResult
	if err := c.call(ctx, op, a, &r, nil); err != nil {
		return "", err
	}
	if !okID(r.ID) {
		return "", bad(op, "container id")
	}
	if !apart {
		return r.ID, nil
	}
	if len(a.Files) > 0 {
		if err := c.FilesPut(ctx, r.ID, a.Files); err != nil {
			return "", err
		}
	}
	if a.Before != nil {
		if err := a.Before(ctx, r.ID); err != nil {
			// Never started, and not left behind: it would be found and changed again and again.
			ectx, cancel := context.WithTimeout(context.WithoutCancel(ctx), beforeCleanup)
			defer cancel()
			_, _ = c.TaskEnd(ectx, r.ID, 0)
			return "", err
		}
	}
	id := r.ID
	if err := c.call(ctx, agent.OpTaskBegin, IDArgs{ID: id}, &r, nil); err != nil {
		return "", err
	}
	return id, nil
}

// TaskWait waits up to wait (at most agent.MaxTaskWait) for a task to end.
func (c *Client) TaskWait(ctx context.Context, id string, wait time.Duration) (TaskWaitResult, error) {
	if !okID(id) {
		return TaskWaitResult{}, errors.New("agentops: id must be a full 64-character hex container id")
	}
	s := int(min(max(wait, time.Second), agent.MaxTaskWait) / time.Second)
	var r TaskWaitResult
	if err := c.call(ctx, agent.OpTaskWait, TaskWaitArgs{ID: id, WaitS: s}, &r, nil); err != nil {
		return TaskWaitResult{}, err
	}
	return r, r.check(agent.OpTaskWait)
}

// check bounds an agent's answer.
func (r TaskWaitResult) check(op string) error {
	if len(r.Output) > 3*MaxTaskOutput || r.ExitCode < -1 || r.ExitCode > 1<<31-1 {
		return bad(op, "result")
	}
	return nil
}

// TaskEnd stops a task container (with a grace, when it still runs) and removes it. The
// result says whether it had ended by itself (Done, with its exit code), and has its output.
func (c *Client) TaskEnd(ctx context.Context, id string, grace int) (TaskWaitResult, error) {
	var r TaskWaitResult
	if !okID(id) {
		return r, errors.New("agentops: id must be a full 64-character hex container id")
	}
	if err := c.call(ctx, agent.OpTaskEnd, GraceArgs{ID: id, Grace: grace}, &r, nil); err != nil {
		return TaskWaitResult{}, err
	}
	return r, r.check(agent.OpTaskEnd)
}

// TaskList lists this install's task containers.
func (c *Client) TaskList(ctx context.Context) ([]ListedTask, error) {
	var r TaskListResult
	if err := c.call(ctx, agent.OpTaskList, Empty{}, &r, nil); err != nil {
		return nil, err
	}
	for _, t := range r.Tasks {
		if _, err := strconv.ParseInt(t.Task, 10, 64); err != nil || !okID(t.ID) {
			return nil, bad(agent.OpTaskList, "task")
		}
	}
	return r.Tasks, nil
}
