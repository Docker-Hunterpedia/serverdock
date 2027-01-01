// Package actions is the typed action registry: every operation the control
// plane performs is a registered Def with a risk tier, a scope, a validated
// input type and an audit trail. M1 has no HTTP exposure; M2 adds routes and
// the JSON Schema reflector on top of this.
package actions

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"regexp"
	"runtime/debug"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
)

// MaxInputBytes bounds an action's raw input.
const MaxInputBytes = 64 << 10

// Risk is an action's tier.
type Risk int

// Risk tiers.
const (
	RiskRead Risk = iota + 1
	RiskMutate
	RiskDestructive
)

func (r Risk) String() string {
	switch r {
	case RiskRead:
		return "read"
	case RiskMutate:
		return "mutate"
	case RiskDestructive:
		return "destructive"
	}
	return "invalid"
}

// Scope is a token or user scope; a higher scope includes the lower ones.
type Scope int

// Scopes.
const (
	ScopeRead Scope = iota + 1
	ScopeWrite
	ScopeAdmin
)

// Validator is an action input that can check itself.
type Validator interface{ Validate() error }

// Plan is what a dry run reports.
type Plan struct {
	Summary string   `json:"summary"`
	Steps   []string `json:"steps,omitempty"`
}

// Call is what Execute and DryRun learn about the invocation.
type Call struct {
	Actor     Actor
	RequestID string
}

// Def declares one action. Register checks it and panics on a bad one, so a
// mistake fails at startup (and in the test that registers every built-in).
type Def[In Validator, Out any] struct {
	Name, Summary string
	Risk          Risk
	Scope         Scope // must fit Risk
	// Sensitive actions are audited intent-first and need a user session, whose sign-in
	// included two-factor; tokens, MCP and webhooks are denied. Secret reveals are Sensitive reads.
	Sensitive bool
	// AuditRead makes a read leave an audit trail without the Sensitive rules:
	// an intent row is written before the read runs and an outcome row after.
	// If the intent row cannot be written, the read does not run and returns no
	// data (audit.ErrAuditUnavailable). There is no 2FA check and tokens keep
	// their scope; use Sensitive for that. Register panics unless Risk is Read.
	AuditRead bool
	// SessionOnly actions refuse every actor except a user session (token, auth
	// and user management).
	SessionOnly bool
	// MergeAudit writes no rows when the log already holds a successful row for the same
	// actor, action and target in the last MergeWindow (plan 0051 D12): for a change that
	// is repeated many times in a row and changes layout only. pinned.go must name it.
	MergeAudit bool
	// RecentCode marks an action that changes how a person signs in, who administers, or who can read the server's keys (ADR 0052): the
	// session must have given a two-factor code in the last few minutes. Only pinned.go
	// may name such an action.
	RecentCode bool
	// OwnCode marks a destructive or sensitive action that takes a one-time code in its input and
	// checks and uses it up itself (plan 0047): the session's recent code is not
	// asked for, so that one who shares the session cannot use the owner's. Only
	// pinned.go may name such an action; Execute must refuse without a good code.
	OwnCode bool
	// System, when non-empty, lets the SystemInvoker run a mutate or destructive
	// action unattended; the text is the written reason. A destructive action
	// with a System reason must be listed in docs/security-unattended.md "Unattended
	// destructive actions" (a test checks).
	System string
	// RemovesAccess marks an action that only takes access away (revoke a session or
	// a token). It always runs: if its audit intent cannot be written it still
	// executes, and the result comes back with audit.ErrAuditOutcome (the caller
	// reports audit: "unrecorded"). Refusing to revoke because the log is down
	// would be worse than a gap in the log.
	RemovesAccess bool
	// ConsoleOnly actions are denied to every actor except the SystemInvoker
	// running them as the system actor via Invoke: `serverdock admin reset` (the
	// operator at the console, as the data owner, with the server stopped) and the
	// reconciler's own actions (plan 0004). A ConsoleOnly action is not an HTTP
	// action at all: REST answers 404 for it and OpenAPI omits it. Register panics
	// if ConsoleOnly is set without a System reason.
	ConsoleOnly bool
	// JobOnly actions (jobs.run_deploy and the like) can be invoked only by the
	// job runner, through SystemInvoker.InvokeAs for the actor that queued the job:
	// every other call is denied (REST, API tokens, MCP, the UI, and the
	// SystemInvoker's own Invoke). REST answers 404 and OpenAPI omits them. Their
	// policy is the queuing actor's: scope, token and two-factor rules apply at run
	// time. Register panics if JobOnly is combined with a System reason (a job
	// never runs as the system actor), or with ConsoleOnly.
	JobOnly bool
	// WebhookAllowed lets a webhook actor run a mutate action on its bound target.
	WebhookAllowed bool
	// WebhookOnly actions are for a webhook actor bound to the target and nobody else
	// (plan 0045). They are no HTTP action: REST answers 404 and OpenAPI omits them.
	// Register panics unless WebhookAllowed is set too.
	WebhookOnly bool
	Target      func(In) string
	// AuditTarget, if set, is what the audit rows name instead of Target, where Target is only
	// what the person types to confirm.
	AuditTarget func(In) string
	// AuditExtra, if set, adds public facts derived from the input to the recorded
	// arguments (plan 0006: an uploaded certificate's SHA-256, issuer and SANs, while the
	// chain and the key are sd:"secret" and never recorded). It must return nothing
	// secret; it runs once, before the intent row.
	AuditExtra func(In) map[string]any
	// AuditActor, if set, adds public facts about the actor (the request's Host) to the
	// recorded arguments of the intent row. It must return nothing secret.
	AuditActor func(Actor) map[string]any
	DryRun     func(context.Context, Call, In) (Plan, error)
	// Unchanged, if set, is asked after the policy allowed the call: when it reports true,
	// Execute would change nothing, so its answer is the result and no audit row is written
	// (plan 0047: push.confirm on every page load). It must change nothing itself. Only a
	// mutate action that is not Sensitive, AuditRead or RemovesAccess may have it, and it
	// skips the guards of SetGuard.
	Unchanged func(context.Context, Call, In) (Out, bool)
	Execute   func(context.Context, Call, In) (Out, error)
}

