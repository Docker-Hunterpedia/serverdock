package guardops

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
)

// guard_put and the saved policies (plan 0040, track 40-A): DATA/guard/<service>.json. A
// policy is put in force first and saved after, so a full disk never keeps protection from
// starting. No error or log line here quotes a policy.

// maxFile bounds one saved policy: the policy and its envelope.
const maxFile = edgepolicy.MaxBytes + 256

// maxUnreadable bounds the list of files guard_read reports.
const maxUnreadable = 64

type savedPolicy struct {
	Service int64              `json:"service"`
	Policy  *edgepolicy.Policy `json:"policy"`
}

// putOps serves guard_put, and guard_read with what this track knows: track 40-C's guardOps,
// merged after it, replaces guard_read with the full one.
func (s *server) putOps() map[string]agent.Handler {
	return map[string]agent.Handler{agent.OpGuardPut: s.put, agent.OpGuardRead: s.read}
}

func invalid(msg string) error { return &agent.OpError{Code: agent.CodeInvalid, Msg: msg} }

func (s *server) put(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a edgepolicy.PutArgs
	if err := agent.DecodeArgs(raw, &a); err != nil {
		return nil, invalid("the policy does not parse: this server's agent may be older than the hub")
	}
	if a.Service < 0 || a.Service > edgepolicy.MaxService {
		return nil, invalid("the service number is not valid")
	}
	if a.Policy != nil {
		if a.Policy.Version != a.Version {
			return nil, invalid("the policy's version differs from the request's")
		}
		if err := a.Policy.ValidateFor(a.Service); err != nil {
			return nil, invalid("the policy is not valid: " + err.Error())
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.proxy.SetPolicy(a.Service, a.Policy); err != nil {
		return nil, &agent.OpError{Code: agent.CodeConflict, Msg: "this server holds too many protection rules"}
	}
	delete(s.unreadable, a.Service)
	delete(s.hashes, a.Service)
	if a.Policy == nil {
		if err := s.discard(s.file(a.Service)); err != nil {
			return s.notSaved(a.Service, "the removed rules are still on disk and would come back at a restart", err), nil
		}
		return edgepolicy.PutResult{Saved: true}, nil
	}
	if err := s.save(a.Service, a.Policy); err != nil {
		// An older file must not take this one's place after a restart: without a file a
		// closed app stays closed.
		if rerr := s.discard(s.file(a.Service)); rerr != nil {
			return s.notSaved(a.Service, "the rules could not be saved, and the older ones could not be removed from disk: a restart would bring them back", rerr), nil
		}
		return s.notSaved(a.Service, "the rules are in force but could not be saved; after a restart they are missing", err), nil
	}
	s.hashes[a.Service] = a.Policy.Hash()
	return edgepolicy.PutResult{Saved: true}, nil
}

func (s *server) notSaved(service int64, reason string, err error) edgepolicy.PutResult {
	if pe := (*os.PathError)(nil); errors.As(err, &pe) {
		err = pe.Err
	}
	reason += " (" + agent.CleanText(err.Error(), 80) + ")"
	s.log.Warn("a protection policy was not saved", "service", service, "reason", reason)
	return edgepolicy.PutResult{Reason: reason}
}

func (s *server) dir() string { return filepath.Join(s.data, agentops.GuardDir) }

// file is the one path a service's policy has: its number in decimal.
func (s *server) file(service int64) string {
	return filepath.Join(s.dir(), strconv.FormatInt(service, 10)+".json")
}

// discard removes a saved policy, or empties it when it cannot be removed: an empty file is
// never put in force.
func (s *server) discard(path string) error {
	err := s.remove(path)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	f, terr := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if terr != nil {
		return err
	}
	return f.Close()
}

// checkDir says whether the directory is the agent's own and closed to others.
func (s *server) checkDir() error {
	st, err := os.Lstat(s.dir())
	if err != nil {
		return err
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); !st.IsDir() || !ok || int(sys.Uid) != s.euid {
		return errors.New("not a directory of the agent's user")
	}
	if st.Mode().Perm() != 0o700 {
		if st.Mode().Perm()&0o022 != 0 {
			return errors.New("the directory can be written by others")
		}
		return os.Chmod(s.dir(), 0o700)
	}
	return nil
}

func (s *server) save(service int64, p *edgepolicy.Policy) error {
	b, err := json.Marshal(savedPolicy{Service: service, Policy: p})
	if err != nil {
		return err
	}
	if err := os.Mkdir(s.dir(), 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := s.checkDir(); err != nil {
		return err
	}
	f, err := os.CreateTemp(s.dir(), "policy.*.tmp") // mode 0600
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, s.file(service))
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if d, derr := os.Open(s.dir()); derr == nil { // best effort: make the rename durable
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// load puts every saved policy in force. A file that fails a check is left where it is,
// reported by guard_read and not in force: a closed app stays closed. The caller holds mu.
func (s *server) load() {
	if err := s.checkDir(); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			s.note(-1, "the saved rules cannot be used: their directory is not the agent's own")
		}
		return
	}
	d, err := os.Open(s.dir())
	if err != nil {
		s.note(-1, "the saved rules could not be listed")
		return
	}
	defer d.Close()
	names, err := d.Readdirnames(4 * edgepolicy.MaxHeld)
	if err != nil && !errors.Is(err, io.EOF) {
		s.note(-1, "the saved rules could not be listed")
		return
	}
	slices.Sort(names) // the rules of all apps ("0.json") come first
	for _, name := range names {
		if strings.HasSuffix(name, ".tmp") {
			_ = os.Remove(filepath.Join(s.dir(), name))
			continue
		}
		base, ok := strings.CutSuffix(name, ".json")
		service, err := strconv.ParseInt(base, 10, 64)
		if !ok || err != nil || service < 0 || service > edgepolicy.MaxService || strconv.FormatInt(service, 10) != base {
			continue // not ours
		}
		p, err := s.readFile(service)
		if err != nil {
			s.note(service, "the saved rules could not be read: "+err.Error())
			continue
		}
		if err := s.proxy.SetPolicy(service, p); err != nil {
			s.note(service, "this server holds too many protection rules")
			continue
		}
		s.hashes[service] = p.Hash()
	}
}

// readFile reads and checks one saved policy. Its errors are fixed texts.
func (s *server) readFile(service int64) (*edgepolicy.Policy, error) {
	f, err := os.OpenFile(s.file(service), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.New("it cannot be opened")
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); !ok || int(sys.Uid) != s.euid || st.Mode().Perm()&0o022 != 0 {
		return nil, errors.New("not owned by the agent's user alone")
	}
	if st.Size() > maxFile {
		return nil, errors.New("too large")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil || len(b) > maxFile {
		return nil, errors.New("it cannot be read")
	}
	var saved savedPolicy
	if agent.DecodeArgs(b, &saved) != nil || saved.Policy == nil {
		return nil, errors.New("it does not parse")
	}
	if saved.Service != service {
		return nil, errors.New("it is for another service")
	}
	if saved.Policy.ValidateFor(service) != nil {
		return nil, errors.New("it is not valid")
	}
	return saved.Policy, nil
}

func (s *server) note(service int64, reason string) {
	s.log.Warn("a saved protection policy is not in force", "service", service, "reason", reason)
	if len(s.unreadable) < maxUnreadable {
		s.unreadable[service] = reason
	}
}

// unreadableList is the files not in force. The caller holds mu.
func (s *server) unreadableList() []edgepolicy.Unreadable {
	var out []edgepolicy.Unreadable
	for _, id := range slices.Sorted(maps.Keys(s.unreadable)) {
		out = append(out, edgepolicy.Unreadable{Service: id, Reason: s.unreadable[id]})
	}
	return out
}

func (s *server) read(_ context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a edgepolicy.ReadArgs
	if err := agent.DecodeArgs(raw, &a); err != nil {
		return nil, invalid("bad arguments")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	held := s.proxy.Policies()
	for i := range held {
		held[i].Hash = s.hashes[held[i].Service]
	}
	return edgepolicy.ReadResult{Policies: held, Unreadable: s.unreadableList()}, nil
}
