package brotli

import (
	"container/list"
	"crypto/sha256"
	"sync"
	"time"
)

// defaultTTL is how long a server keeps a dictionary after its last use.
const defaultTTL = 10 * time.Minute

// entryOverhead is charged per stored dictionary for the map entry, list
// element and item, so many tiny entries cannot dodge the byte bound.
const entryOverhead = 256

// DictKey names a stored dictionary: the SHA-256 of its bytes, within a
// scope (e.g. the authenticated account) so tenants never share one.
type DictKey struct {
	Scope string
	Hash  [sha256.Size]byte
}

// DictStore holds decoded request bodies for later dcb requests. Stored
// slices are never mutated by DecodeRequests or the store.
type DictStore interface {
	Get(key DictKey) ([]byte, bool)
	// Put stores dict under key and reports whether it kept it. Only then
	// is the client told it may use dict as a dictionary.
	Put(key DictKey, dict []byte) bool
}

// MemoryStore is an in-process LRU DictStore bounded by bytes, by a
// per-scope quota and by a sliding TTL, safe for concurrent use. It runs
// no goroutines: expired entries go on Get, Put and Sweep, so a server
// calls Sweep periodically (e.g. from a time.Ticker) for the TTL to bound
// retention while idle. Privacy: it holds whole request bodies
// (conversations) in memory until they expire or are evicted.
type MemoryStore struct {
	maxBytes int64
	// MaxScopeBytes caps the bytes retained for one scope, so one tenant
	// cannot evict every other tenant's dictionaries. When zero it
	// defaults to maxBytes/4 (with a small floor so a tiny store can
	// still hold one entry). Set it before concurrent use.
	MaxScopeBytes int64
	ttl           time.Duration
	now           func() time.Time

	mu    sync.Mutex
	bytes int64
	lru   list.List // of *storeItem, most recently used at the front
	items map[DictKey]*list.Element

	scopeBytes map[string]int64
	scopeLRU   map[string]*list.List // of *storeItem per scope
}

type storeItem struct {
	key      DictKey
	dict     []byte
	expires  time.Time
	globalEl *list.Element
	scopeEl  *list.Element
}

// NewMemoryStore returns a store holding at most maxBytes of
// dictionaries, each for ttl after its last use (0 means 10 minutes).
// Each scope is also capped at MaxScopeBytes, defaulting to maxBytes/4.
func NewMemoryStore(maxBytes int64, ttl time.Duration) *MemoryStore {
	if ttl <= 0 {
		ttl = defaultTTL
	}
	return &MemoryStore{
		maxBytes:   maxBytes,
		ttl:        ttl,
		now:        time.Now,
		items:      map[DictKey]*list.Element{},
		scopeBytes: map[string]int64{},
		scopeLRU:   map[string]*list.List{},
	}
}

// TTL is advertised to clients in the Dictionary-Stored acknowledgment.
func (s *MemoryStore) TTL() time.Duration { return s.ttl }

// scopeLimit is the byte quota for one scope.
func (s *MemoryStore) scopeLimit() int64 {
	if s.MaxScopeBytes > 0 {
		return s.MaxScopeBytes
	}
	if s.maxBytes <= 0 {
		return 0
	}
	return max(s.maxBytes/4, 4*entryOverhead)
}

// Get returns the dictionary stored under key, if it has not expired.
func (s *MemoryStore) Get(key DictKey) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.expire(now)
	el, ok := s.items[key]
	if !ok {
		return nil, false
	}
	it := el.Value.(*storeItem)
	it.expires = now.Add(s.ttl)
	s.lru.MoveToFront(el)
	if sl := s.scopeLRU[key.Scope]; sl != nil && it.scopeEl != nil {
		sl.MoveToFront(it.scopeEl)
	}
	return it.dict, true
}

// Put stores dict, evicting older entries to make room. It refuses (false)
// a dictionary larger than maxBytes or the scope quota.
func (s *MemoryStore) Put(key DictKey, dict []byte) bool {
	c := cost(dict)
	limit := s.scopeLimit()
	if c > s.maxBytes || limit > 0 && c > limit {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if el, ok := s.items[key]; ok {
		it := el.Value.(*storeItem)
		it.expires = now.Add(s.ttl)
		s.lru.MoveToFront(el)
		if sl := s.scopeLRU[key.Scope]; sl != nil && it.scopeEl != nil {
			sl.MoveToFront(it.scopeEl)
		}
		return true
	}
	it := &storeItem{key: key, dict: dict, expires: now.Add(s.ttl)}
	it.globalEl = s.lru.PushFront(it)
	sl := s.scopeLRU[key.Scope]
	if sl == nil {
		sl = list.New()
		s.scopeLRU[key.Scope] = sl
	}
	it.scopeEl = sl.PushFront(it)
	s.items[key] = it.globalEl
	s.bytes += c
	s.scopeBytes[key.Scope] += c
	s.expire(now)
	for limit > 0 && s.scopeBytes[key.Scope] > limit {
		sl := s.scopeLRU[key.Scope]
		if sl == nil || sl.Back() == nil {
			break
		}
		s.drop(sl.Back().Value.(*storeItem))
	}
	for s.bytes > s.maxBytes {
		if s.lru.Back() == nil {
			break
		}
		s.drop(s.lru.Back().Value.(*storeItem))
	}
	return true // the newest entry fits both bounds, so it survived
}

// Held reports the dictionaries and bytes (with overhead) currently stored.
func (s *MemoryStore) Held() (entries int, bytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.items), s.bytes
}

// expire drops expired items; the TTL slides on use, so the LRU tail is
// always the next to expire.
func (s *MemoryStore) expire(now time.Time) {
	for el := s.lru.Back(); el != nil && now.After(el.Value.(*storeItem).expires); el = s.lru.Back() {
		s.drop(el.Value.(*storeItem))
	}
}

func (s *MemoryStore) drop(it *storeItem) {
	if it.globalEl != nil {
		s.lru.Remove(it.globalEl)
		it.globalEl = nil
	}
	if it.scopeEl != nil {
		if sl := s.scopeLRU[it.key.Scope]; sl != nil {
			sl.Remove(it.scopeEl)
			if sl.Len() == 0 {
				delete(s.scopeLRU, it.key.Scope)
			}
		}
		it.scopeEl = nil
	}
	delete(s.items, it.key)
	c := cost(it.dict)
	s.bytes -= c
	s.scopeBytes[it.key.Scope] -= c
	if s.scopeBytes[it.key.Scope] <= 0 {
		delete(s.scopeBytes, it.key.Scope)
	}
}

// cost charges what the store actually retains: the whole backing array.
func cost(dict []byte) int64 { return int64(cap(dict)) + entryOverhead }

// Sweep drops every entry expired at now.
func (s *MemoryStore) Sweep(now time.Time) {
	s.mu.Lock()
	s.expire(now)
	s.mu.Unlock()
}