// Errors returned by Invoke.
var (
	ErrUnknownAction = errors.New("actions: unknown action")
	ErrInvalidInput  = errors.New("actions: invalid input")
	ErrDenied        = errors.New("actions: denied")
	ErrNoDryRun      = errors.New("actions: this action has no dry run")
)

// DeniedError says why the policy refused (the reason is safe to show the actor).
type DeniedError struct {
	Reason string
	// Code is a machine-readable cause the HTTP layer can act on: "mfa_required"
	// (a two-factor code is needed: the SPA asks for one and retries), "confirm"
	// (the exact target must be confirmed), or "" for any other refusal.
	Code string
}

func (e *DeniedError) Error() string   { return "actions: denied: " + e.Reason }
func (e *DeniedError) Is(t error) bool { return t == ErrDenied }

func denied(format string, a ...any) error { return &DeniedError{Reason: fmt.Sprintf(format, a...)} }

// Options are the per-call inputs an actor controls.
type Options struct {
	DryRun bool
	// Confirm must equal the target for a destructive action run by a user.
	Confirm string
	// RequestID correlates audit rows; generated when empty.
	RequestID string
}

// Result of an invocation.
type Result struct {
	Out  any   // the action's output (nil for a dry run)
	Plan *Plan // set for a dry run
	// Audited is true when intent/outcome rows were written.
	Audited bool
	// AuditIntentID is the id of the intent row of this invocation (0 when none was written).
	AuditIntentID int64
	// AuditOutcomeRecorded is false when the action succeeded but its outcome
	// row could not be written (the error is then audit.ErrAuditOutcome).
	AuditOutcomeRecorded bool
}

// Sink is the audit trail the registry writes to.
type Sink interface {
	audit.Appender
	Denied(ctx context.Context, e audit.Entry) (bool, error)
}

type prepared struct {
	target string
	// auditTarget is target unless the action names another.
	auditTarget string
	input       any // the decoded input
	args        string
	rd          *redact.Redactor
	exec        func(context.Context, Call) (any, error)
	dry         func(context.Context, Call) (Plan, error) // nil when the action has none
	unchanged   func(context.Context, Call) (any, bool)   // nil when the action has none
}

type action struct {
	name, summary string
	risk          Risk
	scope         Scope
	sensitive     bool
	auditRead     bool
	sessionOnly   bool
	mergeAudit    bool
	ownCode       bool
	recentCode    bool
	consoleOnly   bool
	jobOnly       bool
	removesAccess bool
	system        string
	webhookOK     bool
	webhookOnly   bool
	hasUnchanged  bool
	inType        reflect.Type
	outType       reflect.Type
	auditActor    func(Actor) map[string]any
	prepare       func(raw []byte) (*prepared, error)
}

// Registry holds the actions.
type Registry struct {
	sink Sink
	log  *slog.Logger
	now  func() time.Time

	mu      sync.RWMutex
	actions map[string]*action

	sysMu    sync.Mutex
	sysTaken bool

	// writesClosed, when set and true, refuses every action that is not a read, for
	// every caller (the system invoker included): the M7b update closes writes before
	// it takes its rollback snapshot (plan 0010 D6).
	writesClosed atomic.Pointer[func() bool]

	// guard, when set, can refuse any action that is not a read, after the policy allowed it
	// and before it runs.
	guard atomic.Pointer[Guard]

	// uploadLimit holds a one-app upload token to its app (upload.go).
	uploadLimit atomic.Pointer[UploadLimit]
}

