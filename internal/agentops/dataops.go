package agentops

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// The ops of plan 0042: volume copies (served by volumecopy.go) and the database helpers
// (served by internal/localops). All are local-only until B7. Every args type has a Check, which
// its handler and the client both run; a handler still checks ownership with this install's id
// (policy.CheckDataVolumeName, the container's labels).

var dataOps = []string{
	agent.OpVolumeOut, agent.OpVolumeIn, agent.OpDBReady, agent.OpDBSetPassword, agent.OpDBScramSecret,
	agent.OpConvertStart, agent.OpConvertDump, agent.OpConvertLoad, agent.OpConvertEnd, agent.OpDBCheck,
	agent.OpVolumeVersion,
}

// Bounds of the ops' fields.
const (
	// MaxVolumeCopyS is the longest a copy runs: 6 hours.
	MaxVolumeCopyS = 6 * 3600
	maxEnv         = 8
	maxEnvEntry    = 4096
	maxArgv        = 64
	maxArg         = 4096
)

var (
	dataVolumeRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^sd-[0-9a-f]{8}-s([0-9]{1,18})-[a-z][a-z0-9-]{0,29}(\.[0-9a-f]{8})?$`)
	})
	dbUserRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`) })
	scramRe  = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^SCRAM-SHA-256\$[1-9][0-9]{0,6}:[A-Za-z0-9+/]{1,64}={0,2}\$[A-Za-z0-9+/]{43}=:[A-Za-z0-9+/]{43}=$`)
	})
	dbEngine = []string{"postgres", "mysql", "redis", "mongodb", "clickhouse"}
	// dataDirs is where each version of an engine's image keeps its data, so where its volume
	// is mounted. "" is every version. A test keeps this in step with databases.Versions.
	dataDirs = map[string]map[string]string{
		"postgres": {"17": "/var/lib/postgresql/data", "18": "/var/lib/postgresql"}, "mysql": {"8.4": "/var/lib/mysql", "9.7": "/var/lib/mysql"},
		"redis": {"7.4": "/data", "8.8": "/data"}, "mongodb": {"": "/data/db"}, "clickhouse": {"": "/var/lib/clickhouse"},
	}
)

var errArgs = errors.New("invalid arguments")

func checkService(n int64) error {
	if !policy.ValidObjectID(n) {
		return fmt.Errorf("%w: service must be a positive id", errArgs)
	}
	return nil
}

func checkDataVolume(service int64, name string) error {
	if err := checkService(service); err != nil {
		return err
	}
	if m := dataVolumeRe().FindStringSubmatch(name); m == nil || m[1] != strconv.FormatInt(service, 10) {
		return fmt.Errorf("%w: volume name", errArgs)
	}
	return nil
}

func checkEngine(e string) error {
	if !slices.Contains(dbEngine, e) {
		return fmt.Errorf("%w: engine", errArgs)
	}
	return nil
}

// DataDir is where the volume of an engine of this version is mounted. An op takes the
// version, never a path, so a caller cannot mount 17's data where 18 looks.
func DataDir(engine, version string) (string, bool) {
	if d, ok := dataDirs[engine][version]; ok {
		return d, true
	}
	d, ok := dataDirs[engine][""]
	return d, ok
}

func checkDataDir(engine, version string) error {
	if _, ok := DataDir(engine, version); !ok {
		return fmt.Errorf("%w: engine version", errArgs)
	}
	return nil
}

func checkImage(id string) error {
	if !imageIDRe().MatchString(id) {
		return fmt.Errorf("%w: image id", errArgs)
	}
	return nil
}

func checkContainer(id string) error {
	if !dockerapi.ValidFullID(id) {
		return fmt.Errorf("%w: container must be a full id", errArgs)
	}
	return nil
}

func checkEnv(env []string) error {
	if len(env) > maxEnv {
		return fmt.Errorf("%w: environment", errArgs)
	}
	for _, e := range env {
		if len(e) > maxEnvEntry || strings.IndexByte(e, '=') < 1 || strings.IndexByte(e, 0) >= 0 {
			return fmt.Errorf("%w: environment", errArgs)
		}
	}
	return nil
}

func checkArgv(argv []string) error {
	if len(argv) > maxArgv {
		return fmt.Errorf("%w: command", errArgs)
	}
	for _, a := range argv {
		if len(a) > maxArg || strings.IndexByte(a, 0) >= 0 {
			return fmt.Errorf("%w: command", errArgs)
		}
	}
	return nil
}

func checkObject(key, dataKey string) error {
	if !objectKeyRe().MatchString(key) || strings.Contains(key, "..") || strings.Contains(key, "//") {
		return fmt.Errorf("%w: object key", errArgs)
	}
	if k, err := base64.StdEncoding.DecodeString(dataKey); err != nil || len(k) != 32 {
		return fmt.Errorf("%w: data key", errArgs)
	}
	return nil
}

// maxHeld is how many containers one copy stops: as many as a service may have
// (deploy.MaxContainersPerService).
const maxHeld = 20

// VolumeOutArgs is the volume_out request. The agent sends the volume's tar in frames over the
// op's stream (FrameWriter), then the result line.
type VolumeOutArgs struct {
	Service int64  `json:"service"`
	Volume  string `json:"volume"`          // the Docker name
	Image   string `json:"image,omitempty"` // the helper's image when no empty one can be made
	// Hold is the live container the agent stops for the copy and starts again whatever
	// happens (the Stop choice); "" copies beside the running app.
	Hold string `json:"hold,omitempty"`
	// Also is the app's further containers, stopped and started again with Hold (plan 0043).
	Also  []string `json:"also,omitempty"`
	Grace int      `json:"grace,omitempty"`
	// Live is "Keep it running": a file that changes while it is read is padded or left out
	// and counted, instead of failing the copy.
	Live bool `json:"live,omitempty"`
	MaxS int  `json:"max_s"` // the longest the copy may take
}

// Check validates the request.
func (a VolumeOutArgs) Check() error {
	if err := checkDataVolume(a.Service, a.Volume); err != nil {
		return err
	}
	if a.Image != "" {
		if err := checkImage(a.Image); err != nil {
			return err
		}
	}
	if a.Hold != "" {
		if err := checkContainer(a.Hold); err != nil {
			return err
		}
	}
	if len(a.Also) > 0 && (a.Hold == "" || len(a.Also) >= maxHeld) {
		return fmt.Errorf("%w: containers to stop", errArgs)
	}
	for _, id := range a.Also {
		if err := checkContainer(id); err != nil {
			return err
		}
	}
	if a.Live && a.Hold != "" {
		return fmt.Errorf("%w: a copy beside the running app stops nothing", errArgs)
	}
	if a.Grace < 0 || a.Grace > MaxGraceS || a.MaxS < 1 || a.MaxS > MaxVolumeCopyS {
		return fmt.Errorf("%w: limits", errArgs)
	}
	return nil
}

// VolumeInArgs is the volume_in request. The hub sends the tar in frames after the request
// line; the volume must be one that was just made (VolumeCreateNew) and is still empty.
type VolumeInArgs struct {
	Service int64  `json:"service"`
	Volume  string `json:"volume"`
	Image   string `json:"image,omitempty"`
	// Bytes is what the files are expected to take, for the check of the free disk space.
	Bytes int64 `json:"bytes,omitempty"`
	// Entries is how many files, directories and links there are: each takes an inode and at
	// least a block.
	Entries int64 `json:"entries,omitempty"`
}

// Check validates the request.
func (a VolumeInArgs) Check() error {
	if err := checkDataVolume(a.Service, a.Volume); err != nil {
		return err
	}
	if a.Bytes < 0 || a.Bytes > MaxVolumeBytes {
		return fmt.Errorf("%w: bytes", errArgs)
	}
	if a.Entries < 0 || a.Entries > MaxVolumeEntries {
		return fmt.Errorf("%w: entries", errArgs)
	}
	if a.Image != "" {
		return checkImage(a.Image)
	}
	return nil
}

// VolumeStreamResult is the result of volume_out and volume_in.
type VolumeStreamResult struct {
	Entries    int64  `json:"entries"`
	Bytes      int64  `json:"bytes"`                 // logical bytes of the files
	Skipped    int64  `json:"skipped"`               // devices and sockets left out
	HoldMS     int64  `json:"hold_ms,omitempty"`     // how long the app was down (volume_out)
	TreeSHA256 string `json:"tree_sha256,omitempty"` // what was written (volume_in)
	// Changed is how many files of a live copy changed while they were read (padded or left
	// out), and the first of their names.
	Changed      int64    `json:"changed,omitempty"`
	ChangedNames []string `json:"changed_names,omitempty"`
}

// Valid reports whether every field is in range.
func (r VolumeStreamResult) Valid() bool {
	const maxHoldMS = 24 * 60 * 60 * 1000 // a day: far above the longest copy
	return r.Entries >= 0 && r.Entries <= MaxVolumeEntries && r.Bytes >= 0 && r.Bytes <= MaxVolumeBytes &&
		r.Skipped >= 0 && r.Skipped <= MaxVolumeEntries && r.HoldMS >= 0 && r.HoldMS <= maxHoldMS &&
		r.Changed >= 0 && r.Changed <= MaxVolumeEntries && len(r.ChangedNames) <= 5 &&
		!slices.ContainsFunc(r.ChangedNames, func(n string) bool { return len(n) > 130 }) &&
		(r.TreeSHA256 == "" || sha256Re().MatchString(r.TreeSHA256))
}

// DBReadyArgs asks once whether a database answers on its container's own network address.
type DBReadyArgs struct {
	Container string `json:"container"`
	Service   int64  `json:"service"`
	Engine    string `json:"engine"`
}

// Check validates the request.
func (a DBReadyArgs) Check() error {
	return errors.Join(checkContainer(a.Container), checkService(a.Service), checkEngine(a.Engine))
}

// DBReadyResult is the db_ready result.
type DBReadyResult struct {
	Ready  bool   `json:"ready"`
	Detail string `json:"detail,omitempty"`
	// Refused: the database answers and will not take the password; waiting does not help.
	Refused bool `json:"refused,omitempty"`
}

// DBSetPasswordArgs sets the passwords inside an old volume to today's variables before it goes
// on the network, in a helper without network. The new password is then tried over TCP, on
// 127.0.0.1, and a wrong one must be refused there. The postgres image trusts its socket and
// loopback (any password passes), so the helper's server starts with a hba_file of its own,
// written in the container and never in the volume: "local all all trust" and "host all all all
// scram-sha-256". MySQL checks the password on 127.0.0.1; MongoDB refuses a wrong one even
// without --auth; Redis and ClickHouse take the variable at every start.
type DBSetPasswordArgs struct {
	Deploy   int64            `json:"deploy"` // the switch's deploy: the helper's label
	Service  int64            `json:"service"`
	Volume   string           `json:"volume"`
	Image    string           `json:"image"`
	Version  string           `json:"version"` // databases.engine_version; the mount path is DataDir's
	Engine   string           `json:"engine"`
	MemoryMB int              `json:"memory_mb,omitempty"`
	Env      Hidden[[]string] `json:"env"` // secret
}

func (a DBSetPasswordArgs) wire() any {
	type plain DBSetPasswordArgs
	return struct {
		plain
		Env []string `json:"env"`
	}{plain(a), a.Env.Get()}
}

// Check validates the request.
func (a DBSetPasswordArgs) Check() error {
	if !policy.ValidObjectID(a.Deploy) || a.MemoryMB < 0 || len(a.Env.Get()) == 0 {
		return fmt.Errorf("%w: deploy, memory or environment", errArgs)
	}
	return errors.Join(checkDataVolume(a.Service, a.Volume), checkImage(a.Image), checkEngine(a.Engine), checkDataDir(a.Engine, a.Version), checkEnv(a.Env.Get()))
}

func (a DBSetPasswordArgs) String() string {
	return fmt.Sprintf("db_set_password{service %d, %s}", a.Service, a.Engine)
}
func (a DBSetPasswordArgs) GoString() string           { return a.String() }
func (a DBSetPasswordArgs) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, a.String()) }
func (a DBSetPasswordArgs) LogValue() slog.Value       { return slog.StringValue(a.String()) }

// DBScramSecretArgs reads the stored SCRAM secret of one Postgres user, for the pooler.
type DBScramSecretArgs struct {
	Container string `json:"container"`
	Service   int64  `json:"service"`
	User      string `json:"user"`
}

// Check validates the request.
func (a DBScramSecretArgs) Check() error {
	if !dbUserRe().MatchString(a.User) {
		return fmt.Errorf("%w: user", errArgs)
	}
	return errors.Join(checkContainer(a.Container), checkService(a.Service))
}

// SCRAMSecret is the db_scram_secret result. It stands for the password, so it prints and
// marshals as nothing; the handler answers with Reply.
type SCRAMSecret struct {
	Secret Hidden[string] `json:"secret"`
}

// Reply is what the op's handler sends.
func (s SCRAMSecret) Reply() any {
	return struct {
		Secret string `json:"secret"`
	}{s.Secret.Get()}
}

// DBCheckArgs signs in to a live database with the given password variables. It signs in over
// TCP to the container's own address on its network, as Docker reports it: never over the
// socket, 127.0.0.1, ::1 or localhost, which the postgres image trusts (any password passes).
// MySQL, MongoDB and Redis check the password everywhere, and the same way is used for them.
// Success is the engine's answer to a query, not the client's exit code (redis-cli exits 0
// when it is refused: only PONG counts).
type DBCheckArgs struct {
	Container string           `json:"container"`
	Service   int64            `json:"service"`
	Engine    string           `json:"engine"`
	Env       Hidden[[]string] `json:"env"` // secret: exec environment or stdin, never argv
}

// Check validates the request.
func (a DBCheckArgs) Check() error {
	if len(a.Env.Get()) == 0 {
		return fmt.Errorf("%w: environment", errArgs)
	}
	return errors.Join(checkContainer(a.Container), checkService(a.Service), checkEngine(a.Engine), checkEnv(a.Env.Get()))
}

func (a DBCheckArgs) wire() any {
	type plain DBCheckArgs
	return struct {
		plain
		Env []string `json:"env"`
	}{plain(a), a.Env.Get()}
}

// Bounds of the lists of a db_check result: all of them together fit a result line.
const (
	MaxCheckItems = 64
	MaxCheckName  = 128
)

// DBCheckResult is the db_check result: whether the database accepted the password, and, when it
// did, what an upgrade would not carry over and what a pooler must know. The lists hold names
// only: a handler never puts a value, a password or a hash in them (a setting's value can be a
// secret). The names come from the database, so they are untrusted text.
type DBCheckResult struct {
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
	// Besides the service's own database and user.
	Databases []string `json:"databases,omitempty"`
	Roles     []string `json:"roles,omitempty"`
	Grants    []string `json:"grants,omitempty"`
	Settings  []string `json:"settings,omitempty"` // changed by ALTER SYSTEM, ALTER DATABASE/ROLE or SET PERSIST
	Definers  []string `json:"definers,omitempty"` // views, routines, triggers and events of another definer
	// Blockers are Postgres roles without all rights that own something: they stop an upgrade.
	Blockers []string `json:"blockers,omitempty"`
	// SecurityDefiners are the service user's own functions that run with their owner's rights.
	SecurityDefiners []string `json:"security_definers,omitempty"`
	// NoLoad and NoRun are MySQL's own objects that use MD5(), SHA1() or SHA(), which the next
	// version does not have: the first cannot be loaded into it, the second load and then fail.
	NoLoad []string `json:"no_load,omitempty"`
	NoRun  []string `json:"no_run,omitempty"`
	// Truncated says a list had more than MaxCheckItems entries: what is shown is not all.
	Truncated      bool `json:"truncated,omitempty"`
	MaxConnections int  `json:"max_connections,omitempty"` // Postgres
}

// clean cuts the lists to their bounds and cleans the names.
func (r *DBCheckResult) clean() {
	r.Detail = agent.CleanText(r.Detail, agent.MaxDetailText)
	for _, l := range []*[]string{&r.Databases, &r.Roles, &r.Grants, &r.Settings, &r.Definers, &r.Blockers, &r.SecurityDefiners, &r.NoLoad, &r.NoRun} {
		if len(*l) > MaxCheckItems {
			*l, r.Truncated = (*l)[:MaxCheckItems], true
		}
		for i, n := range *l {
			(*l)[i] = agent.CleanText(n, MaxCheckName)
		}
	}
}

// ConvertStartArgs starts a database helper without network on one volume: the old image on the
// old volume, or (New) the new image on a new, empty one.
type ConvertStartArgs struct {
	Deploy   int64            `json:"deploy"`
	Service  int64            `json:"service"`
	Volume   string           `json:"volume"`
	Image    string           `json:"image"`
	Version  string           `json:"version"` // databases.engine_version; the mount path is DataDir's
	Engine   string           `json:"engine"`
	Command  Hidden[[]string] `json:"command,omitzero"` // secret: Redis takes its password here
	Env      Hidden[[]string] `json:"env,omitzero"`     // secret
	MemoryMB int              `json:"memory_mb,omitempty"`
	New      bool             `json:"new,omitempty"`
}

func (a ConvertStartArgs) wire() any {
	type plain ConvertStartArgs
	return struct {
		plain
		Command []string `json:"command,omitempty"`
		Env     []string `json:"env,omitempty"`
	}{plain(a), a.Command.Get(), a.Env.Get()}
}

// Check validates the request.
func (a ConvertStartArgs) Check() error {
	if !policy.ValidObjectID(a.Deploy) || a.MemoryMB < 0 {
		return fmt.Errorf("%w: deploy or memory", errArgs)
	}
	return errors.Join(checkDataVolume(a.Service, a.Volume), checkImage(a.Image), checkEngine(a.Engine), checkDataDir(a.Engine, a.Version), checkEnv(a.Env.Get()), checkArgv(a.Command.Get()))
}

func (a ConvertStartArgs) String() string {
	return fmt.Sprintf("convert_start{deploy %d, service %d, %s}", a.Deploy, a.Service, a.Engine)
}
func (a ConvertStartArgs) GoString() string           { return a.String() }
func (a ConvertStartArgs) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, a.String()) }
func (a ConvertStartArgs) LogValue() slog.Value       { return slog.StringValue(a.String()) }

// ConvertStartResult is the helper's full container id.
type ConvertStartResult struct {
	Container string `json:"container"`
}

// ConvertDumpArgs dumps the old helper's database into the target as the pre_upgrade backup and
// reads it back.
type ConvertDumpArgs struct {
	Deploy  int64            `json:"deploy"`
	Service int64            `json:"service"`
	Target  TargetArgs       `json:"target"`
	Key     string           `json:"key"`
	DataKey Hidden[string]   `json:"data_key"`    // secret
	Wrapped string           `json:"wrapped_key"` // the data key sealed by the master key
	Dump    Hidden[DumpSpec] `json:"dump"`        // its environment is secret
	// Estimate sizes the parts of an S3 upload.
	Estimate int64 `json:"estimate,omitempty"`
}

func (a ConvertDumpArgs) wire() any {
	type plain ConvertDumpArgs
	return struct {
		plain
		Target  any      `json:"target"`
		DataKey string   `json:"data_key"`
		Dump    DumpSpec `json:"dump"`
	}{plain(a), a.Target.wire(), a.DataKey.Get(), a.Dump.Get()}
}

// Check validates the request.
func (a ConvertDumpArgs) Check() error {
	if !policy.ValidObjectID(a.Deploy) || a.Wrapped == "" || len(a.Wrapped) > 1024 || a.Estimate < 0 {
		return fmt.Errorf("%w: deploy or wrapped key", errArgs)
	}
	return errors.Join(checkService(a.Service), a.Target.Check(), checkObject(a.Key, a.DataKey.Get()), checkDump(a.Dump.Get()))
}

func checkDump(d DumpSpec) error {
	return errors.Join(checkEngine(d.Engine), checkEnv(d.Env), checkArgv(d.Cmd))
}

func (a ConvertDumpArgs) String() string {
	return fmt.Sprintf("convert_dump{deploy %d, service %d, %s}", a.Deploy, a.Service, a.Target)
}
func (a ConvertDumpArgs) GoString() string           { return a.String() }
func (a ConvertDumpArgs) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, a.String()) }
func (a ConvertDumpArgs) LogValue() slog.Value       { return slog.StringValue(a.String()) }

// ConvertLoadArgs loads that verified copy into the new helper.
type ConvertLoadArgs struct {
	Deploy     int64            `json:"deploy"`
	Service    int64            `json:"service"`
	Target     TargetArgs       `json:"target"`
	Key        string           `json:"key"`
	DataKey    Hidden[string]   `json:"data_key"` // secret
	DumpBytes  int64            `json:"dump_bytes"`
	DumpSHA256 string           `json:"dump_sha256"`
	RawBytes   int64            `json:"raw_bytes"`
	Dump       Hidden[DumpSpec] `json:"dump"`
}

func (a ConvertLoadArgs) wire() any {
	type plain ConvertLoadArgs
	return struct {
		plain
		Target  any      `json:"target"`
		DataKey string   `json:"data_key"`
		Dump    DumpSpec `json:"dump"`
	}{plain(a), a.Target.wire(), a.DataKey.Get(), a.Dump.Get()}
}

// Check validates the request.
func (a ConvertLoadArgs) Check() error {
	if !policy.ValidObjectID(a.Deploy) || a.DumpBytes < 1 || a.RawBytes < 0 || !sha256Re().MatchString(a.DumpSHA256) {
		return fmt.Errorf("%w: deploy or what the upload recorded", errArgs)
	}
	return errors.Join(checkService(a.Service), a.Target.Check(), checkObject(a.Key, a.DataKey.Get()), checkDump(a.Dump.Get()))
}

func (a ConvertLoadArgs) String() string {
	return fmt.Sprintf("convert_load{deploy %d, service %d, %s}", a.Deploy, a.Service, a.Target)
}
func (a ConvertLoadArgs) GoString() string           { return a.String() }
func (a ConvertLoadArgs) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, a.String()) }
func (a ConvertLoadArgs) LogValue() slog.Value       { return slog.StringValue(a.String()) }

// Comparison is what a helper read from its database: the two sides must be equal. SHA256 is over
// the engine's own list (table names with their rows, and so on), so no name leaves the agent.
type Comparison struct {
	SHA256 string `json:"sha256"`
	Items  int64  `json:"items"`
	Rows   int64  `json:"rows"`
}

func (c Comparison) valid() bool {
	return sha256Re().MatchString(c.SHA256) && c.Items >= 0 && c.Rows >= 0
}

// ConvertDumpResult is the convert_dump result.
type ConvertDumpResult struct {
	Backup  BackupResult `json:"backup"`
	Compare Comparison   `json:"compare"`
}

// ConvertLoadResult is the convert_load result.
type ConvertLoadResult struct {
	Compare Comparison `json:"compare"`
}

// ConvertEndArgs stops cleanly and removes the helpers of a service; Deploy 0 removes all of
// them (before anything is started on a volume).
type ConvertEndArgs struct {
	Service int64 `json:"service"`
	Deploy  int64 `json:"deploy,omitempty"`
}

// Check validates the request.
func (a ConvertEndArgs) Check() error {
	if a.Deploy < 0 {
		return fmt.Errorf("%w: deploy", errArgs)
	}
	return checkService(a.Service)
}

// ConvertEndResult is how many helpers were removed. A reply means none is left.
type ConvertEndResult struct {
	Removed int `json:"removed"`
}

// DBReady runs db_ready.
func (c *Client) DBReady(ctx context.Context, a DBReadyArgs) (DBReadyResult, error) {
	var r DBReadyResult
	if err := a.Check(); err != nil {
		return r, err
	}
	err := c.call(ctx, agent.OpDBReady, a, &r, nil)
	r.Detail = agent.CleanText(r.Detail, agent.MaxDetailText)
	return r, err
}

// DBSetPasswordResult: ReaderKept, the explorer's account in the volume could not be removed
// and can no longer sign in (plan 0047).
type DBSetPasswordResult struct {
	ReaderKept bool `json:"reader_kept"`
}

// DBSetPassword runs db_set_password.
func (c *Client) DBSetPassword(ctx context.Context, a DBSetPasswordArgs) (DBSetPasswordResult, error) {
	var r DBSetPasswordResult
	if err := a.Check(); err != nil {
		return r, err
	}
	err := c.call(ctx, agent.OpDBSetPassword, a, &r, nil)
	return r, err
}

// DBCheck runs db_check.
func (c *Client) DBCheck(ctx context.Context, a DBCheckArgs) (DBCheckResult, error) {
	var r DBCheckResult
	if err := a.Check(); err != nil {
		return r, err
	}
	if err := c.call(ctx, agent.OpDBCheck, a, &r, nil); err != nil {
		return DBCheckResult{}, err
	}
	if r.MaxConnections < 0 || r.MaxConnections > 1<<20 {
		return DBCheckResult{}, bad(agent.OpDBCheck, "max_connections")
	}
	r.clean()
	return r, nil
}

// DBScramSecret runs db_scram_secret.
func (c *Client) DBScramSecret(ctx context.Context, a DBScramSecretArgs) (SCRAMSecret, error) {
	var r SCRAMSecret
	if err := a.Check(); err != nil {
		return r, err
	}
	if err := c.call(ctx, agent.OpDBScramSecret, a, &r, nil); err != nil {
		return SCRAMSecret{}, err
	}
	if v := r.Secret.Get(); len(v) > 256 || !scramRe().MatchString(v) {
		return SCRAMSecret{}, bad(agent.OpDBScramSecret, "secret")
	}
	return r, nil
}

// ConvertStart runs convert_start.
func (c *Client) ConvertStart(ctx context.Context, a ConvertStartArgs) (ConvertStartResult, error) {
	var r ConvertStartResult
	if err := a.Check(); err != nil {
		return r, err
	}
	if err := c.call(ctx, agent.OpConvertStart, a, &r, nil); err != nil {
		return ConvertStartResult{}, err
	}
	if !okID(r.Container) {
		return ConvertStartResult{}, bad(agent.OpConvertStart, "container id")
	}
	return r, nil
}

// ConvertDump runs convert_dump.
func (c *Client) ConvertDump(ctx context.Context, a ConvertDumpArgs) (ConvertDumpResult, error) {
	var r ConvertDumpResult
	if err := a.Check(); err != nil {
		return r, err
	}
	if err := c.call(ctx, agent.OpConvertDump, a, &r, nil); err != nil {
		return ConvertDumpResult{}, err
	}
	if !r.Compare.valid() || r.Backup.DumpBytes < 1 || !sha256Re().MatchString(r.Backup.DumpSHA256) {
		return ConvertDumpResult{}, bad(agent.OpConvertDump, "result")
	}
	return r, nil
}

// ConvertLoad runs convert_load.
func (c *Client) ConvertLoad(ctx context.Context, a ConvertLoadArgs) (ConvertLoadResult, error) {
	var r ConvertLoadResult
	if err := a.Check(); err != nil {
		return r, err
	}
	if err := c.call(ctx, agent.OpConvertLoad, a, &r, nil); err != nil {
		return ConvertLoadResult{}, err
	}
	if !r.Compare.valid() {
		return ConvertLoadResult{}, bad(agent.OpConvertLoad, "result")
	}
	return r, nil
}

// ConvertEnd runs convert_end.
func (c *Client) ConvertEnd(ctx context.Context, a ConvertEndArgs) (ConvertEndResult, error) {
	var r ConvertEndResult
	if err := a.Check(); err != nil {
		return r, err
	}
	err := c.call(ctx, agent.OpConvertEnd, a, &r, nil)
	return r, err
}

// VolumeVersionArgs reads which version of its engine a database volume holds, from the files in
// it. Image makes the container that is read through, which is never started.
type VolumeVersionArgs struct {
	Service int64  `json:"service"`
	Volume  string `json:"volume"`
	Image   string `json:"image"`
	Engine  string `json:"engine"`
	Version string `json:"version"` // the recorded one, for the mount path
}

// Check validates the request.
func (a VolumeVersionArgs) Check() error {
	return errors.Join(checkDataVolume(a.Service, a.Volume), checkImage(a.Image), checkEngine(a.Engine), checkDataDir(a.Engine, a.Version))
}

// VolumeVersionResult is the version as the files say it ("17", "8.4.6"), "" when they do not.
type VolumeVersionResult struct {
	Version string `json:"version"`
}

// VolumeVersion runs volume_version.
func (c *Client) VolumeVersion(ctx context.Context, a VolumeVersionArgs) (VolumeVersionResult, error) {
	var r VolumeVersionResult
	if err := a.Check(); err != nil {
		return r, err
	}
	if err := c.call(ctx, agent.OpVolumeVersion, a, &r, nil); err != nil {
		return VolumeVersionResult{}, err
	}
	r.Version = agent.CleanText(r.Version, 32)
	return r, nil
}
