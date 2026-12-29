package deploy

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// SnapshotVersion is the schema version ParseSnapshot returns and Marshal writes.
// Version 1 (M3a) is still read, as version 2 with nothing set.
const SnapshotVersion = 2

// SnapHealth is the health check as a deploy snapshot records it.
type SnapHealth struct {
	Kind     string `json:"kind"`
	Path     string `json:"path,omitempty"`
	TimeoutS int    `json:"timeout_s"`
	Passes   int    `json:"passes"`
}

// SnapMount is one mount as a snapshot records it. For a volume, Source is the
// short volume name; for a bind, the host path as saved.
type SnapMount struct {
	Kind     string `json:"kind"`
	Source   string `json:"source"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"read_only,omitempty"`
	// Part is the hidden part of the Docker name a restore or an upgrade put after a named
	// volume (service_volumes.part, plan 0042).
	Part string `json:"part,omitempty"`
}

// Snapshot is the immutable record of what one deploy runs (data model, schema
// version 2): the image reference, the container port, the health check, the
// effective strategy and the timings, and (new in 2) the env version, mounts and
// limits, frozen at enqueue. The public port is NOT in it: it is a service setting,
// so a rollback never moves the address users reach the app on. ImageID and
// RepoDigest are set for a redeploy or rollback (the pinned image of the source
// deploy); a plain deploy leaves them empty and resolves them at the pull stage.
type Snapshot struct {
	V             int        `json:"v"`
	ImageRef      string     `json:"image_ref"`
	ContainerPort int        `json:"container_port,omitempty"` // 0: a worker with no HTTP entry
	Health        SnapHealth `json:"health"`
	Strategy      string     `json:"strategy"`
	DrainS        int        `json:"drain_s"`
	StopGraceS    int        `json:"stop_grace_s"`
	ImageID       string     `json:"image_id,omitempty"`
	RepoDigest    string     `json:"repo_digest,omitempty"`

	// Version 2. A v1 snapshot has none of these set.

	// EnvVersion and EnvVersionID name the service's env version the deploy runs
	// with; both are zero for a deploy with no variables.
	EnvVersion   int   `json:"env_version,omitempty"`
	EnvVersionID int64 `json:"env_version_id,omitempty"`
	// StrategyForced: the service's setting was blue_green, but a writable mount
	// makes Strategy stop_first.
	// SharedProjectID and SharedEnvironmentID name the versions of the shared variables the
	// deploy fills references from (plan 0051); zero when there are none.
	SharedProjectID     int64       `json:"shared_project_id,omitempty"`
	SharedEnvironmentID int64       `json:"shared_environment_id,omitempty"`
	StrategyForced      bool        `json:"strategy_forced,omitempty"`
	Mounts              []SnapMount `json:"mounts,omitempty"`
	MemoryMB            int         `json:"memory_mb,omitempty"`
	CPUsMilli           int         `json:"cpus_milli,omitempty"`
	NoNewPrivileges     bool        `json:"no_new_privileges,omitempty"`
	// Commit is the git commit a build made the image from (plan 0007), when known: it
	// becomes SD_COMMIT. Empty for image deploys and for a build of a branch head.
	Commit string `json:"commit,omitempty"`
	// Command is the stored argv (plan 0008), unexpanded: $(NAME) references only.
	Command []string `json:"command,omitempty"`
	// PinDigest and FromRef are set only by an automatic update (plan 0021 D10). The
	// deploy pulls repository@PinDigest, not the tag, and refuses the image when the
	// pulled digest is another one (image_mismatch). FromRef is the service's image
	// reference when the update was queued: the commit changes services.image_ref to
	// ImageRef only while it is still FromRef.
	PinDigest string `json:"pin_digest,omitempty"`
	FromRef   string `json:"from_ref,omitempty"`
	// Before and After are the commands around this deploy (plan 0037); a rollback has none.
	Before *DeployCommand `json:"before_deploy,omitempty"`
	After  *DeployCommand `json:"after_deploy,omitempty"`
	// FileVersion and FileVersionID name the service's config files the deploy runs with
	// (plan 0038); both are zero for a deploy with none. A ServerDock from before them refuses
	// the unknown field: it never runs the deploy without its files.
	FileVersion   int   `json:"file_version,omitempty"`
	FileVersionID int64 `json:"file_version_id,omitempty"`
	// Switch is set only on the deploy that changes the service's data (a switch, an upgrade or
	// an undo, plan 0042) and is absent in every other one. A ServerDock from before it refuses
	// the unknown field.
	Switch *DataSwitch `json:"switch,omitempty"`
	// Move is the app_moves row of a deploy that a move makes, on the way there or back (plan
	// 0046), and absent in every other one. A copy of the snapshot never keeps it.
	Move int64 `json:"move,omitempty"`
	// Plan 0043, all absent for one container: the main process's copies, the extra
	// processes and the static site. A rollback takes today's.
	Replicas  int         `json:"replicas,omitempty"`
	Processes []Process   `json:"processes,omitempty"`
	Static    *StaticSpec `json:"static,omitempty"`
	// Plan 0044, all absent when not used: the run options, the config file the settings came
	// from, and leave for a pinned update to move to a new major version (a template's update
	// of its app, never of a database).
	Run          *RunOptions `json:"run,omitempty"`
	ConfigFileID int64       `json:"config_file_id,omitempty"`
	MajorOK      bool        `json:"major_ok,omitempty"`
}

