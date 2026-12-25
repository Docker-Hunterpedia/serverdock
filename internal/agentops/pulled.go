package agentops

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/datadir"
)

// maxPulled bounds the image ids a remote agent remembers it pulled (plan 0031 review C2).
const maxPulled = 256

// pulledSet is the image ids this agent pulled itself, newest last, at most maxPulled. A remote
// agent creates containers only from these: a compromised hub cannot start an image that was
// already on the host for another reason. It lives in memory and, with a file, on disk (0600),
// so a restart keeps it.
type pulledSet struct {
	mu   sync.Mutex
	ids  []string
	path string
}

// loadPulled reads the file (a missing or damaged one is an empty set: the next deploy pulls
// again).
func loadPulled(path string) *pulledSet {
	p := &pulledSet{path: path}
	if path == "" {
		return p
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) > 64<<10 {
		return p
	}
	var ids []string
	if json.Unmarshal(raw, &ids) != nil {
		return p
	}
	for _, id := range ids {
		if imageIDRe().MatchString(id) {
			p.ids = append(p.ids, id)
		}
	}
	if len(p.ids) > maxPulled {
		p.ids = p.ids[len(p.ids)-maxPulled:]
	}
	return p
}

func (p *pulledSet) has(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, x := range p.ids {
		if x == id {
			return true
		}
	}
	return false
}

// add records id as the newest and saves the set. A failed save is returned: the image was
// pulled, but a restart would forget it.
func (p *pulledSet) add(id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	kept := p.ids[:0:0]
	for _, x := range p.ids {
		if x != id {
			kept = append(kept, x)
		}
	}
	kept = append(kept, id)
	if len(kept) > maxPulled {
		kept = kept[len(kept)-maxPulled:]
	}
	p.ids = kept
	if p.path == "" {
		return nil
	}
	raw, _ := json.Marshal(p.ids)
	return datadir.WriteAtomic(p.path, raw, 0o600)
}

// maxBuilt bounds the built images an agent has under their own names (plan 0045). Far above
// the versions kept of the services of one server.
const maxBuilt = 512

// builtImage is one name image_in gave here, when, and the id once the load was done.
type builtImage struct {
	Ref   string `json:"ref"`
	ID    string `json:"id,omitempty"`
	Added int64  `json:"added,omitempty"` // Unix seconds: when a load began that has not ended well; 0 after a good one
}

// unsure reports a name Docker may still be about to give: its load did not end well, and
// Docker's older image store goes on with a load it has in full. Such a name stays on the
// list although Docker does not have it. Added is from before the load, which may itself
// take the whole of LoadMaxTime, so the wait is twice that; either way round, so that a clock
// that was set wrong does not keep a name for long.
func (e builtImage) unsure() bool {
	return e.Added != 0 && time.Since(time.Unix(e.Added, 0)).Abs() < 2*build.LoadMaxTime
}

// notOurs reports that somebody else gave the name to the image id since: names such as
// serverdock.invalid/s7:b3 carry no install id.
func (e builtImage) notOurs(id string) bool { return e.ID != "" && e.Added == 0 && id != e.ID }

// builtSet is the images this agent loaded itself, kept apart from the pulled ids so that
// neither pushes the other out. A name leaves only when Docker no longer has it: when the set
// is full the next load is refused. It lives in memory and, with a file, on disk (0600).
type builtSet struct {
	mu   sync.Mutex
	list []builtImage
	path string
}

var errBuiltFull = errors.New("agentops: the list of built images is full")

// loadBuilt reads the file; a missing or damaged one is an empty set, and its images are
// then neither started nor removed by this agent: build again. The error says that a file
// that is there could not be used.
func loadBuilt(path string) (*builtSet, error) {
	b := &builtSet{path: path}
	if path == "" {
		return b, nil
	}
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return b, nil
	case err != nil:
		return b, err
	case len(raw) > 256<<10:
		return b, errors.New("the file is too large")
	}
	var list []builtImage
	if err := json.Unmarshal(raw, &list); err != nil {
		return b, err
	}
	for _, e := range list {
		if len(b.list) < maxBuilt && builtRefRe().MatchString(e.Ref) && (e.ID == "" || imageIDRe().MatchString(e.ID)) {
			b.list = append(b.list, e)
		}
	}
	return b, nil
}

func (b *builtSet) get(ref string) (builtImage, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	i := slices.IndexFunc(b.list, func(e builtImage) bool { return e.Ref == ref })
	if i < 0 {
		return builtImage{}, false
	}
	return b.list[i], true
}

func (b *builtSet) hasID(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return id != "" && slices.ContainsFunc(b.list, func(e builtImage) bool { return e.ID == id })
}

func (b *builtSet) all() []builtImage {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.list)
}

// add saves ref's name before its image is loaded. When the set is full, the names gone
// reports (and that are not unsure) are dropped first; with none, the load is refused. A failed save is returned and
// the name is not kept.
func (b *builtSet) add(ref string, gone func(ref string) bool) error {
	if _, ok := b.get(ref); ok {
		// Every attempt starts the wait again.
		return b.change(ref, func(e *builtImage) { e.Added = time.Now().Unix() })
	}
	if list := b.all(); len(list) >= maxBuilt {
		var dropped []string
		for _, e := range list {
			if !e.unsure() && gone(e.Ref) {
				dropped = append(dropped, e.Ref)
			}
		}
		if len(dropped) > 0 {
			if err := b.drop(dropped...); err != nil {
				return err
			}
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.list) >= maxBuilt {
		return errBuiltFull
	}
	old := b.list
	b.list = append(slices.Clone(old), builtImage{Ref: ref, Added: time.Now().Unix()})
	if err := b.save(); err != nil {
		b.list = old
		return err
	}
	return nil
}

// setID records what Docker calls ref's image, after a load that ended well.
func (b *builtSet) setID(ref, id string) error {
	return b.change(ref, func(e *builtImage) { e.ID, e.Added = id, 0 })
}

func (b *builtSet) change(ref string, f func(e *builtImage)) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.list {
		if b.list[i].Ref == ref {
			f(&b.list[i])
		}
	}
	return b.save()
}

func (b *builtSet) drop(refs ...string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.list = slices.DeleteFunc(slices.Clone(b.list), func(e builtImage) bool { return slices.Contains(refs, e.Ref) })
	return b.save()
}

// save writes the set; b.mu is held.
func (b *builtSet) save() error {
	if b.path == "" {
		return nil
	}
	raw, _ := json.Marshal(b.list)
	return datadir.WriteAtomic(b.path, raw, 0o600)
}
