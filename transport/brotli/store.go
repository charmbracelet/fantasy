package brotli

import (
	"container/list"
	"crypto/sha256"
	"sync"
	"time"
)

// defaultTTL is how long a server keeps a dictionary after its last use.
const defaultTTL = 10 * time.Minute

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
	Put(key DictKey, dict []byte)
}

// MemoryStore is an in-process LRU DictStore bounded by bytes and by a
// sliding TTL, safe for concurrent use. Privacy: it holds whole request
// bodies (conversations) in memory for up to TTL after their last use.
type MemoryStore struct {
	maxBytes int64
	ttl      time.Duration
	now      func() time.Time

	mu    sync.Mutex
	bytes int64
	lru   list.List // of *storeItem, most recently used at the front
	items map[DictKey]*list.Element
}

type storeItem struct {
	key     DictKey
	dict    []byte
	expires time.Time
}

// NewMemoryStore returns a store holding at most maxBytes of
// dictionaries, each for ttl after its last use (0 means 10 minutes).
func NewMemoryStore(maxBytes int64, ttl time.Duration) *MemoryStore {
	if ttl <= 0 {
		ttl = defaultTTL
	}
	return &MemoryStore{maxBytes: maxBytes, ttl: ttl, now: time.Now, items: map[DictKey]*list.Element{}}
}

// TTL is advertised to clients in the Dictionary-Stored acknowledgment.
func (s *MemoryStore) TTL() time.Duration { return s.ttl }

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
	return it.dict, true
}

func (s *MemoryStore) Put(key DictKey, dict []byte) {
	if int64(len(dict)) > s.maxBytes {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if el, ok := s.items[key]; ok {
		el.Value.(*storeItem).expires = now.Add(s.ttl)
		s.lru.MoveToFront(el)
		return
	}
	s.items[key] = s.lru.PushFront(&storeItem{key: key, dict: dict, expires: now.Add(s.ttl)})
	s.bytes += int64(len(dict))
	s.expire(now)
	for s.bytes > s.maxBytes {
		s.drop(s.lru.Back())
	}
}

// Held reports the dictionaries and bytes currently stored.
func (s *MemoryStore) Held() (entries int, bytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.items), s.bytes
}

// expire drops expired items; the TTL slides on use, so the LRU tail is
// always the next to expire.
func (s *MemoryStore) expire(now time.Time) {
	for el := s.lru.Back(); el != nil && now.After(el.Value.(*storeItem).expires); el = s.lru.Back() {
		s.drop(el)
	}
}

func (s *MemoryStore) drop(el *list.Element) {
	it := s.lru.Remove(el).(*storeItem)
	delete(s.items, it.key)
	s.bytes -= int64(len(it.dict))
}