// Guard refuses an action for what it would change: in is the action's decoded input. Its error
// is the action's.
type Guard func(ctx context.Context, name string, in any) error

// SetGuard adds a guard, asked after the ones added before it. It must be cheap: it sees
// every action that is not a read.
func (r *Registry) SetGuard(g Guard) {
	if old := r.guard.Load(); old != nil {
		first, next := *old, g
		g = func(ctx context.Context, name string, in any) error {
			if err := first(ctx, name, in); err != nil {
				return err
			}
			return next(ctx, name, in)
		}
	}
	r.guard.Store(&g)
}

// Guarded asks the guards what they are asked before the action name runs with in: for a way
// in that runs another action's steps without that action.
func (r *Registry) Guarded(ctx context.Context, name string, in any) error {
	if g := r.guard.Load(); g != nil {
		return (*g)(ctx, name, in)
	}
	return nil
}

// ErrWritesClosed is the message of an action refused while writes are closed.
const ErrWritesClosed = "ServerDock is updating itself, so changes are refused until it has restarted. Try again in a minute."

// SetWriteGate installs the check that closes writes (M7b). closed is called on every
// non-read invocation and must be cheap.
func (r *Registry) SetWriteGate(closed func() bool) { r.writesClosed.Store(&closed) }

func (r *Registry) writesAreClosed() bool {
	f := r.writesClosed.Load()
	return f != nil && (*f)()
}

// Option configures New.
type Option func(*Registry)

// WithClock injects the clock (tests).
func WithClock(now func() time.Time) Option { return func(r *Registry) { r.now = now } }

// New returns an empty registry writing to sink.
func New(sink Sink, log *slog.Logger, opts ...Option) *Registry {
	if sink == nil {
		panic("actions: New needs an audit sink")
	}
	r := &Registry{sink: sink, log: log, now: time.Now, actions: map[string]*action{}}
	for _, o := range opts {
		o(r)
	}
	return r
}

var nameRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)
})

// Register adds d. It panics when the definition breaks a rule:
//   - the scope does not fit the risk (Read: any scope; Mutate: write or
//     higher; Destructive or Sensitive: admin);
//   - In has a free-form field (map, any/interface, json.RawMessage) without
//     the tag sd:"secret" (redacted) or sd:"audit" (explicitly safe to record);
//   - the name is malformed or taken, or required functions are missing.
func Register[In Validator, Out any](r *Registry, d Def[In, Out]) {
	// Every action has its own In/Out pair, so whatever this body holds is compiled
	// once per action (a few hundred times). It only hands the definition to
	// register, which reads it by reflection and is compiled once.
	register(r, eraseDef(reflect.ValueOf(&d).Elem(), reflect.TypeFor[In](), reflect.TypeFor[Out]()))
}

// eraseDef reads a Def[In, Out] (v) into an erased definition. The function fields
// are called by reflection: an action runs at most a few times a second, so the
// cost of reflect.Value.Call does not matter.
func eraseDef(v reflect.Value, inType, outType reflect.Type) *erased {
	f := func(name string) reflect.Value { return v.FieldByName(name) }
	e := &erased{
		name: f("Name").String(), summary: f("Summary").String(), risk: Risk(f("Risk").Int()), scope: Scope(f("Scope").Int()),
		sensitive: f("Sensitive").Bool(), auditRead: f("AuditRead").Bool(), sessionOnly: f("SessionOnly").Bool(), ownCode: f("OwnCode").Bool(), mergeAudit: f("MergeAudit").Bool(), recentCode: f("RecentCode").Bool(),
		system: f("System").String(), removesAccess: f("RemovesAccess").Bool(), consoleOnly: f("ConsoleOnly").Bool(),
		jobOnly: f("JobOnly").Bool(), webhookOK: f("WebhookAllowed").Bool(), webhookOnly: f("WebhookOnly").Bool(), inType: inType, outType: outType,
	}
	e.auditActor, _ = f("AuditActor").Interface().(func(Actor) map[string]any)
	e.decode = func(raw []byte) (Validator, error) {
		p := reflect.New(inType)
		err := decodeStrict(raw, p.Interface())
		return p.Elem().Interface().(Validator), err
	}
	ctxErr := func(out []reflect.Value) error {
		err, _ := out[len(out)-1].Interface().(error)
		return err
	}
	if fn := f("Execute"); !fn.IsNil() {
		e.execute = func(ctx context.Context, c Call, in Validator) (any, error) {
			out := fn.Call([]reflect.Value{reflect.ValueOf(ctx), reflect.ValueOf(c), reflect.ValueOf(in)})
			return out[0].Interface(), ctxErr(out)
		}
	}
	if fn := f("Unchanged"); !fn.IsNil() {
		e.unchanged = func(ctx context.Context, c Call, in Validator) (any, bool) {
			out := fn.Call([]reflect.Value{reflect.ValueOf(ctx), reflect.ValueOf(c), reflect.ValueOf(in)})
			return out[0].Interface(), out[1].Bool()
		}
	}
	if fn := f("DryRun"); !fn.IsNil() {
		e.dryRun = func(ctx context.Context, c Call, in Validator) (Plan, error) {
			out := fn.Call([]reflect.Value{reflect.ValueOf(ctx), reflect.ValueOf(c), reflect.ValueOf(in)})
			return out[0].Interface().(Plan), ctxErr(out)
		}
	}
	if fn := f("Target"); !fn.IsNil() {
		e.target = func(in Validator) string { return fn.Call([]reflect.Value{reflect.ValueOf(in)})[0].String() }
	}
	if fn := f("AuditTarget"); !fn.IsNil() {
		e.auditTarget = func(in Validator) string { return fn.Call([]reflect.Value{reflect.ValueOf(in)})[0].String() }
	}
	if fn := f("AuditExtra"); !fn.IsNil() {
		e.auditExtra = func(in Validator) map[string]any {
			m, _ := fn.Call([]reflect.Value{reflect.ValueOf(in)})[0].Interface().(map[string]any)
			return m
		}
	}
	return e
}

