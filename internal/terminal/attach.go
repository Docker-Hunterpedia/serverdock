package terminal

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"sync"
	"time"
)

// A terminal is attached with a key of its own, not with its id: the id is in terminal.list,
// which a stolen session can read without a code (security M1). The key is returned once,
// by the action that made the terminal, and only its hash is kept, in memory: a waiting
// terminal does not survive a restart. The page sends it as the socket's first message, so
// that it is in no URL a proxy would log.

// AttachFrame is the type of that first message; the rest of it is the key.
const AttachFrame byte = 8

// AttachMessageMax is the longest such message.
const AttachMessageMax = 64

type attachKey struct {
	hash [sha256.Size]byte
	made time.Time
}

type attachKeys struct {
	mu sync.Mutex
	m  map[string]attachKey
}

// newKey makes the key of the waiting terminal id. A key is forgotten once its terminal can
// no longer be attached.
func (t *Terminals) newKey(id string) string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	key := base64.RawURLEncoding.EncodeToString(b)
	now := t.c.Now()
	t.keys.mu.Lock()
	defer t.keys.mu.Unlock()
	if t.keys.m == nil {
		t.keys.m = map[string]attachKey{}
	}
	for old, k := range t.keys.m {
		if now.Sub(k.made) > t.c.Limits.AttachWithin+time.Second {
			delete(t.keys.m, old)
		}
	}
	t.keys.m[id] = attachKey{sha256.Sum256([]byte(key)), now}
	return key
}

// keyFits reports whether key is id's. Asking takes nothing: the row's state lets one
// attach through, and only that one forgets the key.
func (t *Terminals) keyFits(id, key string) bool {
	sum := sha256.Sum256([]byte(key))
	t.keys.mu.Lock()
	defer t.keys.mu.Unlock()
	k, ok := t.keys.m[id]
	return ok && subtle.ConstantTimeCompare(sum[:], k.hash[:]) == 1
}

func (t *Terminals) forgetKey(id string) {
	t.keys.mu.Lock()
	defer t.keys.mu.Unlock()
	delete(t.keys.m, id)
}
