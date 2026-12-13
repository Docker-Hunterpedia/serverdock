package agentops

import (
	"encoding/json"
	"os"
	"sync"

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