// erased is a Def with its input and output types replaced by interfaces.
type erased struct {
	name, summary string
	risk          Risk
	scope         Scope
	sensitive     bool
	auditRead     bool
	sessionOnly   bool
	mergeAudit    bool
	ownCode       bool
	recentCode    bool
	system        string
	removesAccess bool
	consoleOnly   bool
	jobOnly       bool
	webhookOK     bool
	webhookOnly   bool
	auditActor    func(Actor) map[string]any
	inType        reflect.Type
	outType       reflect.Type
	decode        func([]byte) (Validator, error)
	execute       func(context.Context, Call, Validator) (any, error)
	dryRun        func(context.Context, Call, Validator) (Plan, error)
	unchanged     func(context.Context, Call, Validator) (any, bool)
	target        func(Validator) string
	auditTarget   func(Validator) string
	auditExtra    func(Validator) map[string]any
}

func register(r *Registry, d *erased) {
	inType := d.inType
	mustf := func(format string, a ...any) {
		panic(fmt.Sprintf("actions: Register(%q): %s", d.name, fmt.Sprintf(format, a...)))
	}
	switch {
	case !nameRe().MatchString(d.name):
		mustf("name must look like area.verb")
	case d.summary == "":
		mustf("Summary is required")
	case d.execute == nil:
		mustf("Execute is required")
	case d.unchanged != nil && (d.risk != RiskMutate || d.sensitive || d.auditRead || d.removesAccess):
		mustf("Unchanged leaves no audit row: it is for a mutate action that is not Sensitive, AuditRead or RemovesAccess")
	case d.auditRead && d.risk != RiskRead:
		mustf("AuditRead is for read actions (a mutate or destructive action is always audited)")
	case d.removesAccess && d.risk == RiskRead:
		mustf("RemovesAccess is for mutate or destructive actions")
	case d.consoleOnly && d.system == "":
		mustf("a ConsoleOnly action needs a System reason (the SystemInvoker is the only actor that may run it)")
	case d.jobOnly && d.system != "":
		mustf("a JobOnly action cannot have a System reason (a job runs as the actor that queued it, never as the system)")
	case d.jobOnly && d.consoleOnly:
		mustf("JobOnly and ConsoleOnly exclude each other")
	case d.webhookOnly && (!d.webhookOK || d.consoleOnly || d.jobOnly || d.system != ""):
		mustf("WebhookOnly needs WebhookAllowed and excludes ConsoleOnly, JobOnly and a System reason")
	}
	want, isPinned := pinnedOf(d.name)
	if isPinned && (pinned{risk: d.risk, scope: d.scope, sensitive: d.sensitive, sessionOnly: d.sessionOnly, auditRead: d.auditRead, ownCode: d.ownCode, recentCode: d.recentCode, mergeAudit: d.mergeAudit}) != want {
		mustf("its risk, scope, sensitivity, session-only, audit, own code and recent code are pinned (pinned.go)")
	}
	if d.mergeAudit && !want.mergeAudit {
		mustf("only an action that pinned.go names may merge its audit rows")
	}
	if d.ownCode && !want.ownCode {
		mustf("only an action that pinned.go names may take a code of its own")
	}
	if d.recentCode && !want.recentCode {
		mustf("only an action that pinned.go names may ask for a recent code")
	}
	switch d.risk {
	case RiskRead:
	case RiskMutate:
		if d.scope < ScopeWrite {
			mustf("a mutate action needs write scope or higher")
		}
	case RiskDestructive:
		if d.scope < ScopeAdmin {
			mustf("a destructive action needs admin scope")
		}
	default:
		mustf("Risk is required")
	}
	if d.scope < ScopeRead || d.scope > ScopeAdmin {
		mustf("Scope is required")
	}
	if d.sensitive && d.scope < ScopeAdmin {
		mustf("a sensitive action needs admin scope")
	}
	if (d.risk != RiskRead || d.sensitive || d.webhookOK) && d.target == nil {
		mustf("Target is required (audit rows, confirmation and webhook binding use it)")
	}
	if d.webhookOK && (d.risk != RiskMutate || d.sensitive || d.sessionOnly) {
		mustf("WebhookAllowed is only for non-sensitive mutate actions that are not SessionOnly")
	}
	if err := checkFreeForm(inType, ""); err != nil {
		mustf("%v", err)
	}
	if err := checkMarshalerSecrets(inType, map[reflect.Type]bool{}); err != nil {
		mustf("%v", err)
	}

	a := &action{name: d.name, summary: d.summary, risk: d.risk, scope: d.scope, sensitive: d.sensitive, auditRead: d.auditRead,
		sessionOnly: d.sessionOnly, ownCode: d.ownCode, mergeAudit: d.mergeAudit, recentCode: d.recentCode, consoleOnly: d.consoleOnly, jobOnly: d.jobOnly, removesAccess: d.removesAccess, system: d.system, webhookOK: d.webhookOK, webhookOnly: d.webhookOnly, hasUnchanged: d.unchanged != nil, inType: inType, outType: d.outType, auditActor: d.auditActor}
	a.prepare = func(raw []byte) (*prepared, error) {
		in, err := d.decode(raw)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
		}
		if inType.Kind() == reflect.Pointer && reflect.ValueOf(in).IsNil() {
			return nil, fmt.Errorf("%w: input is required", ErrInvalidInput)
		}
		if err := in.Validate(); err != nil {
			// A Validate that echoes a field (a password in a message) must not leak it
			// into the error the caller sees or the denial row: redact before wrapping.
			return nil, fmt.Errorf("%w: %s", ErrInvalidInput, redact.ForInput(in).Err(err))
		}
		args, err := redact.ArgsJSON(in)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
		}
		if d.auditExtra != nil {
			if extra := d.auditExtra(in); len(extra) > 0 {
				var m map[string]any
				if json.Unmarshal([]byte(args), &m) == nil && m != nil {
					for k, v := range extra {
						m[k] = v
					}
					if b, merr := json.Marshal(m); merr == nil {
						args = string(b)
					}
				}
			}
		}
		p := &prepared{input: in, args: args, rd: redact.ForInput(in)}
		if d.target != nil {
			p.target = d.target(in)
			p.auditTarget = p.target
		}
		if d.auditTarget != nil {
			p.auditTarget = d.auditTarget(in)
		}
		p.exec = func(ctx context.Context, c Call) (any, error) { return d.execute(ctx, c, in) }
		if d.unchanged != nil {
			p.unchanged = func(ctx context.Context, c Call) (any, bool) { return d.unchanged(ctx, c, in) }
		}
		if d.dryRun != nil {
			p.dry = func(ctx context.Context, c Call) (Plan, error) { return d.dryRun(ctx, c, in) }
		}
		return p, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.actions[d.name]; dup {
		mustf("already registered")
	}
	r.actions[d.name] = a
}

