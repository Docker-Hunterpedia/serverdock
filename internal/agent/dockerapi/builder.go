package dockerapi

import (
	"bufio"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// The Docker endpoints of builds (plan 0007, ADR 0021 and ADR 0012 "image load in
// M5"): the BuildKit container, its network, exec of buildctl with an argv, and
// image load. Like every endpoint here each has a fixed path and a typed body; the
// BuildKit container's body is its own type, so nothing a user typed can reach it.

// BuilderSpec is the BuildKit container. Every field is set by internal/build from
// constants and the build settings; none comes from a repository or a user string.
type BuilderSpec struct {
	Name        string
	Image       string // pinned by digest
	Cmd         []string
	Labels      map[string]string
	Network     string
	Memory      int64 // bytes; swap is the same (no swap)
	NanoCPUs    int64
	PidsLimit   int64
	OomScoreAdj int // 0 to 1000: the higher, the sooner the kernel kills it
	SecurityOpt []string
	// UnmaskSystemPaths sends HostConfig.MaskedPaths and ReadonlyPaths as empty
	// arrays: the Engine API form of the docker CLI's --security-opt
	// systempaths=unconfined, which is not an Engine security option. Rootless
	// BuildKit needs /proc unmasked to mount its own procfs for each RUN step.
	UnmaskSystemPaths bool
	VolumeName        string
	VolumeTarget      string
}

type builderBody struct {
	Image      string            `json:"Image"`
	Cmd        []string          `json:"Cmd"`
	Labels     map[string]string `json:"Labels"`
	HostConfig struct {
		NetworkMode   string        `json:"NetworkMode"`
		Memory        int64         `json:"Memory"`
		MemorySwap    int64         `json:"MemorySwap"`
		NanoCpus      int64         `json:"NanoCpus"`
		PidsLimit     int64         `json:"PidsLimit"`
		OomScoreAdj   int           `json:"OomScoreAdj"`
		SecurityOpt   []string      `json:"SecurityOpt"`
		MaskedPaths   *[]string     `json:"MaskedPaths,omitempty"`   // a pointer: empty must be sent as []
		ReadonlyPaths *[]string     `json:"ReadonlyPaths,omitempty"` // (omitempty drops an empty slice)
		Mounts        []Mount       `json:"Mounts"`
		RestartPolicy RestartPolicy `json:"RestartPolicy"`
		LogConfig     LogConfig     `json:"LogConfig"`
		Privileged    bool          `json:"Privileged"`
		CapAdd        []string      `json:"CapAdd"`
	} `json:"HostConfig"`
}

// allowedBuilderSecurityOpt is the only security options a builder may carry
// (rootless BuildKit in Docker, plan 0007 D4). Privileged and added capabilities are
// always false and empty. systempaths=unconfined is a docker CLI flag, not an Engine
// option (the Engine refuses it): BuilderSpec.UnmaskSystemPaths is its API form.
// apparmor=serverdock-buildkit is the profile used where the kernel restricts
// unprivileged user namespaces (internal/build/apparmor.go).
var allowedBuilderSecurityOpt = map[string]bool{"seccomp=unconfined": true, "apparmor=unconfined": true, "apparmor=serverdock-buildkit": true}

// BuilderCreate creates the BuildKit container. It refuses any security option not
// in the allowlist, a missing memory or CPU cap, and an image that is not pinned by
// digest. It never sets Privileged or CapAdd.
func (c *Client) BuilderCreate(ctx context.Context, s BuilderSpec) (string, error) {
	if !isName(s.Name, 128) || !isName(s.Network, 64) || !isName(s.VolumeName, 128) {
		return "", errors.New("dockerapi: builder: invalid name")
	}
	if !strings.Contains(s.Image, "@sha256:") {
		return "", errors.New("dockerapi: builder: the image must be pinned by digest")
	}
	if s.Memory < 64<<20 || s.NanoCPUs <= 0 || s.PidsLimit <= 0 {
		return "", errors.New("dockerapi: builder: memory, CPU and PID caps are required")
	}
	if s.OomScoreAdj < 0 || s.OomScoreAdj > 1000 {
		return "", errors.New("dockerapi: builder: the OOM score must be 0 to 1000")
	}
	for _, o := range s.SecurityOpt {
		if !allowedBuilderSecurityOpt[o] {
			return "", errors.New("dockerapi: builder: security option not allowed")
		}
	}
	var b builderBody
	b.Image, b.Cmd, b.Labels = s.Image, s.Cmd, s.Labels
	h := &b.HostConfig
	h.NetworkMode, h.Memory, h.MemorySwap, h.NanoCpus, h.PidsLimit = s.Network, s.Memory, s.Memory, s.NanoCPUs, s.PidsLimit
	h.SecurityOpt = s.SecurityOpt
	h.OomScoreAdj = s.OomScoreAdj
	if s.UnmaskSystemPaths {
		h.MaskedPaths, h.ReadonlyPaths = &[]string{}, &[]string{}
	}
	h.Mounts = []Mount{{Type: "volume", Source: s.VolumeName, Target: s.VolumeTarget}}
	h.RestartPolicy = RestartPolicy{Name: "no"}
	h.LogConfig = LogConfig{Type: "json-file", Config: map[string]string{"max-size": "1m", "max-file": "1"}}
	h.CapAdd = []string{}
	body, err := json.Marshal(b)
	if err != nil {
		return "", err
	}
	st, resp, err := c.call(ctx, c.short, http.MethodPost, "/containers/create?name="+url.QueryEscape(s.Name), body)
	if err != nil {
		return "", err
	}
	if st != http.StatusCreated {
		return "", newAPIError("builder create", st, resp)
	}
	var r struct{ Id string }
	if err := json.Unmarshal(resp, &r); err != nil || !ValidFullID(r.Id) {
		return "", errors.New("dockerapi: builder create: bad response")
	}
	return r.Id, nil
}

// BuilderRemove removes the builder container by full id, forcing a running one
// (the cache lives in the volume, which is kept).
func (c *Client) BuilderRemove(ctx context.Context, id string) error {
	if !ValidFullID(id) {
		return errors.New("dockerapi: invalid container id")
	}
	st, body, err := c.call(ctx, c.short, http.MethodDelete, "/containers/"+id+"?force=1", nil)
	if err != nil {
		return err
	}
	return statusErr("builder remove", st, body, http.StatusNoContent, http.StatusNotFound)
}

// BuildNetworkEnsure makes sure the builds' bridge network exists: Docker picks the
// subnet, inter-container traffic is off, and it carries labels. An existing network
// must carry the labels (else ErrForeignNetwork) and have ICC off.
func (c *Client) BuildNetworkEnsure(ctx context.Context, name string, labels map[string]string) error {
	if !isName(name, 64) || len(labels) == 0 {
		return errors.New("dockerapi: invalid build network")
	}
	check := func() error {
		info, err := c.NetworkInspect(ctx, name)
		if err != nil {
			return err
		}
		for k, v := range labels {
			if info.Labels[k] != v {
				return ErrForeignNetwork
			}
		}
		if info.Driver != "bridge" || info.ICC != "false" {
			return fmt.Errorf("%w: the build network is not a bridge with inter-container traffic off", ErrNetworkSettings)
		}
		return nil
	}
	err := check()
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	body, _ := json.Marshal(struct {
		Name    string            `json:"Name"`
		Driver  string            `json:"Driver"`
		Options map[string]string `json:"Options"`
		Labels  map[string]string `json:"Labels"`
	}{Name: name, Driver: "bridge", Options: map[string]string{"com.docker.network.bridge.enable_icc": "false"}, Labels: labels})
	st, resp, err := c.call(ctx, c.short, http.MethodPost, "/networks/create", body)
	if err != nil {
		return err
	}
	if err := statusErr("network create", st, resp, http.StatusCreated); err != nil && !errors.Is(err, ErrConflict) {
		return err
	}
	return check()
}

// MaxExecArgs and MaxExecArg bound an exec's argv; MaxExecEnv bounds its environment.
const (
	MaxExecArgs = 72 // an upload with every build argument and secret takes 66 (plan 0044)
	MaxExecArg  = 4096
	MaxExecEnv  = 12 // a script of the data explorer takes five (plan 0047)
)

// execEnvName accepts NAME of an exec environment entry: [A-Z][A-Z0-9_]{0,63}.
func execEnvName(n string) bool {
	if n == "" || len(n) > 64 || n[0] < 'A' || n[0] > 'Z' {
		return false
	}
	for i := 0; i < len(n); i++ {
		c := n[i]
		if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

// ExecCreate creates an exec of argv (no shell: argv[0] is the program) in a
// running container by full id. env entries are NAME=value; a value is a secret as
// far as this client is concerned: it is never put in an error, and Docker's exec
// inspect does not return it.
func (c *Client) ExecCreate(ctx context.Context, container string, argv, env []string) (string, error) {
	return c.execCreate(ctx, container, argv, env, false, false)
}

// ExecCreateUser is ExecCreate (with stdin attached when asked) as a user of the image instead
// of its default. The caller's code names the user; no input does.
func (c *Client) ExecCreateUser(ctx context.Context, container, user string, argv, env []string, stdin bool) (string, error) {
	return c.execCreateAs(ctx, container, user, argv, env, stdin, false)
}

// ExecCreateStdin is ExecCreate with stdin attached: ExecStdin then feeds it.
func (c *Client) ExecCreateStdin(ctx context.Context, container string, argv, env []string) (string, error) {
	return c.execCreate(ctx, container, argv, env, true, false)
}

func (c *Client) execCreate(ctx context.Context, container string, argv, env []string, stdin, tty bool) (string, error) {
	return c.execCreateAs(ctx, container, "", argv, env, stdin, tty)
}

func (c *Client) execCreateAs(ctx context.Context, container, user string, argv, env []string, stdin, tty bool) (string, error) {
	if !ValidFullID(container) {
		return "", errors.New("dockerapi: invalid container id")
	}
	if len(argv) == 0 || len(argv) > MaxExecArgs || len(env) > MaxExecEnv {
		return "", errors.New("dockerapi: exec: bad argv or env size")
	}
	for _, a := range argv {
		if len(a) > MaxExecArg || strings.ContainsRune(a, 0) {
			return "", errors.New("dockerapi: exec: bad argument")
		}
	}
	for _, e := range env {
		name, _, ok := strings.Cut(e, "=")
		if !ok || !execEnvName(name) || strings.ContainsRune(e, 0) || len(e) > MaxExecArg {
			return "", errors.New("dockerapi: exec: bad environment entry")
		}
	}
	body, _ := json.Marshal(struct {
		AttachStdin  bool     `json:"AttachStdin,omitempty"`
		AttachStdout bool     `json:"AttachStdout"`
		AttachStderr bool     `json:"AttachStderr"`
		Tty          bool     `json:"Tty"`
		Cmd          []string `json:"Cmd"`
		Env          []string `json:"Env,omitempty"`
		User         string   `json:"User,omitempty"`
	}{stdin, true, true, tty, argv, env, user})
	st, resp, err := c.call(ctx, c.short, http.MethodPost, "/containers/"+container+"/exec", body)
	if err != nil {
		return "", err
	}
	if st != http.StatusCreated {
		return "", newAPIErrorScrub("exec create", st, resp, envScrubber(env))
	}
	var r struct{ Id string }
	if err := json.Unmarshal(resp, &r); err != nil || !ValidFullID(r.Id) {
		return "", errors.New("dockerapi: exec create: bad response")
	}
	return r.Id, nil
}

// ExecStart starts an exec and copies its stdout to stdout and its stderr to stderr
// (the multiplexed stream, demultiplexed) until the program ends or ctx ends. It
// then returns the exit code from exec inspect.
func (c *Client) ExecStart(ctx context.Context, id string, stdout, stderr io.Writer) (int, error) {
	if !ValidFullID(id) {
		return -1, errors.New("dockerapi: invalid exec id")
	}
	body, _ := json.Marshal(struct {
		Detach bool `json:"Detach"`
		Tty    bool `json:"Tty"`
	}{false, false})
	resp, err := c.stream(ctx, http.MethodPost, "/exec/"+id+"/start", body)
	if err != nil {
		return -1, err
	}
	derr := DemuxSplit(stdout, stderr, resp.Body)
	resp.Body.Close()
	if ctx.Err() != nil {
		return -1, ctx.Err()
	}
	if derr != nil {
		return -1, fmt.Errorf("dockerapi: exec stream: %w", derr)
	}
	ictx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.short+30*time.Second)
	defer cancel()
	code, err := c.ExecExitCode(ictx, id)
	if err != nil {
		return -1, err
	}
	return code, nil
}

// DemuxSplit is Demux with stdout (type 1) and stderr (type 2) sent to their own
// writers; stdin frames (type 0) are dropped.
func DemuxSplit(stdout, stderr io.Writer, src io.Reader) error {
	var hdr [8]byte
	for {
		if _, err := io.ReadFull(src, hdr[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if hdr[0] > 2 {
			return fmt.Errorf("dockerapi: bad stream type %d", hdr[0])
		}
		n := binary.BigEndian.Uint32(hdr[4:])
		if n > maxFrame {
			return fmt.Errorf("dockerapi: frame too large (%d)", n)
		}
		dst := io.Discard
		switch hdr[0] {
		case 1:
			dst = stdout
		case 2:
			dst = stderr
		}
		if _, err := io.CopyN(dst, src, int64(n)); err != nil {
			if errors.Is(err, io.EOF) {
				return io.ErrUnexpectedEOF
			}
			return err
		}
	}
}

// LoadedImage is what ImageLoad reports.
type LoadedImage struct {
	// Names are the "Loaded image: <ref>" and "Loaded image ID: <id>" values, cleaned.
	Names []string
}

// MaxLoadMessages bounds the JSON lines of an image load answer.
const MaxLoadMessages = 64

// ImageLoad sends an image tar (docker archive format) from r to POST /images/load.
// It is bounded by ctx only (the caller gives it its own deadline); the answer's
// JSON lines are capped and cleaned.
func (c *Client) ImageLoad(ctx context.Context, r io.Reader) (LoadedImage, error) {
	resp, err := c.upload(ctx, http.MethodPost, "/images/load?quiet=1", "application/x-tar", r)
	if err != nil {
		return LoadedImage{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return LoadedImage{}, newAPIError("image load", resp.StatusCode, b)
	}
	return readLoad(resp.Body)
}

// renamedOld is what Docker's older image store says before it moves a name to the new image.
var renamedOld = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^The image \S+ already exists, renaming the old one with ID sha256:[0-9a-f]{64} to empty string$`)
})

// readLoad reads the answer of an image load. A load can fail with status 200 and no error
// field: the containerd store says "Loaded image: <ref>" and then, as an ordinary line,
// "Error unpacking image <ref>: ...", and keeps the name. So only the lines a good load
// gives are taken, and any other one fails it.
func readLoad(r io.Reader) (LoadedImage, error) {
	var out LoadedImage
	fail := func(msg string) (LoadedImage, error) {
		return LoadedImage{}, &APIError{Op: "image load", Status: http.StatusInternalServerError, Msg: agent.CleanText(msg, 300)}
	}
	sc := bufio.NewScanner(io.LimitReader(r, 1<<20))
	sc.Buffer(make([]byte, 0, 4096), 64<<10)
	for n := 0; sc.Scan(); n++ {
		var m struct {
			Stream      string `json:"stream"`
			Error       string `json:"error"`
			ErrorDetail struct {
				Message string `json:"message"`
			} `json:"errorDetail"`
		}
		if n == MaxLoadMessages || json.Unmarshal(sc.Bytes(), &m) != nil {
			return fail("Docker's answer to the load is not the one of a good load")
		}
		if e := cmp.Or(m.Error, m.ErrorDetail.Message); e != "" {
			return fail(e)
		}
		s := strings.TrimSpace(m.Stream)
		if v, ok := strings.CutPrefix(s, "Loaded image: "); ok {
			out.Names = append(out.Names, agent.CleanText(v, 256))
		} else if v, ok := strings.CutPrefix(s, "Loaded image ID: "); ok {
			out.Names = append(out.Names, agent.CleanText(v, 256))
		} else if !renamedOld().MatchString(s) {
			return fail(cmp.Or(s, "Docker's answer to the load is not the one of a good load"))
		}
	}
	if err := sc.Err(); err != nil {
		return fail("Docker's answer to the load could not be read: " + err.Error())
	}
	if len(out.Names) == 0 {
		return out, errors.New("dockerapi: image load: no image was loaded")
	}
	return out, nil
}

// upload sends a streamed request body (an image tar, or a file for the archive API
// in exec.go). Docker answers only after it
// has read the whole body, so there is no header deadline: ctx bounds the whole
// request, and the caller gives it its own deadline (plan 0007: the image load).
func (c *Client) upload(ctx context.Context, method, path, contentType string, body io.Reader) (*http.Response, error) {
	prefix, err := c.negotiate(ctx)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+prefix+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := c.hc.Do(req)
	if err != nil {
		if ctx.Err() == nil {
			c.forget() // the daemon may have changed: negotiate again on the next call (plan 0008)
		}
		return nil, fmt.Errorf("dockerapi: %w", err)
	}
	return resp, nil
}