func pinDigestShape(d string) bool {
	rest, ok := strings.CutPrefix(d, "sha256:")
	if !ok || len(rest) != 64 {
		return false
	}
	for _, c := range rest {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// HasWritableMount reports whether any recorded mount is writable.
func (s Snapshot) HasWritableMount() bool {
	for _, m := range s.Mounts {
		if !m.ReadOnly {
			return true
		}
	}
	return false
}

func (s Snapshot) hasV2Fields() bool {
	return s.EnvVersion != 0 || s.EnvVersionID != 0 || s.StrategyForced || len(s.Mounts) != 0 ||
		s.MemoryMB != 0 || s.CPUsMilli != 0 || s.NoNewPrivileges || s.Commit != "" || len(s.Command) != 0 || s.PinDigest != "" || s.FromRef != "" || s.Before != nil || s.After != nil ||
		s.FileVersion != 0 || s.FileVersionID != 0 || s.Switch != nil || s.Move != 0 ||
		s.Replicas != 0 || len(s.Processes) != 0 || s.Static != nil ||
		s.Run != nil || s.ConfigFileID != 0 || s.MajorOK || s.SharedProjectID != 0 || s.SharedEnvironmentID != 0
}

// gated is the main process's health check as its gate runs it, and as the gate of this
// version does when it is started again. A gate that waits for a check the service sets
// lasts at least as long as that check may take to answer (HealthCheck.WaitS); a longer wait
// the service sets stands. An extra process gets no
// check of the service's, so its own limit stands.
func (s Snapshot) gated() SnapHealth {
	h := s.Health
	if h.Kind == HealthContainer && s.Run != nil && s.Run.Healthcheck != nil {
		h.TimeoutS = max(h.TimeoutS, s.Run.Healthcheck.WaitS())
	}
	return h
}

// Settings are the values that decide the job's timeout.
func (s Snapshot) Settings() jobs.Settings {
	timeout := s.gated().TimeoutS // all containers are asked at once: the longest one counts
	for _, p := range s.Processes {
		timeout = max(timeout, p.Health.TimeoutS)
	}
	return jobs.Settings{Strategy: s.Strategy, HealthTimeoutS: timeout, DrainS: s.DrainS, StopGraceS: s.StopGraceS, BeforeS: s.Before.seconds(), AfterS: s.After.seconds()}
}

// Marshal encodes the snapshot. It writes only the current version: a snapshot
// read as v1 is written as v2.
func (s Snapshot) Marshal() (json.RawMessage, error) {
	s.V = SnapshotVersion
	return json.Marshal(s)
}

// Validate checks every field of a snapshot read from the database or about to be
// written: a row the runner cannot trust fails the deploy before anything runs.
func (s Snapshot) Validate() error {
	if s.V != 1 && s.V != SnapshotVersion {
		return fmt.Errorf("snapshot version %d is not supported", s.V)
	}
	if s.V == 1 && s.hasV2Fields() {
		return errors.New("a version 1 snapshot cannot carry env, mounts or limits")
	}
	if err := s.validateV2(); err != nil {
		return err
	}
	if s.Replicas == 1 || s.Replicas < 0 {
		return errors.New("replicas is absent for one copy")
	}
	if err := checkShape(s.Replicas, s.Processes, s.Static, s.Mounts, s.Command); err != nil {
		return err
	}
	if _, err := policy.ParseRef(s.ImageRef); err != nil {
		return fmt.Errorf("image_ref: %w", err)
	}
	if s.Commit != "" && !commitHex(s.Commit) {
		return errors.New("commit must be 40 lowercase hex characters")
	}
	if s.ContainerPort != 0 {
		if err := policy.ValidateContainerPort(s.ContainerPort); err != nil {
			return err
		}
	}
	switch s.Health.Kind {
	case "http":
		if err := policy.ValidateHealthPath(s.Health.Path); err != nil {
			return fmt.Errorf("health.path: %w", err)
		}
		if s.ContainerPort == 0 {
			return errors.New("an http health check needs a container port")
		}
	case "tcp":
		if s.ContainerPort == 0 {
			return errors.New("a tcp health check needs a container port")
		}
	case "running":
	case HealthContainer:
		if s.Health.Path != "" {
			return errors.New("health.path is for the http kind only")
		}
	default:
		return errors.New("health.kind must be http, tcp, running or container")
	}
	if s.Run != nil && (s.Run.empty() || s.Static != nil) {
		return errors.New("run options are absent when empty, and a static site has none")
	}
	if err := s.Run.Validate(); err != nil {
		return fmt.Errorf("run: %w", err)
	}
	if s.ConfigFileID < 0 {
		return errors.New("config_file_id cannot be negative")
	}
	if s.MajorOK && s.PinDigest == "" {
		return errors.New("major_ok is for a pinned update only")
	}
	if err := policy.ValidateHealthTimeoutS(s.Health.TimeoutS); err != nil {
		return err
	}
	if err := policy.ValidateHealthPasses(s.Health.Passes); err != nil {
		return err
	}
	if err := policy.ValidateDrainS(s.DrainS); err != nil {
		return err
	}
	if err := policy.ValidateStopGraceS(s.StopGraceS); err != nil {
		return err
	}
	if err := s.Settings().Validate(); err != nil {
		return err
	}
	if s.PinDigest != "" {
		if !pinDigestShape(s.PinDigest) {
			return errors.New("pin_digest is not a sha256 digest")
		}
		if s.ImageID != "" || s.RepoDigest != "" {
			return errors.New("a pinned update cannot also pin an image id")
		}
		if _, err := policy.ParseRef(s.FromRef); err != nil || !policy.SameRepository(s.FromRef, s.ImageRef) {
			return errors.New("from_ref must be a reference of the image's repository")
		}
	} else if s.FromRef != "" {
		return errors.New("from_ref is for a pinned update only")
	}
	if s.RepoDigest != "" && s.ImageID == "" {
		return errors.New("a pinned repo digest needs its image id")
	}
	if s.ImageID != "" && !imageIDShape(s.ImageID) {
		return errors.New("image_id is not a sha256 image id")
	}
	if s.RepoDigest != "" {
		// A digest the deploy may pull by must name a digest of the SAME repository
		// as the snapshot's reference, never another image.
		r, err := policy.ParseRef(s.RepoDigest)
		if err != nil || r.Digest == "" {
			return errors.New("repo_digest is not a repository with a sha256 digest")
		}
		if !policy.SameRepository(s.ImageRef, s.RepoDigest) {
			return errors.New("repo_digest is not a digest of the image's repository")
		}
	}
	return nil
}

func (s Snapshot) validateV2() error {
	if s.Move < 0 || s.Move != 0 && s.Switch != nil {
		return errors.New("move: not a deploy of a move")
	}
	if s.Switch != nil {
		if err := s.Switch.validate(); err != nil {
			return fmt.Errorf("switch: %w", err)
		}
	}
	if err := policy.ValidateCommand(s.Command); err != nil {
		return err
	}
	if err := errors.Join(s.Before.Validate(), s.After.Validate()); err != nil {
		return fmt.Errorf("the command around the deploy: %w", err)
	}
	if (s.EnvVersion == 0) != (s.EnvVersionID == 0) || s.EnvVersion < 0 || s.EnvVersionID < 0 {
		return errors.New("env_version and env_version_id are both set or both absent")
	}
	if (s.FileVersion == 0) != (s.FileVersionID == 0) || s.FileVersion < 0 || s.FileVersionID < 0 {
		return errors.New("file_version and file_version_id are both set or both absent")
	}
	if len(s.Mounts) > policy.MaxMounts {
		return fmt.Errorf("at most %d mounts", policy.MaxMounts)
	}
	targets := map[string]bool{}
	volumes := map[string]bool{}
	for i, m := range s.Mounts {
		var err error
		switch m.Kind {
		case policy.MountVolume:
			err = policy.ValidateVolumeName(m.Source)
		case policy.MountBind:
			err = policy.ValidateBindSourceShape(m.Source)
		default:
			err = errors.New("kind must be volume or bind")
		}
		if err != nil {
			return fmt.Errorf("mounts[%d]: %w", i, err)
		}
		if m.Part != "" && (m.Kind != policy.MountVolume || !policy.ValidVolumePart(m.Part)) {
			return fmt.Errorf("mounts[%d]: not a volume part", i)
		}
		if err := policy.ValidateMountTarget(m.Target); err != nil {
			return fmt.Errorf("mounts[%d].target: %w", i, err)
		}
		if targets[m.Target] {
			return fmt.Errorf("mounts[%d]: the target %s is used twice", i, m.Target)
		}
		targets[m.Target] = true
		if m.Kind == policy.MountVolume {
			if volumes[m.Source] {
				return fmt.Errorf("mounts[%d]: the volume %s is mounted twice", i, m.Source)
			}
			volumes[m.Source] = true
		}
	}
	if s.HasWritableMount() && s.Strategy != jobs.StrategyStopFirst {
		return errors.New("a writable mount needs the stop_first strategy")
	}
	if s.StrategyForced && (s.Strategy != jobs.StrategyStopFirst || !s.HasWritableMount()) {
		return errors.New("strategy_forced needs stop_first and a writable mount")
	}
	if s.MemoryMB != 0 {
		if err := policy.ValidateMemoryMB(s.MemoryMB); err != nil {
			return err
		}
	}
	if s.CPUsMilli != 0 {
		if err := policy.ValidateCPUsMilli(s.CPUsMilli); err != nil {
			return err
		}
	}
	return nil
}

// ParseSnapshot decodes and validates a snapshot (strict: unknown and duplicate
// keys are refused). A version 1 snapshot is returned as version 2 with nothing
// new set.
func ParseSnapshot(raw string) (Snapshot, error) {
	var s Snapshot
	if err := agent.DecodeArgs(json.RawMessage(raw), &s); err != nil {
		return Snapshot{}, fmt.Errorf("the deploy's snapshot is not valid: %w", err)
	}
	if err := s.Validate(); err != nil {
		return Snapshot{}, fmt.Errorf("the deploy's snapshot is not valid: %w", err)
	}
	s.V = SnapshotVersion
	return s, nil
}

func imageIDShape(id string) bool {
	if len(id) != len("sha256:")+64 || id[:7] != "sha256:" {
		return false
	}
	for _, c := range id[7:] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// commitHex reports whether c is a full lowercase hex commit id.
func commitHex(c string) bool {
	if len(c) != 40 {
		return false
	}
	for i := 0; i < len(c); i++ {
		if !(c[i] >= '0' && c[i] <= '9' || c[i] >= 'a' && c[i] <= 'f') {
			return false
		}
	}
	return true
}

// noCommandsNote is what a plan of a move says of an app that has such commands.
const noCommandsNote = "the commands before and after a deploy do not run during a move or when going back: it is the same version on copied data"

// withoutCommands is the snapshot of a move and of a way back (plan 0046): the same version of
// the program on copied data. A command before it would write into volumes that are still to
// be filled, or change an outside database while the other app serves.
func (s *Snapshot) withoutCommands() { s.Before, s.After = nil, nil }