func decodeStrict(raw []byte, into any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data after the input")
	}
	return nil
}

// checkFreeForm rejects map / interface / json.RawMessage fields that are not
// tagged sd:"secret" or sd:"audit", at any depth.
func checkFreeForm(t reflect.Type, path string) error {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() && !f.Anonymous {
			continue
		}
		if !f.IsExported() { // an unexported embedded struct: its exported fields are still input
			if err := checkFreeForm(f.Type, path+f.Name+"."); err != nil {
				return err
			}
			continue
		}
		tag := f.Tag.Get("sd")
		if tag != "" && tag != redact.TagSecret && tag != redact.TagAudit {
			return fmt.Errorf("field %s%s has an unknown sd tag %q", path, f.Name, tag)
		}
		if isFreeForm(f.Type) && tag == "" {
			return fmt.Errorf("field %s%s is free-form (%s): tag it sd:\"secret\" (redacted) or sd:\"audit\" (safe to record)", path, f.Name, f.Type)
		}
		if err := checkFreeForm(f.Type, path+f.Name+"."); err != nil {
			return err
		}
	}
	return nil
}

var (
	jsonMarshalerType = reflect.TypeFor[json.Marshaler]()
	textMarshalerType = reflect.TypeFor[encoding.TextMarshaler]()
)

