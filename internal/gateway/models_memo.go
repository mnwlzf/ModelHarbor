package gateway

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	"modelharbor/internal/catalog"
	"modelharbor/internal/domain"
)

const (
	// modelsMemoCapacity bounds the memo. An entry is one (catalog generation,
	// dialect set, policy) triple, so this holds the working set of one admin page
	// without letting a long-lived process accumulate policies nobody lists again.
	modelsMemoCapacity = 256
	// modelsMemoTTL bounds an entry even when the catalog version never moves. A
	// listing is not purely a function of the catalog: key expiry and token billing
	// validity are wall-clock facts read by the same check, so an entry must not
	// outlive them by more than a short, bounded window.
	modelsMemoTTL = 5 * time.Minute
)

// modelsMemoEntry is one memoised listing. The slice is shared with every caller
// that hits the entry, so callers must treat it as read-only.
type modelsMemoEntry struct {
	key     string
	listed  []listedModel
	expires time.Time
}

// modelsMemo is a concurrency-safe LRU of model listings. The zero value is
// usable: the map and the eviction order are created on first write, which keeps
// an Engine built as a struct literal working without a constructor step.
type modelsMemo struct {
	mu      sync.Mutex
	now     func() time.Time
	entries map[string]*list.Element
	order   *list.List // front is the most recently used entry
}

func (m *modelsMemo) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

// get returns the memoised listing for key while it is younger than its TTL.
// A stale entry is dropped on the way out so a bump of the catalog version can
// never be resurrected by a later hit.
func (m *modelsMemo) get(key string) ([]listedModel, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	element, ok := m.entries[key]
	if !ok {
		return nil, false
	}
	entry := element.Value.(*modelsMemoEntry)
	if !m.clock().Before(entry.expires) {
		m.order.Remove(element)
		delete(m.entries, key)
		return nil, false
	}
	m.order.MoveToFront(element)
	return entry.listed, true
}

// put stores one listing and evicts the least recently used entries beyond the
// capacity. Re-storing an existing key refreshes it in place instead of growing
// the map.
func (m *modelsMemo) put(key string, listed []listedModel, ttl time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.entries == nil {
		m.entries = map[string]*list.Element{}
	}
	if m.order == nil {
		m.order = list.New()
	}
	entry := &modelsMemoEntry{key: key, listed: listed, expires: m.clock().Add(ttl)}
	if element, ok := m.entries[key]; ok {
		element.Value = entry
		m.order.MoveToFront(element)
	} else {
		m.entries[key] = m.order.PushFront(entry)
	}
	for m.order.Len() > modelsMemoCapacity {
		oldest := m.order.Back()
		if oldest == nil {
			return
		}
		stale := oldest.Value.(*modelsMemoEntry)
		m.order.Remove(oldest)
		delete(m.entries, stale.key)
	}
}

// len reports the number of live entries. Tests use it to prove that a nil
// catalog holder never writes to the memo.
func (m *modelsMemo) len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.entries)
}

// catalogVersion is the catalog generation a listing is memoised under. The
// snapshot's own version wins over the holder's: a listing must never be filed
// under a key that predates the data it was computed from, which is what happens
// when the first Current call builds the snapshot that the holder then numbers.
func (e *Engine) catalogVersion(facts *catalog.Facts) uint64 {
	if facts != nil {
		return facts.Version
	}
	if e.Catalog != nil {
		return e.Catalog.Version()
	}
	return 0
}

// visibleModelsMemoKey builds the memo key of one listing:
// `<catalog version>|<client dialects>|<policy fingerprint>`. It reports false
// when the policy cannot be fingerprinted, in which case the caller computes the
// listing without memoising it rather than failing the request.
func visibleModelsMemoKey(version uint64, clients []string, p domain.KeyPolicy) (string, bool) {
	fingerprint, ok := policyFingerprint(p)
	if !ok {
		return "", false
	}
	var b strings.Builder
	b.WriteString(strconv.FormatUint(version, 10))
	b.WriteByte('|')
	b.WriteString(strings.Join(clients, ","))
	b.WriteByte('|')
	b.WriteString(fingerprint)
	return b.String(), true
}

// policyFingerprint is the first 16 bytes of the SHA-256 of the policy JSON. The
// listing depends on the key's enabled state, its expiry, its scope and its
// site/account/upstream-key restrictions — every decision input of the static
// check — and marshalling the whole policy covers all of them, so two keys that
// would see different models can never share an entry.
func policyFingerprint(p domain.KeyPolicy) (string, bool) {
	raw, err := json.Marshal(p)
	if err != nil {
		return "", false
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16]), true
}