func marshals(t reflect.Type) bool {
	p := reflect.PointerTo(t)
	return t.Implements(jsonMarshalerType) || p.Implements(jsonMarshalerType) ||
		t.Implements(textMarshalerType) || p.Implements(textMarshalerType)
}

// checkMarshalerSecrets rejects an input type that has a json.Marshaler or
// encoding.TextMarshaler struct with an sd:"secret" field anywhere inside it.
// Such a type encodes itself, so the audit row would record its own output and
// the field-level redaction could not reach the secret.
func checkMarshalerSecrets(t reflect.Type, seen map[reflect.Type]bool) error {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || seen[t] {
		return nil
	}
	seen[t] = true
	if marshals(t) && hasSecretField(t, map[reflect.Type]bool{}) {
		return fmt.Errorf("%s encodes itself (MarshalJSON or MarshalText) and has an sd:\"secret\" field inside it; its secrets could not be redacted from the audit row", t)
	}
	for i := 0; i < t.NumField(); i++ {
		if err := checkMarshalerSecrets(t.Field(i).Type, seen); err != nil {
			return err
		}
	}
	return nil
}

// hasSecretField reports whether t, or any struct reachable from it, has an
// sd:"secret" field.
func hasSecretField(t reflect.Type, seen map[reflect.Type]bool) bool {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || seen[t] {
		return false
	}
	seen[t] = true
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Tag.Get("sd") == redact.TagSecret || hasSecretField(f.Type, seen) {
			return true
		}
	}
	return false
}

var rawMessage = reflect.TypeFor[json.RawMessage]()

func isFreeForm(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
		if t == rawMessage {
			return true
		}
		t = t.Elem()
	}
	return t == rawMessage || t.Kind() == reflect.Map || t.Kind() == reflect.Interface
}

// Info describes a registered action (for docs and the M2 route table).
type Info struct {
	Name, Summary string
	Risk          Risk
	Scope         Scope
	Sensitive     bool
	AuditRead     bool
	SessionOnly   bool
	RecentCode    bool
	ConsoleOnly   bool
	JobOnly       bool
	RemovesAccess bool
	System        string
	WebhookOK     bool
	WebhookOnly   bool
	Unchanged     bool // Def.Unchanged is set
	InputType     reflect.Type
	OutputType    reflect.Type
}

// List returns every action sorted by name.
func (r *Registry) List() []Info {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Info, 0, len(r.actions))
	for _, a := range r.actions {
		out = append(out, Info{Name: a.name, Summary: a.summary, Risk: a.risk, Scope: a.scope, Sensitive: a.sensitive, AuditRead: a.auditRead,
			SessionOnly: a.sessionOnly, RecentCode: a.recentCode, ConsoleOnly: a.consoleOnly, JobOnly: a.jobOnly, RemovesAccess: a.removesAccess, System: a.system, WebhookOK: a.webhookOK, WebhookOnly: a.webhookOnly, Unchanged: a.hasUnchanged, InputType: a.inType, OutputType: a.outType})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Lookup returns the Info of one action.
func (r *Registry) Lookup(name string) (Info, bool) {
	a, err := r.lookup(name)
	if err != nil {
		return Info{}, false
	}
	return Info{Name: a.name, Summary: a.summary, Risk: a.risk, Scope: a.scope, Sensitive: a.sensitive, AuditRead: a.auditRead,
		SessionOnly: a.sessionOnly, RecentCode: a.recentCode, ConsoleOnly: a.consoleOnly, JobOnly: a.jobOnly, RemovesAccess: a.removesAccess, System: a.system, WebhookOK: a.webhookOK, WebhookOnly: a.webhookOnly, Unchanged: a.hasUnchanged, InputType: a.inType, OutputType: a.outType}, true
}

func (r *Registry) lookup(name string) (*action, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, ok := r.actions[name]
	if !ok {
		return nil, ErrUnknownAction
	}
	return a, nil
}

// Invoke runs an action as actor. Flow: size check and strict decode, Validate,
// policy, audit intent, Execute (or DryRun), audit outcome. A policy refusal
// writes one rate-limited "denied" row and returns a *DeniedError.
func (r *Registry) Invoke(ctx context.Context, actor Actor, name string, raw json.RawMessage, opts Options) (Result, error) {
	return r.invoke(ctx, actor, "", name, raw, opts)
}

// Authorize runs the decode, validation and policy steps without executing or
// auditing success (a denial is still recorded). A job queue calls it at enqueue
// time; the job then runs through SystemInvoker.InvokeAs, which checks again.
func (r *Registry) Authorize(ctx context.Context, actor Actor, name string, raw json.RawMessage, opts Options) error {
	act, p, err := r.prep(name, raw)
	if err != nil {
		return err
	}
	return r.check(ctx, actor, "", act, p, opts)
}

// Checked is what Check says about an action and its input.
type Checked struct {
	Info   Info
	Target string
	// Input is the decoded input written again: what would run, without a field that was given
	// twice or spelled in another case. It holds the input's secrets, if the action has any.
	Input json.RawMessage
}

// Check decodes and validates an input, and does nothing else: no policy, no audit and no way
// to run it. It is for a request that a person decides on later (plan 0038).
func (r *Registry) Check(name string, raw json.RawMessage) (Checked, error) {
	_, p, err := r.prep(name, raw)
	if err != nil {
		return Checked{}, err
	}
	in, err := json.Marshal(p.input)
	if err != nil {
		return Checked{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	info, _ := r.Lookup(name)
	return Checked{Info: info, Target: p.target, Input: in}, nil
}

// WritesClosed reports whether changes are refused now (an update is running).
func (r *Registry) WritesClosed() bool { return r.writesAreClosed() }

func (r *Registry) prep(name string, raw json.RawMessage) (*action, *prepared, error) {
	act, err := r.lookup(name)
	if err != nil {
		return nil, nil, err
	}
	if len(raw) > MaxInputBytes {
		return nil, nil, fmt.Errorf("%w: input is larger than %d bytes", ErrInvalidInput, MaxInputBytes)
	}
	p, err := act.prepare(raw)
	return act, p, err
}

func (r *Registry) check(ctx context.Context, actor Actor, executor string, act *action, p *prepared, opts Options) error {
	err := r.authorize(actor, executor, act, p.target, opts)
	if err == nil && actor.uploadOnly {
		err = r.checkUploadOnly(ctx, actor, p.input)
	}
	if err == nil {
		return nil
	}
	e := audit.Entry{ActorKind: string(actor.kind), ActorID: actor.id, Executor: executor, Action: act.name, Target: p.auditTarget,
		Risk: act.risk.String(), DryRun: opts.DryRun, ArgsJSON: p.args, RequestID: requestID(opts), Error: err.Error()}
	if e.ActorKind == "" {
		e.ActorKind, e.ActorID = "invalid", "invalid"
	}
	if e.ActorID == "" {
		e.ActorID = "unknown"
	}
	if _, derr := r.sink.Denied(ctx, e); derr != nil {
		r.log.Error("audit denied-row write failed", "action", act.name, "request_id", e.RequestID)
	}
	return err
}

// MergeWindow is how long one audit row stands for the repeats of a MergeAudit action.
const MergeWindow = 5 * time.Minute

// merged says the call is a repeat that the log already stands for. A log that cannot say
// so writes a row.
func (r *Registry) merged(ctx context.Context, actor Actor, name, target string) bool {
	log, ok := r.sink.(interface {
		HasOK(ctx context.Context, since time.Time, actorKind, actorID, action, target string) (bool, error)
	})
	if !ok {
		return false
	}
	has, err := log.HasOK(ctx, time.Now().Add(-MergeWindow), string(actor.kind), actor.id, name, target)
	return err == nil && has
}

func (r *Registry) invoke(ctx context.Context, actor Actor, executor, name string, raw json.RawMessage, opts Options) (Result, error) {
	res, err := r.run(ctx, actor, executor, name, raw, opts)
	// builds.upload_info answers only paths of the token's own app: a folder named like
	// another app is not that app's name.
	if actor.uploadOnly && (err != nil || name != "builds.upload_info") {
		return r.hideOthers(ctx, actor, res, err)
	}
	return res, err
}

func (r *Registry) run(ctx context.Context, actor Actor, executor, name string, raw json.RawMessage, opts Options) (Result, error) {
	act, p, err := r.prep(name, raw)
	if err != nil {
		return Result{}, err
	}
	if act.risk != RiskRead && !opts.DryRun && r.writesAreClosed() {
		return Result{}, Unavailable(ErrWritesClosed)
	}
	if err := r.check(ctx, actor, executor, act, p, opts); err != nil {
		return Result{}, err
	}
	call := Call{Actor: actor, RequestID: requestID(opts)}
	if p.unchanged != nil && !opts.DryRun {
		var same bool
		res, err := protect(ctx, func(ctx context.Context) (Result, error) {
			out, ok := p.unchanged(ctx, call)
			same = ok
			return Result{Out: out}, nil
		})
		if err != nil {
			return Result{}, redactExec(p.rd, err)
		}
		if same {
			return res, nil
		}
	}
	var run func(context.Context) (Result, error)
	if opts.DryRun {
		if p.dry == nil {
			return Result{}, ErrNoDryRun
		}
		run = func(ctx context.Context) (Result, error) {
			plan, err := p.dry(ctx, call)
			return Result{Plan: &plan}, markExec(err)
		}
	} else {
		run = func(ctx context.Context) (Result, error) {
			out, err := p.exec(ctx, call)
			return Result{Out: out}, markExec(err)
		}
	}
	if g := r.guard.Load(); g != nil && act.risk != RiskRead {
		guarded := run
		run = func(ctx context.Context) (Result, error) {
			if err := (*g)(ctx, act.name, p.input); err != nil {
				return Result{}, markExec(err)
			}
			return guarded(ctx)
		}
	}
	if act.risk == RiskRead && !act.sensitive && !act.auditRead {
		res, err := protect(ctx, run) // plain reads are not audited (Sensitive and AuditRead reads are)
		return res, redactExec(p.rd, err)
	}
	if act.mergeAudit && !opts.DryRun && r.merged(ctx, actor, act.name, p.auditTarget) {
		res, err := protect(ctx, run)
		if err != nil {
			// The row before it says ok: the failure is at least in the server's log.
			r.log.Warn("repeated action failed, with no audit row of its own", "action", act.name, "target", p.target, "request_id", call.RequestID)
		}
		return res, redactExec(p.rd, err)
	}
	intent := audit.Entry{ActorKind: string(actor.kind), ActorID: actor.id, Executor: executor, Action: act.name, Target: p.auditTarget,
		Risk: act.risk.String(), DryRun: opts.DryRun, ArgsJSON: withActorFacts(p.args, act.auditActor, actor), RequestID: call.RequestID}
	oc, err := audit.Execute(ctx, r.sink, r.log, p.rd, intent, run)
	if act.removesAccess && errors.Is(err, audit.ErrAuditUnavailable) {
		// An action that only removes access always runs; the gap is flagged.
		r.log.Error("access-removing action ran without an audit record: the intent could not be written", "action", act.name, "target", p.target, "request_id", call.RequestID)
		res, rerr := protect(ctx, run)
		res.Audited, res.AuditOutcomeRecorded = false, false
		if rerr != nil {
			return res, redactExec(p.rd, rerr)
		}
		return res, audit.ErrAuditOutcome
	}
	res := oc.Value
	res.Audited, res.AuditOutcomeRecorded, res.AuditIntentID = oc.IntentID != 0, oc.AuditOutcomeRecorded, oc.IntentID
	return res, redactExec(p.rd, err)
}

// execFailure marks an error that came out of an action's own code (as opposed to
// a policy, validation or audit error), so Invoke can redact exactly those.
type execFailure struct{ err error }

func (e *execFailure) Error() string { return e.err.Error() }
func (e *execFailure) Unwrap() error { return e.err }

func markExec(err error) error {
	if err == nil {
		return nil
	}
	return &execFailure{err}
}

// redactedError carries only redacted text. errors.Is and As still see the cause
// (a sentinel), but nothing that prints the error shows a secret from the input.
type redactedError struct {
	msg   string
	cause error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.cause }

// redactExec replaces an action's execution error by one whose text has the
// call's secret values removed before Invoke returns it.
func redactExec(rd *redact.Redactor, err error) error {
	var ef *execFailure
	if err == nil || !errors.As(err, &ef) {
		return err
	}
	red := &redactedError{msg: rd.Err(ef.err), cause: ef.err}
	if errors.Is(err, audit.ErrAuditOutcome) {
		return fmt.Errorf("%w: %w", red, audit.ErrAuditOutcome)
	}
	return red
}

func protect(ctx context.Context, fn func(context.Context) (Result, error)) (res Result, err error) {
	defer func() {
		if p := recover(); p != nil {
			_ = debug.Stack()
			err = markExec(fmt.Errorf("action panicked: %v", p))
		}
	}()
	return fn(ctx)
}

func requestID(o Options) string {
	if o.RequestID != "" {
		return o.RequestID
	}
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// withActorFacts adds the action's public facts about the actor (for example the
// request's Host) to the recorded arguments.
func withActorFacts(args string, f func(Actor) map[string]any, a Actor) string {
	var extra map[string]any
	if f != nil {
		extra = f(a)
	}
	// A webhook delivery's sender address (it may have passed the panel allowlist on its
	// signature alone, so the row says where it came from).
	if a.Kind() == KindWebhook && a.Peer().IsValid() {
		if extra == nil {
			extra = map[string]any{}
		}
		extra["sender_ip"] = a.Peer().String()
	}
	if len(extra) == 0 {
		return args
	}
	var m map[string]any
	if json.Unmarshal([]byte(args), &m) != nil || m == nil {
		return args
	}
	for k, v := range extra {
		m[k] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		return args
	}
	return string(b)
}
